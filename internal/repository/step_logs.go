package repository

import (
	"context"
	"database/sql"

	"durpdeploy/internal/db"
	"durpdeploy/internal/logscrub"
)

// Serialize log allocation through commit per deployment. Identity values alone
// do not follow commit order on PostgreSQL. The frozen source provides a durable
// row that cancellation and agent lifecycle transitions do not need to lock.
func (r *Repository) withDeploymentLogTx(
	ctx context.Context,
	id int64,
	fn func(*db.Queries) error,
) error {
	return r.WithTx(ctx, func(q *db.Queries) error {
		if err := lockDeploymentLogStream(ctx, q, id); err != nil {
			return err
		}
		return fn(q)
	})
}

func lockDeploymentLogStream(
	ctx context.Context,
	q *db.Queries,
	id int64,
) error {
	locked, err := q.LockDeploymentLogStream(ctx, id)
	if err == nil && locked != 1 {
		return sql.ErrNoRows
	}
	return err
}

// Commit the terminal state and buffered tail together, before a reader can
// observe completion. The same lock also orders IDs across concurrent agents.
func (r *Repository) FinishRemoteStepWithLogs(
	ctx context.Context,
	identity RemoteLifecycleClaim,
	state string,
	scrubber *logscrub.Scrubber,
) ([]db.DeploymentLog, bool, error) {
	var inserted []db.DeploymentLog
	handled := false
	err := r.WithDeploymentTx(
		ctx,
		identity.DeploymentID,
		func(ctx context.Context, q *db.Queries) error {
			locked, err := q.LockDeploymentLogStream(ctx, identity.DeploymentID)
			if err != nil {
				return err
			}
			if locked != 1 {
				return sql.ErrNoRows
			}
			if state == "cancelled" {
				_, handled, err = acknowledgeRemoteStepCancellation(
					ctx,
					q,
					identity,
				)
			} else {
				handled, err = finishRemoteStep(ctx, q, identity, state)
			}
			if err != nil || !handled {
				return err
			}
			run, err := remoteStepRun(ctx, q, identity)
			if err != nil {
				return err
			}
			inserted, err = r.appendRemoteStepLogs(
				ctx,
				q,
				identity,
				run,
				nil,
				scrubber,
				true,
			)
			return err
		},
	)
	if err == nil && handled {
		r.notifyRemoteStepChange(identity.DeploymentID)
	}
	return inserted, handled, err
}

func (r *Repository) FinishRemoteDeploymentWithLogs(
	ctx context.Context,
	identity RemoteLifecycleClaim,
	state string,
	scrubber *logscrub.Scrubber,
) ([]db.DeploymentLog, RemoteTerminalResult, error) {
	var (
		inserted   []db.DeploymentLog
		result     RemoteTerminalResult
		dep        db.Deployment
		finishedAt int64
	)
	err := r.WithDeploymentTx(
		ctx,
		identity.DeploymentID,
		func(ctx context.Context, q *db.Queries) error {
			inserted = nil
			result = RemoteTerminalResult{}
			locked, err := q.LockDeploymentLogStream(ctx, identity.DeploymentID)
			if err != nil {
				return err
			}
			if locked != 1 {
				return sql.ErrNoRows
			}
			dep, err = q.GetDeployment(ctx, identity.DeploymentID)
			if err != nil {
				return err
			}
			finishedAt, err = q.CurrentUnixTime(ctx)
			if err != nil {
				return err
			}
			if state == "cancelled" {
				var depCancelled bool
				_, depCancelled, err = acknowledgeRemoteCancellationWithOutcome(
					ctx,
					q,
					identity,
				)
				if err == nil && depCancelled {
					result = RemoteTerminalResult{
						Changed:      true,
						DeploymentID: identity.DeploymentID,
						State:        "cancelled",
					}
				}
			} else {
				result, err = finishRemoteDeploymentLifecycle(
					ctx,
					q,
					identity,
					state,
				)
			}
			if err != nil {
				return err
			}
			inserted, err = r.appendRemoteDeploymentLogs(
				ctx,
				q,
				identity,
				nil,
				scrubber,
				true,
			)
			return err
		},
	)
	if err == nil && result.Changed &&
		!isTerminalDeploymentStatus(dep.Status) {
		r.recordDeploymentCompleted(
			dep.Kind,
			dep.Operation,
			result.State,
			dep.StartedAt,
			finishedAt,
		)
	}
	return inserted, result, err
}

func (r *Repository) CreateStepDeploymentLog(
	ctx context.Context,
	arg db.CreateStepDeploymentLogParams,
) (db.DeploymentLog, error) {
	var log db.DeploymentLog
	err := r.withDeploymentLogTx(
		ctx,
		arg.DeploymentID,
		func(q *db.Queries) error {
			var err error
			log, err = q.CreateStepDeploymentLog(ctx, arg)
			return err
		},
	)
	return log, err
}

// CreateStepDeploymentLogs commits a batch under the same stream lock as
// individual lines. Callers publish the lines only after this method succeeds.
func (r *Repository) CreateStepDeploymentLogs(
	ctx context.Context,
	arg db.CreateStepDeploymentLogParams,
	lines []string,
) error {
	if len(lines) == 0 {
		return nil
	}
	return r.withDeploymentLogTx(
		ctx,
		arg.DeploymentID,
		func(q *db.Queries) error {
			for i, line := range lines {
				// The first insert ensures this step has metadata.
				if i > 0 && !arg.StepState.Valid {
					err := q.AppendStepDeploymentOutput(
						ctx, db.AppendStepDeploymentOutputParams{
							DeploymentID: arg.DeploymentID,
							StepName:     arg.StepName,
							Line:         line,
							StepIndex:    arg.StepIndex,
						},
					)
					if err != nil {
						return err
					}
					continue
				}
				arg.Line = line
				if _, err := q.CreateStepDeploymentLog(ctx, arg); err != nil {
					return err
				}
			}
			return nil
		},
	)
}
