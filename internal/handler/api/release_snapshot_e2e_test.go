//go:build e2e

package api_test

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/robfig/cron/v3"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/server"
	"durpdeploy/internal/testutil"
	"durpdeploy/internal/testutil/sqlitefixture"
)

type refreshEndpointFixture struct {
	repo    *repository.Repository
	server  *httptest.Server
	client  *http.Client
	token   string
	session string
	csrf    string
	project db.Project
}

func newRefreshEndpointFixture(
	t *testing.T,
	conn *sql.DB,
	upstream *httptest.Server,
) *refreshEndpointFixture {
	t.Helper()
	repo := repository.New(conn)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)
	repo.ArtifactClient = &artifact.Client{
		HTTP:    upstream.Client(),
		TempDir: t.TempDir(),
	}
	const agentID = "refresh-e2e-agent"
	if _, err := repo.DB.ExecContext(
		t.Context(),
		`INSERT INTO agents(id, name, endpoint)
VALUES(?, 'Refresh E2E', 'https://agent.example')`,
		agentID,
	); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"env-a", "env-b"} {
		if _, err := repo.Queries.AddAgentLabel(
			t.Context(),
			db.AddAgentLabelParams{AgentID: agentID, Label: label},
		); err != nil {
			t.Fatal(err)
		}
	}
	user := seedAPIUser(t, repo, "refresh-e2e@example.com", "admin")
	_, token := seedAPIToken(t, repo, user.ID)
	session, csrf, err := auth.NewSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Queries.CreateSession(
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
	broker := runner.NewLogBroker()
	rnr := runner.New(repo, broker)
	router := server.NewRouter(
		repo,
		rnr,
		cron.NewParser(cron.Minute|cron.Hour|cron.Dom|cron.Month|cron.Dow),
		handler.NewAuthHandler(repo),
	)
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	client := &http.Client{
		Timeout: time.Minute,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &refreshEndpointFixture{
		repo:    repo,
		server:  srv,
		client:  client,
		token:   token,
		session: session,
		csrf:    csrf,
		project: seedProject(t, repo),
	}
}

func (f *refreshEndpointFixture) apiJSON(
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
		f.server.URL+path,
		input,
	)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != want {
		t.Fatalf("%s %s: status=%d want=%d body=%s",
			method, path, resp.StatusCode, want, string(data))
	}
	return data
}

func (f *refreshEndpointFixture) webForm(
	t *testing.T,
	method, path string,
	form url.Values,
	want int,
) []byte {
	t.Helper()
	if form == nil {
		form = url.Values{}
	}
	form.Set("csrf_token", f.csrf)
	req, err := http.NewRequestWithContext(
		t.Context(),
		method,
		f.server.URL+path,
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "session", Value: f.session})
	req.Header.Set("X-CSRF-Token", f.csrf)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != want {
		t.Fatalf("web %s %s: status=%d want=%d body=%s",
			method, path, resp.StatusCode, want, string(data))
	}
	return data
}

