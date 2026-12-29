package main

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/robfig/cron/v3"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/config"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/metrics"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/server"
	"durpdeploy/internal/testutil/sqlitefixture"
)

func TestStartMetricsListenerDisabledByDefault(t *testing.T) {
	conn := sqlitefixture.Open(
		t, filepath.Join(t.TempDir(), "metrics-listener.db"), "",
	)
	cfg := config.Defaults()
	repo := repository.NewConfigured(conn, cfg)
	prom := metrics.New(repo, nil)

	ml, err := startMetricsListener(context.Background(), cfg, repo, prom)
	if err != nil {
		t.Fatalf("startMetricsListener: %v", err)
	}
	if ml != nil {
		_ = ml.shutdown(context.Background())
		t.Fatal("expected nil metrics listener when listen addr is empty")
	}
}

func TestStartMetricsListenerLifecycleAndAdminToggle(t *testing.T) {
	conn := sqlitefixture.Open(
		t, filepath.Join(t.TempDir(), "metrics-listener.db"), "",
	)

	cfg, err := config.LoadWithLookup(func(key string) (string, bool) {
		if key == "DURPDEPLOY_METRICS_LISTEN_ADDR" {
			return "127.0.0.1:0", true
		}
		return "", false
	})
	if err != nil {
		t.Fatalf("LoadWithLookup: %v", err)
	}
	repo := repository.NewConfigured(conn, cfg)
	prom := metrics.New(repo, nil)

	ml, err := startMetricsListener(context.Background(), cfg, repo, prom)
	if err != nil {
		t.Fatalf("startMetricsListener: %v", err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(
			context.Background(),
			5*time.Second,
		)
		defer cancel()
		if err := ml.shutdown(shutdownCtx); err != nil {
			t.Errorf("metrics listener shutdown: %v", err)
		}
	}()

	base := "http://" + ml.listener.Addr().String()
	client := &http.Client{Timeout: 5 * time.Second}

	// Enabled by default when startup listener is configured and no admin
	// has explicitly toggled it yet.
	resp, err := client.Get(base + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(body), "durpdeploy_build_info") {
		t.Fatal("GET /metrics missing durpdeploy_build_info")
	}

	// Unknown routes on the metrics listener return 404.
	resp, err = client.Get(base + "/other")
	if err != nil {
		t.Fatalf("GET /other: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /other status = %d, want 404", resp.StatusCode)
	}

	// Disabling via admin toggle immediately pauses /metrics with 404.
	if _, err := repo.UpdateMetricsSettings(
		context.Background(),
		false,
	); err != nil {
		t.Fatalf("disable metrics: %v", err)
	}
	resp, err = client.Get(base + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics after disable: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf(
			"GET /metrics after disable = %d, want 404",
			resp.StatusCode,
		)
	}

	// Re-enabling restores 200.
	if _, err := repo.UpdateMetricsSettings(
		context.Background(),
		true,
	); err != nil {
		t.Fatalf("enable metrics: %v", err)
	}
	resp, err = client.Get(base + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics after re-enable: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf(
			"GET /metrics after re-enable = %d, want 200",
			resp.StatusCode,
		)
	}
}

func TestLoadServerStartupRejectsInvalidMetricsListenAddr(t *testing.T) {
	_, err := loadServerStartupWithLookup(func(key string) (string, bool) {
		switch key {
		case "DURPDEPLOY_METRICS_LISTEN_ADDR":
			return "not-a-host-port", true
		default:
			return "", false
		}
	})
	if err == nil {
		t.Fatal("expected error for invalid DURPDEPLOY_METRICS_LISTEN_ADDR")
	}
}

func TestMetricsAuthenticatedAPIToggleAndDedicatedListenerLifecycle(
	t *testing.T,
) {
	conn := sqlitefixture.Open(
		t, filepath.Join(t.TempDir(), "metrics-integrated.db"), "",
	)

	cfg, err := config.LoadWithLookup(func(key string) (string, bool) {
		if key == "DURPDEPLOY_METRICS_LISTEN_ADDR" {
			return "127.0.0.1:0", true
		}
		return "", false
	})
	if err != nil {
		t.Fatalf("LoadWithLookup: %v", err)
	}
	repo := repository.NewConfigured(conn, cfg)
	broker := runner.NewLogBroker()
	prom := metrics.New(repo, broker)
	rnr := runner.New(repo, broker)
	rnr.SetMetrics(prom)
	authH := handler.NewAuthHandler(repo)
	parser := cron.NewParser(
		cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow,
	)
	mainRouter := server.NewRouterWithAgentManagement(
		repo,
		rnr,
		parser,
		authH,
		nil,
		false,
		prom,
	)
	mainTS := httptest.NewServer(mainRouter)
	defer mainTS.Close()

	ml, err := startMetricsListener(context.Background(), cfg, repo, prom)
	if err != nil {
		t.Fatalf("startMetricsListener: %v", err)
	}
	var shutdownOnce sync.Once
	shutdownMetrics := func() error {
		var shutdownErr error
		shutdownOnce.Do(func() {
			shutdownCtx, cancel := context.WithTimeout(
				context.Background(),
				5*time.Second,
			)
			defer cancel()
			shutdownErr = ml.shutdown(shutdownCtx)
		})
		return shutdownErr
	}
	t.Cleanup(func() {
		if err := shutdownMetrics(); err != nil {
			t.Errorf("metrics listener shutdown: %v", err)
		}
	})
	metricsBase := "http://" + ml.listener.Addr().String()

	// Seed admin user and bearer token.
	ctx := context.Background()
	hash, err := auth.HashPassword("Integrated-Pass-1234!")
	if err != nil {
		t.Fatal(err)
	}
	adminUser, err := repo.Queries.CreateUser(ctx, db.CreateUserParams{
		Email:        "integrated-admin@example.test",
		Name:         "Integrated Admin",
		PasswordHash: hash,
		Role:         "admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	rawToken, prefix, tokenHash, err := auth.MintApiToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Queries.CreateApiToken(ctx, db.CreateApiTokenParams{
		ID:          "tok-metrics-integrated",
		UserID:      adminUser.ID,
		Name:        "metrics-admin",
		TokenPrefix: prefix,
		TokenHash:   tokenHash,
		Scope:       "global",
	}); err != nil {
		t.Fatal(err)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	apiReq := func(method, path, body string) (*http.Response, string) {
		t.Helper()
		var reader io.Reader
		if body != "" {
			reader = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, mainTS.URL+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+rawToken)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(raw)
	}

	// 1. Main listener /metrics always returns 404 even when enabled.
	resp, err := client.Get(mainTS.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("main /metrics = %d, want 404", resp.StatusCode)
	}

	// 2. Dedicated listener starts enabled when DURPDEPLOY_METRICS_LISTEN_ADDR
	// is configured.
	resp, err = client.Get(metricsBase + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dedicated /metrics initial = %d, want 200", resp.StatusCode)
	}

	// 3. Authenticated API toggle disables both dedicated listener and API scrape.
	resp, _ = apiReq(
		http.MethodPut,
		"/api/v1/admin/metrics/settings",
		`{"enabled":false}`,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT disable = %d, want 200", resp.StatusCode)
	}
	resp, err = client.Get(metricsBase + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf(
			"dedicated /metrics after API disable = %d, want 404",
			resp.StatusCode,
		)
	}
	resp, _ = apiReq(http.MethodGet, "/api/v1/admin/metrics", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf(
			"API /admin/metrics after disable = %d, want 404",
			resp.StatusCode,
		)
	}

	// 4. Authenticated API toggle re-enables both; dedicated listener reflects
	// real authenticated HTTP traffic on the shared production registry.
	resp, _ = apiReq(
		http.MethodPut,
		"/api/v1/admin/metrics/settings",
		`{"enabled":true}`,
	)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT enable = %d, want 200", resp.StatusCode)
	}
	resp, err = client.Get(metricsBase + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	scrapeBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf(
			"dedicated /metrics after API enable = %d, want 200",
			resp.StatusCode,
		)
	}
	if !strings.Contains(
		string(scrapeBody),
		`durpdeploy_http_requests_total{method="PUT",route="/api/v1/admin/metrics/settings",status_class="2xx"}`,
	) {
		t.Fatalf(
			"dedicated scrape missing API PUT counter:\n%s",
			string(scrapeBody),
		)
	}

	// 5. Clean shutdown closes the dedicated listener.
	if err := shutdownMetrics(); err != nil {
		t.Fatalf("metrics listener shutdown: %v", err)
	}
	if resp, err := client.Get(metricsBase + "/metrics"); err == nil {
		resp.Body.Close()
		t.Fatal("expected connection error after metrics listener shutdown")
	}
}

func TestStartupRecoveryEmitsMetricsCompletions(t *testing.T) {
	conn := sqlitefixture.Open(
		t, filepath.Join(t.TempDir(), "metrics-startup-recovery.db"), "",
	)

	repo := repository.New(conn)
	broker := runner.NewLogBroker()
	prom := metrics.New(repo, broker)
	rnr := runner.New(repo, broker)
	rnr.SetMetrics(prom)

	ctx := context.Background()
	proj, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "recovery-metrics-proj",
	})
	if err != nil {
		t.Fatal(err)
	}
	envUnconfirmed, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "recovery-unconfirmed-env"},
	)
	if err != nil {
		t.Fatal(err)
	}
	envOrphan, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "recovery-orphan-env"},
	)
	if err != nil {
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

	// Deployment 1: running local container deployment -> cleanup_unconfirmed.
	depUnconfirmed, err := repo.Queries.CreateDeployment(
		ctx,
		db.CreateDeploymentParams{
			ReleaseID:     rel.ID,
			EnvironmentID: envUnconfirmed.ID,
			Status:        "running",
			StartedAt:     sql.NullInt64{Int64: 100, Valid: true},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		`UPDATE deployments SET container_namespace = 'ns-orphan' WHERE id = ?`,
		depUnconfirmed.ID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		`INSERT INTO deployment_step_sources (deployment_id, steps_json)
		 VALUES (?, '[]')`,
		depUnconfirmed.ID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		`INSERT INTO deployment_steps (
			deployment_id, step_index, name, script_body, execution_target,
			container_image
		) VALUES (?, 0, 'step', 'echo hi', 'local', 'alpine:3.20')`,
		depUnconfirmed.ID,
	); err != nil {
		t.Fatal(err)
	}

	// Deployment 2: running orphan without container namespace -> failed.
	depOrphan, err := repo.Queries.CreateDeployment(
		ctx,
		db.CreateDeploymentParams{
			ReleaseID:     rel.ID,
			EnvironmentID: envOrphan.ID,
			Status:        "running",
			StartedAt:     sql.NullInt64{Int64: 100, Valid: true},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		`INSERT INTO deployment_step_sources (deployment_id, steps_json)
		 VALUES (?, '[]')`,
		depOrphan.ID,
	); err != nil {
		t.Fatal(err)
	}

	recoverPendingDeployments(ctx, rnr, repo)

	rec := httptest.NewRecorder()
	prom.Handler().ServeHTTP(
		rec,
		httptest.NewRequest(http.MethodGet, "/metrics", nil),
	)
	body := rec.Body.String()
	for _, want := range []string{
		`durpdeploy_deployments_completed_total{kind="deployment",operation="script",status="cleanup_unconfirmed"} 1`,
		`durpdeploy_deployments_completed_total{kind="deployment",operation="script",status="failed"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("startup recovery metrics missing %q:\n%s", want, body)
		}
	}
}
