package repository

import (
	"context"
	"database/sql"
	"errors"

	"durpdeploy/internal/db"
)

var ErrAgentUnavailable = errors.New("agent is not active and paired")

func (r *Repository) SetAgentDraining(
	ctx context.Context,
	agentID string,
	draining bool,
) (bool, error) {
	var changed int64
	err := withSQLiteBusyRetry(ctx, func() error {
		changed = 0
		return r.WithTx(ctx, func(q *db.Queries) error {
			locked, err := q.LockClaimAgent(ctx, agentID)
			if err != nil {
				return err
			}
			if _, err := q.GetAgent(ctx, agentID); err != nil {
				return err
			}
			if locked != 1 {
				return ErrAgentUnavailable
			}
			var value int64
			if draining {
				value = 1
			}
			changed, err = q.SetAgentDraining(ctx, db.SetAgentDrainingParams{
				ID: agentID, Draining: value,
			})
			return err
		})
	})
	if err != nil {
		return false, err
	}
	if changed != 0 && !draining {
		r.notifyRemoteWork(agentID)
	}
	return changed != 0, nil
}

func (r *Repository) RevokeAgent(
	ctx context.Context,
	agentID string,
) (bool, error) {
	changed := false
	var completions []DeploymentCompletion
	err := r.WithQueueMaintenanceTx(
		ctx,
		func(ctx context.Context, q *db.Queries) error {
			var err error
			completions = nil
			changed, completions, err = revokeAgent(ctx, q, agentID)
			return err
		},
	)
	if err == nil {
		r.RecordDeploymentCompletions(completions)
	}
	return changed, err
}

func revokeAgent(
	ctx context.Context,
	q *db.Queries,
	agentID string,
) (bool, []DeploymentCompletion, error) {
	locked, err := q.LockRevocableAgent(ctx, agentID)
	if err != nil {
		return false, nil, err
	}
	agent, err := q.GetAgent(ctx, agentID)
	if err != nil {
		return false, nil, err
	}
	if agent.Status == "revoked" {
		return false, nil, nil
	}
	if locked != 1 {
		return false, nil, ErrAgentUnavailable
	}
	if _, err := q.SetAgentStatus(ctx, db.SetAgentStatusParams{
		Status: "revoked",
		ID:     agentID,
	}); err != nil {
		return false, nil, err
	}
	if err := clearAgentTransferCapabilities(ctx, q, agentID); err != nil {
		return false, nil, err
	}
	now, err := q.CurrentUnixTime(ctx)
	if err != nil {
		return false, nil, err
	}
	if _, err := q.RevokeAgentRemoteStepRuns(
		ctx,
		db.RevokeAgentRemoteStepRunsParams{
			Now: sql.NullInt64{Int64: now, Valid: true}, AgentID: agentID,
		},
	); err != nil {
		return false, nil, err
	}
	claims, err := q.ListRevocableAgentClaims(ctx, agentID)
	if err != nil {
		return false, nil, err
	}
	var completions []DeploymentCompletion
	for _, claim := range claims {
		completion, err := revokeAgentClaim(ctx, q, now, claim)
		if err != nil {
			return false, nil, err
		}
		if completion != nil {
			completions = append(completions, *completion)
		}
	}
	stepCompletions, err := FailDeploymentsWithTerminalRemoteStepRuns(
		ctx,
		q,
		now,
	)
	if err != nil {
		return false, nil, err
	}
	completions = append(completions, stepCompletions...)
	if err := q.ReconcileTerminalVerifications(ctx); err != nil {
		return false, nil, err
	}
	return true, completions, nil
}

func revokeAgentClaim(
	ctx context.Context,
	q *db.Queries,
	now int64,
	claim db.RemoteDeploymentClaim,
) (*DeploymentCompletion, error) {
	dep, err := q.GetDeployment(ctx, claim.DeploymentID)
	if err != nil {
		return nil, err
	}
	var changed int64
	if claim.StartedAt.Valid {
		changed, err = q.RevokeStartedRemoteClaim(
			ctx,
			db.RevokeStartedRemoteClaimParams{
				Now:          sql.NullInt64{Int64: now, Valid: true},
				DeploymentID: claim.DeploymentID,
				AgentID:      claim.AgentID,
			},
		)
	} else {
		changed, err = q.RevokeUnstartedRemoteClaim(
			ctx,
			db.RevokeUnstartedRemoteClaimParams{
				Now:          sql.NullInt64{Int64: now, Valid: true},
				DeploymentID: claim.DeploymentID,
				AgentID:      claim.AgentID,
			},
		)
	}
	if err != nil || changed != 1 {
		return nil, transitionError(err)
	}
	changed, err = q.TerminateRevokedRemoteDeployment(
		ctx,
		db.TerminateRevokedRemoteDeploymentParams{
			Now:          sql.NullInt64{Int64: now, Valid: true},
			DeploymentID: claim.DeploymentID,
			AgentID: sql.NullString{
				String: claim.AgentID,
				Valid:  true,
			},
		},
	)
	if err != nil || changed != 1 {
		return nil, transitionError(err)
	}
	if isTerminalDeploymentStatus(dep.Status) {
		return nil, nil
	}
	return &DeploymentCompletion{
		Kind:       dep.Kind,
		Operation:  dep.Operation,
		Status:     "failed",
		StartedAt:  dep.StartedAt,
		FinishedAt: now,
	}, nil
}