func refreshTestZIP(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	entry, err := zw.Create("app.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte("package")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type apiStepResponse struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	SortOrder int64  `json:"sort_order"`
}

func TestRefreshReleasePreflightSkipsArtifactFetchE2E(t *testing.T) {
	var requests atomic.Int64
	var failUpstream atomic.Bool
	payload := refreshTestZIP(t)
	upstream := testutil.PrivateHTTPSServer(t,
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if failUpstream.Load() {
				requests.Add(1)
				http.Error(w, "upstream failure", http.StatusBadGateway)
				return
			}
			_, _ = w.Write(payload)
		}),
	)
	t.Cleanup(upstream.Close)

	f := newRefreshEndpointFixture(t, newAPITestDatabase(t), upstream)
	base := fmt.Sprintf("/api/v1/projects/%d", f.project.ID)

	var step apiStepResponse
	rawStep := f.apiJSON(t, "POST", base+"/steps", map[string]any{
		"name":             "deploy",
		"script_body":      "echo v1",
		"interpreter":      "bash",
		"execution_target": "agent",
		"agent_selectors":  []string{"env-a"},
	}, http.StatusCreated)
	if err := json.Unmarshal(rawStep, &step); err != nil {
		t.Fatal(err)
	}

	f.apiJSON(t, "PUT", base+"/package-repository", map[string]any{
		"url_template": upstream.URL + "/{version}.zip",
		"auth_type":    "noauth",
	}, http.StatusOK)

	var release db.Release
	rawRel := f.apiJSON(t, "POST", base+"/releases", map[string]any{
		"version": "1.0.0",
	}, http.StatusCreated)
	if err := json.Unmarshal(rawRel, &release); err != nil {
		t.Fatal(err)
	}

	failUpstream.Store(true)
	tooManyRetries := f.repo.ResourceLimits().Execution.MaxRetries + 1
	if _, err := f.repo.DB.ExecContext(
		t.Context(),
		"UPDATE steps SET max_retries = ? WHERE id = ?",
		tooManyRetries,
		step.ID,
	); err != nil {
		t.Fatal(err)
	}

	relPath := fmt.Sprintf("/projects/%d/releases/%d/refresh",
		f.project.ID, release.ID)
	f.apiJSON(t, "POST", "/api/v1"+relPath, nil,
		http.StatusUnprocessableEntity)
	f.webForm(t, "POST", relPath, url.Values{},
		http.StatusUnprocessableEntity)
	if got := requests.Load(); got != 0 {
		t.Fatalf("upstream artifact requests=%d, want 0", got)
	}
}

