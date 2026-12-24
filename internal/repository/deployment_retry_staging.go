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

// resolveRetryStagingOwner finds the deployment that captured stepIndex's
// staging input. A retry child owns snapshots for steps after its retried
// step; retries of the same step walk back to the earlier owner.
func resolveRetryStagingOwner(
	ctx context.Context,
	q *db.Queries,
	deploymentID, stepIndex int64,
) (int64, error) {
	curr := deploymentID
	for {
		row, err := q.GetDeploymentStepRetryByChild(ctx, curr)
		if errors.Is(err, sql.ErrNoRows) {
			return curr, nil
		}
		if err != nil {
			return 0, err
		}
		if stepIndex > row.OriginalStepIndex {
			return curr, nil
		}
		if stepIndex < row.OriginalStepIndex {
			return 0, ErrStepRetryUnreproducible
		}
		curr = row.SourceDeploymentID
	}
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
		if stepIndex > row.OriginalStepIndex {
			return nil, nil
		}
		return nil, ErrStepRetryUnreproducible
	}
	ownerID, err := resolveRetryStagingOwner(
		ctx, r.Queries, row.SourceDeploymentID, stepIndex,
	)
	if err != nil {
		return nil, err
	}
	return r.LoadStaging(ctx, db.GetStagingSnapshotParams{
		DeploymentID: ownerID,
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
			return withSQLiteBusyRetry(ctx, func() error {
				return r.WithTx(ctx, func(q *db.Queries) error {
					return purgeExpiredRetryStagingDeployment(
						ctx, q, id, cutoff,
					)
				})
			})
		})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return nil
}

func purgeExpiredRetryStagingDeployment(
	ctx context.Context,
	q *db.Queries,
	id, cutoff int64,
) error {
	dep, err := q.GetDeployment(ctx, id)
	if err != nil {
		return err
	}
	if _, err := q.LockDeploymentEnvironment(
		ctx, dep.EnvironmentID,
	); err != nil {
		return err
	}
	dep, err = q.GetDeployment(ctx, id)
	if err != nil {
		return err
	}
	if dep.Status != "failed" || !dep.FinishedAt.Valid ||
		dep.FinishedAt.Int64 > cutoff {
		return nil
	}
	rootID := dep.ID
	if parent, err := q.GetDeploymentStepRetryByChild(
		ctx, dep.ID,
	); err == nil {
		rootID = parent.RootDeploymentID
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	slots, err := q.ListDeploymentStepRetrySlotsBySource(ctx, rootID)
	if err != nil {
		return err
	}
	pinned := make(map[int64]bool, len(slots))
	for _, slot := range slots {
		ownerID, err := resolveRetryStagingOwner(
			ctx, q, slot.ChildDeploymentID, slot.OriginalStepIndex,
		)
		if err != nil {
			return err
		}
		if ownerID == dep.ID {
			pinned[slot.OriginalStepIndex] = true
		}
	}
	snaps, err := q.ListStagingSnapshots(ctx, dep.ID)
	if err != nil {
		return err
	}
	deleted := make(map[int64]bool, len(snaps))
	for _, snap := range snaps {
		if pinned[snap.StepIndex] || deleted[snap.StepIndex] {
			continue
		}
		if err := q.DeleteStepStaging(ctx, db.DeleteStepStagingParams{
			DeploymentID: dep.ID,
			StepIndex:    snap.StepIndex,
		}); err != nil {
			return err
		}
		deleted[snap.StepIndex] = true
	}
	return nil
}
