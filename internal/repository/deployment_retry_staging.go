package repository

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/mssqldriver"
)

const retryStagingRetention = 24 * time.Hour

func (r *Repository) checkRetryStaging(
	ctx context.Context, q *db.Queries, rootID, stepIndex, now int64,
) error {
	size, err := q.GetRetainedRetryStagingSize(ctx,
		db.GetRetainedRetryStagingSizeParams{
			DeploymentID:  rootID,
			StepIndex:     stepIndex,
			FinishedAfter: now - int64(retryStagingRetention/time.Second),
		})
	if errors.Is(err, sql.ErrNoRows) {
		return ErrStepRetryStagingRequired
	}
	if err != nil {
		return err
	}
	if size < 1024 || size > r.ResourceLimits().Staging.ArchiveBytes {
		return ErrStepRetryStagingRequired
	}
	return nil
}

// LoadStepRetryStaging returns the admitted retry's staging input, if any.
// The retry slot keeps the source input available through execution.
func (r *Repository) LoadStepRetryStaging(
	ctx context.Context, deploymentID, stepIndex int64,
) (*os.File, error) {
	row, err := r.Queries.GetDeploymentStepRetryByChild(ctx, deploymentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if row.OriginalStepIndex != stepIndex {
		return nil, ErrStepRetryUnreproducible
	}
	return r.LoadStaging(ctx, db.GetStagingSnapshotParams{
		DeploymentID: row.RootDeploymentID,
		StepIndex:    stepIndex,
	})
}

func (r *Repository) PurgeExpiredRetryStaging(ctx context.Context) error {
	now, err := r.Queries.CurrentUnixTime(ctx)
	if err != nil {
		return err
	}
	cutoff := now - int64(retryStagingRetention/time.Second)
	ids, err := r.Queries.ListExpiredRetryStagingDeployments(ctx, cutoff)
	if err != nil {
		return err
	}
	for _, id := range ids {
		err := mssqldriver.RetryDeadlock(ctx, func() error {
			return r.WithDeploymentTx(ctx, id, func(
				ctx context.Context, q *db.Queries,
			) error {
				return q.DeleteExpiredRetryStaging(ctx,
					db.DeleteExpiredRetryStagingParams{
						DeploymentID: id, FinishedBefore: cutoff,
					})
			})
		})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return nil
}
