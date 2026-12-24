package runner

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/repository"
)

func (r *DeploymentRunner) failStep(
	ctx, cancelCtx context.Context,
	event events.Event,
	cancellationWins bool,
) {
	status, persisted := r.persistCompletion(
		ctx, cancelCtx, event.DeploymentID, "failed", cancellationWins,
	)
	if persisted && status == "failed" {
		r.publish(ctx, event)
	}
}

func (r *DeploymentRunner) completeDeployment(
	ctx, cancelCtx context.Context,
	deploymentID int64,
	status string,
	cancellationWins, localCleanupConfirmed bool,
) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cancellationWins && cancelCtx.Err() != nil {
		status = "cancelled"
	}
	var (
		transitioned bool
		kind         string
		operation    string
		startedAt    sql.NullInt64
	)
	err := r.repo.WithDeploymentTx(
		ctx,
		deploymentID,
		func(ctx context.Context, q *db.Queries) error {
			deployment, err := q.GetDeployment(ctx, deploymentID)
			if err != nil {
				return err
			}
			kind = deployment.Kind
			operation = deployment.Operation
			startedAt = deployment.StartedAt
			status, err = argoCompletionStatus(ctx, q, deployment, status)
			if err != nil {
				return err
			}
			if localCleanupConfirmed && status == "cleanup_unconfirmed" {
				if err := q.ConfirmRemoteDeploymentLocalCleanup(
					ctx,
					deploymentID,
				); err != nil {
					return err
				}
			}
			wasTerminal := false
			switch deployment.Status {
			case "succeeded",
				"failed",
				"cancelled",
				"rejected",
				"expired",
				"cleanup_unconfirmed":
				wasTerminal = true
				if status != "cleanup_unconfirmed" {
					status = deployment.Status
					return nil
				}
			}
			updated := true
			if status == "cancelled" {
				var n int64
				n, err = q.CancelStepDeployment(ctx, deploymentID)
				updated = n == 1
			} else {
				err = q.UpdateDeploymentStatus(
					ctx,
					db.UpdateDeploymentStatusParams{
						ID: deploymentID, Status: status,
						FinishedAt: sql.NullInt64{
							Int64: time.Now().Unix(), Valid: true,
						},
					},
				)
			}
			if err != nil {
				return err
			}
			transitioned = !wasTerminal && updated
			return finishDeploymentGates(ctx, q, deploymentID, status)
		},
	)
	if err == nil {
		delete(r.cancels, deploymentID)
		delete(r.argoRuns, deploymentID)
		if transitioned {
			duration := -time.Second
			if startedAt.Valid {
				duration = time.Since(time.Unix(startedAt.Int64, 0))
				if duration < 0 {
					duration = 0
				}
			}
			r.metrics.RecordDeploymentCompleted(
				kind,
				operation,
				status,
				duration,
			)
		}
		r.repo.NotifyRollout()
	}
	return status, err
}

func argoCompletionStatus(
	ctx context.Context,
	q *db.Queries,
	deployment db.Deployment,
	status string,
) (string, error) {
	if deployment.Operation != repository.ArgoSyncOperation {
		return status, nil
	}
	unsettled, err := q.HasUnsettledArgoSync(ctx, deployment.ID)
	if err != nil {
		return status, err
	}
	if unsettled != 0 {
		return status, repository.ErrArgoPending
	}
	request, err := q.GetArgoSyncRequest(ctx, deployment.ID)
	if err != nil {
		return status, err
	}
	if request.CancelRequested != 0 && status != "cleanup_unconfirmed" {
		status = "cancelled"
	}
	return status, nil
}

func finishDeploymentGates(
	ctx context.Context,
	q *db.Queries,
	deploymentID int64,
	status string,
) error {
	if err := q.FinishArtifactGates(ctx, db.FinishArtifactGatesParams{
		DeploymentID: deploymentID, Status: "cancelled",
	}); err != nil {
		return err
	}
	verificationStatus := "failed"
	if status == "cancelled" {
		verificationStatus = "cancelled"
	}
	return q.FinishDeploymentVerification(
		ctx,
		db.FinishDeploymentVerificationParams{
			DeploymentID: deploymentID, Status: verificationStatus,
		},
	)
}

