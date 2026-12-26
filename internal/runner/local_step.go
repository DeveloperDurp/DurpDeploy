package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"durpdeploy/internal/agentexecution"
	"durpdeploy/internal/config"
	"durpdeploy/internal/containerenv"
	"durpdeploy/internal/interpreter"
	"durpdeploy/internal/stepdefinition"
)

var errContainerCleanup = errors.New("container cleanup unconfirmed")
var errPendingSocketCreate = errors.New("missing Podman create receipt")

type localStepProbes struct {
	runtimeHost  <-chan string
	imagePresent <-chan bool
}

type localStepAttempt struct {
	localStepProbes
	deploymentID  int64
	step          deploymentStep
	logWriter     *broadcastWriter
	environment   map[string]string
	attempt       int
	artifact      artifactStage
	verification  bool
	handoff       artifactStage
	approved      artifactStage
	ansible       ansibleAttempt
	releaseKeeper bool
	stageInput    *os.File
}

func (request localStepAttempt) prepareBeforeStart() bool {
	return request.releaseKeeper ||
		(request.handoff.volume != "" && request.handoff.keeper == "")
}

func (r *DeploymentRunner) runStepAttempt(
	runCtx context.Context, request localStepAttempt,
) (result error) {
	if err := agentexecution.ValidateLimitsWithPolicy(
		request.step.TimeoutSeconds,
		request.step.MaxRetries,
		r.repo.ResourceLimits().Execution,
	); err != nil {
		return err
	}
	if !r.beginLocalWork() {
		return context.Canceled
	}
	defer r.localWork.Done()
	if request.logWriter.outputFailed {
		return errPendingLogLimit
	}
	if err := request.logWriter.state("running"); err != nil {
		return err
	}
	defer func() {
		if request.verification {
			persistCtx, persistCancel := context.WithTimeout(
				context.WithoutCancel(runCtx),
				5*time.Second,
			)
			defer persistCancel()
			prev := request.logWriter.ctx
			request.logWriter.ctx = persistCtx
			defer func() { request.logWriter.ctx = prev }()
		}
		request.logWriter.finishState(result, runCtx.Err() != nil)
	}()
	if err := request.step.validateLocalContainerImage(); err != nil {
		return err
	}
	if r.localErr != nil {
		err := fmt.Errorf("initialize container execution: %w", r.localErr)
		_, _ = io.WriteString(request.logWriter, fmt.Sprintf(
			"step %q: attempt %d failed before execution: %v\n",
			request.step.Name, request.attempt, err,
		))
		request.logWriter.Flush()
		return err
	}
	if _, exists := request.environment[containerenv.StageVariable]; exists {
		return fmt.Errorf(
			"%s conflicts with a snapshotted variable",
			containerenv.StageVariable,
		)
	}
	if !request.releaseKeeper {
		stageCtx := runCtx
		if request.verification {
			var cancelStage context.CancelFunc
			stageCtx, cancelStage = context.WithTimeout(runCtx, 5*time.Second)
			defer cancelStage()
		}
		if err := r.checkLocalStepStaging(
			stageCtx, request.artifact, request.handoff, request.approved,
		); err != nil {
			return err
		}
	}
	if err := stepdefinition.Definition(request.step).
		ValidateKind(); err != nil {
		return err
	}
	selected := "ansible-playbook"
	var err error
	if request.step.Kind != stepdefinition.AnsibleKind {
		selected, err = interpreter.Validate(request.step.Interpreter)
		if err != nil {
			return err
		}
	}
	var host string
	if request.runtimeHost == nil {
		host = r.engine.hostname(runCtx)
	} else {
		select {
		case host = <-request.runtimeHost:
		case <-runCtx.Done():
			return runCtx.Err()
		}
	}
	limits := r.repo.ResourceLimits()
	timeout := time.Duration(
		limits.Execution.DefaultTimeoutSeconds,
	) * time.Second
	if request.step.TimeoutSeconds > 0 {
		timeout = time.Duration(request.step.TimeoutSeconds) * time.Second
	}
	stepCtx, cancel := context.WithTimeout(runCtx, timeout)
	request.logWriter.cancelAttempt = cancel
	if request.verification {
		prevLogCtx := request.logWriter.ctx
		request.logWriter.ctx = stepCtx
		defer func() {
			request.logWriter.ctx = prevLogCtx
		}()
	}
	defer cancel()
	if r.engine.kind == "docker" {
		err = r.rejectDockerImageVolumes(
			stepCtx,
			request.step.ContainerImage,
		)
		if err != nil {
			_, _ = io.WriteString(request.logWriter, fmt.Sprintf(
				"step %q: attempt %d failed before execution: %v\n",
				request.step.Name, request.attempt, err,
			))
			request.logWriter.Flush()
			return err
		}
	}
	split := request.prepareBeforeStart()
	if split && !request.hasImage(stepCtx, r.engine) {
		// Resolve the image before starting the mutation. A registry failure
		// cannot leave a deployment container behind.
		pull := r.engine.command(
			stepCtx, "pull", "--quiet",
			request.step.ContainerImage,
		)
		pull.Stderr = request.logWriter
		pull.WaitDelay = 2 * time.Second
		if err := pull.Run(); err != nil {
			return fmt.Errorf("prepare deployment image: %w", err)
		}
	}
	if request.step.Kind == stepdefinition.AnsibleKind {
		request.ansible, err = r.prepareAnsibleAttempt(stepCtx, request)
		defer func() {
			result = errors.Join(result, r.cleanupAnsibleAttempt(
				request.deploymentID, request.ansible.stage,
			))
		}()
		if err != nil {
			_, logErr := fmt.Fprintf(
				request.logWriter,
				"step %q: Ansible preparation failed: %v\n",
				request.step.Name,
				err,
			)
			request.logWriter.Flush()
			return errors.Join(err, logErr)
		}
	}
	selectedEnv, envArgs, err := request.containerEnvironment()
	if err != nil {
		_, logErr := fmt.Fprintf(request.logWriter,
			"step %q: failed before execution: %v\n", request.step.Name, err)
		request.logWriter.Flush()
		return errors.Join(err, logErr)
	}
	nonce := make([]byte, 12)
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	name := fmt.Sprintf(
		"durpdeploy-%d-%d-%s",
		request.deploymentID,
		request.attempt,
		hex.EncodeToString(nonce),
	)
	args := r.localContainerArgs(
		request,
		name,
		selected,
		timeout,
		envArgs,
		limits,
	)
	if _, err := io.WriteString(request.logWriter, fmt.Sprintf(
		"Execution location: target=server host=%q mode=container runtime=%q container=%q image=%q interpreter=%q attempt=%d\n",
		request.logWriter.scrubber.Scrub(host),
		r.engine.kind,
		name,
		request.step.ContainerImage,
		selected,
		request.attempt,
	)); err != nil {
		return fmt.Errorf("record execution location: %w", err)
	}
	if !split {
		r.trackAttempt(request.deploymentID, name)
	}
	var attemptTimedOut bool
	defer r.untrackAttempt(request.deploymentID)
	defer func() {
		if errors.Is(result, errPendingSocketCreate) {
			// Keep the eventual container as the durable create receipt.
			return
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(
			context.Background(),
			10*time.Second,
		)
		defer cleanupCancel()
		output, err := r.engine.removeContainer(cleanupCtx, name)
		persistCtx, persistCancel := context.WithTimeout(
			context.WithoutCancel(runCtx),
			5*time.Second,
		)
		defer persistCancel()
		prevLogCtx := request.logWriter.ctx
		request.logWriter.ctx = persistCtx
		defer func() { request.logWriter.ctx = prevLogCtx }()
		request.logWriter.Flush()
		if err != nil {
			result = errors.Join(
				result,
				fmt.Errorf(
					"%w: remove container %s: %v: %s",
					errContainerCleanup,
					name,
					err,
					strings.TrimSpace(string(output)),
				),
			)
			line := request.logWriter.scrubber.Scrub(fmt.Sprintf(
				"step %q: container cleanup unconfirmed: %v: %s",
				request.step.Name,
				err,
				strings.TrimSpace(string(output)),
			))
			if persistErr := request.logWriter.writeLine(
				line,
				"",
			); persistErr != nil {
				result = errors.Join(result, fmt.Errorf(
					"persist container cleanup diagnostic: %w", persistErr,
				))
			}
		}
		if attemptTimedOut {
			_, _ = io.WriteString(
				request.logWriter,
				fmt.Sprintf(
					"step %q: attempt %d timed out after %s\n",
					request.step.Name,
					request.attempt,
					timeout,
				),
			)
		}
	}()
	if split {
		args[0] = "create"
		if err := r.prepareMountedWorkload(
			stepCtx,
			request,
			name,
			args,
			selectedEnv,
		); err != nil {
			if errors.Is(err, context.DeadlineExceeded) &&
				stepCtx.Err() == context.DeadlineExceeded {
				attemptTimedOut = true
			}
			_, logErr := fmt.Fprintf(
				request.logWriter,
				"step %q: attempt %d could not start: %v\n",
				request.step.Name,
				request.attempt,
				err,
			)
			return errors.Join(err, logErr)
		}
		if request.releaseKeeper {
			// Confirm the keeper is still alive after the workload pins
			// the mount. This prevents accepting a remounted empty tmpfs.
			if err := r.checkLocalStepStaging(
				stepCtx, request.artifact, request.handoff, request.approved,
			); err != nil {
				return err
			}
			// Join helper cleanup before recording the attempt's outcome.
			released := make(chan error, 1)
			go func() {
				released <- r.releaseFinalKeeper(request.deploymentID, request.handoff)
			}()
			defer func() { result = errors.Join(result, <-released) }()
		}
		if request.ansible.input != nil {
			if err := r.engine.importAnsibleInputs(
				stepCtx,
				request.ansible,
			); err != nil {
				return err
			}
		}
		args = []string{"start", "--attach", "--interactive"}
		if r.engine.url != "" {
			// Podman Remote logs restart bookkeeping at error level.
			// Attached workload output and command errors still reach the log.
			args = append(args, "--log-level=fatal")
		}
		args = append(args, name)
		selectedEnv = nil
	}
	if split && r.engine.url != "" && r.engine.podmanAPI != nil {
		err = r.engine.startAttached(
			stepCtx,
			name,
			request.step.ScriptBody,
			request.logWriter,
		)
		if err == nil {
			err = r.engine.checkPodmanExit(stepCtx, name)
		}
	} else {
		cmd := r.engine.command(stepCtx, args...)
		cmd.Env = append(cmd.Env, selectedEnv...)
		if request.step.Kind != stepdefinition.AnsibleKind {
			cmd.Stdin = strings.NewReader(request.step.ScriptBody)
		}
		cmd.Stdout = request.logWriter
		cmd.Stderr = request.logWriter
		err = cmd.Run()
	}
	if request.logWriter.outputFailed {
		return errors.Join(errPendingLogLimit, err)
	}
	if err != nil {
		if stepCtx.Err() == context.DeadlineExceeded {
			attemptTimedOut = true
			return errors.Join(context.DeadlineExceeded, err)
		} else if runCtx.Err() == nil {
			_, _ = io.WriteString(
				request.logWriter,
				fmt.Sprintf(
					"step %q: attempt %d failed: %v\n",
					request.step.Name,
					request.attempt,
					err,
				),
			)
		}
	}
	return err
}

func (r *DeploymentRunner) prepareMountedWorkload(
	ctx context.Context, request localStepAttempt,
	name string, args, environment []string,
) (result error) {
	if request.stageInput != nil {
		// The final workload can be created and initialized while its
		// keeper installs the previous agent's authenticated archive.
		// Both operations must settle before the workload can start.
		transferCtx, stop := context.WithCancel(ctx)
		imported := make(chan error, 1)
		go func() {
			err := r.importRemoteStaging(
				transferCtx,
				request.handoff,
				request.stageInput,
			)
			if err == nil {
				err = r.replaceTransfer(request.deploymentID, nil)
			}
			imported <- err
		}()
		defer func() {
			if result != nil {
				stop()
			}
			if err := <-imported; err != nil {
				result = errors.Join(
					result,
					fmt.Errorf("staging failed before execution: %w", err),
				)
			}
			stop()
		}()
	}
	if err := r.prepareSingleUseAttempt(
		ctx,
		request,
		name,
		args,
		environment,
	); err != nil {
		return err
	}
	r.trackAttempt(request.deploymentID, name)
	if request.releaseKeeper || request.ansible.input != nil {
		if err := r.engine.initWorkload(ctx, name); err != nil {
			return fmt.Errorf("initialize staging mounts: %w", err)
		}
	}
	return nil
}

func (r *DeploymentRunner) prepareSingleUseAttempt(
	ctx context.Context,
	request localStepAttempt,
	name string,
	args, environment []string,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// The runtime can finish creating a container after losing its client.
	// Let create settle before cancellation can remove the container and volume.
	var setupCtx context.Context
	var finish context.CancelFunc
	if deadline, ok := ctx.Deadline(); ok {
		setupCtx, finish = context.WithDeadline(
			context.WithoutCancel(ctx),
			deadline,
		)
	} else {
		setupCtx, finish = context.WithCancel(context.WithoutCancel(ctx))
	}
	defer finish()
	stop := context.AfterFunc(ctx, func() {
		// Bound cancellation and shutdown even if a cold image pull is slow.
		timer := time.AfterFunc(30*time.Second, finish)
		<-setupCtx.Done()
		timer.Stop()
	})
	defer stop()
	intent, err := r.beginWorkloadCreate(setupCtx, request, name)
	if err != nil {
		return fmt.Errorf("record pending container create: %w", err)
	}
	var uncertain bool
	var receipt bytes.Buffer
	if intent.ObjectName != "" && r.engine.url != "" &&
		r.engine.podmanAPI != nil {
		uncertain, err = r.engine.runSocketCreate(
			setupCtx, args, environment, &receipt, request.logWriter,
		)
	} else {
		create := r.engine.command(setupCtx, args...)
		create.WaitDelay = 2 * time.Second
		create.Env = append(create.Env, environment...)
		create.Stderr = request.logWriter
		if intent.ObjectName != "" {
			create.Stdout = &receipt
		}
		err = create.Run()
		uncertain = create.Process != nil &&
			(setupCtx.Err() != nil || r.engine.url != "")
	}
	if err == nil && intent.ObjectName != "" {
		id, decodeErr := hex.DecodeString(strings.TrimSpace(receipt.String()))
		if decodeErr != nil || len(id) != 32 {
			err = errPendingSocketCreate
			uncertain = true
		}
	}
	if err != nil {
		// A remote command failure can mean the Engine lost its response
		// while creating the container and implicitly creating the volume.
		if uncertain {
			r.retainStagesForPendingCreate(request)
			err = errors.Join(errContainerCleanup, setupCtx.Err(), err)
			if intent.ObjectName != "" {
				err = errors.Join(errPendingSocketCreate, err)
			}
		} else {
			err = errors.Join(err, r.settleSocketCreate(setupCtx, intent))
		}
		return fmt.Errorf("create deployment container: %w", err)
	}
	if err := r.settleSocketCreate(setupCtx, intent); err != nil {
		r.retainStagesForPendingCreate(request)
		return errors.Join(errPendingSocketCreate, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.verifyAttemptStages(ctx, request)
}

func (r *DeploymentRunner) retainStagesForPendingCreate(
	request localStepAttempt,
) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for index, stage := range r.staging[request.deploymentID] {
		switch stage.volume {
		case request.handoff.volume, request.artifact.volume,
			request.approved.volume, request.ansible.stage.volume:
			stage.creationUnconfirmed = true
			stage.keepForPendingCreate = true
			r.staging[request.deploymentID][index] = stage
		}
	}
}

func (r *DeploymentRunner) checkLocalStepStaging(
	ctx context.Context, stages ...artifactStage,
) error {
	for _, stage := range stages {
		if stage.keeper == "" {
			continue
		}
		var container struct {
			Name   string
			State  struct{ Running bool }
			Config struct{ Labels map[string]string }
		}
		if r.engine.podmanRead(
			ctx,
			"containers/"+stage.keeper+"/json",
			&container,
		) {
			if container.State.Running &&
				strings.TrimPrefix(container.Name, "/") == stage.keeper &&
				container.Config.Labels["io.durpdeploy.namespace"] == r.engine.scope() {
				continue
			}
			return errors.New("staging container is unavailable")
		}
		output, err := r.engine.command(ctx, "inspect", "--format={{.State.Running}}", stage.keeper).
			Output()
		if err != nil || strings.TrimSpace(string(output)) != "true" {
			return errors.New("staging container is unavailable")
		}
	}
	return nil
}

func (r *DeploymentRunner) localContainerArgs(
	request localStepAttempt,
	name, selected string,
	timeout time.Duration,
	envArgs []string,
	limits config.Limits,
) []string {
	args := []string{"run"}
	// Older Podman Remote clients can report success after an attached
	// nonzero exit. Keep that container until its exit status is confirmed.
	confirmExit := r.engine.url != "" && r.engine.podmanAPI != nil &&
		request.prepareBeforeStart()
	if r.engine.kind == "podman" && !confirmExit {
		args = append(args, "--rm")
	}
	timeoutFlag := "--stop-timeout="
	if r.engine.kind == "podman" {
		timeoutFlag = "--timeout="
	}
	network := request.step.NetworkMode
	tmpfs := fmt.Sprintf("--tmpfs=/tmp:rw,nosuid,size=%d",
		limits.Container.TmpfsBytes)
	if request.step.ApprovalArtifactPath != "" ||
		request.approved.volume != "" {
		// Providers execute in /tmp; staging and approved context stay noexec.
		tmpfs = fmt.Sprintf(
			"--tmpfs=/tmp:rw,exec,nosuid,nodev,size=%d",
			limits.Artifact.DownloadBytes+limits.Container.TmpfsBytes,
		)
	}
	if network == "" {
		network = "none"
	}
	pullPolicy := "--pull=missing"
	if request.prepareBeforeStart() {
		pullPolicy = "--pull=never"
	}
	args = append(args,
		"--interactive", pullPolicy,
		timeoutFlag+fmt.Sprint(int64(timeout/time.Second)),
		"--log-driver=none",
		"--name="+name, "--label=io.durpdeploy.attempt="+name,
		"--label=io.durpdeploy.namespace="+r.engine.scope(),
		"--network="+network, "--read-only", "--cap-drop=ALL",
		"--security-opt=no-new-privileges", "--user=65534:65534",
		tmpfs,
		"--env=HOME=/tmp", "--env=TERM=dumb",
		fmt.Sprintf("--pids-limit=%d", r.repo.ResourceLimits().Container.PIDs))
	if r.engine.kind == "podman" {
		args = append(args, "--image-volume=ignore", "--http-proxy=false")
	}
	args = append(args, envArgs...)
	args = append(args, r.artifactMountArgs(request.artifact)...)
	args = append(args, r.deploymentMountArgs(request.handoff)...)
	if request.approved.volume != "" {
		args = append(
			args,
			"--volume="+request.approved.volume+":"+approvedMount+":ro,nocopy",
		)
	}
	if request.ansible.stage.volume != "" {
		opts := ":ro,nocopy"
		if request.ansible.input != nil {
			opts += ",noexec,nosuid,nodev,z"
		}
		args = append(
			args,
			"--volume="+request.ansible.stage.volume+":"+ansibleMount+opts,
		)
	}
	args = append(args, "--entrypoint="+selected, request.step.ContainerImage)
	if request.step.Kind == stepdefinition.AnsibleKind {
		return append(args, request.ansible.args...)
	}
	switch selected {
	case interpreter.Bash:
		if request.verification {
			args = append(args, "-p")
		}
		args = append(args, "-s")
	case interpreter.PowerShell:
		args = append(
			args,
			"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "-",
		)
	case interpreter.Python:
		args = append(args, "-")
	}
	return args
}
