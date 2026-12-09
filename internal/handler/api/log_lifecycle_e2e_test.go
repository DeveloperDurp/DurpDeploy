//go:build e2e

package api_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/server"
	"github.com/robfig/cron/v3"
)

func TestConcurrentLogDisconnectAPIWebE2E(t *testing.T) {
	h := newAPIHarness(t)
	user := seedAPIUser(t, h.repo, "log-lifecycle@example.com", "admin")
	_, token := seedAPIToken(t, h.repo, user.ID)
	session, err := auth.IssueBrowserSession(t.Context(), h.repo,
		auth.BrowserSessionIssue{UserID: user.ID, Audit: func(db.Session) {}})
	if err != nil {
		t.Fatal(err)
	}
	project := seedProject(t, h.repo)
	environment := seedEnv(t, h.repo)
	release := seedRelease(t, h.repo, project.ID)
	deployment := seedDeployment(t, h.repo, release.ID, environment.ID,
		"running")
	if _, err := h.repo.Queries.CreateDeploymentLog(t.Context(),
		db.CreateDeploymentLogParams{DeploymentID: deployment.ID,
			Line: "synthetic-ready"}); err != nil {
		t.Fatal(err)
	}
	router := server.NewRouter(h.repo, h.runner,
		cron.NewParser(cron.Minute|cron.Hour|cron.Dom|cron.Month|cron.Dow),
		handler.NewAuthHandler(h.repo))
	perTransport := 4
	streamBudget := 5 * time.Second
	measure := os.Getenv("DURPDEPLOY_RESILIENCE_PROFILE") == "controlled"
	if measure {
		perTransport = 16
		streamBudget = 30 * time.Second
	}
	finished := make(chan bool, 2*perTransport)
	probes := make(chan struct{}, 10)
	srv := newLifecycleStreamServer(t, router, measure, finished, probes)
	var warm resilienceSample
	if measure {
		warm = measureResilienceHealth(t, srv, "warm")
	}
	ctx, cancel := context.WithTimeout(t.Context(), streamBudget)
	defer cancel()
	streams := openLifecycleStreams(
		t,
		ctx,
		srv,
		deployment.ID,
		token,
		session.ID,
		perTransport,
	)
	if measure {
		observeLiveLifecycleStreams(
			t,
			ctx,
			warm,
			len(streams),
			finished,
			probes,
		)
	}
	select {
	case <-finished:
		t.Fatal("a stream exited before the client disconnected")
	default:
	}
	var workers sync.WaitGroup
	for _, stream := range streams {
		workers.Go(func() { _, _ = io.Copy(io.Discard, stream.Body) })
	}
	workers.Go(func() {
		for range 1000 {
			h.broker.Broadcast(deployment.ID, "synthetic-wakeup")
		}
	})
	// All streams replayed before cancellation races with live wakeups.
	cancel()
	disconnect := time.NewTimer(3 * time.Second)
	defer disconnect.Stop()
	for range streams {
		select {
		case disconnected := <-finished:
			if !disconnected {
				t.Fatal("a stream returned without a client disconnect")
			}
		case <-disconnect.C:
			t.Fatal("API or web stream retained a disconnected client")
		}
	}
	workers.Wait()
	h.broker.Broadcast(deployment.ID, "after disconnect")
	if measure {
		recovered := measureResilienceHealth(t, srv, "recovered")
		if recovered.Descriptors > warm.Descriptors+8 {
			t.Fatalf(
				"stream recovery descriptors=%d warm=%d",
				recovered.Descriptors,
				warm.Descriptors,
			)
		}
		// Measure retained RSS after the same recovery interval on each run.
		time.Sleep(time.Minute)
		logResilienceSample(t, readResilienceSample(t, "settled"))
	}
}

func newLifecycleStreamServer(
	t *testing.T,
	router http.Handler,
	measure bool,
	finished chan<- bool,
	probes chan<- struct{},
) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/logs/stream") {
				defer func() { finished <- r.Context().Err() != nil }()
			}
			router.ServeHTTP(w, r)
			if measure && r.URL.Path == "/api/v1/healthz" &&
				r.UserAgent() == "durpdeploy-resilience" {
				select {
				case probes <- struct{}{}:
				default:
				}
			}
		}))
	if measure {
		if err := srv.Listener.Close(); err != nil {
			t.Fatal(err)
		}
		var err error
		srv.Listener, err = net.Listen("tcp4", "127.0.0.1:18080")
		if err != nil {
			t.Fatal("could not bind the isolated health probe listener")
		}
	}
	srv.Start()
	t.Cleanup(func() { closeStreamServer(t, srv) })
	return srv
}

func observeLiveLifecycleStreams(
	t *testing.T,
	ctx context.Context,
	warm resilienceSample,
	streamCount int,
	finished <-chan bool,
	probes <-chan struct{},
) {
	t.Helper()
	live := readResilienceSample(t, "live")
	if live.Descriptors < warm.Descriptors+streamCount {
		t.Fatal("the descriptor sample missed the active streams")
	}
	logResilienceSample(t, live)
	t.Log("RESILIENCE_PROBE_READY")
	for range cap(probes) {
		select {
		case <-probes:
		case <-finished:
			t.Fatal("a stream exited before the probes finished")
		case <-ctx.Done():
			t.Fatal("fixed health stream did not finish while SSE was live")
		}
	}
}

func openLifecycleStreams(
	t *testing.T, ctx context.Context, srv *httptest.Server,
	deploymentID int64, token, session string,
	perTransport int,
) []*http.Response {
	t.Helper()
	var streams []*http.Response
	for _, prefix := range []string{"/api/v1", ""} {
		for range perTransport {
			path := fmt.Sprintf("%s/deployments/%d/logs/stream",
				prefix, deploymentID)
			streams = append(streams,
				openLifecycleStream(t, ctx, srv, path, token, session))
		}
	}
	return streams
}

func openLifecycleStream(
	t *testing.T, ctx context.Context, srv *httptest.Server,
	path, token, session string,
) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(path, "/api/v1/") {
		req.Header.Set("Authorization", "Bearer "+token)
	} else {
		req.AddCookie(&http.Cookie{Name: "session", Value: session})
	}
	response, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { response.Body.Close() })
	if response.StatusCode != 200 ||
		response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("%s: status=%d", path, response.StatusCode)
	}
	reader := bufio.NewReader(response.Body)
	line, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(line, "synthetic-ready") {
		t.Fatalf("%s: replay missing: %v", path, err)
	}
	t.Logf("GET %s: status=%d type=%s replay=%q", path,
		response.StatusCode, response.Header.Get("Content-Type"), line)
	return response
}
