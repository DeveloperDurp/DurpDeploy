package runner

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"durpdeploy/internal/config"
	"durpdeploy/internal/containerenv"
	"durpdeploy/internal/db"
)

const deploymentStageMount = "/stage"

func deploymentStageCapacity(limits config.StagingLimits) int64 {
	return limits.PayloadBytes + limits.Entries*int64(os.Getpagesize())
}

func boundedStageTmpfs(capacity, nodes int64) string {
	// Security attributes also count against the tmpfs inode quota.
	return fmt.Sprintf(
		"noexec,nosuid,nodev,size=%d,nr_inodes=%d,uid=65534,gid=65534,mode=0755",
		capacity,
		2*(nodes+1),
	)
}

func (r *DeploymentRunner) recordContainerNamespace(
	ctx context.Context,
	deploymentID int64,
) (int64, error) {
	return r.repo.Queries.RecordContainerNamespace(ctx,
		db.RecordContainerNamespaceParams{
			DeploymentID: deploymentID,
			Namespace:    sql.NullString{String: r.engine.scope(), Valid: true},
		})
}

func (r *DeploymentRunner) stageDeployment(
	ctx context.Context,
	deploymentID int64,
	environment map[string]string,
) (artifactStage, error) {
	recorded, err := r.recordContainerNamespace(ctx, deploymentID)
	if err != nil {
		return artifactStage{}, fmt.Errorf("record staging namespace: %w", err)
	}
	if recorded != 1 {
		return artifactStage{}, errContainerCleanup
	}
	return r.stageDeploymentWithKeeper(ctx, deploymentID, environment, true)
}

// The caller records the runtime namespace before creating any stage.
func (r *DeploymentRunner) stageDeploymentWithKeeper(
	ctx context.Context,
	deploymentID int64,
	environment map[string]string,
	keepMounted bool,
) (artifactStage, error) {
	if _, exists := environment[containerenv.StageVariable]; exists {
		return artifactStage{}, fmt.Errorf(
			"%s conflicts with a snapshotted variable",
			containerenv.StageVariable,
		)
	}
	if r.localErr != nil {
		return artifactStage{}, r.localErr
	}
	return r.createStage(ctx, deploymentID, deploymentStageMount, keepMounted)
}

// ponytail: one writable directory per deployment; immutable publication and
// durable approval retention belong to the intermediate approval workflow.
func (r *DeploymentRunner) createStagingVolume(
	ctx context.Context,
	deploymentID int64,
	mount string,
) (artifactStage, error) {
	return r.createStage(ctx, deploymentID, mount, true)
}

func (r *DeploymentRunner) createStage(
	ctx context.Context,
	deploymentID int64,
	mount string,
	keepMounted bool,
) (artifactStage, error) {
	if err := ctx.Err(); err != nil {
		return artifactStage{}, err
	}
	// An engine can finish creating resources after its client is killed.
	// Let setup settle before cleanup, even when the deployment is cancelled.
	setupTimeout := 30 * time.Second
	if deadline, exists := ctx.Deadline(); exists {
		setupTimeout = min(setupTimeout, time.Until(deadline))
	}
	setupCtx, cancelSetup := context.WithTimeout(
		context.WithoutCancel(ctx), setupTimeout,
	)
	defer cancelSetup()
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return artifactStage{}, fmt.Errorf("name staging volume: %w", err)
	}
	name := fmt.Sprintf("durpdeploy-artifact-%d-%s", deploymentID,
		hex.EncodeToString(nonce[:]))
	stage := artifactStage{volume: name}
	if keepMounted {
		stage.keeper = name + "-keeper"
	}
	artifactLimits := r.repo.ResourceLimits().Artifact
	capacity, nodes := artifactStagingCapacity(
		artifactLimits,
	), artifactLimits.StagingNodes
	if mount == deploymentStageMount {
		limits := r.repo.ResourceLimits().Staging
		capacity = deploymentStageCapacity(limits)
		nodes = limits.Entries
	}
	if mount == ansibleMount {
		capacity, nodes = ansibleStagingBytes, ansibleStagingNodes
	}
	r.mu.Lock()
	r.staging[deploymentID] = append(r.staging[deploymentID], stage)
	r.mu.Unlock()
	defer func() {
		if setupCtx.Err() != nil {
			r.markStagingCreationUnconfirmed(deploymentID, stage.volume)
		}
	}()
	bounded := r.engine.kind == "docker" || mount == deploymentStageMount ||
		mount == ansibleMount
	options := boundedStageTmpfs(capacity, nodes)
	var created bool
	var intent db.ContainerCreateIntent
	if !keepMounted {
		var err error
		intent, err = r.beginSocketCreate(
			setupCtx,
			deploymentID,
			"volume",
			stage.volume,
		)
		if err != nil {
			r.forgetStagingVolume(deploymentID, stage.volume)
			return artifactStage{}, fmt.Errorf(
				"record pending staging create: %w",
				err,
			)
		}
	}
	// Use the native create only when restart recovery can track its receipt.
	if bounded && intent.Namespace != "" {
		var err error
		created, err = r.engine.createPodmanStage(
			setupCtx,
			stage.volume,
			options,
		)
		if err != nil {
			if created && errors.Is(err, errRejectedVolumeCreate) {
				if settleErr := r.settleSocketCreate(
					setupCtx,
					intent,
				); settleErr != nil {
					r.markStagingCreationUnconfirmed(deploymentID, stage.volume)
					err = errors.Join(err, settleErr)
				}
			} else if created {
				r.markStagingCreationUnconfirmed(deploymentID, stage.volume)
				err = errors.Join(errContainerCleanup, err)
			} else {
				r.forgetStagingVolume(deploymentID, stage.volume)
				stage = artifactStage{}
				err = errors.Join(err, r.settleSocketCreate(setupCtx, intent))
			}
			return stage, fmt.Errorf("create staging volume: %w", err)
		}
	}
	if !created {
		args := []string{
			"volume", "create", "--label=io.durpdeploy.artifact=true",
			"--label=io.durpdeploy.namespace=" + r.engine.scope(),
		}
		if bounded {
			args = append(args, "--driver=local", "--opt=type=tmpfs",
				"--opt=device=tmpfs", "--opt=o="+options)
		}
		args = append(args, stage.volume)
		create := r.engine.command(setupCtx, args...)
		if _, err := create.CombinedOutput(); err != nil {
			if !keepMounted && create.Process != nil &&
				(r.engine.url != "" || setupCtx.Err() != nil) {
				r.markStagingCreationUnconfirmed(deploymentID, stage.volume)
				err = errors.Join(errContainerCleanup, err)
			} else {
				err = errors.Join(err, r.settleSocketCreate(setupCtx, intent))
			}
			return stage, fmt.Errorf("create staging volume: %w", err)
		}
	}
	if err := r.settleSocketCreate(setupCtx, intent); err != nil {
		r.markStagingCreationUnconfirmed(deploymentID, stage.volume)
		return stage, err
	}
	if err := ctx.Err(); err != nil {
		return stage, err
	}
	if !keepMounted {
		return stage, nil
	}
	keeperMount := stage.volume + ":" + mount + ":rw,nocopy"
	if r.engine.kind == "podman" {
		keeperMount += ",noexec,nosuid,nodev"
		if mount == deploymentStageMount || mount == ansibleMount {
			keeperMount += ",z"
		} else {
			keeperMount += ",U"
		}
	}
	args := []string{
		"run", "--detach", "--pull=missing", "--name=" + stage.keeper,
		"--label=io.durpdeploy.namespace=" + r.engine.scope(),
		"--network=none", "--read-only", "--cap-drop=ALL",
		"--security-opt=no-new-privileges", "--user=65534:65534",
		fmt.Sprintf(
			"--pids-limit=%d",
			r.repo.ResourceLimits().Container.HelperPIDs,
		),
		fmt.Sprintf("--memory=%d", capacity+
			r.repo.ResourceLimits().Container.HelperMemoryOverheadBytes),
		"--cpus=" + strconv.FormatFloat(
			r.repo.ResourceLimits().Container.HelperCPUs, 'f', -1, 64),
		"--volume=" + keeperMount,
		"--entrypoint=/usr/bin/tail",
		r.engine.dockerHubImage(artifactHelperImage),
		"-f", "/dev/null",
	}
	if _, err := r.engine.command(setupCtx, args...).
		CombinedOutput(); err != nil {
		return stage, fmt.Errorf("start staging keeper: %w", err)
	}
	return stage, ctx.Err()
}

