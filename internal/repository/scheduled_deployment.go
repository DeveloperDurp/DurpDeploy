package repository

import (
	"context"
	"database/sql"
	"errors"

	"durpdeploy/internal/db"
)

var ErrScheduleConflict = errors.New("schedule changed concurrently")

func (r *Repository) CreateScheduledDeployment(
	ctx context.Context,
	arg db.CreateScheduledDeploymentParams,
) (db.ScheduledDeployment, error) {
	var schedule db.ScheduledDeployment
	err := withSQLiteBusyRetry(ctx, func() error {
		return r.WithTx(ctx, func(q *db.Queries) error {
			if _, err := q.LockDeploymentEnvironment(ctx, arg.EnvironmentID); err != nil {
				return err
			}
			if err := lockRelease(ctx, q, arg.ReleaseID); err != nil {
				return err
			}
			var err error
			schedule, err = q.CreateScheduledDeployment(ctx, arg)
			return err
		})
	})
	if err != nil {
		return db.ScheduledDeployment{}, err
	}
	return schedule, nil
}

func (r *Repository) UpdateScheduledDeployment(
	ctx context.Context,
	arg db.UpdateScheduledDeploymentParams,
) (db.ScheduledDeployment, error) {
	var schedule db.ScheduledDeployment
	err := withSQLiteBusyRetry(ctx, func() error {
		return r.WithTx(ctx, func(q *db.Queries) error {
			if _, err := q.LockDeploymentEnvironment(ctx, arg.EnvironmentID); err != nil {
				return err
			}
			if err := lockRelease(ctx, q, arg.ReleaseID); err != nil {
				return err
			}
			var err error
			schedule, err = q.UpdateScheduledDeployment(ctx, arg)
			return err
		})
	})
	if err != nil {
		return db.ScheduledDeployment{}, err
	}
	return schedule, nil
}

// UpdateScheduledDeploymentConfig updates schedule configuration while leaving
// last_fired_at untouched so concurrent scheduler ticks are never overwritten.
func (r *Repository) UpdateScheduledDeploymentConfig(
	ctx context.Context,
	arg db.UpdateScheduledDeploymentParams,
) (db.ScheduledDeployment, error) {
	var schedule db.ScheduledDeployment
	err := withSQLiteBusyRetry(ctx, func() error {
		tx, err := r.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		q := db.New(tx)
		if _, err := q.LockDeploymentEnvironment(
			ctx,
			arg.EnvironmentID,
		); err != nil {
			return err
		}
		if err := lockRelease(ctx, q, arg.ReleaseID); err != nil {
			return err
		}
		res, err := tx.ExecContext(
			ctx,
			`UPDATE scheduled_deployments
SET project_id = ?, release_id = ?, environment_id = ?, cron = ?,
    next_run_at = ?, enabled = ?, note = ?, last_error = '',
    updated_at = unixepoch()
WHERE id = ? AND project_id = ?`,
			arg.ProjectID, arg.ReleaseID, arg.EnvironmentID, arg.Cron,
			arg.NextRunAt, arg.Enabled, arg.Note, arg.ID, arg.ProjectID,
		)
		if err != nil {
			return err
		}
		rows, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if rows == 0 {
			return sql.ErrNoRows
		}
		schedule, err = q.GetScheduledDeployment(ctx, arg.ID)
		if err != nil {
			return err
		}
		return tx.Commit()
	})
	if err != nil {
		return db.ScheduledDeployment{}, err
	}
	return schedule, nil
}

// ToggleScheduledDeployment flips enabled atomically only when the schedule's
// enabled state, cron expression, and release still match expected.
func (r *Repository) ToggleScheduledDeployment(
	ctx context.Context,
	expected db.ScheduledDeployment,
	nextRunAt int64,
) (db.ScheduledDeployment, error) {
	var schedule db.ScheduledDeployment
	err := withSQLiteBusyRetry(ctx, func() error {
		tx, err := r.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		var res sql.Result
		if expected.Enabled == 0 {
			res, err = tx.ExecContext(
				ctx,
				`UPDATE scheduled_deployments
SET enabled = 1, last_error = '', next_run_at = ?, updated_at = unixepoch()
WHERE id = ? AND project_id = ? AND enabled = 0 AND cron = ? AND release_id = ?`,
				nextRunAt, expected.ID, expected.ProjectID,
				expected.Cron, expected.ReleaseID,
			)
		} else {
			res, err = tx.ExecContext(
				ctx,
				`UPDATE scheduled_deployments
SET enabled = 0, updated_at = unixepoch()
WHERE id = ? AND project_id = ? AND enabled = 1 AND cron = ? AND release_id = ?`,
				expected.ID, expected.ProjectID,
				expected.Cron, expected.ReleaseID,
			)
		}
		if err != nil {
			return err
		}
		rows, err := res.RowsAffected()
		if err != nil {
			return err
		}
		q := db.New(tx)
		if rows == 0 {
			if _, getErr := q.GetScheduledDeployment(
				ctx,
				expected.ID,
			); errors.Is(getErr, sql.ErrNoRows) {
				return sql.ErrNoRows
			} else if getErr != nil {
				return getErr
			}
			return ErrScheduleConflict
		}
		schedule, err = q.GetScheduledDeployment(ctx, expected.ID)
		if err != nil {
			return err
		}
		return tx.Commit()
	})
	if err != nil {
		return db.ScheduledDeployment{}, err
	}
	return schedule, nil
}
