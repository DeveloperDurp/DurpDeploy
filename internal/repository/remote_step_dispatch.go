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

var errQueueStatement = errors.New(
	"remote step queue transaction failed before commit",
)

func (r *Repository) QueueRemoteStepRuns(
	ctx context.Context,
	deploymentID, stepIndex int64,
) (int64, error) {
	return r.queueRemoteStepRuns(ctx, deploymentID, stepIndex, nil)
}

// QueueRemoteStepWithLogs makes the waiting state and queue announcement
// visible before an agent can claim the step. If the announcement needs
// streaming log handling, the caller can write it normally after commit.
func (r *Repository) QueueRemoteStepWithLogs(
	ctx context.Context, waiting db.CreateStepDeploymentLogParams,
	announce func(int64) (string, bool),
) (count int64, rolledBack bool, err error) {
	count, err = r.queueRemoteStepRuns(
		ctx,
		waiting.DeploymentID,
		waiting.StepIndex.Int64,
		func(ctx context.Context, q *db.Queries, count int64) error {
			if err := lockDeploymentLogStream(
				ctx,
				q,
				waiting.DeploymentID,
			); err != nil {
				return err
			}
			if _, err := q.CreateStepDeploymentLog(ctx, waiting); err != nil {
				return err
			}
			if count == 0 {
				return nil
			}
			line, ok := announce(count)
			if !ok {
				return nil
			}
			return q.AppendStepDeploymentOutput(
				ctx,
				db.AppendStepDeploymentOutputParams{
					DeploymentID: waiting.DeploymentID,
					StepName:     waiting.StepName,
					StepIndex:    waiting.StepIndex,
					Line:         line,
				},
			)
		},
	)
	return count, errors.Is(err, errQueueStatement), err
}

func (r *Repository) queueRemoteStepRuns(
	ctx context.Context, deploymentID, stepIndex int64,
	logs func(context.Context, *db.Queries, int64) error,
) (int64, error) {
	var created int64
	var runs []db.ListRemoteStepRunsForRunnerRow
	err := r.WithDeploymentTx(
		ctx,
		deploymentID,
		func(ctx context.Context, q *db.Queries) (result error) {
			defer func() {
				if result != nil && logs != nil {
					result = errors.Join(result, errQueueStatement)
				}
			}()
			d, err := q.GetDeployment(ctx, deploymentID)
			if err != nil {
				return err
			}
			if err := advanceEnvironmentQueue(
				ctx,
				q,
				d.EnvironmentID,
			); err != nil {
				return err
			}
			created, err = q.CreateRemoteStepRuns(ctx,
				db.CreateRemoteStepRunsParams{
					DeploymentID: deploymentID, StepIndex: stepIndex,
				})
			if err != nil {
				return err
			}
			if logs != nil {
				if err := logs(ctx, q, created); err != nil {
					return err
				}
			}
			if created == 0 {
				return nil
			}
			runs, err = q.ListRemoteStepRunsForRunner(ctx,
				db.ListRemoteStepRunsForRunnerParams{
					DeploymentID: deploymentID, StepIndex: stepIndex,
				})
			return err
		},
	)
	if err != nil {
		return 0, err
	}
	if created > 0 {
		for _, run := range runs {
			r.notifyRemoteWork(run.AgentID)
		}
	}
	return created, err
}

// ClaimRemoteStepPayload may repeat prepare after a rolled-back claim.
// The callback must only prepare the payload, without external side effects.
func (r *Repository) ClaimRemoteStepPayload(
	ctx context.Context,
	agentID string,
	prepare func(RemotePayloadSnapshot) (RemotePreparedClaim, error),
) (RemoteClaim, bool, error) {
	type claimResult struct {
		claim       RemoteClaim
		claimed     bool
		completions []DeploymentCompletion
	}
	result, err := withPollClaimRetryValue(
		ctx,
		func() (claimResult, error) {
			attempt := claimResult{}
			waiting, err := r.Queries.ListWaitingRemoteStepRuns(ctx, agentID)
			if err != nil || len(waiting) == 0 {
				return attempt, err
			}
			candidate := waiting[0]
			err = r.WithDeploymentTx(
				ctx,
				candidate.DeploymentID,
				func(ctx context.Context, q *db.Queries) error {
					attempt.completions = nil
					claim, claimed, completion, err := r.claimRemoteStepPayload(
						ctx, q, agentID, candidate, prepare,
					)
					if claimed {
						attempt.claimed = true
						attempt.claim = claim
					}
					if completion != nil {
						attempt.completions = append(
							attempt.completions,
							*completion,
						)
					}
					return err
				},
			)
			if err != nil {
				return claimResult{}, err
			}
			return attempt, nil
		},
	)
	if err == nil {
		r.RecordDeploymentCompletions(result.completions)
	}
	return result.claim, result.claimed, err
}

