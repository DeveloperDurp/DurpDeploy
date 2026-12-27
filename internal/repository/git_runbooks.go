package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"durpdeploy/internal/db"
	"github.com/robfig/cron/v3"
)

var ErrGitManaged = errors.New(
	"schedule or runbook ownership does not permit this change",
)

func (r *Repository) DisableLocalRunbookSchedule(
	ctx context.Context,
	projectID, bookID, scheduleID int64,
) error {
	return r.editSchedule(ctx, projectID, bookID, scheduleID, nil)
}

func (r *Repository) SetGitSchedulePause(
	ctx context.Context,
	projectID, bookID, scheduleID int64,
	paused bool,
) error {
	return r.editSchedule(ctx, projectID, bookID, scheduleID, &paused)
}

func (r *Repository) editSchedule(
	ctx context.Context,
	projectID, bookID, scheduleID int64,
	paused *bool,
) error {
	return r.WithProjectStepsTx(ctx, projectID, func(q *db.Queries) error {
		book, err := q.GetRunbook(
			ctx,
			db.GetRunbookParams{ID: bookID, ProjectID: projectID},
		)
		if err != nil {
			return err
		}
		row, err := q.GetRunbookSchedule(
			ctx,
			db.GetRunbookScheduleParams{ID: scheduleID, RunbookID: bookID},
		)
		if err != nil {
			return err
		}
		if row.GitRemoved != 0 {
			return sql.ErrNoRows
		}
		if (book.GitManaged != 0) != (paused != nil) {
			return ErrGitManaged
		}
		if paused == nil {
			return q.DisableRunbookSchedule(ctx, row.ID)
		}
		if *paused {
			row.GitPaused = 1
			row.Enabled = 0
			return SaveGitSchedule(ctx, q, row)
		}
		return resumeGitSchedule(ctx, q, row)
	})
}

func resumeGitSchedule(
	ctx context.Context, q *db.Queries, row db.RunbookSchedule,
) error {
	if row.GitEnabled == 0 {
		return ErrGitManaged
	}
	if row.GitPaused == 0 {
		return nil
	}
	parsed, err := cron.ParseStandard(row.Cron)
	if err != nil {
		return err
	}
	row.NextRunAt = parsed.Next(time.Now()).Unix()
	row.GitPaused = 0
	row.Enabled = 1
	return SaveGitSchedule(ctx, q, row)
}

func SaveGitSchedule(
	ctx context.Context,
	q *db.Queries,
	row db.RunbookSchedule,
) error {
	// Serialize both pause and retarget with the destination environment's
	// deletion check. A foreign key alone permits a concurrent cascade.
	if row.GitPaused != 0 {
		locked, err := q.LockDeploymentEnvironment(ctx, row.EnvironmentID)
		if err != nil {
			return err
		}
		if locked == 0 {
			return sql.ErrNoRows
		}
	}
	return q.SetGitRunbookSchedule(ctx, db.SetGitRunbookScheduleParams{
		ID: row.ID, RunbookID: row.RunbookID, GitName: row.GitName, GitEnabled: row.GitEnabled,
		GitPaused: row.GitPaused, GitRemoved: row.GitRemoved, Enabled: row.Enabled,
		Cron: row.Cron, VersionID: row.VersionID, EnvironmentID: row.EnvironmentID, NextRunAt: row.NextRunAt,
	})
}
