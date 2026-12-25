package api_test

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/robfig/cron/v3"

	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/server"
)

func TestSchedules_ProductionRoutesE2E(t *testing.T) {
	h := newHandlerHarness(t)
	admin := seedAPIUser(t, h.repo, "sched-admin@example.com", "admin")
	_, token := seedAPIToken(t, h.repo, admin.ID)
	project := seedProject(t, h.repo)
	env := seedEnv(t, h.repo)
	release := seedRelease(t, h.repo, project.ID)
	parser := cron.NewParser(
		cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow,
	)
	router := server.NewRouter(
		h.repo,
		runner.New(h.repo, runner.NewLogBroker()),
		parser,
		handler.NewAuthHandler(h.repo),
	)

	// 1. Re-enabling a stale disabled schedule recomputes next_run_at
	// and persists it on a subsequent GET.
	stale := time.Now().Add(-24 * time.Hour).Unix()
	s, err := h.repo.Queries.CreateScheduledDeployment(
		t.Context(),
		db.CreateScheduledDeploymentParams{
			ProjectID:     project.ID,
			ReleaseID:     release.ID,
			EnvironmentID: env.ID,
			Cron:          "0 9 * * *",
			NextRunAt:     stale,
			Enabled:       0,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	before := time.Now().Unix()
	req := httptest.NewRequest(
		http.MethodPost,
		fmt.Sprintf(
			"/api/v1/projects/%d/schedules/%d/toggle",
			project.ID,
			s.ID,
		),
		nil,
	)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("toggle status = %d: %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(
		http.MethodGet,
		fmt.Sprintf("/api/v1/projects/%d/schedules/%d", project.ID, s.ID),
		nil,
	)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("get status = %d: %s", rec.Code, rec.Body.String())
	}
	var got db.ScheduledDeployment
	mustDecode(t, rec.Body, &got)
	if got.Enabled != 1 || got.NextRunAt <= before {
		t.Fatalf(
			"persisted schedule stale: enabled=%d next_run_at=%d before=%d",
			got.Enabled,
			got.NextRunAt,
			before,
		)
	}

	// 2. Unsatisfiable cron returns 422 without enabling.
	bad, err := h.repo.Queries.CreateScheduledDeployment(
		t.Context(),
		db.CreateScheduledDeploymentParams{
			ProjectID:     project.ID,
			ReleaseID:     release.ID,
			EnvironmentID: env.ID,
			Cron:          "0 0 31 2 *",
			NextRunAt:     stale,
			Enabled:       0,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(
		http.MethodPost,
		fmt.Sprintf(
			"/api/v1/projects/%d/schedules/%d/toggle",
			project.ID,
			bad.ID,
		),
		nil,
	)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unsatisfiable toggle = %d, want 422", rec.Code)
	}
	afterBad, err := h.repo.Queries.GetScheduledDeployment(t.Context(), bad.ID)
	if err != nil || afterBad.Enabled != 0 {
		t.Fatalf("unsatisfiable schedule mutated: %+v err=%v", afterBad, err)
	}

	// 3. Updating schedule config preserves last_fired_at.
	fired := sql.NullInt64{Int64: 1700000456, Valid: true}
	if _, err := h.repo.DB.ExecContext(
		t.Context(),
		`UPDATE scheduled_deployments SET last_fired_at = ? WHERE id = ?`,
		fired.Int64,
		s.ID,
	); err != nil {
		t.Fatal(err)
	}
	body := strings.NewReader(
		fmt.Sprintf(
			`{"release_id":%d,"environment_id":%d,"cron":"0 10 * * *","enabled":false,"note":"cfg"}`,
			release.ID,
			env.ID,
		),
	)
	req = httptest.NewRequest(
		http.MethodPut,
		fmt.Sprintf("/api/v1/projects/%d/schedules/%d", project.ID, s.ID),
		body,
	)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d: %s", rec.Code, rec.Body.String())
	}
	afterUpd, err := h.repo.Queries.GetScheduledDeployment(t.Context(), s.ID)
	if err != nil || afterUpd.LastFiredAt != fired {
		t.Fatalf(
			"LastFiredAt = %+v, want %+v (err=%v)",
			afterUpd.LastFiredAt,
			fired,
			err,
		)
	}

	// 4. Conditional toggle rejects stale snapshot with ErrScheduleConflict.
	if _, err := h.repo.ToggleScheduledDeployment(
		t.Context(),
		got,
		time.Now().Add(time.Hour).Unix(),
	); !errors.Is(err, repository.ErrScheduleConflict) {
		t.Fatalf("expected ErrScheduleConflict for stale toggle, got %v", err)
	}

	// 5. Authenticated admin submitting invalid web schedule for missing
	// project receives 404 (not 500).
	sessionToken := "sched-e2e-session"
	csrf := "sched-csrf-token"
	if _, err := h.repo.Queries.CreateSession(
		t.Context(),
		db.CreateSessionParams{
			ID:        sessionToken,
			UserID:    admin.ID,
			CsrfToken: csrf,
			ExpiresAt: time.Now().Add(time.Hour).Unix(),
		},
	); err != nil {
		t.Fatal(err)
	}
	form := url.Values{
		"release_id":     {"1"},
		"environment_id": {"1"},
		"cron":           {"bad cron"},
		"csrf_token":     {csrf},
	}
	req = httptest.NewRequest(
		http.MethodPost,
		"/projects/999999/schedules",
		strings.NewReader(form.Encode()),
	)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "session", Value: sessionToken})
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing project web schedule = %d, want 404", rec.Code)
	}
}
