package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

func (s *Scheduler) tickRunbooks(ctx context.Context) bool {
	due, err := s.repo.Queries.ListDueRunbookSchedules(ctx, s.now().Unix())
	if err != nil {
		s.log.Error("list due runbook schedules", "error", err)
		return false
	}
	for _, schedule := range due {
		s.fireRunbook(ctx, schedule)
	}
	return true
}

func (s *Scheduler) fireRunbook(ctx context.Context, row db.RunbookSchedule) {
	parsed, err := s.parser.Parse(row.Cron)
	if err != nil {
		s.log.Error("invalid runbook cron", "schedule_id", row.ID, "error", err)
		s.disableRunbookSchedule(ctx, row)
		return
	}
	next := parsed.Next(s.now())
	if next.IsZero() {
		s.log.Error("unsatisfiable runbook cron", "schedule_id", row.ID)
		s.disableRunbookSchedule(ctx, row)
		return
	}
	book, err := s.repo.Queries.GetRunbookByID(ctx, row.RunbookID)
	if err != nil {
		s.metrics.RecordSchedulerTrigger("runbook", "error")
		s.log.Error(
			"read scheduled runbook",
			"schedule_id",
			row.ID,
			"error",
			err,
		)
		return
	}
	project, err := s.repo.Queries.GetProject(ctx, book.ProjectID)
	if err != nil {
		s.metrics.RecordSchedulerTrigger("runbook", "error")
		s.log.Error("read runbook project", "schedule_id", row.ID, "error", err)
		return
	}
	if _, err := s.repo.Queries.GetEnvironment(
		ctx,
		row.EnvironmentID,
	); err != nil {
		s.metrics.RecordSchedulerTrigger("runbook", "error")
		s.log.Error(
			"read runbook environment",
			"schedule_id",
			row.ID,
			"error",
			err,
		)
		return
	}
	if project.LifecycleID.Valid {
		stages, err := s.repo.Queries.ListLifecycleStages(
			ctx,
			project.LifecycleID.Int64,
		)
		if err != nil {
			s.metrics.RecordSchedulerTrigger("runbook", "error")
			s.log.Error(
				"read runbook lifecycle",
				"schedule_id",
				row.ID,
				"error",
				err,
			)
			return
		}
		accessible := slices.ContainsFunc(
			stages,
			func(stage db.LifecycleStage) bool {
				return stage.EnvironmentID == row.EnvironmentID
			},
		)
		if !accessible {
			s.log.Warn("disable inaccessible runbook environment",
				"schedule_id", row.ID)
			s.disableRunbookSchedule(ctx, row)
			return
		}
	}
	s.createScheduledRunbookExecution(ctx, row, book, next)
}

func (s *Scheduler) createScheduledRunbookExecution(
	ctx context.Context,
	row db.RunbookSchedule,
	book db.Runbook,
	next time.Time,
) {
	versionID := int64(0)
	if row.VersionID.Valid {
		versionID = row.VersionID.Int64
	}
	execution, result, err := s.repo.CreateRunbookExecution(ctx,
		repository.RunbookExecutionRequest{
			ProjectID: book.ProjectID, RunbookID: book.ID,
			VersionID: versionID, EnvironmentID: row.EnvironmentID,
			ScheduleID:            sql.NullInt64{Int64: row.ID, Valid: true},
			ScheduleNextRunAt:     next.Unix(),
			ScheduleExpectedRunAt: row.NextRunAt,
			FiredAt:               s.now().Unix(),
		})
	if err != nil {
		if errors.Is(err, repository.ErrLegacyServerStep) {
			changed, disableErr := s.repo.Queries.DisableRunbookScheduleWithReason(
				ctx,
				db.DisableRunbookScheduleWithReasonParams{
					LastError: err.Error() + "; save a new runbook version with a container image",
					ID:        row.ID,
					NextRunAt: row.NextRunAt,
				},
			)
			if disableErr != nil {
				s.metrics.RecordSchedulerTrigger("runbook", "error")
				s.log.Error("disable legacy runbook schedule failed",
					"schedule_id", row.ID, "error", disableErr)
			} else if changed == 1 {
				s.metrics.RecordSchedulerTrigger("runbook", "disabled")
				s.log.Warn("disabled legacy runbook schedule",
					"schedule_id", row.ID, "error", err)
			}
			return
		}
		if errors.Is(err, repository.ErrRunbookScheduleConflict) {
			return
		}
		if errors.Is(err, repository.ErrRunbookGate) {
			s.skipGatedRunbookSchedule(ctx, row, next)
			return
		}
		s.metrics.RecordSchedulerTrigger("runbook", "error")
		s.log.Error(
			"create scheduled runbook execution",
			"schedule_id",
			row.ID,
			"error",
			err,
		)
		return
	}
	s.metrics.RecordSchedulerTrigger("runbook", "triggered")
	s.log.Info("runbook fired", slog.Int64("schedule_id", row.ID),
		slog.Int64("execution_id", execution.ID))
	if result.Deployment.Status == "pending" {
		go s.runFunc(context.WithoutCancel(ctx), result.Deployment.ID,
			result.Deployment.ReleaseID, result.Deployment.EnvironmentID)
	}
}

func (s *Scheduler) disableRunbookSchedule(
	ctx context.Context,
	row db.RunbookSchedule,
) {
	changed, err := s.repo.Queries.DisableScheduledRunbookIfEnabled(
		ctx,
		db.DisableScheduledRunbookIfEnabledParams{
			ID:        row.ID,
			NextRunAt: row.NextRunAt,
		},
	)
	if err != nil {
		s.metrics.RecordSchedulerTrigger("runbook", "error")
		s.log.Error("disable runbook schedule", "schedule_id", row.ID,
			"error", err)
		return
	}
	if changed == 1 {
		s.metrics.RecordSchedulerTrigger("runbook", "disabled")
	}
}

func (s *Scheduler) skipGatedRunbookSchedule(
	ctx context.Context,
	row db.RunbookSchedule,
	next time.Time,
) {
	changed, skipErr := s.repo.Queries.SkipRunbookSchedule(
		ctx,
		db.SkipRunbookScheduleParams{
			NextRunAt:   next.Unix(),
			ID:          row.ID,
			NextRunAt_2: row.NextRunAt,
		},
	)
	if skipErr != nil {
		s.metrics.RecordSchedulerTrigger("runbook", "error")
		s.log.Error("skip gated runbook schedule", "schedule_id",
			row.ID, "error", skipErr)
		return
	}
	if changed == 1 {
		s.metrics.RecordSchedulerTrigger("runbook", "skipped")
	}
}
