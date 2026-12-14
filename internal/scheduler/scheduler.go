package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gate"
	"durpdeploy/internal/metrics"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/verification"

	"github.com/robfig/cron/v3"
)

// Scheduler fires due scheduled deployments on a fixed interval.
type Scheduler struct {
	repo     *repository.Repository
	runner   *runner.DeploymentRunner
	runFunc  func(ctx context.Context, deploymentID, releaseID, environmentID int64)
	interval time.Duration
	now      func() time.Time
	parser   cron.Parser
	log      *slog.Logger
	metrics  *metrics.Metrics
	wg       sync.WaitGroup
	cancel   context.CancelFunc
}

// Option configures a Scheduler.
type Option func(*Scheduler)

// WithNow sets the clock function used by the scheduler (tests override this).
func WithNow(fn func() time.Time) Option {
	return func(s *Scheduler) { s.now = fn }
}

// WithInterval sets the tick interval (default 60s).
func WithInterval(d time.Duration) Option {
	return func(s *Scheduler) { s.interval = d }
}

// WithLogger sets the slog logger.
func WithLogger(l *slog.Logger) Option {
	return func(s *Scheduler) { s.log = l }
}

// New creates a Scheduler with a 60s tick interval and the standard 5-field cron parser.
func New(
	repo *repository.Repository,
	rnr *runner.DeploymentRunner,
	opts ...Option,
) *Scheduler {
	s := &Scheduler{
		repo:     repo,
		runner:   rnr,
		runFunc:  rnr.Run,
		interval: 60 * time.Second,
		now:      time.Now,
		parser: cron.NewParser(
			cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow,
		),
		log: slog.Default(),
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

// SetRunFunc replaces the runner function (tests use this to avoid real bash processes).
func (s *Scheduler) SetRunFunc(
	fn func(ctx context.Context, deploymentID, releaseID, environmentID int64),
) {
	s.runFunc = fn
}

// SetMetrics wires Prometheus scheduler metrics into the scheduler.
func (s *Scheduler) SetMetrics(m *metrics.Metrics) {
	s.metrics = m
}

// Start begins the background ticker goroutine. Call Stop to shut it down cleanly.
func (s *Scheduler) Start(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(s.interval)
		defer ticker.Stop()
		s.log.Info("scheduler started", "interval", s.interval.String())
		for {
			select {
			case <-ctx.Done():
				s.log.Info("scheduler stopped")
				return
			case <-ticker.C:
				s.tick(ctx)
			}
		}
	}()
}

// Stop cancels the ticker and waits for the goroutine to exit.
func (s *Scheduler) Stop() {
	if s.cancel != nil {
		s.cancel()
	}
	s.wg.Wait()
}

// Tick is exposed for tests so they can trigger a single evaluation without sleeping.
func (s *Scheduler) Tick(ctx context.Context) {
	s.tick(ctx)
}

func (s *Scheduler) tick(ctx context.Context) {
	// Expired token-flash rows still hold a plaintext bearer
	// credential, so purge them on schedule and not only when the
	// next mint happens (issue #32).
	if err := s.repo.Queries.DeleteExpiredTokenFlashSecrets(
		ctx, s.now().Unix(),
	); err != nil {
		s.log.Error("token flash sweep failed", "error", err)
	}

	due, err := s.repo.Queries.ListDueScheduledDeployments(ctx, s.now().Unix())
	if err != nil {
		s.log.Error("list due scheduled deployments", "error", err)
		s.metrics.RecordSchedulerTick("error")
		return
	}
	for _, row := range due {
		s.fireOne(ctx, row)
	}
	if s.tickRunbooks(ctx) {
		s.metrics.RecordSchedulerTick("ok")
	} else {
		s.metrics.RecordSchedulerTick("error")
	}
}

func (s *Scheduler) fireOne(ctx context.Context, row db.ScheduledDeployment) {
	schedule, err := s.parser.Parse(row.Cron)
	if err != nil {
		s.park(ctx, row, fmt.Sprintf("invalid cron: %v", err))
		return
	}

	next := schedule.Next(s.now())
	if next.IsZero() {
		s.park(ctx, row, "invalid cron: unsatisfiable")
		return
	}

	// gate check
	project, err := s.repo.Queries.GetProject(ctx, row.ProjectID)
	if err != nil {
		s.metrics.RecordSchedulerTrigger("deployment", "error")
		s.log.Error(
			"gate check failed: get project",
			"schedule_id",
			row.ID,
			"project_id",
			row.ProjectID,
			"error",
			err,
		)
		return
	}
	release, err := s.repo.Queries.GetRelease(ctx, row.ReleaseID)
	if err != nil {
		s.metrics.RecordSchedulerTrigger("deployment", "error")
		s.log.Error(
			"gate check failed: get release",
			"schedule_id",
			row.ID,
			"project_id",
			row.ProjectID,
			"error",
			err,
		)
		return
	}
	if release.ProjectID != project.ID {
		s.metrics.RecordSchedulerTrigger("deployment", "error")
		s.log.Error(
			"gate check failed: release belongs to another project",
			"schedule_id", row.ID,
			"project_id", row.ProjectID,
			"release_id", row.ReleaseID,
		)
		if _, err := s.advance(ctx, row, next); err != nil {
			s.log.Error("advance failed", "schedule_id", row.ID, "error", err)
		}
		return
	}
	// Combines the deployability gate and the requires-approval check
	// (same lifecycle-stage gate the manual deploy handler enforces) into
	// a single call so the lifecycle stages are only loaded once.
	blocked, reason, requiresApproval, err := gate.CheckAndApproval(
		ctx,
		s.repo.Queries,
		project,
		release,
		row.EnvironmentID,
	)
	if err != nil {
		s.metrics.RecordSchedulerTrigger("deployment", "error")
		s.log.Error(
			"gate check failed",
			"schedule_id",
			row.ID,
			"project_id",
			row.ProjectID,
			"error",
			err,
		)
		return
	}
	if blocked {
		s.log.Info(
			"skipped_gate",
			"schedule_id",
			row.ID,
			"project_id",
			row.ProjectID,
			"reason",
			reason,
		)
		advanced, err := s.advance(ctx, row, next)
		if err != nil {
			s.metrics.RecordSchedulerTrigger("deployment", "error")
			s.log.Error(
				"advance failed",
				"schedule_id",
				row.ID,
				"project_id",
				row.ProjectID,
				"error",
				err,
			)
			return
		}
		if advanced {
			s.metrics.RecordSchedulerTrigger("deployment", "skipped")
		}
		return
	}
	initialStatus := "pending"
	if requiresApproval {
		initialStatus = "pending_approval"
	}
	s.createScheduledOccurrence(ctx, row, next, initialStatus)
}

func (s *Scheduler) createScheduledOccurrence(
	ctx context.Context,
	row db.ScheduledDeployment,
	next time.Time,
	initialStatus string,
) {
	note := fmt.Sprintf("Scheduled: %d - %s", row.ID, row.Note.String)
	result, err := s.repo.CreateScheduledOccurrence(
		ctx,
		db.CreateDeploymentParams{
			ReleaseID:     row.ReleaseID,
			EnvironmentID: row.EnvironmentID,
			Status:        initialStatus,
			StartedAt:     sql.NullInt64{},
			FinishedAt:    sql.NullInt64{},
			Forced:        0,
			Note:          sql.NullString{String: note, Valid: true},
		},
		repository.ScheduledOccurrence{
			Schedule: row, NextRunAt: next.Unix(), FiredAt: s.now().Unix(),
		},
	)
	if err != nil {
		if errors.Is(err, repository.ErrScheduleOccurrenceChanged) {
			return
		}
		if errors.Is(err, repository.ErrLegacyServerStep) ||
			errors.Is(err, artifact.ErrGateConfig) ||
			errors.Is(err, verification.ErrInvalid) {
			updated := row
			updated.Enabled = 0
			updated.LastError = err.Error()
			disableErr := s.repo.UpdateScheduledOccurrence(ctx, row, updated)
			if errors.Is(disableErr, repository.ErrScheduleOccurrenceChanged) {
				return
			}
			if disableErr != nil {
				s.metrics.RecordSchedulerTrigger("deployment", "error")
				s.log.Error("disable invalid scheduled deployment failed",
					"schedule_id", row.ID, "error", disableErr)
			} else {
				s.metrics.RecordSchedulerTrigger("deployment", "disabled")
				s.log.Warn("disabled invalid scheduled deployment",
					"schedule_id", row.ID, "error", err)
			}
			return
		}
		s.metrics.RecordSchedulerTrigger("deployment", "error")
		s.log.Error(
			"create deployment failed",
			"schedule_id",
			row.ID,
			"project_id",
			row.ProjectID,
			"error",
			err,
		)

		return
	}

	s.metrics.RecordSchedulerTrigger("deployment", "triggered")
	s.log.Info(
		"fired",
		"schedule_id",
		row.ID,
		"project_id",
		row.ProjectID,
		"deployment_id",
		result.Deployment.ID,
		"status",
		initialStatus,
	)

	if result.Mode == repository.ExecutionLocal &&
		result.Deployment.Status == "pending" {
		// spawn runner without blocking the ticker
		go s.runFunc(
			context.Background(),
			result.Deployment.ID,
			row.ReleaseID,
			row.EnvironmentID,
		)
	}
}

func (s *Scheduler) park(
	ctx context.Context,
	row db.ScheduledDeployment,
	reason string,
) {
	updated := row
	updated.NextRunAt = s.now().Add(10 * 365 * 24 * time.Hour).Unix()
	if err := s.repo.UpdateScheduledOccurrence(ctx, row, updated); err != nil {
		if !errors.Is(err, repository.ErrScheduleOccurrenceChanged) {
			s.metrics.RecordSchedulerTrigger("deployment", "error")
			s.log.Error("park failed", "schedule_id", row.ID,
				"project_id", row.ProjectID, "error", err)
		}
		return
	}
	s.metrics.RecordSchedulerTrigger("deployment", "parked")
	s.log.Info(
		"parked",
		"schedule_id",
		row.ID,
		"project_id",
		row.ProjectID,
		"reason",
		reason,
	)
}

func (s *Scheduler) advance(
	ctx context.Context,
	row db.ScheduledDeployment,
	next time.Time,
) (bool, error) {
	updated := row
	updated.NextRunAt = next.Unix()
	err := s.repo.UpdateScheduledOccurrence(ctx, row, updated)
	if errors.Is(err, repository.ErrScheduleOccurrenceChanged) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}
