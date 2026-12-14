package repository

import (
	"context"
	"database/sql"

	"durpdeploy/internal/db"
)

const remoteAgentFailedReason = "remote_agent_failed"

type RemoteTerminalResult struct {
	Changed         bool
	DeploymentID    int64
	ProjectID       int64
	EnvironmentID   int64
	EnvironmentName string
	State           string
}

func (r *Repository) FinishRemoteDeploymentLifecycle(
	ctx context.Context,
	identity RemoteLifecycleClaim,
	state string,
) (RemoteTerminalResult, error) {
	result := RemoteTerminalResult{}
	err := r.WithDeploymentTx(
		ctx,
		identity.DeploymentID,
		func(ctx context.Context, q *db.Queries) error {
			var err error
			result, err = finishRemoteDeploymentLifecycle(
				ctx,
				q,
				identity,
				state,
			)
			return err
		},
	)
	return result, err
}

func finishRemoteDeploymentLifecycle(
	ctx context.Context,
	q *db.Queries,
	identity RemoteLifecycleClaim,
	state string,
) (RemoteTerminalResult, error) {
	claim, deployment, err := lockRemoteLifecycle(ctx, q, identity, true)
	if err != nil {
		return RemoteTerminalResult{}, err
	}
	now, err := q.CurrentUnixTime(ctx)
	if err != nil {
		return RemoteTerminalResult{}, err
	}
	if claim.State == state {
		return RemoteTerminalResult{}, nil
	}
	if (state != "succeeded" && state != "failed" && state != "cleanup_unconfirmed") ||
		(claim.State != "started" && claim.State != "lost" && claim.State != "cancel_unconfirmed" &&
			(claim.State != "cancel_requested" || state != "cleanup_unconfirmed")) ||
		(deployment.Status != "running" && deployment.Status != "failed") {
		return RemoteTerminalResult{}, ErrRemoteLifecycleConflict
	}
	release, err := q.GetRelease(ctx, deployment.ReleaseID)
	if err != nil {
		return RemoteTerminalResult{}, err
	}
	environment, err := q.GetEnvironment(ctx, deployment.EnvironmentID)
	if err != nil {
		return RemoteTerminalResult{}, err
	}
	reason := sql.NullString{}
	if state == "failed" {
		reason = sql.NullString{String: remoteAgentFailedReason, Valid: true}
	}
	changed, err := q.FinishRemoteDeployment(
		ctx,
		db.FinishRemoteDeploymentParams{
			State: state, Reason: reason,
			Now:            sql.NullInt64{Int64: now, Valid: true},
			DeploymentID:   identity.DeploymentID,
			AgentID:        identity.AgentID,
			ClaimTokenHash: identity.ClaimTokenHash,
		},
	)
	if err != nil || changed != 1 {
		return RemoteTerminalResult{}, transitionError(err)
	}
	// A late outcome resolves the claim without reviving a failed deployment.
	if deployment.Status == "failed" && state != "cleanup_unconfirmed" {
		return RemoteTerminalResult{}, nil
	}
	changed, err = q.FinishRemoteDeploymentStatus(
		ctx,
		db.FinishRemoteDeploymentStatusParams{
			State:        state,
			Now:          sql.NullInt64{Int64: now, Valid: true},
			DeploymentID: identity.DeploymentID,
			AgentID: sql.NullString{
				String: identity.AgentID,
				Valid:  true,
			},
		},
	)
	if err != nil || changed != 1 {
		return RemoteTerminalResult{}, transitionError(err)
	}
	return RemoteTerminalResult{
		Changed:         true,
		DeploymentID:    deployment.ID,
		ProjectID:       release.ProjectID,
		EnvironmentID:   environment.ID,
		EnvironmentName: environment.Name,
		State:           state,
	}, nil
}

func (r *Repository) AcknowledgeRemoteCancellation(
	ctx context.Context,
	identity RemoteLifecycleClaim,
) (bool, error) {
	changed := false
	err := r.WithDeploymentTx(
		ctx,
		identity.DeploymentID,
		func(ctx context.Context, q *db.Queries) error {
			var err error
			changed, err = acknowledgeRemoteCancellation(ctx, q, identity)
			return err
		},
	)
	return changed, err
}

func acknowledgeRemoteCancellation(
	ctx context.Context,
	q *db.Queries,
	identity RemoteLifecycleClaim,
) (bool, error) {
	changed, _, err := acknowledgeRemoteCancellationWithOutcome(
		ctx,
		q,
		identity,
	)
	return changed, err
}

func acknowledgeRemoteCancellationWithOutcome(
	ctx context.Context,
	q *db.Queries,
	identity RemoteLifecycleClaim,
) (bool, bool, error) {
	claim, deployment, err := lockRemoteLifecycle(ctx, q, identity, true)
	if err != nil {
		return false, false, err
	}
	now, err := q.CurrentUnixTime(ctx)
	if err != nil {
		return false, false, err
	}
	if claim.State == "cancelled" {
		return false, false, nil
	}
	if (claim.State != "cancel_requested" && claim.State != "cancel_unconfirmed") ||
		(deployment.Status != "running" && deployment.Status != "failed") {
		return false, false, ErrRemoteLifecycleConflict
	}
	rows, err := q.AcknowledgeRemoteDeploymentCancellation(
		ctx,
		db.AcknowledgeRemoteDeploymentCancellationParams{
			Now:            sql.NullInt64{Int64: now, Valid: true},
			DeploymentID:   identity.DeploymentID,
			AgentID:        identity.AgentID,
			ClaimTokenHash: identity.ClaimTokenHash,
		},
	)
	if err != nil || rows != 1 {
		return false, false, transitionError(err)
	}
	if deployment.Status == "failed" {
		return true, false, nil
	}
	if err := cancelRemoteDeploymentStatus(ctx, q, now, identity); err != nil {
		return false, false, err
	}
	return true, true, nil
}

func cancelRemoteDeploymentStatus(
	ctx context.Context,
	q *db.Queries,
	now int64,
	identity RemoteLifecycleClaim,
) error {
	changed, err := q.CancelRemoteDeploymentStatus(
		ctx,
		db.CancelRemoteDeploymentStatusParams{
			Now:          sql.NullInt64{Int64: now, Valid: true},
			DeploymentID: identity.DeploymentID,
			AgentID: sql.NullString{
				String: identity.AgentID,
				Valid:  true,
			},
		},
	)
	if err != nil || changed != 1 {
		return transitionError(err)
	}
	return nil
}
