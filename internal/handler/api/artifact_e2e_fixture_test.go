//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/config"
	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/server"
	"github.com/google/uuid"
	"github.com/robfig/cron/v3"
)

type artifactE2E struct {
	h                    *harness
	server               *httptest.Server
	baseURL              string
	client               *http.Client
	token, session, csrf string
	project              db.Project
	environment          db.Environment
	upstream             string
	done                 chan events.Event
	changePackage        func(string)
	changeCredential     func(string)
	completionTimeout    time.Duration
	omitFailurePayloads  bool
}

type artifactNotifier struct{ done chan events.Event }

func (n artifactNotifier) Name() string { return "artifact-e2e" }

func (n artifactNotifier) Notify(
	_ context.Context,
	e events.Event,
) (bool, error) {
	switch e.Type {
	case events.ArtifactAwaitingApproval,
		events.DeploymentSucceeded,
		events.DeploymentFailed,
		events.RunbookSucceeded,
		events.RunbookFailed:
		n.done <- e
	}
	return true, nil
}

func newArtifactE2E(t *testing.T, binary ...string) *artifactE2E {
	return newConfiguredArtifactE2E(t, nil, binary...)
}

func setArtifactRuntime(t *testing.T) {
	t.Helper()
	if os.Getenv("DURPDEPLOY_CONTAINER_RUNTIME") == "" {
		kind := "docker"
		if _, err := exec.LookPath("podman"); err == nil {
			kind = "podman"
		}
		t.Setenv("DURPDEPLOY_CONTAINER_RUNTIME", kind)
	}
}

func newConfiguredArtifactE2E(
	t *testing.T,
	container *config.ContainerLimits,
	binary ...string,
) *artifactE2E {
	t.Helper()
	f := newNamespacedArtifactE2E(t, "artifact-e2e-"+uuid.NewString(),
		container, binary...)
	upstream, client, change, credential := artifactHTTPSFixture(t)
	workspace, err := artifact.OpenWorkspace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := workspace.Close(); err != nil {
			t.Error(err)
		}
	})
	client.TempDir = workspace.Directory
	f.h.repo.ArtifactClient = client
	f.upstream = upstream
	f.changePackage = change
	f.changeCredential = credential
	return f
}

func newNamespacedArtifactE2E(
	t *testing.T,
	namespace string,
	container *config.ContainerLimits,
	binary ...string,
) *artifactE2E {
	t.Helper()
	setArtifactRuntime(t)
	t.Setenv("DURPDEPLOY_CONTAINER_NAMESPACE", namespace)
	var settings *config.Config
	if container != nil {
		resolved, err := config.Load()
		if err != nil {
			t.Fatal(err)
		}
		resolved.Limits.Container = *container
		if err := resolved.Limits.Validate(); err != nil {
			t.Fatal(err)
		}
		settings = &resolved
	}
	h := newConfiguredAPIHarness(t, settings, binary...)
	if !h.runner.ContainerRuntimeReady() {
		t.Fatal("a working container endpoint is required for artifact E2E")
	}
	cleanupArtifactRuntime(t, h, binary...)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	h.repo.SetSecretBox(box)
	user := seedAPIUser(t, h.repo, "artifact-e2e@example.com", "admin")
	_, token := seedAPIToken(t, h.repo, user.ID)
	session, csrf, err := auth.NewSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.repo.Queries.CreateSession(
		t.Context(),
		db.CreateSessionParams{
			ID:        session,
			UserID:    user.ID,
			CsrfToken: csrf,
			ExpiresAt: time.Now().Add(time.Hour).Unix(),
		},
	); err != nil {
		t.Fatal(err)
	}
	router := server.NewRouter(
		h.repo,
		h.runner,
		cron.NewParser(cron.Minute|cron.Hour|cron.Dom|cron.Month|cron.Dow),
		handler.NewAuthHandler(h.repo),
	)
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	done := make(chan events.Event, 16)
	bus := events.NewBus(h.repo)
	bus.Register(artifactNotifier{done})
	h.runner.SetEventBus(bus)
	return &artifactE2E{
		h:       h,
		server:  srv,
		baseURL: srv.URL,
		client: &http.Client{
			Timeout:       time.Minute,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
		token:             token,
		session:           session,
		csrf:              csrf,
		project:           seedProject(t, h.repo),
		environment:       seedEnv(t, h.repo),
		done:              done,
		completionTimeout: 30 * time.Second,
	}
}

func (f *artifactE2E) api(
	t *testing.T,
	method, path string,
	body any,
	want int,
) []byte {
	t.Helper()
	var input io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		input = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(
		t.Context(),
		method,
		f.baseURL+path,
		input,
	)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Content-Type", "application/json")
	response, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	result := f.readResponse(t, response)
	if response.StatusCode != want {
		t.Fatalf(
			"%s %s: status=%d want=%d body=%s",
			method,
			path,
			response.StatusCode,
			want,
			f.failurePayload(result),
		)
	}
	if want == http.StatusForbidden &&
		(!strings.HasPrefix(response.Header.Get("Content-Type"),
			"application/json") || !json.Valid(result)) {
		t.Fatalf("%s %s: invalid 403 JSON: %s",
			method, path, f.failurePayload(result))
	}
	return result
}

func (f *artifactE2E) web(
	t *testing.T,
	method, path string,
	form url.Values,
	want int,
	configure ...func(*http.Request),
) string {
	t.Helper()
	if form == nil {
		form = url.Values{}
	}
	form.Set("csrf_token", f.csrf)
	req, err := http.NewRequestWithContext(
		t.Context(),
		method,
		f.baseURL+path,
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "session", Value: f.session})
	req.Header.Set("X-CSRF-Token", f.csrf)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, option := range configure {
		option(req)
	}
	response, err := f.client.Do(req)
	if err != nil {
		if f.omitFailurePayloads {
			t.Fatalf("browser fixture %s request failed (%T)", method, err)
		}
		t.Fatal(err)
	}
	defer response.Body.Close()
	result := f.readResponse(t, response)
	if response.StatusCode != want {
		t.Fatalf(
			"web %s %s: status=%d body=%s",
			method,
			path,
			response.StatusCode,
			f.failurePayload(result),
		)
	}
	return string(result)
}

