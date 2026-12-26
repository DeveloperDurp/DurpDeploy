package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"durpdeploy/internal/db"

	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
)

type RemoteAssignedDeployment struct {
	DeploymentID int64
	AgentID      string
}

func (r *Repository) CancelAssignedRemoteDeployment(
	ctx context.Context,
	assigned RemoteAssignedDeployment,
) error {
	_, err := r.CancelAssignedRemoteDeploymentStatus(ctx, assigned)
	return err
}

func (r *Repository) CancelAssignedRemoteDeploymentStatus(
	ctx context.Context,
	assigned RemoteAssignedDeployment,
) (string, error) {
	var (
		cancelled  bool
		status     = "cancellation_requested"
		dep        db.Deployment
		finishedAt int64
	)
	err := r.WithDeploymentTx(
		ctx,
		assigned.DeploymentID,
		func(ctx context.Context, q *db.Queries) error {
			cancelled = false
			status = "cancellation_requested"
			now, err := q.CurrentUnixTime(ctx)
			if err != nil {
				return err
			}
			identity := RemoteLifecycleClaim{
				DeploymentID: assigned.DeploymentID,
				AgentID:      assigned.AgentID,
			}
			claim, deployment, err := lockRemoteLifecycle(
				ctx,
				q,
				identity,
				false,
			)
			if err != nil {
				return err
			}
			switch claim.State {
			case "waiting", "claimed":
				if err := cancelUnstartedRemoteDeployment(
					ctx, q, now, identity, deployment.Status,
				); err != nil {
					return err
				}
				cancelled = true
				status = "cancelled"
				dep = deployment
				finishedAt = now
				return nil
			case "started":
				if deployment.Status != "running" {
					return ErrRemoteLifecycleConflict
				}
				return requestRemoteCancellation(
					ctx, q, now, assigned.DeploymentID,
				)
			case "cancel_requested":
				if deployment.Status == "running" {
					return nil
				}
			case "cancelled":
				if deployment.Status == "cancelled" {
					status = "cancelled"
					return nil
				}
			}
			return ErrRemoteLifecycleConflict
		},
	)
	if err == nil && cancelled {
		r.recordDeploymentCompleted(
			dep.Kind,
			dep.Operation,
			"cancelled",
			dep.StartedAt,
			finishedAt,
		)
	}
	return status, err
}

func cancelUnstartedRemoteDeployment(
	ctx context.Context,
	q *db.Queries,
	now int64,
	identity RemoteLifecycleClaim,
	status string,
) error {
	if status != "pending" && status != "pending_approval" {
		return ErrRemoteLifecycleConflict
	}
	if err := requestRemoteCancellation(
		ctx, q, now, identity.DeploymentID,
	); err != nil {
		return err
	}
	return cancelRemoteDeploymentStatus(ctx, q, now, identity)
}

func requestRemoteCancellation(
	ctx context.Context,
	q *db.Queries,
	now, deploymentID int64,
) error {
	changed, err := q.RequestRemoteDeploymentCancellation(ctx,
		db.RequestRemoteDeploymentCancellationParams{
			Now:          now,
			DeploymentID: deploymentID,
		})
	if err != nil || changed != 1 {
		return transitionError(err)
	}
	return nil
}