func (r *DeploymentRunner) markStagingCreationUnconfirmed(
	deploymentID int64, volume string,
) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for index, stage := range r.staging[deploymentID] {
		if stage.volume == volume {
			r.staging[deploymentID][index].creationUnconfirmed = true
			return
		}
	}
}

func (r *DeploymentRunner) releaseFinalKeeper(
	deploymentID int64,
	stage artifactStage,
) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := r.engine.removeContainer(ctx, stage.keeper); err != nil {
		return errors.Join(errContainerCleanup, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for index, owned := range r.staging[deploymentID] {
		if owned.volume == stage.volume {
			r.staging[deploymentID][index].keeper = ""
			break
		}
	}
	return nil
}

func (r *DeploymentRunner) deploymentMountArgs(stage artifactStage) []string {
	if stage.volume == "" {
		return nil
	}
	options := ":rw,nocopy"
	if r.engine.kind == "podman" {
		options += ",noexec,nosuid,nodev,z"
	}
	return []string{
		"--volume=" + stage.volume + ":" + deploymentStageMount + options,
	}
}

// Podman can create a plain volume when the named volume is absent. Check the
// attached volume after container creation, before allowing the workload to run.
func (r *DeploymentRunner) verifyAttemptStages(
	ctx context.Context, request localStepAttempt,
) error {
	limits := r.repo.ResourceLimits().Staging
	expected := map[string]string{
		request.handoff.volume: boundedStageTmpfs(
			deploymentStageCapacity(limits),
			limits.Entries,
		),
	}
	if request.ansible.input != nil {
		expected[request.ansible.stage.volume] = boundedStageTmpfs(
			ansibleStagingBytes,
			ansibleStagingNodes,
		)
	}
	args := []string{"volume", "inspect"}
	for name, options := range expected {
		var volume podmanVolume
		if !r.engine.podmanRead(ctx, "volumes/"+name+"/json", &volume) {
			args = append(args, name)
			continue
		}
		if !r.engine.validPodmanStage(volume, name, options) {
			return errors.New(
				"cannot verify staging volume ownership and limits",
			)
		}
		delete(expected, name)
	}
	if len(expected) == 0 {
		return nil
	}
	output, err := r.engine.command(ctx, args...).Output()
	if err != nil {
		return fmt.Errorf("inspect staging volumes: %w", err)
	}
	var volumes []podmanVolume
	if err := json.Unmarshal(
		output,
		&volumes,
	); err != nil ||
		len(volumes) != len(expected) {
		return errors.New("cannot verify staging volumes")
	}
	for _, volume := range volumes {
		options, found := expected[volume.Name]
		if !found || !r.engine.validPodmanStage(volume, volume.Name, options) {
			return errors.New(
				"cannot verify staging volume ownership and limits",
			)
		}
		delete(expected, volume.Name)
	}
	return nil
}
