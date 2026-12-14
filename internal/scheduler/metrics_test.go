package scheduler_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/metrics"
	"durpdeploy/internal/scheduler"
)

func scrapeMetricsText(t *testing.T, m *metrics.Metrics) string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	m.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape status = %d, want 200", rec.Code)
	}
	return rec.Body.String()
}

func TestSchedulerMetricsStaleOccurrenceConflictDoesNotCountSkipOrDisable(
	t *testing.T,
) {
	f := newFixture(t)
	prom := metrics.New(f.repo, nil)
	f.sched.SetMetrics(prom)
	ctx := context.Background()

	lc, err := f.repo.Queries.CreateLifecycle(ctx, db.CreateLifecycleParams{
		Name: "metrics-lc",
	})
	if err != nil {
		t.Fatal(err)
	}
	devEnv, err := f.repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "metrics-dev"},
	)
	if err != nil {
		t.Fatal(err)
	}
	prodEnv, err := f.repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "metrics-prod"},
	)
	if err != nil {
		t.Fatal(err)
	}
	outsideEnv, err := f.repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "metrics-outside"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.Queries.CreateLifecycleStage(
		ctx,
		db.CreateLifecycleStageParams{
			LifecycleID:   lc.ID,
			EnvironmentID: devEnv.ID,
			SortOrder:     1,
		},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.Queries.CreateLifecycleStage(
		ctx,
		db.CreateLifecycleStageParams{
			LifecycleID:   lc.ID,
			EnvironmentID: prodEnv.ID,
			SortOrder:     2,
		},
	); err != nil {
		t.Fatal(err)
	}
	proj, err := f.repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "metrics-sched-proj",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.repo.Queries.SetProjectLifecycle(
		ctx,
		db.SetProjectLifecycleParams{
			LifecycleID: sql.NullInt64{Int64: lc.ID, Valid: true},
			ID:          proj.ID,
		},
	); err != nil {
		t.Fatal(err)
	}
	rel, err := f.repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: proj.ID,
		Version:   "v1",
		StepsJson: "[]",
	})
	if err != nil {
		t.Fatal(err)
	}

	dueAt := f.now.Add(-time.Minute).Unix()

	schedRow, err := f.repo.Queries.CreateScheduledDeployment(
		ctx,
		db.CreateScheduledDeploymentParams{
			ProjectID:     proj.ID,
			ReleaseID:     rel.ID,
			EnvironmentID: prodEnv.ID,
			Cron:          "* * * * *",
			Enabled:       1,
			NextRunAt:     dueAt,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.repo.UpdateScheduledOccurrence(
		ctx,
		schedRow,
		db.ScheduledDeployment{
			ID:            schedRow.ID,
			ProjectID:     schedRow.ProjectID,
			ReleaseID:     schedRow.ReleaseID,
			EnvironmentID: schedRow.EnvironmentID,
			Cron:          schedRow.Cron,
			Enabled:       1,
			NextRunAt:     f.now.Add(time.Hour).Unix(),
		},
	); err != nil {
		t.Fatal(err)
	}

	rb, err := f.repo.Queries.CreateRunbook(ctx, db.CreateRunbookParams{
		ProjectID: proj.ID,
		Name:      "metrics-rb",
	})
	if err != nil {
		t.Fatal(err)
	}
	rbSched, err := f.repo.Queries.CreateRunbookSchedule(
		ctx,
		db.CreateRunbookScheduleParams{
			RunbookID:     rb.ID,
			EnvironmentID: outsideEnv.ID,
			Cron:          "* * * * *",
			NextRunAt:     dueAt,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	f.sched.Tick(ctx)
	body := scrapeMetricsText(t, prom)
	if strings.Contains(
		body,
		`durpdeploy_scheduler_triggers_total{kind="deployment",outcome="skipped"}`,
	) {
		t.Fatalf("moved deployment schedule must not record skipped:\n%s", body)
	}
	if !strings.Contains(
		body,
		`durpdeploy_scheduler_triggers_total{kind="runbook",outcome="disabled"} 1`,
	) {
		t.Fatalf(
			"inaccessible runbook schedule must record disabled=1:\n%s",
			body,
		)
	}

	if _, err := f.repo.DB.ExecContext(
		ctx,
		`UPDATE scheduled_deployments SET next_run_at = ? WHERE id = ?`,
		dueAt,
		schedRow.ID,
	); err != nil {
		t.Fatal(err)
	}
	f.sched.Tick(ctx)
	body = scrapeMetricsText(t, prom)
	if !strings.Contains(
		body,
		`durpdeploy_scheduler_triggers_total{kind="deployment",outcome="skipped"} 1`,
	) {
		t.Fatalf("expected deployment skipped=1:\n%s", body)
	}

	changed, err := f.repo.Queries.DisableScheduledRunbookIfEnabled(
		ctx,
		db.DisableScheduledRunbookIfEnabledParams{
			ID:        rbSched.ID,
			NextRunAt: dueAt,
		},
	)
	if err != nil || changed != 0 {
		t.Fatalf(
			"DisableScheduledRunbookIfEnabled on disabled row: changed=%d err=%v",
			changed,
			err,
		)
	}
	changed, err = f.repo.Queries.SkipRunbookSchedule(
		ctx,
		db.SkipRunbookScheduleParams{
			NextRunAt:   f.now.Add(time.Minute).Unix(),
			ID:          rbSched.ID,
			NextRunAt_2: dueAt,
		},
	)
	if err != nil || changed != 0 {
		t.Fatalf(
			"SkipRunbookSchedule on disabled row: changed=%d err=%v",
			changed,
			err,
		)
	}

	f.sched.Tick(ctx)
	body = scrapeMetricsText(t, prom)
	if !strings.Contains(
		body,
		`durpdeploy_scheduler_triggers_total{kind="runbook",outcome="disabled"} 1`,
	) {
		t.Fatalf("runbook disabled count drifted:\n%s", body)
	}
	if !strings.Contains(
		body,
		`durpdeploy_scheduler_triggers_total{kind="deployment",outcome="skipped"} 1`,
	) {
		t.Fatalf("deployment skipped count drifted:\n%s", body)
	}

	_ = scheduler.New
}
