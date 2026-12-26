package runner

import (
	"context"
	"database/sql"
	"errors"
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

var errStaleRunOwnership = errors.New("stale deployment run ownership")

func (r *DeploymentRunner) isStaleRunLocked(
	deploymentID int64,
	ownedToken uint64,
) bool {
	activeToken := r.cancelTokens[deploymentID]
	return (ownedToken == 0 && activeToken != 0) ||
		(ownedToken != 0 && activeToken != 0 && activeToken != ownedToken)
}

func (r *DeploymentRunner) completeDeployment(
	ctx, cancelCtx context.Context,
	deploymentID int64,
	status string,
	cancellationWins, localCleanupConfirmed bool,
) (string, bool, error) {
	ownedToken := cancelTokenFromContext(cancelCtx)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.isStaleRunLocked(deploymentID, ownedToken) {
		return status, false, errStaleRunOwnership
	}
	explicitCancel := ownedToken == 0 ||
		r.shutdownCancelled[deploymentID] != ownedToken
	if cancellationWins && cancelCtx.Err() != nil && explicitCancel {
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
		delete(r.cancelTokens, deploymentID)
		delete(r.explicitCancels, deploymentID)
		delete(r.shutdownCancelled, deploymentID)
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
	return status, transitioned, err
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
	ctx, cancelCtx context.Context,
	deploymentID int64,
) {
	r.persistCompletionDetached(
		ctx,
		withCancelToken(
			context.Background(),
			cancelTokenFromContext(cancelCtx),
		),
		deploymentID,
		"cancelled",
		false,
	)
}

func (r *DeploymentRunner) persistCompletion(
	ctx, cancelCtx context.Context,
	deploymentID int64,
	status string,
	cancellationWins bool,
) (string, bool) {
	return r.persistCompletionWithMode(
		ctx, cancelCtx, deploymentID, status, cancellationWins, false,
	)
}

func (r *DeploymentRunner) persistCompletionDetached(
	ctx, cancelCtx context.Context,
	deploymentID int64,
	status string,
	cancellationWins bool,
) (string, bool) {
	return r.persistCompletionWithMode(
		ctx, cancelCtx, deploymentID, status, cancellationWins, true,
	)
}

func (r *DeploymentRunner) persistCompletionWithMode(
	ctx, cancelCtx context.Context,
	deploymentID int64,
	status string,
	cancellationWins, detachWrite bool,
) (string, bool) {
	ownedToken := cancelTokenFromContext(cancelCtx)
	r.mu.Lock()
	stale := r.isStaleRunLocked(deploymentID, ownedToken)
	r.mu.Unlock()
	if stale {
		return status, false
	}
	localCleanupConfirmed := r.cleanupArtifact(deploymentID) == nil
	if !localCleanupConfirmed {
		status = "cleanup_unconfirmed"
		cancellationWins = false
	}
	var writeCtx context.Context
	var cancelWrite context.CancelFunc
	if detachWrite {
		writeCtx, cancelWrite = argoPersistenceContext(ctx)
	} else {
		writeCtx, cancelWrite = context.WithTimeout(ctx, 5*time.Second)
	}
	defer cancelWrite()
	finalStatus, _, err := r.completeDeployment(
		writeCtx,
		cancelCtx,
		deploymentID,
		status,
		cancellationWins,
		localCleanupConfirmed,
	)
	if err == nil {
		return finalStatus, true
	}
	if errors.Is(err, errStaleRunOwnership) {
		return finalStatus, false
	}
	r.mu.Lock()
	var runCancel context.CancelFunc
	var runToken uint64
	if ownedToken != 0 && r.cancelTokens[deploymentID] == ownedToken {
		runCancel = r.cancels[deploymentID]
		runToken = ownedToken
	}
	if r.stopping || errors.Is(err, repository.ErrArgoPending) {
		if runToken != 0 {
			r.unregisterCancelIfTokenLocked(deploymentID, runToken)
		}
	}
	if r.stopping {
		r.mu.Unlock()
		slog.Error("terminal status left for startup recovery",
			"deployment_id", deploymentID, "status", finalStatus, "err", err)
		return finalStatus, false
	}
	if errors.Is(err, repository.ErrArgoPending) {
		r.mu.Unlock()
		return finalStatus, false
	}
	if _, exists := r.completionCancels[deploymentID]; exists {
		r.mu.Unlock()
		return finalStatus, false
	}
	if runCancel != nil && runToken != 0 {
		if r.cancelTransferred == nil {
			r.cancelTransferred = make(map[int64]uint64)
		}
		r.cancelTransferred[deploymentID] = runToken
	}
	retryCtx, cancelRetry := context.WithTimeout(
		context.WithoutCancel(ctx), 30*time.Second,
	)
	if r.completionCancels == nil {
		r.completionCancels = make(map[int64]context.CancelFunc)
	}
	if r.completionTokens == nil {
		r.completionTokens = make(map[int64]uint64)
	}
	r.completionCancels[deploymentID] = cancelRetry
	if runToken != 0 {
		r.completionTokens[deploymentID] = runToken
	}
	r.completionWork.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.completionWork.Done()
		defer func() {
			r.mu.Lock()
			if runToken != 0 {
				r.unregisterCancelIfTokenLocked(deploymentID, runToken)
			}
			delete(r.completionCancels, deploymentID)
			if r.completionTokens[deploymentID] == runToken {
				delete(r.completionTokens, deploymentID)
			}
			r.mu.Unlock()
			if runCancel != nil && runToken != 0 {
				runCancel()
			}
		}()
		r.retryCompletion(retryCtx, cancelRetry, completionRetry{
			cancelCtx:             cancelCtx,
			deploymentID:          deploymentID,
			runToken:              runToken,
			status:                status,
			cancellationWins:      cancellationWins,
			localCleanupConfirmed: localCleanupConfirmed,
		})
	}()
	slog.Error(
		"persist deployment terminal status",
		"deployment_id", deploymentID,
		"status", finalStatus,
		"err", err,
	)
	return finalStatus, false
}

type completionRetry struct {
	cancelCtx             context.Context
	deploymentID          int64
	runToken              uint64
	status                string
	cancellationWins      bool
	localCleanupConfirmed bool
}

func (r *DeploymentRunner) retryCompletion(
	ctx context.Context,
	cancel context.CancelFunc,
	req completionRetry,
) {
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			slog.Error(
				"deployment terminal status retry exhausted",
				"deployment_id", req.deploymentID,
				"status", req.status,
				"err", ctx.Err(),
			)
			return
		case <-ticker.C:
			r.mu.Lock()
			stale := r.isStaleRunLocked(req.deploymentID, req.runToken)
			r.mu.Unlock()
			if stale {
				return
			}
			finalStatus, _, err := r.completeDeployment(
				ctx,
				req.cancelCtx,
				req.deploymentID,
				req.status,
				req.cancellationWins,
				req.localCleanupConfirmed,
			)
			if err == nil {
				slog.Info(
					"recovered deployment terminal status",
					"deployment_id", req.deploymentID,
					"status", finalStatus,
				)
				return
			}
			if errors.Is(err, repository.ErrArgoPending) ||
				errors.Is(err, errStaleRunOwnership) {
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
		r.finalizeCancellation(ctx, cancelCtx, deploymentID)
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
