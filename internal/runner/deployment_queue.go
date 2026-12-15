package runner

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

// ServeQueue repairs missed launches without relying on an in-memory wakeup.
func (r *DeploymentRunner) ServeQueue(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	stagingExpiry := time.NewTicker(time.Minute)
	defer stagingExpiry.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-stagingExpiry.C:
			if err := r.repo.PurgeExpiredRetryStaging(ctx); err != nil {
				slog.Error("purge expired retry staging", "err", err)
			}
		case <-r.repo.QueueReady():
		case <-ticker.C:
			if err := r.repo.ReconcileDeploymentQueues(ctx); err != nil {
				slog.Error("reconcile deployment queues", "err", err)
				continue
			}
		}
		pending, err := r.repo.Queries.ListPendingDeployments(ctx)
		if err != nil {
			slog.Error("list admitted deployments", "err", err)
			continue
		}
		for _, d := range pending {
			if !d.AssignedAgentID.Valid {
				go r.Run(ctx, d.ID, d.ReleaseID, d.EnvironmentID)
			}
		}
		active, err := r.repo.Queries.ListRecoverableArgoSyncDeployments(ctx)
		if err != nil {
			slog.Error("list ArgoCD operations for observation", "err", err)
			continue
		}
		for _, d := range active {
			go r.Run(ctx, d.ID, d.ReleaseID, d.EnvironmentID)
		}
	}
}

// CancelPrestart also handles work admitted between the handler read and lock.
func (r *DeploymentRunner) CancelPrestart(
	ctx context.Context, id int64,
) (string, error) {
	err := r.repo.CancelQueuedDeployment(ctx, id)
	if errors.Is(err, repository.ErrDeploymentQueueConflict) {
		return "cancellation_requested", r.Cancel(id)
	}
	return "cancelled", err
}

type DeploymentCancellationKind int

const (
	CancellationIneligible DeploymentCancellationKind = iota
	CancellationPrestart
	CancellationArtifact
	CancellationRemote
	CancellationLocal
)

type DeploymentCancellation struct {
	Kind DeploymentCancellationKind
	// Status is meaningful on success for prestart, artifact, and local cancellation.
	Status string
}

// CancelDeployment selects and requests cancellation for a deployment.
// It returns the selected kind even if the request fails.
func (r *DeploymentRunner) CancelDeployment(
	ctx context.Context,
	deployment db.Deployment,
) (DeploymentCancellation, error) {
	id, status := deployment.ID, deployment.Status
	switch {
	case status == "queued" ||
		!deployment.AssignedAgentID.Valid && (status == "pending" || status == "pending_approval"):
		status, err := r.CancelPrestart(ctx, id)
		return DeploymentCancellation{
			Kind:   CancellationPrestart,
			Status: status,
		}, err
	case status == "awaiting_artifact_approval":
		const cancelled = "cancelled"
		err := r.repo.RejectArtifact(ctx, id, cancelled)
		return DeploymentCancellation{
			Kind:   CancellationArtifact,
			Status: cancelled,
		}, err
	case deployment.AssignedAgentID.Valid:
		err := r.repo.CancelAssignedRemoteDeployment(
			ctx,
			repository.RemoteAssignedDeployment{
				DeploymentID: id,
				AgentID:      deployment.AssignedAgentID.String,
			},
		)
		return DeploymentCancellation{Kind: CancellationRemote}, err
	case status == "running" || status == "publishing_artifact":
		err := r.Cancel(id)
		return DeploymentCancellation{
			Kind:   CancellationLocal,
			Status: status,
		}, err
	default:
		return DeploymentCancellation{Kind: CancellationIneligible}, nil
	}
}