func (f *artifactE2E) readResponse(
	t *testing.T,
	response *http.Response,
) []byte {
	t.Helper()
	body := response.Body
	if f.omitFailurePayloads {
		body = http.MaxBytesReader(nil, body, 1<<20)
	}
	result, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func (f *artifactE2E) failurePayload(result []byte) string {
	if f.omitFailurePayloads {
		return "[omitted]"
	}
	return string(result)
}

func (f *artifactE2E) cleanupFailure(ctx context.Context, id int64) error {
	failure := fmt.Errorf("deployment %d: cleanup_unconfirmed", id)
	if f.omitFailurePayloads {
		return failure
	}
	// Report only the operation. Runtime output can contain secrets.
	logs, err := f.h.repo.Queries.ListDeploymentLogsByDeployment(ctx, id)
	if err != nil {
		return failure
	}
	for _, log := range logs {
		for _, op := range []string{
			"create staging volume", "start staging keeper",
			"remove staging keeper", "remove staging volume",
		} {
			if strings.Contains(log.Line, ": "+op) {
				return fmt.Errorf("%w (%s)", failure, op)
			}
		}
	}
	return failure
}

func (f *artifactE2E) completionEvent(
	ctx context.Context,
	id int64,
) (events.Event, error) {
	check := time.NewTicker(time.Second)
	defer check.Stop()
	for {
		select {
		case event := <-f.done:
			if event.DeploymentID == id {
				return event, nil
			}
		case <-check.C:
			// Unconfirmed cleanup ends the run without a completion event.
			if f.h.runner.Broker().DeploymentActive(id) {
				continue
			}
			d, err := f.h.repo.Queries.GetDeployment(ctx, id)
			if err == nil && d.Status == "cleanup_unconfirmed" {
				return events.Event{}, f.cleanupFailure(ctx, id)
			}
		case <-ctx.Done():
			return events.Event{}, ctx.Err()
		}
	}
}

func (f *artifactE2E) completion(t *testing.T, id int64, want events.Type) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), f.completionTimeout)
	defer cancel()
	event, err := f.completionEvent(ctx, id)
	if err != nil {
		if ctx.Err() == nil {
			t.Fatal(err)
		}
		statusCtx, cancelStatus := context.WithTimeout(t.Context(), time.Second)
		defer cancelStatus()
		d, readErr := f.h.repo.Queries.GetDeployment(statusCtx, id)
		if readErr == nil {
			t.Logf("deployment %d status at deadline: %s", id, d.Status)
		}
		t.Fatalf("deployment %d did not finish: %v", id, err)
	}
	if event.Type == want {
		return
	}
	if f.omitFailurePayloads {
		t.Fatalf("completion=%s, want=%s", event.Type, want)
	}
	logs, err := f.h.repo.Queries.ListDeploymentLogsByDeployment(
		t.Context(), id,
	)
	t.Logf("deployment logs (read error: %v): %+v", err, logs)
	t.Fatalf("completion=%s: %s", event.Type, event.Message)
}

func (f *artifactE2E) base() string { return fmt.Sprintf("/api/v1/projects/%d", f.project.ID) }
