package handler

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/runner"
	"github.com/go-chi/chi/v5"
)

func openLogStream(
	t *testing.T, h *LogHandler, deploymentID int64,
) *bufio.Scanner {
	t.Helper()
	r := chi.NewRouter()
	r.Use(streamTestAuth(t, h.repo))
	r.Get("/deployments/{id}/logs/stream", h.StreamLogs)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)

	client := srv.Client()
	client.Timeout = 2 * time.Second
	resp, err := client.Get(
		fmt.Sprintf("%s/deployments/%d/logs/stream", srv.URL, deploymentID),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("expected text/event-stream, got %s", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("expected no-cache, got %s", cc)
	}
	return bufio.NewScanner(resp.Body)
}

func requireLogLines(t *testing.T, scanner *bufio.Scanner, want ...string) {
	t.Helper()
	for _, line := range want {
		if !scanner.Scan() {
			if err := scanner.Err(); err != nil {
				t.Fatalf("reading %q: %v", line, err)
			}
			t.Fatalf("stream ended before %q", line)
		}
		if got := scanner.Text(); got != line {
			t.Fatalf("expected %q, got %q", line, got)
		}
	}
}

func TestStreamLogs_ReplaysHistoricalLogs(t *testing.T) {
	broker := runner.NewLogBroker()
	repo := setupTestRepo(t)
	id := seedStreamTestDeployment(t, repo)
	var lastID int64
	for _, line := range []string{"historical log 1", "historical log 2"} {
		row, err := repo.Queries.CreateDeploymentLog(
			t.Context(),
			db.CreateDeploymentLogParams{
				DeploymentID: id,
				StepName:     sql.NullString{String: "Step1", Valid: true},
				Line:         line,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		lastID = row.ID
	}

	stream := openLogStream(t, NewLogHandler(broker, repo), id)
	requireLogLines(t, stream,
		"data: historical log 1", "",
		"data: historical log 2", "",
		fmt.Sprintf("id: %d", lastID), "",
	)

	// The replay cursor marks the boundary before live events.
	live, err := repo.Queries.CreateDeploymentLog(
		t.Context(),
		db.CreateDeploymentLogParams{DeploymentID: id, Line: "live log"},
	)
	if err != nil {
		t.Fatal(err)
	}
	broker.Broadcast(id, "live log")
	requireLogLines(t, stream,
		fmt.Sprintf("id: %d", live.ID), "data: live log", "",
	)
}

func TestStreamLogs_BadID(t *testing.T) {
	broker := runner.NewLogBroker()
	repo := setupTestRepo(t)
	h := NewLogHandler(broker, repo)

	req := httptest.NewRequest(
		http.MethodGet,
		"/deployments/abc/logs/stream",
		nil,
	)
	rr := httptest.NewRecorder()
	h.StreamLogs(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}

func TestStreamLogs_RealServer(t *testing.T) {
	repo := setupTestRepo(t)
	id := seedStreamTestDeployment(t, repo)
	row, err := repo.Queries.CreateDeploymentLog(
		t.Context(),
		db.CreateDeploymentLogParams{DeploymentID: id, Line: "real server log"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.UpdateDeploymentStatus(
		t.Context(),
		db.UpdateDeploymentStatusParams{ID: id, Status: "succeeded"},
	); err != nil {
		t.Fatal(err)
	}
	h := NewLogHandler(runner.NewLogBroker(), repo)
	stream := openLogStream(t, h, id)
	requireLogLines(t, stream,
		"data: real server log", "",
		fmt.Sprintf("id: %d", row.ID), "",
		"event: complete", `data: {"status":"succeeded"}`, "",
	)
	if stream.Scan() || stream.Err() != nil {
		t.Fatalf("expected EOF after completion, got %q, %v",
			stream.Text(), stream.Err())
	}
}

func TestStreamLogs_ClientDisconnect(t *testing.T) {
	broker := runner.NewLogBroker()
	repo := setupTestRepo(t)
	seedStreamTestDeployment(t, repo)
	h := NewLogHandler(broker, repo)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	done := make(chan struct{})
	srv := httptest.NewServer(
		streamTestAuth(
			t,
			repo,
		)(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(started)
				h.streamDeploymentLogs(w, r, 1)
				close(done)
			}),
		),
	)
	defer srv.Close()
	defer srv.CloseClientConnections()
	req, err := http.NewRequestWithContext(ctx, "GET", srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		resp, err := srv.Client().Do(req)
		if err == nil {
			resp.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("handler did not start")
	}
	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("handler did not return after context cancel")
	}

	broker.Broadcast(1, "after disconnect")
}

func TestExportLogs(t *testing.T) {
	broker := runner.NewLogBroker()
	repo := setupTestRepo(t)
	h := NewLogHandler(broker, repo)

	project, err := repo.Queries.CreateProject(
		context.Background(),
		db.CreateProjectParams{
			Name:        "test-project",
			Description: sql.NullString{},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	env, err := repo.Queries.CreateEnvironment(
		context.Background(),
		db.CreateEnvironmentParams{
			Name:        "test-env",
			Description: sql.NullString{},
			Tags:        sql.NullString{},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	release, err := repo.Queries.CreateRelease(
		context.Background(),
		db.CreateReleaseParams{
			ProjectID: project.ID,
			Version:   "1.0.0",
			StepsJson: "[]",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Unix()
	deployment, err := repo.Queries.CreateDeployment(
		context.Background(),
		db.CreateDeploymentParams{
			ReleaseID:     release.ID,
			EnvironmentID: env.ID,
			Status:        "succeeded",
			StartedAt:     sql.NullInt64{Int64: now, Valid: true},
			FinishedAt:    sql.NullInt64{Int64: now, Valid: true},
			Forced:        0,
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	_, err = repo.Queries.CreateDeploymentLog(
		context.Background(),
		db.CreateDeploymentLogParams{
			DeploymentID: deployment.ID,
			StepName:     sql.NullString{String: "build", Valid: true},
			Line:         "starting build",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	_, err = repo.Queries.CreateDeploymentLog(
		context.Background(),
		db.CreateDeploymentLogParams{
			DeploymentID: deployment.ID,
			StepName:     sql.NullString{},
			Line:         "some line without step",
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	r := chi.NewRouter()
	r.Get("/deployments/{id}/logs.txt", h.ExportLogs)
	srv := httptest.NewServer(r)
	defer srv.Close()

	req, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodGet,
		fmt.Sprintf("%s/deployments/%d/logs.txt", srv.URL, deployment.ID),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	if ct := resp.Header.Get(
		"Content-Type",
	); ct != "text/plain; charset=utf-8" {
		t.Errorf("expected text/plain; charset=utf-8, got %s", ct)
	}

	expectedCD := fmt.Sprintf(
		`attachment; filename="deployment-%d.log"`,
		deployment.ID,
	)
	if cd := resp.Header.Get("Content-Disposition"); cd != expectedCD {
		t.Errorf("expected Content-Disposition %q, got %q", expectedCD, cd)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	bodyStr := string(body)

	expectedHeader := fmt.Sprintf(
		"=== deployment #%d | project=test-project | release=1.0.0 | env=test-env | status=succeeded ===\n",
		deployment.ID,
	)
	if !strings.Contains(bodyStr, expectedHeader) {
		t.Errorf(
			"expected header %q in body, got:\n%s",
			expectedHeader,
			bodyStr,
		)
	}

	if !strings.Contains(bodyStr, "starting build") {
		t.Errorf("expected 'starting build' in body, got:\n%s", bodyStr)
	}
	if !strings.Contains(bodyStr, "some line without step") {
		t.Errorf("expected 'some line without step' in body, got:\n%s", bodyStr)
	}

	if !strings.Contains(bodyStr, "[build]") {
		t.Errorf("expected '[build]' step label in body, got:\n%s", bodyStr)
	}

	if !regexp.MustCompile(`\[[0-9]{4}-`).MatchString(bodyStr) {
		t.Errorf(
			"expected a timestamp in [YYYY format in body, got:\n%s",
			bodyStr,
		)
	}

	if !strings.HasSuffix(bodyStr, "\n") {
		t.Errorf("expected body to end with newline")
	}
}

func TestExportLogs_NotFound(t *testing.T) {
	broker := runner.NewLogBroker()
	repo := setupTestRepo(t)
	h := NewLogHandler(broker, repo)

	r := chi.NewRouter()
	r.Get("/deployments/{id}/logs.txt", h.ExportLogs)
	srv := httptest.NewServer(r)
	defer srv.Close()

	req, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodGet,
		fmt.Sprintf("%s/deployments/99999/logs.txt", srv.URL),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("expected 404, got %d", resp.StatusCode)
	}
}

func TestExportLogs_BadID(t *testing.T) {
	broker := runner.NewLogBroker()
	repo := setupTestRepo(t)
	h := NewLogHandler(broker, repo)

	req := httptest.NewRequest(http.MethodGet, "/deployments/abc/logs.txt", nil)
	rr := httptest.NewRecorder()
	h.ExportLogs(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rr.Code)
	}
}
