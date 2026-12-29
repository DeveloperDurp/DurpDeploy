package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/robfig/cron/v3"

	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/metrics"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/scheduler"
	"durpdeploy/internal/server"
)

func newMetricsAPITestServer(
	t *testing.T,
) (*httptest.Server, *repository.Repository, string, string) {
	t.Helper()
	conn, err := migrate.Run(filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	repo := repository.New(conn)
	broker := runner.NewLogBroker()
	rnr := runner.New(repo, broker)
	authH := handler.NewAuthHandler(repo)
	parser := cron.NewParser(
		cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow,
	)
	router := server.NewRouter(repo, rnr, parser, authH)
	ts := httptest.NewServer(router)
	t.Cleanup(ts.Close)

	adminUser := seedAPIUser(t, repo, "metrics-admin@example.test", "admin")
	viewerUser := seedAPIUser(t, repo, "metrics-viewer@example.test", "viewer")
	_, adminToken := seedAPIToken(t, repo, adminUser.ID)
	_, viewerToken := seedAPIToken(t, repo, viewerUser.ID)
	return ts, repo, adminToken, viewerToken
}

func doMetricsAPIRequest(
	t *testing.T,
	method, url, token string,
	body string,
) (*http.Response, string) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = bytes.NewBufferString(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s response: %v", method, url, err)
	}
	return resp, string(data)
}

func TestAdminMetricsAPIAuthAndLifecycle(t *testing.T) {
	ts, repo, adminToken, viewerToken := newMetricsAPITestServer(t)

	// Unauthenticated requests are rejected with 401.
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/admin/metrics/settings", ""},
		{http.MethodPut, "/api/v1/admin/metrics/settings", `{"enabled":true}`},
		{http.MethodGet, "/api/v1/admin/metrics", ""},
	} {
		resp, _ := doMetricsAPIRequest(
			t,
			tc.method,
			ts.URL+tc.path,
			"",
			tc.body,
		)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf(
				"unauth %s %s = %d, want 401",
				tc.method, tc.path, resp.StatusCode,
			)
		}
	}

	// Non-admin tokens are rejected with 403.
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/admin/metrics/settings", ""},
		{http.MethodPut, "/api/v1/admin/metrics/settings", `{"enabled":true}`},
		{http.MethodGet, "/api/v1/admin/metrics", ""},
	} {
		resp, _ := doMetricsAPIRequest(
			t, tc.method, ts.URL+tc.path, viewerToken, tc.body,
		)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf(
				"viewer %s %s = %d, want 403",
				tc.method, tc.path, resp.StatusCode,
			)
		}
	}

	// Default state: disabled; scrape returns 404.
	resp, body := doMetricsAPIRequest(
		t,
		http.MethodGet,
		ts.URL+"/api/v1/admin/metrics/settings",
		adminToken,
		"",
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET settings = %d, want 200: %s", resp.StatusCode, body)
	}
	var settings repository.MetricsSettings
	if err := json.Unmarshal([]byte(body), &settings); err != nil {
		t.Fatalf("unmarshal settings: %v", err)
	}
	if settings.Enabled || settings.ConfiguredExplicit ||
		settings.ListenerConfigured {
		t.Fatalf("unexpected initial settings: %+v", settings)
	}

	resp, _ = doMetricsAPIRequest(
		t, http.MethodGet, ts.URL+"/api/v1/admin/metrics", adminToken, "",
	)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET metrics while disabled = %d, want 404", resp.StatusCode)
	}

	// Missing enabled field returns 422.
	resp, _ = doMetricsAPIRequest(
		t,
		http.MethodPut,
		ts.URL+"/api/v1/admin/metrics/settings",
		adminToken,
		`{}`,
	)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("PUT empty JSON = %d, want 422", resp.StatusCode)
	}

	// Enable via PUT /api/v1/admin/metrics/settings.
	resp, body = doMetricsAPIRequest(
		t,
		http.MethodPut,
		ts.URL+"/api/v1/admin/metrics/settings",
		adminToken,
		`{"enabled":true}`,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT enable = %d, want 200: %s", resp.StatusCode, body)
	}
	if err := json.Unmarshal([]byte(body), &settings); err != nil {
		t.Fatalf("unmarshal updated settings: %v", err)
	}
	if !settings.Enabled || !settings.ConfiguredExplicit {
		t.Fatalf("expected enabled settings, got %+v", settings)
	}

	// Public /metrics still returns 404 even when enabled.
	resp, _ = doMetricsAPIRequest(t, http.MethodGet, ts.URL+"/metrics", "", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("public GET /metrics = %d, want 404", resp.StatusCode)
	}

	// Admin scrape returns 200 with Prometheus text format and live HTTP counts.
	resp, body = doMetricsAPIRequest(
		t, http.MethodGet, ts.URL+"/api/v1/admin/metrics", adminToken, "",
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf(
			"GET metrics while enabled = %d, want 200: %s",
			resp.StatusCode,
			body,
		)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(
		ct,
		"text/plain",
	) {
		t.Fatalf("Content-Type = %q, want text/plain", ct)
	}
	for _, want := range []string{
		"durpdeploy_build_info{",
		`durpdeploy_http_requests_total{method="PUT",route="/api/v1/admin/metrics/settings",status_class="2xx"}`,
		`durpdeploy_deployments_active{status="running"}`,
		`durpdeploy_agents{status="online"}`,
		`go_sql_open_connections{db_name="durpdeploy"}`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("admin metrics output missing %q", want)
		}
	}

	// Disable again and verify 404.
	resp, _ = doMetricsAPIRequest(
		t,
		http.MethodPut,
		ts.URL+"/api/v1/admin/metrics/settings",
		adminToken,
		`{"enabled":false}`,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT disable = %d, want 200", resp.StatusCode)
	}
	resp, _ = doMetricsAPIRequest(
		t, http.MethodGet, ts.URL+"/api/v1/admin/metrics", adminToken, "",
	)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET metrics after disable = %d, want 404", resp.StatusCode)
	}

	// Audit log contains update_metrics_settings entries.
	entries, err := repo.ListAuditLogEntries(
		context.Background(),
		db.ListAuditLogEntriesParams{PageLimit: 100},
	)
	if err != nil {
		t.Fatalf("ListAuditLog: %v", err)
	}
	count := 0
	for _, entry := range entries {
		if entry.Action == "update_metrics_settings" {
			count++
		}
	}
	if count < 2 {
		t.Fatalf(
			"expected at least 2 update_metrics_settings audit entries, got %d",
			count,
		)
	}
}