func (r *Repository) claimRemoteStepPayload(
	ctx context.Context,
	q *db.Queries,
	agentID string,
	candidate db.ListWaitingRemoteStepRunsRow,
	prepare func(RemotePayloadSnapshot) (RemotePreparedClaim, error),
) (RemoteClaim, bool, *DeploymentCompletion, error) {
	locked, err := q.LockClaimAgent(ctx, agentID)
	if err != nil || locked == 0 {
		return RemoteClaim{}, false, nil, err
	}
	agent, err := q.GetAgent(ctx, agentID)
	if err != nil || agent.Draining != 0 {
		return RemoteClaim{}, false, nil, err
	}
	waiting, err := q.ListWaitingRemoteStepRuns(ctx, agentID)
	if err != nil || len(waiting) == 0 {
		return RemoteClaim{}, false, nil, err
	}
	if waiting[0].DeploymentID != candidate.DeploymentID ||
		waiting[0].StepIndex != candidate.StepIndex {
		return RemoteClaim{}, false, nil, nil
	}
	snapshot, err := r.remoteStepPayloadSnapshot(ctx, q, agentID, candidate)
	if errors.Is(err, agentexecution.ErrLimits) {
		completion, failErr := failInvalidRemoteSteps(
			ctx,
			q,
			candidate.DeploymentID,
			err,
		)
		return RemoteClaim{}, false, completion, failErr
	}
	if err != nil {
		return RemoteClaim{}, false, nil, err
	}
	prepared, err := prepare(snapshot)
	if errors.Is(err, containerenv.ErrEnvironment) {
		completion, failErr := failInvalidRemoteSteps(
			ctx,
			q,
			candidate.DeploymentID,
			err,
		)
		return RemoteClaim{}, false, completion, failErr
	}
	if err != nil {
		return RemoteClaim{}, false, nil, err
	}
	now, err := q.CurrentUnixTime(ctx)
	if err != nil {
		return RemoteClaim{}, false, nil, err
	}
	changed, err := q.ClaimRemoteStepRun(
		ctx,
		db.ClaimRemoteStepRunParams{
			ClaimTokenHash: prepared.TokenHash,
			Ciphertext: sql.NullString{
				String: string(
					prepared.Ciphertext,
				), Valid: true,
			},
			ClaimExpiresAt: sql.NullInt64{
				Int64: now + int64(
					agentproto.PreStartClaimTimeout/time.Second,
				),
				Valid: true,
			},
			Now: sql.NullInt64{
				Int64: now,
				Valid: true,
			},
			DeploymentID: candidate.DeploymentID,
			StepIndex:    candidate.StepIndex,
			AgentID:      agentID,
		},
	)
	if err != nil || changed == 0 {
		return RemoteClaim{}, false, nil, err
	}
	return RemoteClaim{
		DeploymentID: candidate.DeploymentID,
		Token:        prepared.Token,
		Ciphertext:   prepared.Ciphertext,
	}, true, nil, nil
}

func (r *Repository) remoteStepPayloadSnapshot(
	ctx context.Context,
	q *db.Queries,
	agentID string,
	candidate db.ListWaitingRemoteStepRunsRow,
) (RemotePayloadSnapshot, error) {
	snapshot, err := r.remotePayloadSnapshot(
		ctx,
		q,
		agentID,
		candidate.DeploymentID,
	)
	if err != nil {
		return RemotePayloadSnapshot{}, err
	}
	var matched *db.DeploymentStep
	for i := range snapshot.Steps {
		if snapshot.Steps[i].StepIndex == candidate.StepIndex {
			matched = &snapshot.Steps[i]
			break
		}
	}
	if matched == nil ||
		matched.Included == 0 ||
		matched.ExecutionTarget != "agent" {
		return RemotePayloadSnapshot{}, fmt.Errorf(
			"remote step index %d is not an included agent step",
			candidate.StepIndex,
		)
	}
	snapshot.Steps = []db.DeploymentStep{*matched}
	stage, err := q.HasStagingInput(ctx, db.HasStagingInputParams(candidate))
	if err != nil {
		return RemotePayloadSnapshot{}, err
	}
	snapshot.Staging = stage != 0
	return snapshot, nil
}

func failInvalidRemoteSteps(ctx context.Context, q *db.Queries,
	deploymentID int64, validationErr error,
) (*DeploymentCompletion, error) {
	dep, err := q.GetDeployment(ctx, deploymentID)
	if err != nil {
		return nil, err
	}
	if _, err := q.CreateDeploymentLog(ctx, db.CreateDeploymentLogParams{
		DeploymentID: deploymentID, Line: validationErr.Error(),
	}); err != nil {
		return nil, err
	}
	now, err := q.CurrentUnixTime(ctx)
	if err != nil {
		return nil, err
	}
	if err := q.FailInvalidWaitingRemoteSteps(ctx,
		db.FailInvalidWaitingRemoteStepsParams{
			DeploymentID: deploymentID,
			Now:          sql.NullInt64{Int64: now, Valid: true},
		}); err != nil {
		return nil, err
	}
	changed, err := q.FailInvalidRemoteStepDeployment(ctx,
		db.FailInvalidRemoteStepDeploymentParams{
			DeploymentID: deploymentID,
			Now:          sql.NullInt64{Int64: now, Valid: true},
		})
	if err != nil || changed != 1 || isTerminalDeploymentStatus(dep.Status) {
		return nil, err
	}
	return &DeploymentCompletion{
		Kind:       dep.Kind,
		Operation:  dep.Operation,
		Status:     "failed",
		StartedAt:  dep.StartedAt,
		FinishedAt: now,
	}, nil
}