func (r *Repository) MaintainRemoteLifecycle(ctx context.Context) error {
	claims, err := r.Queries.ListRemoteLifecycleClaims(ctx)
	if err != nil {
		return err
	}
	for _, candidate := range claims {
		if err := r.maintainRemoteClaim(ctx, candidate); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repository) maintainRemoteClaim(
	ctx context.Context,
	candidate db.ListRemoteLifecycleClaimsRow,
) error {
	var (
		failed     bool
		dep        db.Deployment
		finishedAt int64
	)
	err := r.WithDeploymentTx(
		ctx,
		candidate.DeploymentID,
		func(ctx context.Context, q *db.Queries) error {
			failed = false
			now, err := q.CurrentUnixTime(ctx)
			if err != nil {
				return err
			}
			identity := RemoteLifecycleClaim{
				DeploymentID: candidate.DeploymentID,
				AgentID:      candidate.AgentID,
			}
			if candidate.State == "claimed" {
				if _, err := q.LockDeploymentLogStream(ctx, candidate.DeploymentID); err != nil {
					return err
				}
			}
			claim, deployment, err := lockRemoteLifecycle(
				ctx,
				q,
				identity,
				false,
			)
			if err != nil {
				if err == ErrRemoteLifecycleConflict {
					return nil
				}
				return err
			}
			switch claim.State {
			case "claimed":
				if claim.ClaimExpiresAt.Valid &&
					claim.ClaimExpiresAt.Int64 <= now {
					var depFailed bool
					depFailed, err = expireUnstartedRemoteClaim(
						ctx, q, now, claim,
					)
					if err == nil && depFailed {
						failed = true
						dep = deployment
						finishedAt = now
					}
					return err
				}
			case "started":
				var depFailed bool
				depFailed, err = loseStaleRemoteClaim(
					ctx, q, now, identity, claim, deployment,
				)
				if err == nil && depFailed {
					failed = true
					dep = deployment
					finishedAt = now
				}
				return err
			case "cancel_requested":
				var depFailed bool
				depFailed, err = expireStaleRemoteCancellation(
					ctx, q, now, identity, claim, deployment,
				)
				if err == nil && depFailed {
					failed = true
					dep = deployment
					finishedAt = now
				}
				return err
			}
			return nil
		},
	)
	if err == nil && failed {
		r.recordDeploymentCompleted(
			dep.Kind,
			dep.Operation,
			"failed",
			dep.StartedAt,
			finishedAt,
		)
	}
	return err
}

func expireUnstartedRemoteClaim(
	ctx context.Context,
	q *db.Queries,
	now int64,
	claim db.RemoteDeploymentClaim,
) (bool, error) {
	changed, err := q.ExpireRemoteClaim(ctx, db.ExpireRemoteClaimParams{
		Now:          now,
		DeploymentID: claim.DeploymentID,
		AgentID:      claim.AgentID,
	})
	if err != nil || changed != 1 {
		return false, transitionError(err)
	}
	if claim.ExpiredClaims == 0 {
		return false, nil
	}
	changed, err = q.FailUnstartedRemoteDeploymentStatus(
		ctx,
		db.FailUnstartedRemoteDeploymentStatusParams{
			Now:          sql.NullInt64{Int64: now, Valid: true},
			DeploymentID: claim.DeploymentID,
			AgentID:      sql.NullString{String: claim.AgentID, Valid: true},
		},
	)
	if err != nil || changed != 1 {
		return false, transitionError(err)
	}
	_, err = q.CreateDeploymentLog(ctx, db.CreateDeploymentLogParams{
		DeploymentID: claim.DeploymentID,
		Line: fmt.Sprintf(
			"Agent %q did not start the deployment after two claims.",
			claim.AgentID,
		),
	})
	return err == nil, err
}

func loseStaleRemoteClaim(
	ctx context.Context,
	q *db.Queries,
	now int64,
	identity RemoteLifecycleClaim,
	claim db.RemoteDeploymentClaim,
	deployment db.Deployment,
) (bool, error) {
	staleBefore := now - int64(agentproto.LostThreshold/time.Second)
	if !claim.LastHeartbeatAt.Valid ||
		claim.LastHeartbeatAt.Int64 > staleBefore {
		return false, nil
	}
	changed, err := q.LoseStaleRemoteClaim(ctx, db.LoseStaleRemoteClaimParams{
		Now:          sql.NullInt64{Int64: now, Valid: true},
		DeploymentID: claim.DeploymentID,
		AgentID:      claim.AgentID,
		StaleBefore:  sql.NullInt64{Int64: staleBefore, Valid: true},
	})
	if err != nil || changed != 1 {
		return false, transitionError(err)
	}
	err = failRemoteDeployment(ctx, q, now, identity, deployment)
	return err == nil, err
}

func expireStaleRemoteCancellation(
	ctx context.Context,
	q *db.Queries,
	now int64,
	identity RemoteLifecycleClaim,
	claim db.RemoteDeploymentClaim,
	deployment db.Deployment,
) (bool, error) {
	staleBefore := now - int64(
		agentproto.CancelAcknowledgementTimeout/time.Second,
	)
	if !claim.CancelRequestedAt.Valid ||
		claim.CancelRequestedAt.Int64 > staleBefore {
		return false, nil
	}
	changed, err := q.ExpireRemoteCancellationClaim(ctx,
		db.ExpireRemoteCancellationClaimParams{
			Now:          sql.NullInt64{Int64: now, Valid: true},
			DeploymentID: claim.DeploymentID,
			AgentID:      claim.AgentID,
			StaleBefore:  sql.NullInt64{Int64: staleBefore, Valid: true},
		})
	if err != nil || changed != 1 {
		return false, transitionError(err)
	}
	err = failRemoteDeployment(ctx, q, now, identity, deployment)
	return err == nil, err
}

func failRemoteDeployment(
	ctx context.Context,
	q *db.Queries,
	now int64,
	identity RemoteLifecycleClaim,
	deployment db.Deployment,
) error {
	if deployment.Status != "running" {
		return ErrRemoteLifecycleConflict
	}
	changed, err := q.FailRemoteDeploymentStatus(ctx,
		db.FailRemoteDeploymentStatusParams{
			Now:          sql.NullInt64{Int64: now, Valid: true},
			DeploymentID: identity.DeploymentID,
			AgentID:      sql.NullString{String: identity.AgentID, Valid: true},
		})
	if err != nil || changed != 1 {
		return transitionError(err)
	}
	return nil
}
