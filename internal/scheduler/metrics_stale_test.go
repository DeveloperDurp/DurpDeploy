package scheduler

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/metrics"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/testutil/sqlitefixture"
)

func TestStaleOccurrenceDoesNotRecordSkipOrDisable(t *testing.T) {
	conn := sqlitefixture.Open(
		t,
		filepath.Join(t.TempDir(), "stale.db"),
		"_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)",
	)
	repo := repository.New(conn)
	rnr := runner.New(repo, runner.NewLogBroker())
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	sched := New(repo, rnr, WithNow(func() time.Time { return now }))
	prom := metrics.New(repo, nil)
	sched.SetMetrics(prom)

	ctx := context.Background()
	lc, err := repo.Queries.CreateLifecycle(ctx, db.CreateLifecycleParams{
		Name: "stale-lc",
	})
	if err != nil {
		t.Fatal(err)
	}
	devEnv, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "stale-dev"},
	)
	if err != nil {
		t.Fatal(err)
	}
	prodEnv, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "stale-prod"},
	)
	if err != nil {
		t.Fatal(err)
	}
	outsideEnv, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "stale-outside"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Queries.CreateLifecycleStage(
		ctx,
		db.CreateLifecycleStageParams{
			LifecycleID:   lc.ID,
			EnvironmentID: devEnv.ID,
			SortOrder:     1,
		},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Queries.CreateLifecycleStage(
		ctx,
		db.CreateLifecycleStageParams{
			LifecycleID:   lc.ID,
			EnvironmentID: prodEnv.ID,
			SortOrder:     2,
		},
	); err != nil {
		t.Fatal(err)
	}
	proj, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "stale-proj",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.SetProjectLifecycle(
		ctx,
		db.SetProjectLifecycleParams{
			LifecycleID: sql.NullInt64{Int64: lc.ID, Valid: true},
			ID:          proj.ID,
		},
	); err != nil {
		t.Fatal(err)
	}
	rel, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: proj.ID,
		Version:   "v1",
		StepsJson: "[]",
	})
	if err != nil {
		t.Fatal(err)
	}

	dueAt := now.Add(-time.Minute).Unix()
	futureAt := now.Add(time.Hour).Unix()

	// 1. Stale deployment schedule gated behind dev: DB already moved forward.
	staleDeploy, err := repo.Queries.CreateScheduledDeployment(
		ctx,
		db.CreateScheduledDeploymentParams{
			ProjectID:     proj.ID,
			ReleaseID:     rel.ID,
			EnvironmentID: prodEnv.ID,
			Cron:          "* * * * *",
			Enabled:       1,
			NextRunAt:     futureAt,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	staleDeploy.NextRunAt = dueAt
	sched.fireOne(ctx, staleDeploy)

	// 2. Stale runbook schedule with inaccessible env: DB already moved forward.
	rb, err := repo.Queries.CreateRunbook(ctx, db.CreateRunbookParams{
		ProjectID: proj.ID,
		Name:      "stale-rb",
	})
	if err != nil {
		t.Fatal(err)
	}
	staleDisable, err := repo.Queries.CreateRunbookSchedule(
		ctx,
		db.CreateRunbookScheduleParams{
			RunbookID:     rb.ID,
			EnvironmentID: outsideEnv.ID,
			Cron:          "* * * * *",
			NextRunAt:     futureAt,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	staleDisable.NextRunAt = dueAt
	sched.fireRunbook(ctx, staleDisable)

	// 3. Stale runbook gate skip (SkipRunbookSchedule affects 0 rows when DB
	// next_run_at already moved past stale row), followed by a real due gated
	// schedule hitting ErrRunbookGate and recording exactly 1 skip.
	rbVer, err := repo.Queries.CreateRunbookVersion(
		ctx,
		db.CreateRunbookVersionParams{
			RunbookID: rb.ID,
			Version:   1,
			ReleaseID: rel.ID,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	staleGate, err := repo.Queries.CreateRunbookSchedule(
		ctx,
		db.CreateRunbookScheduleParams{
			RunbookID:     rb.ID,
			VersionID:     sql.NullInt64{Int64: rbVer.ID, Valid: true},
			EnvironmentID: prodEnv.ID,
			Cron:          "* * * * *",
			NextRunAt:     futureAt,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	staleGate.NextRunAt = dueAt
	sched.skipGatedRunbookSchedule(ctx, staleGate, now.Add(time.Minute))

	rec := httptest.NewRecorder()
	prom.Handler().ServeHTTP(
		rec,
		httptest.NewRequest(http.MethodGet, "/metrics", nil),
	)
	body := rec.Body.String()
	for _, forbidden := range []string{
		`durpdeploy_scheduler_triggers_total{kind="deployment",outcome="skipped"}`,
		`durpdeploy_scheduler_triggers_total{kind="runbook",outcome="disabled"}`,
		`durpdeploy_scheduler_triggers_total{kind="runbook",outcome="skipped"}`,
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf(
				"stale occurrence must not record %s:\n%s",
				forbidden,
				body,
			)
		}
	}

	// Now arm the gated runbook schedule to dueAt and run the full
	// createScheduledRunbookExecution path to prove ErrRunbookGate records 1.
	if _, err := repo.DB.ExecContext(
		ctx,
		`UPDATE runbook_schedules SET next_run_at = ? WHERE id = ?`,
		dueAt,
		staleGate.ID,
	); err != nil {
		t.Fatal(err)
	}
	sched.createScheduledRunbookExecution(
		ctx,
		staleGate,
		rb,
		now.Add(time.Minute),
	)
	// Calling skipGatedRunbookSchedule again with the stale dueAt after it was
	// advanced must leave the counter at 1.
	sched.skipGatedRunbookSchedule(ctx, staleGate, now.Add(2*time.Minute))

	rec2 := httptest.NewRecorder()
	prom.Handler().ServeHTTP(
		rec2,
		httptest.NewRequest(http.MethodGet, "/metrics", nil),
	)
	body2 := rec2.Body.String()
	if !strings.Contains(
		body2,
		`durpdeploy_scheduler_triggers_total{kind="runbook",outcome="skipped"} 1`,
	) {
		t.Fatalf("expected runbook skipped=1 after ErrRunbookGate:\n%s", body2)
	}
}
