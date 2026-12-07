package runner

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"durpdeploy/internal/db"
)

// A socket server may commit a create after its client, or this process, dies.
// Write its identity before sending the request. Absence is not a receipt.
func (r *DeploymentRunner) beginSocketCreate(
	ctx context.Context, deploymentID int64, kind, name string,
) (db.ContainerCreateIntent, error) {
	if !r.engine.tracksPodmanCreates() {
		return db.ContainerCreateIntent{}, nil
	}
	intent := db.ContainerCreateIntent{
		DeploymentID: deploymentID, Namespace: r.engine.scope(),
		ObjectKind: kind, ObjectName: name,
	}
	return intent, r.repo.Queries.BeginContainerCreate(
		ctx, db.BeginContainerCreateParams(intent),
	)
}

func (p containerEndpoint) tracksPodmanCreates() bool {
	return (p.localPodman && p.url == "") || (p.url != "" && p.podmanAPI != nil)
}

// A named volume can be replaced implicitly by Podman during container create.
// Keep its exact generated name after the create settles, until its removal.
func (r *DeploymentRunner) beginWorkloadCreate(
	ctx context.Context, request localStepAttempt, name string,
) (db.ContainerCreateIntent, error) {
	var intent db.ContainerCreateIntent
	if !r.engine.localPodman && r.engine.podmanAPI == nil {
		return intent, nil
	}
	err := r.repo.WithTx(ctx, func(q *db.Queries) error {
		for _, stage := range []artifactStage{
			request.handoff, request.ansible.stage, request.artifact, request.approved,
		} {
			if stage.volume == "" {
				continue
			}
			if err := q.RecordContainerStageClaim(
				ctx,
				db.RecordContainerStageClaimParams{
					DeploymentID: request.deploymentID,
					Namespace:    r.engine.scope(),
					VolumeName:   stage.volume,
				},
			); err != nil {
				return err
			}
		}
		if r.engine.tracksPodmanCreates() {
			intent = db.ContainerCreateIntent{
				DeploymentID: request.deploymentID,
				Namespace:    r.engine.scope(),
				ObjectKind:   "container",
				ObjectName:   name,
			}
			return q.BeginContainerCreate(
				ctx,
				db.BeginContainerCreateParams(intent),
			)
		}
		return nil
	})
	if err == nil {
		r.mu.Lock()
		if r.stageClaims == nil {
			r.stageClaims = make(map[int64]bool)
		}
		r.stageClaims[request.deploymentID] = true
		r.mu.Unlock()
	}
	return intent, err
}

func (r *DeploymentRunner) releaseLiveStageClaims(
	ctx context.Context,
	id int64,
) error {
	r.mu.Lock()
	claimed := r.stageClaims[id]
	r.mu.Unlock()
	if !claimed {
		return nil
	}
	if err := r.releaseStageClaims(ctx, id); err != nil {
		return err
	}
	r.mu.Lock()
	delete(r.stageClaims, id)
	r.mu.Unlock()
	return nil
}

func (r *DeploymentRunner) releaseStageClaims(
	ctx context.Context,
	id int64,
) error {
	if r.repo == nil || r.engine.kind != "podman" {
		return nil
	}
	removed, err := r.repo.Queries.ReleaseContainerStageClaims(
		ctx,
		db.ReleaseContainerStageClaimsParams{
			DeploymentID: id, Namespace: r.engine.scope(),
		},
	)
	if err != nil || removed != 0 {
		return err
	}
	intents, err := r.repo.Queries.ListContainerCreateIntents(
		ctx,
		r.engine.scope(),
	)
	if err != nil {
		return err
	}
	for _, intent := range intents {
		if intent.DeploymentID == id {
			return errContainerCleanup
		}
	}
	return nil
}