func TestAdminMetricsLifecycleProductionWiring(t *testing.T) {
	conn, err := migrate.Run(
		filepath.Join(t.TempDir(), "metrics-lifecycle.db"),
	)
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	repo := repository.New(conn)
	broker := runner.NewLogBroker()
	prom := metrics.New(repo, broker)
	rnr := runner.New(repo, broker)
	rnr.SetMetrics(prom)
	bus := events.NewBus(repo)
	bus.SetMetrics(prom)
	rnr.SetEventBus(bus)
	sched := scheduler.New(repo, rnr)
	sched.SetMetrics(prom)

	authH := handler.NewAuthHandler(repo)
	parser := cron.NewParser(
		cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow,
	)
	router := server.NewRouterWithAgentManagement(
		repo,
		rnr,
		parser,
		authH,
		nil,
		false,
		prom,
	)
	ts := httptest.NewServer(router)
	t.Cleanup(ts.Close)

	adminUser := seedAPIUser(t, repo, "lifecycle-admin@example.test", "admin")
	_, adminToken := seedAPIToken(t, repo, adminUser.ID)

	resp, _ := doMetricsAPIRequest(
		t,
		http.MethodPut,
		ts.URL+"/api/v1/admin/metrics/settings",
		adminToken,
		`{"enabled":true}`,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("enable metrics = %d, want 200", resp.StatusCode)
	}

	// Trigger one real local deployment through the public API (0 steps ->
	// starts and succeeds cleanly through production queue/runner/metrics wiring).
	ctx := context.Background()
	proj := seedProject(t, repo)
	env := seedEnv(t, repo)
	rel, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: proj.ID,
		Version:   "v1.0.0",
		StepsJson: "[]",
	})
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	createBody := `{"release_id":` + strconv.FormatInt(rel.ID, 10) +
		`,"environment_id":` + strconv.FormatInt(env.ID, 10) + `}`
	resp, deployResp := doMetricsAPIRequest(
		t,
		http.MethodPost,
		ts.URL+"/api/v1/projects/"+strconv.FormatInt(
			proj.ID,
			10,
		)+"/deployments",
		adminToken,
		createBody,
	)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf(
			"create deployment = %d, want 201: %s",
			resp.StatusCode,
			deployResp,
		)
	}
	var created struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal([]byte(deployResp), &created); err != nil {
		t.Fatalf("unmarshal deployment: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		status, statusBody := doMetricsAPIRequest(
			t,
			http.MethodGet,
			ts.URL+"/api/v1/deployments/"+strconv.FormatInt(
				created.ID,
				10,
			)+"/status",
			adminToken,
			"",
		)
		if status.StatusCode != http.StatusOK {
			t.Fatalf("deployment status = %d, want 200", status.StatusCode)
		}
		// The runner records metrics after it commits the terminal status.
		if strings.Contains(statusBody, `"succeeded"`) &&
			!broker.DeploymentActive(created.ID) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("deployment did not finish successfully: %s", statusBody)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Exercise scheduler tick telemetry.
	sched.Tick(ctx)

	// Verify real lifecycle counters through GET /api/v1/admin/metrics.
	resp, body := doMetricsAPIRequest(
		t,
		http.MethodGet,
		ts.URL+"/api/v1/admin/metrics",
		adminToken,
		"",
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("scrape metrics = %d, want 200", resp.StatusCode)
	}
	for _, want := range []string{
		`durpdeploy_deployments_started_total{kind="deployment",operation="script"} 1`,
		`durpdeploy_deployments_completed_total{kind="deployment",operation="script",status="succeeded"} 1`,
		`durpdeploy_deployment_duration_seconds_count{kind="deployment",operation="script",status="succeeded"} 1`,
		`durpdeploy_scheduler_ticks_total{outcome="ok"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("lifecycle metrics missing %q\nbody:\n%s", want, body)
		}
	}
}
