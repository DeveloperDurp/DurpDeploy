package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"durpdeploy/internal/agentexecution"
	"durpdeploy/internal/containerenv"
	"durpdeploy/internal/db"

	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
)

type RemotePreparedClaim struct {
	Token      string
	TokenHash  []byte
	Ciphertext []byte
}

type RemoteClaim struct {
	DeploymentID int64
	Token        string
	Ciphertext   []byte
}

// ClaimRemoteDeploymentPayload may repeat prepare after a rolled-back claim.
// The callback must only prepare the payload, without external side effects.
func (r *Repository) ClaimRemoteDeploymentPayload(
	ctx context.Context,
	agentID string,
	prepare func(RemotePayloadSnapshot) (RemotePreparedClaim, error),
) (RemoteClaim, bool, error) {
	var (
		result      RemoteClaim
		completions []DeploymentCompletion
	)
	claimed := false
	recordClaim := func(claim RemoteClaim) {
		result, claimed = claim, true
	}
	recordFailed := func(failed []DeploymentCompletion) {
		completions = append(completions, failed...)
	}
	err := withPollClaimRetry(ctx, func() error {
		result = RemoteClaim{}
		claimed = false
		completions = nil
		waiting, err := r.Queries.ListWaitingRemoteDeploymentClaims(
			ctx,
			agentID,
		)
		if err != nil || len(waiting) == 0 {
			return err
		}
		candidate := waiting[0]
		return r.WithDeploymentTx(
			ctx,
			candidate,
			func(ctx context.Context, q *db.Queries) error {
				result = RemoteClaim{}
				claimed = false
				completions = nil
				return r.claimRemoteDeploymentPayload(
					ctx,
					q,
					agentID,
					candidate,
					prepare,
					recordClaim,
					recordFailed,
				)
			},
		)
	})
	if err != nil {
		return RemoteClaim{}, false, err
	}
	r.RecordDeploymentCompletions(completions)
	return result, claimed, nil
}

func (r *Repository) claimRemoteDeploymentPayload(
	ctx context.Context,
	q *db.Queries,
	agentID string,
	candidate int64,
	prepare func(RemotePayloadSnapshot) (RemotePreparedClaim, error),
	recordClaim func(RemoteClaim),
	recordFailed func([]DeploymentCompletion),
) error {
	locked, err := q.LockClaimAgent(ctx, agentID)
	if err != nil {
		return fmt.Errorf("lock active agent: %w", err)
	}
	if locked == 0 {
		return nil
	}
	agent, err := q.GetAgent(ctx, agentID)
	if err != nil || agent.Draining != 0 {
		return err
	}
	now, err := q.CurrentUnixTime(ctx)
	if err != nil {
		return fmt.Errorf("read database time: %w", err)
	}
	waiting, err := q.ListWaitingRemoteDeploymentClaims(
		ctx,
		agentID,
	)
	if err != nil {
		return fmt.Errorf("list waiting remote claims: %w", err)
	}
	if len(waiting) == 0 ||
		waiting[0] != candidate {
		return nil
	}
	locked, err = q.LockWaitingRemoteDeploymentClaim(
		ctx,
		db.LockWaitingRemoteDeploymentClaimParams{
			DeploymentID: candidate,
			AgentID:      agentID,
		},
	)
	if err != nil {
		return fmt.Errorf("lock waiting remote claim: %w", err)
	}
	if locked == 0 {
		return nil
	}
	locked, err = q.LockPendingRemoteDeployment(
		ctx,
		db.LockPendingRemoteDeploymentParams{
			DeploymentID: candidate,
			AgentID: sql.NullString{
				String: agentID,
				Valid:  true,
			},
		},
	)
	if err != nil {
		return fmt.Errorf("lock pending deployment: %w", err)
	}
	if locked == 0 {
		return nil
	}
	snapshot, err := r.remotePayloadSnapshot(
		ctx,
		q,
		agentID,
		candidate,
	)
	if errors.Is(err, agentexecution.ErrLimits) {
		// The claim schema uses a shared capability failure category.
		// Keep the exact validation error in the deployment log.
		if _, err := q.CreateDeploymentLog(ctx, db.CreateDeploymentLogParams{
			DeploymentID: candidate, Line: err.Error(),
		}); err != nil {
			return err
		}
		return failWaitingRemotePayload(
			ctx,
			q,
			candidate,
			agentID,
			now,
			"remote_execution_capability_unavailable",
			recordFailed,
		)
	}
	if err != nil {
		return err
	}
	prepared, err := prepare(snapshot)
	if err != nil {
		if errors.Is(err, containerenv.ErrEnvironment) {
			if _, logErr := q.CreateDeploymentLog(ctx, db.CreateDeploymentLogParams{
				DeploymentID: candidate, Line: err.Error(),
			}); logErr != nil {
				return logErr
			}
			return failWaitingRemotePayload(
				ctx,
				q,
				candidate,
				agentID,
				now,
				"remote_execution_capability_unavailable",
				recordFailed,
			)
		}
		if errors.Is(err, agentproto.ErrUnsupportedProtocol) {
			return failWaitingRemotePayload(
				ctx,
				q,
				candidate,
				agentID,
				now,
				"remote_payload_requires_agent_3",
				recordFailed,
			)
		}
		return err
	}
	changed, err := q.ClaimRemoteDeployment(
		ctx,
		db.ClaimRemoteDeploymentParams{
			ClaimTokenHash: prepared.TokenHash,
			Ciphertext: sql.NullString{
				String: string(prepared.Ciphertext),
				Valid:  true,
			},
			ClaimExpiresAt: now + int64(
				agentproto.PreStartClaimTimeout/time.Second,
			),
			Now:          now,
			DeploymentID: candidate,
			AgentID:      agentID,
		},
	)
	if err != nil {
		return fmt.Errorf("claim remote deployment: %w", err)
	}
	if changed == 0 {
		return nil
	}
	recordClaim(RemoteClaim{
		DeploymentID: candidate,
		Token:        prepared.Token,
		Ciphertext:   prepared.Ciphertext,
	})
	return nil
}

func failWaitingRemotePayload(ctx context.Context, q *db.Queries,
	deploymentID int64, agentID string, now int64, reason string,
	recordFailed func([]DeploymentCompletion),
) error {
	if err := q.FailWaitingRemotePayload(ctx, db.FailWaitingRemotePayloadParams{
		DeploymentID: deploymentID, AgentID: agentID,
		Now:    sql.NullInt64{Int64: now, Valid: true},
		Reason: sql.NullString{String: reason, Valid: true},
	}); err != nil {
		return err
	}
	failed, err := q.FailUnsupportedRemoteDeploymentStatus(ctx,
		db.FailUnsupportedRemoteDeploymentStatusParams{
			Now: sql.NullInt64{Int64: now, Valid: true}, AgentID: agentID,
		})
	if err != nil {
		return err
	}
	if len(failed) > 0 && recordFailed != nil {
		completions := make([]DeploymentCompletion, 0, len(failed))
		for _, row := range failed {
			completions = append(completions, DeploymentCompletion{
				Kind:       row.Kind,
				Operation:  row.Operation,
				Status:     "failed",
				StartedAt:  row.StartedAt,
				FinishedAt: now,
			})
		}
		recordFailed(completions)
	}
	return nil
}