func (r *DeploymentRunner) reconcileStageClaims(
	ctx context.Context,
	pending map[int64]bool,
) error {
	if r.repo == nil {
		return nil
	}
	claims, err := r.repo.Queries.ListContainerStageClaims(
		ctx,
		r.engine.scope(),
	)
	if err != nil {
		return err
	}
	recovered := make(map[int64]bool)
	for _, claim := range claims {
		if pending[claim.DeploymentID] {
			continue
		}
		if err := r.engine.removeClaimedStage(ctx, claim); err != nil {
			pending[claim.DeploymentID] = true
			slog.Warn(
				"retaining unconfirmed staging volume",
				"deployment_id",
				claim.DeploymentID,
				"namespace",
				claim.Namespace,
				"volume",
				claim.VolumeName,
				"err",
				err,
			)
			continue
		}
		recovered[claim.DeploymentID] = true
	}
	for id := range recovered {
		if pending[id] {
			continue
		}
		if err := r.releaseStageClaims(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func (p containerEndpoint) removeClaimedStage(
	ctx context.Context,
	claim db.ContainerStageClaim,
) error {
	volume, exists, err := p.inspectClaimedVolume(ctx, claim.VolumeName)
	if err != nil || !exists {
		return err
	}
	// Podman gives an implicit replacement no labels or options.
	implicit := volume.Driver == "local" && len(volume.Labels) == 0 &&
		len(volume.Options) == 0
	if !implicit && !volume.ownedBy(claim.Namespace) {
		return errors.New("cannot confirm ownership of claimed volume")
	}
	if _, err := p.command(ctx, "volume", "rm", claim.VolumeName).
		Output(); err != nil {
		return fmt.Errorf("remove claimed volume: %w", err)
	}
	return nil
}

func (v podmanVolume) ownedBy(namespace string) bool {
	return v.Labels["io.durpdeploy.namespace"] == namespace &&
		v.Labels["io.durpdeploy.artifact"] == "true"
}

func (r *DeploymentRunner) settleSocketCreate(
	ctx context.Context, intent db.ContainerCreateIntent,
) error {
	if intent.ObjectName == "" {
		return nil
	}
	save, cancel := context.WithTimeout(
		context.WithoutCancel(ctx),
		5*time.Second,
	)
	defer cancel()
	n, err := r.repo.Queries.SettleContainerCreate(
		save,
		db.SettleContainerCreateParams(intent),
	)
	if err != nil || n != 1 {
		return errors.Join(errContainerCleanup, err)
	}
	return nil
}

func (p containerEndpoint) observesSocketCreate(
	ctx context.Context,
	intent db.ContainerCreateIntent,
) bool {
	switch intent.ObjectKind {
	case "volume":
		volume, exists, err := p.inspectClaimedVolume(ctx, intent.ObjectName)
		return err == nil && exists &&
			volume.Name == intent.ObjectName && volume.Labels["io.durpdeploy.artifact"] == "true" &&
			volume.Labels["io.durpdeploy.namespace"] == intent.Namespace
	case "container":
		_, ok := p.inspectOwnedWorkload(ctx, intent)
		return ok
	}
	return false
}

type podmanWorkload struct {
	Name   string
	Config struct{ Labels map[string]string }
	Mounts []struct{ Type, Name, Destination string }
}

func (p containerEndpoint) inspectOwnedWorkload(
	ctx context.Context,
	intent db.ContainerCreateIntent,
) (podmanWorkload, bool) {
	var container podmanWorkload
	if p.podmanAPI != nil {
		if !p.podmanRead(
			ctx,
			"containers/"+url.PathEscape(intent.ObjectName)+"/json",
			&container,
		) {
			return container, false
		}
	} else {
		output, err := p.command(ctx, "container", "inspect", intent.ObjectName).
			Output()
		var workload []podmanWorkload
		if err != nil || json.Unmarshal(output, &workload) != nil ||
			len(workload) != 1 {
			return container, false
		}
		container = workload[0]
	}
	ok := strings.TrimPrefix(container.Name, "/") == intent.ObjectName &&
		container.Config.Labels["io.durpdeploy.attempt"] == intent.ObjectName &&
		container.Config.Labels["io.durpdeploy.namespace"] == intent.Namespace
	return container, ok
}

func (r *DeploymentRunner) pendingSocketCreates(
	ctx context.Context,
) (map[int64]bool, error) {
	if r.repo == nil {
		return nil, nil
	}
	intents, err := r.repo.Queries.ListContainerCreateIntents(
		ctx,
		r.engine.scope(),
	)
	if err != nil {
		return nil, err
	}
	pending := make(map[int64]bool, len(intents))
	if len(intents) == 0 {
		return pending, nil
	}
	claims, err := r.repo.Queries.ListContainerStageClaims(
		ctx,
		r.engine.scope(),
	)
	if err != nil {
		return nil, err
	}
	claimed := make(map[int64]bool)
	for _, claim := range claims {
		claimed[claim.DeploymentID] = true
	}
	for _, intent := range intents {
		observed := r.engine.observesSocketCreate(ctx, intent)
		if observed && intent.ObjectKind == "container" &&
			!claimed[intent.DeploymentID] {
			// A create interrupted before this schema upgrade has no recorded
			// mount names. Recover them from the acknowledged, labelled object.
			observed = r.claimPriorWorkloadMounts(ctx, intent)
		}
		if observed {
			if err := r.settleSocketCreate(ctx, intent); err != nil {
				return nil, err
			}
			continue
		}
		pending[intent.DeploymentID] = true
		slog.Warn(
			"retaining resources for an unconfirmed container runtime create",
			"deployment_id",
			intent.DeploymentID,
			"namespace",
			intent.Namespace,
			"kind",
			intent.ObjectKind,
			"name",
			intent.ObjectName,
		)
	}
	return pending, nil
}

func (r *DeploymentRunner) claimPriorWorkloadMounts(
	ctx context.Context,
	intent db.ContainerCreateIntent,
) bool {
	container, ok := r.engine.inspectOwnedWorkload(ctx, intent)
	if !ok {
		return false
	}
	prefix := fmt.Sprintf("durpdeploy-artifact-%d-", intent.DeploymentID)
	var volumes []string
	handoff := false
	for _, mount := range container.Mounts {
		if mount.Type != "volume" {
			continue
		}
		suffix, generated := strings.CutPrefix(mount.Name, prefix)
		nonce, err := hex.DecodeString(suffix)
		if !generated || err != nil || len(nonce) != 12 {
			return false
		}
		volumes = append(volumes, mount.Name)
		handoff = handoff || mount.Destination == deploymentStageMount
	}
	return handoff && r.repo.WithTx(ctx, func(q *db.Queries) error {
		for _, name := range volumes {
			if err := q.RecordContainerStageClaim(
				ctx,
				db.RecordContainerStageClaimParams{
					DeploymentID: intent.DeploymentID,
					Namespace:    intent.Namespace,
					VolumeName:   name,
				},
			); err != nil {
				return err
			}
		}
		return nil
	}) == nil
}

func protectedStageName(name string, pending map[int64]bool) bool {
	name = strings.TrimPrefix(name, "/")
	suffix, found := strings.CutPrefix(name, "durpdeploy-artifact-")
	if !found {
		suffix, found = strings.CutPrefix(name, "durpdeploy-")
	}
	id, _, separated := strings.Cut(suffix, "-")
	deploymentID, err := strconv.ParseInt(id, 10, 64)
	return found && separated && err == nil && pending[deploymentID]
}

func (r *DeploymentRunner) protectsContainer(
	ctx context.Context, id string, pending map[int64]bool,
) (bool, error) {
	if len(pending) == 0 {
		return false, nil
	}
	output, err := r.engine.command(ctx, "inspect", "--format={{.Name}}", id).
		Output()
	if err != nil {
		return false, fmt.Errorf("check orphan container identity: %w", err)
	}
	return protectedStageName(strings.TrimSpace(string(output)), pending), nil
}