func (r *DeploymentRunner) finalizeCancellation(
	ctx context.Context,
	deploymentID int64,
) {
	r.persistCompletion(
		ctx, context.Background(), deploymentID, "cancelled", false,
	)
}

func (r *DeploymentRunner) persistCompletion(
	ctx, cancelCtx context.Context,
	deploymentID int64,
	status string,
	cancellationWins bool,
) (string, bool) {
	localCleanupConfirmed := r.cleanupArtifact(deploymentID) == nil
	if !localCleanupConfirmed {
		status = "cleanup_unconfirmed"
		cancellationWins = false
	}
	finalStatus, err := r.completeDeployment(
		ctx,
		cancelCtx,
		deploymentID,
		status,
		cancellationWins,
		localCleanupConfirmed,
	)
	if err == nil {
		return finalStatus, true
	}
	r.UnregisterCancel(deploymentID)
	r.mu.Lock()
	if r.stopping {
		r.mu.Unlock()
		slog.Error("terminal status left for startup recovery",
			"deployment_id", deploymentID, "status", finalStatus, "err", err)
		return finalStatus, false
	}
	if _, exists := r.completionCancels[deploymentID]; exists {
		r.mu.Unlock()
		return finalStatus, false
	}
	retryCtx, cancelRetry := context.WithTimeout(
		context.WithoutCancel(ctx), 30*time.Second,
	)
	if r.completionCancels == nil {
		r.completionCancels = make(map[int64]context.CancelFunc)
	}
	r.completionCancels[deploymentID] = cancelRetry
	r.completionWork.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.completionWork.Done()
		defer func() {
			r.mu.Lock()
			delete(r.completionCancels, deploymentID)
			r.mu.Unlock()
		}()
		r.retryCompletion(retryCtx, cancelRetry, cancelCtx,
			deploymentID, status, cancellationWins, localCleanupConfirmed)
	}()
	slog.Error(
		"persist deployment terminal status",
		"deployment_id", deploymentID,
		"status", finalStatus,
		"err", err,
	)
	return finalStatus, false
}

func (r *DeploymentRunner) retryCompletion(
	ctx context.Context,
	cancel context.CancelFunc,
	cancelCtx context.Context,
	deploymentID int64,
	status string,
	cancellationWins, localCleanupConfirmed bool,
) {
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			slog.Error(
				"deployment terminal status retry exhausted",
				"deployment_id", deploymentID,
				"status", status,
				"err", ctx.Err(),
			)
			return
		case <-ticker.C:
			finalStatus, err := r.completeDeployment(
				ctx,
				cancelCtx,
				deploymentID,
				status,
				cancellationWins,
				localCleanupConfirmed,
			)
			if err == nil {
				slog.Info(
					"recovered deployment terminal status",
					"deployment_id", deploymentID,
					"status", finalStatus,
				)
				return
			}
		}
	}
}

// publish is a no-op when the runner has no event bus wired (SetEventBus
// never called), so tests and the recovery path don't need a bus.
func (r *DeploymentRunner) publish(
	ctx context.Context,
	event events.Event,
) {
	if r.bus == nil {
		return
	}
	r.bus.Publish(ctx, event)
}

func (r *DeploymentRunner) failUnlessCancelled(
	ctx, cancelCtx context.Context,
	deploymentID int64,
) {
	if cancelCtx.Err() != nil {
		r.finalizeCancellation(ctx, deploymentID)
		return
	}
	deployment, err := r.repo.Queries.GetDeployment(ctx, deploymentID)
	if err != nil {
		slog.Error(
			"load deployment after runner failure",
			"deployment_id", deploymentID,
			"err", err,
		)
		return
	}
	if deployment.Status == "cancelled" {
		return
	}
	release, err := r.repo.Queries.GetRelease(ctx, deployment.ReleaseID)
	if err != nil {
		slog.Error(
			"load release after runner failure",
			"deployment_id",
			deploymentID,
			"err",
			err,
		)
		r.persistCompletion(ctx, cancelCtx, deploymentID, "failed", true)
		return
	}
	r.failStep(ctx, cancelCtx, events.Event{
		Type: events.DeploymentFailed, DeploymentID: deploymentID,
		ProjectID: release.ProjectID, EnvironmentID: deployment.EnvironmentID,
		Message: "Deployment failed",
	}, true)
}
