package metrics

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/db"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
)

type fakeSubscribers int

func (f fakeSubscribers) SubscriberCount() int { return int(f) }

func newTestRepo(t *testing.T) *repository.Repository {
	t.Helper()
	conn, err := migrate.Run(":memory:")
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return repository.New(conn)
}

func scrapeBody(t *testing.T, m *Metrics) string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	m.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape status = %d, want 200", rec.Code)
	}
	return rec.Body.String()
}

func TestMetricsCollectorAndLowCardinalityHTTP(t *testing.T) {
	repo := newTestRepo(t)
	m := New(repo, fakeSubscribers(3))

	r := chi.NewRouter()
	r.Use(m.HTTPMiddleware)
	r.Get("/projects/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	for _, id := range []string{"12345", "99999"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/projects/"+id, nil)
		r.ServeHTTP(rec, req)
	}
	// Unmatched route must normalize to "unmatched", never raw path.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/secret-unmatched-path", nil)
	r.ServeHTTP(rec, req)

	m.RecordDeploymentStarted("deployment", "script")
	m.RecordDeploymentCompleted(
		"deployment",
		"script",
		"succeeded",
		2*time.Second,
	)
	m.RecordNotification("slack", "ok")
	m.RecordSchedulerTick("ok")
	m.RecordSchedulerTrigger("deployment", "triggered")

	body := scrapeBody(t, m)

	wantSubstrings := []string{
		"durpdeploy_build_info{",
		`durpdeploy_http_requests_total{method="GET",route="/projects/{id}",status_class="2xx"} 2`,
		`durpdeploy_http_requests_total{method="GET",route="unmatched",status_class="4xx"} 1`,
		`durpdeploy_deployments_started_total{kind="deployment",operation="script"} 1`,
		`durpdeploy_deployments_completed_total{kind="deployment",operation="script",status="succeeded"} 1`,
		`durpdeploy_deployment_duration_seconds_count{kind="deployment",operation="script",status="succeeded"} 1`,
		`durpdeploy_log_stream_subscribers 3`,
		`durpdeploy_notifications_total{notifier="slack",outcome="ok"} 1`,
		`durpdeploy_scheduler_ticks_total{outcome="ok"} 1`,
		`durpdeploy_scheduler_triggers_total{kind="deployment",outcome="triggered"} 1`,
		`durpdeploy_deployments_active{status="running"} 0`,
		`durpdeploy_agents{status="online"} 0`,
		`go_sql_open_connections{db_name="durpdeploy"}`,
		`go_goroutines`,
	}
	for _, want := range wantSubstrings {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output missing %q", want)
		}
	}
	// Unmatched route must normalize to "unmatched", never raw path.
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "durpdeploy_http_requests_total{") {
			for _, forbidden := range []string{
				"12345",
				"99999",
				"secret-unmatched-path",
			} {
				if strings.Contains(line, forbidden) {
					t.Errorf(
						"HTTP metric line leaked raw path/ID %q: %s",
						forbidden,
						line,
					)
				}
			}
		}
	}
	if strings.Contains(body, `status="cleanup_unconfirmed"`) {
		t.Error(
			"durpdeploy_deployments_active must not include cleanup_unconfirmed",
		)
	}
}

func TestMetricsAgentClassification(t *testing.T) {
	now := int64(10000)
	started := int64(9900)
	cases := []struct {
		name  string
		agent db.Agent
		want  string
	}{
		{
			name:  "pending",
			agent: db.Agent{Status: "pending"},
			want:  "pending",
		},
		{
			name:  "disabled",
			agent: db.Agent{Status: "disabled"},
			want:  "disabled",
		},
		{
			name:  "revoked",
			agent: db.Agent{Status: "revoked"},
			want:  "revoked",
		},
		{
			name:  "draining",
			agent: db.Agent{Status: "active", Draining: 1},
			want:  "draining",
		},
		{
			name: "online",
			agent: db.Agent{
				Status:          "active",
				LastHeartbeatAt: sql.NullInt64{Int64: now - 10, Valid: true},
			},
			want: "online",
		},
		{
			name: "stale",
			agent: db.Agent{
				Status:          "active",
				LastHeartbeatAt: sql.NullInt64{Int64: now - 200, Valid: true},
			},
			want: "stale",
		},
		{
			name: "offline",
			agent: db.Agent{
				Status:          "active",
				LastHeartbeatAt: sql.NullInt64{Int64: now - 700, Valid: true},
			},
			want: "offline",
		},
	}
	for _, tc := range cases {
		if got := classifyAgentStatus(tc.agent, now, started); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestMetricsNilSafe(t *testing.T) {
	var m *Metrics
	m.RecordDeploymentStarted("deployment", "deploy")
	m.RecordDeploymentCompleted(
		"deployment",
		"deploy",
		"succeeded",
		time.Second,
	)
	m.RecordNotification("slack", "ok")
	m.RecordSchedulerTick("ok")
	m.RecordSchedulerTrigger("deployment", "triggered")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	m.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("nil handler status = %d, want 404", rec.Code)
	}
}

func TestMetricsDBAgentsGauge(t *testing.T) {
	repo := newTestRepo(t)
	ctx := context.Background()
	if _, err := repo.Queries.CreateAgent(ctx, db.CreateAgentParams{
		ID:       "agent-1",
		Name:     "worker-1",
		Endpoint: "https://worker-1.example.test:23187",
	}); err != nil {
		t.Fatalf("create agent: %v", err)
	}
	m := New(repo, nil)
	body := scrapeBody(t, m)
	if !strings.Contains(body, `durpdeploy_agents{status="pending"} 1`) {
		t.Fatalf("expected pending agent count 1 in metrics output:\n%s", body)
	}
	if strings.Contains(body, "worker-1") || strings.Contains(body, "agent-1") {
		t.Fatal("metrics output leaked agent identity")
	}
}