func TestRefreshReleaseConcurrentEditDuringFetchE2E(t *testing.T) {
	inFetch := make(chan struct{})
	releaseFetch := make(chan struct{})
	unblockFetch := sync.OnceFunc(func() { close(releaseFetch) })
	defer unblockFetch()
	var gateActive atomic.Bool
	payload := refreshTestZIP(t)
	upstream := testutil.PrivateHTTPSServer(t,
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if gateActive.Load() {
				close(inFetch)
				<-releaseFetch
			}
			_, _ = w.Write(payload)
		}),
	)
	t.Cleanup(upstream.Close)

	f := newRefreshEndpointFixture(t, newAPITestDatabase(t), upstream)
	base := fmt.Sprintf("/api/v1/projects/%d", f.project.ID)

	var step apiStepResponse
	rawStep := f.apiJSON(t, "POST", base+"/steps", map[string]any{
		"name":             "deploy",
		"script_body":      "echo v1",
		"interpreter":      "bash",
		"execution_target": "agent",
		"agent_selectors":  []string{"env-a"},
	}, http.StatusCreated)
	if err := json.Unmarshal(rawStep, &step); err != nil {
		t.Fatal(err)
	}
	var variable struct {
		ID int64 `json:"id"`
	}
	rawVar := f.apiJSON(t, "POST", base+"/variables", map[string]any{
		"name":  "APP_VER",
		"value": "v1",
	}, http.StatusCreated)
	if err := json.Unmarshal(rawVar, &variable); err != nil {
		t.Fatal(err)
	}
	f.apiJSON(t, "PUT", base+"/package-repository", map[string]any{
		"url_template": upstream.URL + "/{version}.zip",
		"auth_type":    "noauth",
	}, http.StatusOK)

	var release db.Release
	rawRel := f.apiJSON(t, "POST", base+"/releases", map[string]any{
		"version": "1.0.0",
	}, http.StatusCreated)
	if err := json.Unmarshal(rawRel, &release); err != nil {
		t.Fatal(err)
	}

	gateActive.Store(true)
	type callResult struct {
		body []byte
		err  error
		code int
	}
	done := make(chan callResult, 1)
	go func() {
		req, err := http.NewRequestWithContext(
			t.Context(),
			"POST",
			f.server.URL+fmt.Sprintf(
				"%s/releases/%d/refresh",
				base,
				release.ID,
			),
			nil,
		)
		if err != nil {
			done <- callResult{err: err}
			return
		}
		req.Header.Set("Authorization", "Bearer "+f.token)
		resp, err := f.client.Do(req)
		if err != nil {
			done <- callResult{err: err}
			return
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		done <- callResult{body: data, code: resp.StatusCode, err: err}
	}()

	select {
	case <-inFetch:
	case res := <-done:
		t.Fatalf("refresh finished before fetch: code=%d err=%v body=%s",
			res.code, res.err, string(res.body))
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not reach artifact fetch")
	}

	f.apiJSON(t, "PUT", fmt.Sprintf("%s/steps/%d", base, step.ID),
		map[string]any{
			"name":             step.Name,
			"script_body":      "echo v2",
			"sort_order":       step.SortOrder,
			"interpreter":      "bash",
			"execution_target": "agent",
			"agent_selectors":  []string{"env-b"},
		}, http.StatusOK)
	f.apiJSON(t, "PUT", fmt.Sprintf("%s/variables/%d", base, variable.ID),
		map[string]any{
			"name":  "APP_VER",
			"value": "v2",
		}, http.StatusOK)

	unblockFetch()
	res := <-done
	if res.err != nil {
		t.Fatalf("refresh request err=%v", res.err)
	}
	if res.code != http.StatusOK {
		t.Fatalf("refresh status=%d body=%s", res.code, string(res.body))
	}
	var updated db.Release
	if err := json.Unmarshal(res.body, &updated); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(updated.StepsJson, "echo v2") ||
		!strings.Contains(updated.StepsJson, "env-b") {
		t.Fatalf("steps_json=%q, want echo v2 and env-b", updated.StepsJson)
	}
	vars, err := f.repo.ListReleaseVariablesByRelease(t.Context(), release.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(vars) != 1 || vars[0].Value.String != "v2" {
		t.Fatalf("release variables=%+v, want APP_VER=v2", vars)
	}
}

func TestRefreshReleaseConcurrentRepoAttachmentConflictE2E(t *testing.T) {
	ctx := t.Context()
	dsn := sqlitefixture.DSN(
		t,
		filepath.Join(t.TempDir(), "refresh-repo-race-e2e.db"),
		sqlitefixture.WebPragmas,
	)
	baseDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = baseDB.Close() })

	var onBeforeLock atomic.Pointer[func()]
	conn := sql.OpenDB(lockHookConnector{
		upstream: baseDB.Driver(),
		dsn:      dsn,
		hook:     &onBeforeLock,
	})
	t.Cleanup(func() { _ = conn.Close() })

	writerDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writerDB.Close() })
	writerRepo := repository.New(writerDB)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	writerRepo.SetSecretBox(box)

	payload := refreshTestZIP(t)
	upstream := testutil.PrivateHTTPSServer(t,
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(payload)
		}),
	)
	t.Cleanup(upstream.Close)

	f := newRefreshEndpointFixture(t, conn, upstream)
	base := fmt.Sprintf("/api/v1/projects/%d", f.project.ID)

	var step apiStepResponse
	rawStep := f.apiJSON(t, "POST", base+"/steps", map[string]any{
		"name":             "deploy",
		"script_body":      "echo v1",
		"interpreter":      "bash",
		"execution_target": "agent",
		"agent_selectors":  []string{"env-a"},
	}, http.StatusCreated)
	if err := json.Unmarshal(rawStep, &step); err != nil {
		t.Fatal(err)
	}
	f.apiJSON(t, "PUT", base+"/package-repository", map[string]any{
		"url_template": upstream.URL + "/{version}.zip",
		"auth_type":    "noauth",
	}, http.StatusOK)

	var release db.Release
	rawRel := f.apiJSON(t, "POST", base+"/releases", map[string]any{
		"version": "1.0.0",
	}, http.StatusCreated)
	if err := json.Unmarshal(rawRel, &release); err != nil {
		t.Fatal(err)
	}
	relPath := fmt.Sprintf("/projects/%d/releases/%d/refresh",
		f.project.ID, release.ID)
	// Populate the release pin, then detach so refresh resolution sees nil.
	f.apiJSON(t, "POST", "/api/v1"+relPath, nil, http.StatusOK)
	oldPin, err := writerRepo.Queries.GetReleaseArtifact(ctx, release.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.apiJSON(t, "DELETE", base+"/package-repository", nil,
		http.StatusNoContent)

	var (
		attachOnce sync.Once
		attachErr  error
	)
	hookFn := func() {
		attachOnce.Do(func() {
			_, err := writerRepo.SaveProjectPackageRepository(
				ctx,
				f.project.ID,
				artifact.Repository{
					URLTemplate: upstream.URL + "/new-{version}.zip",
					AuthType:    "noauth",
				},
			)
			if err != nil {
				attachErr = err
				return
			}
			_, attachErr = writerRepo.Queries.UpdateStep(
				ctx,
				db.UpdateStepParams{
					ID:          step.ID,
					Name:        step.Name,
					ScriptBody:  "echo v2",
					SortOrder:   step.SortOrder,
					Interpreter: "bash",
				},
			)
		})
	}
	onBeforeLock.Store(&hookFn)

	f.apiJSON(t, "POST", "/api/v1"+relPath, nil, http.StatusConflict)
	if attachErr != nil {
		t.Fatalf("concurrent attach err=%v", attachErr)
	}
	after, err := writerRepo.Queries.GetDeploymentRelease(ctx, release.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(after.StepsJson, "echo v1") ||
		strings.Contains(after.StepsJson, "echo v2") {
		t.Fatalf("steps_json=%q, want preserved echo v1", after.StepsJson)
	}
	pinAfter, err := writerRepo.Queries.GetReleaseArtifact(ctx, release.ID)
	if err != nil {
		t.Fatalf("old artifact pin lost: %v", err)
	}
	if pinAfter != oldPin {
		t.Fatalf("artifact pin changed: got %+v, want %+v", pinAfter, oldPin)
	}

	// Repeat against the web refresh endpoint as well.
	f.apiJSON(t, "DELETE", base+"/package-repository", nil,
		http.StatusNoContent)
	var webOnce sync.Once
	var webAttachErr error
	webHookFn := func() {
		webOnce.Do(func() {
			_, webAttachErr = writerRepo.SaveProjectPackageRepository(
				ctx,
				f.project.ID,
				artifact.Repository{
					URLTemplate: upstream.URL + "/web-{version}.zip",
					AuthType:    "noauth",
				},
			)
		})
	}
	onBeforeLock.Store(&webHookFn)
	f.webForm(t, "POST", relPath, url.Values{}, http.StatusConflict)
	if webAttachErr != nil {
		t.Fatalf("concurrent web attach err=%v", webAttachErr)
	}
	pinAfterWeb, err := writerRepo.Queries.GetReleaseArtifact(ctx, release.ID)
	if err != nil || pinAfterWeb != oldPin {
		t.Fatalf("old pin changed after web conflict: %+v (%v)",
			pinAfterWeb, err)
	}
}

type lockHookConnector struct {
	upstream driver.Driver
	dsn      string
	hook     *atomic.Pointer[func()]
}

func (c lockHookConnector) Driver() driver.Driver { return c.upstream }

func (c lockHookConnector) Connect(ctx context.Context) (driver.Conn, error) {
	var (
		conn driver.Conn
		err  error
	)
	if upstream, ok := c.upstream.(driver.DriverContext); ok {
		connector, openErr := upstream.OpenConnector(c.dsn)
		if openErr != nil {
			return nil, openErr
		}
		conn, err = connector.Connect(ctx)
	} else {
		conn, err = c.upstream.Open(c.dsn)
	}
	if err != nil {
		return nil, err
	}
	return &lockHookConn{Conn: conn, hook: c.hook}, nil
}

type lockHookConn struct {
	driver.Conn
	hook *atomic.Pointer[func()]
}

func (c *lockHookConn) BeginTx(
	ctx context.Context,
	opts driver.TxOptions,
) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

func (c *lockHookConn) CheckNamedValue(value *driver.NamedValue) error {
	if checker, ok := c.Conn.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(value)
	}
	return driver.ErrSkip
}

func (c *lockHookConn) ResetSession(ctx context.Context) error {
	if reset, ok := c.Conn.(driver.SessionResetter); ok {
		return reset.ResetSession(ctx)
	}
	return nil
}

func (c *lockHookConn) ExecContext(
	ctx context.Context,
	query string,
	args []driver.NamedValue,
) (driver.Result, error) {
	if strings.Contains(query, "-- name: LockProject :execrows") {
		if fn := c.hook.Load(); fn != nil {
			(*fn)()
		}
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *lockHookConn) QueryContext(
	ctx context.Context,
	query string,
	args []driver.NamedValue,
) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}
