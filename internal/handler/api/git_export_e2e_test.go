package api_test

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/testutil/gitfixture"
)

func TestGitStepExportAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	const endpoint = "/steps/git-export"
	const secret = "git-export-secret-sentinel"
	f.expect(t, "POST", "/variables", map[string]any{
		"name": "TOKEN", "value": secret, "secret": true,
	}, 201, nil)
	f.expect(t, "POST", "/steps", map[string]any{
		"name": "Deploy", "interpreter": "bash", "script_body": "echo Deploy\n",
		"container_image": gitStepsImage, "variable_names": []string{"TOKEN"},
	}, 201, nil)
	f.expect(t, "POST", "/steps", map[string]any{
		"name": "Configure", "kind": "ansible",
		"container_image": gitStepsImage, "network_mode": "none",
		"ansible": map[string]string{
			"connection": "local",
			"playbook":   "- hosts: all\n  tasks: []\n",
			"inventory":  "all:\n  hosts:\n    localhost:\n",
		},
	}, 201, nil)

	denied := f
	user := seedAPIUser(t, h.repo, "git-export-viewer@example.com", "viewer")
	_, denied.token = seedAPIToken(t, h.repo, user.ID)
	denied.expect(t, "GET", endpoint, nil, 403, nil)
	denied.token = ""
	denied.expect(t, "GET", endpoint, nil, 401, nil)

	response := f.request(t, "GET", endpoint, nil)
	if response.Code != http.StatusOK ||
		response.Header().Get("Content-Type") != "application/zip" ||
		response.Header().Get("X-Content-Type-Options") != "nosniff" ||
		response.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(response.Header().Get("Content-Disposition"),
			"durpdeploy-steps.zip") {
		t.Fatalf("export response: %d %v", response.Code, response.Header())
	}
	archive := exportedGitFiles(t, response.Body.Bytes())
	manifest := archive[".durpdeploy/steps.yaml"]
	if len(archive) != 4 || !strings.Contains(manifest, "TOKEN") ||
		strings.Contains(manifest, "script_body") ||
		strings.Contains(manifest, "sort_order") {
		t.Fatalf("unexpected export manifest: %s", manifest)
	}
	for _, body := range archive {
		if strings.Contains(body, secret) {
			t.Fatal("export leaked a variable value")
		}
	}
	exportedSHA := remote.Commit(t, archive)
	remote.Branch(t, "exported")
	f.expect(t, "PUT", "/steps/git-source", gitsteps.Source{
		RepositoryURL: remote.URL, Branch: "exported",
	}, 204, nil)
	preview := f.awaitPreview(t, exportedSHA)
	if preview.Confirm || len(preview.Changes) != 0 {
		t.Fatalf("exported branch changed project steps: %+v", preview)
	}
	var applied gitStepsOutput
	f.expect(t, "POST", "/steps/git-import",
		gitStepsInput{Preview: preview.Preview}, 200, &applied)
	f.expect(t, "POST", "/releases", map[string]string{
		"version": "exported", "steps_revision": applied.Revision,
		"repository_url": remote.URL, "commit_sha": exportedSHA,
	}, 201, nil)
}

type roleCheckedTransport struct {
	base                 http.RoundTripper
	readUser, readPass   string
	writeUser, writePass string
}

func (t roleCheckedTransport) RoundTrip(
	r *http.Request,
) (*http.Response, error) {
	isWrite := strings.Contains(r.URL.RawQuery, "git-receive-pack") ||
		strings.HasSuffix(r.URL.Path, "/git-receive-pack")
	user, pass, ok := r.BasicAuth()
	if isWrite {
		if !ok || user != t.writeUser || pass != t.writePass {
			return &http.Response{
				StatusCode: http.StatusForbidden,
				Body:       http.NoBody,
				Header:     make(http.Header),
			}, nil
		}
	} else {
		validRead := ok && user == t.readUser && pass == t.readPass
		validWrite := ok && user == t.writeUser && pass == t.writePass
		if !validRead && !validWrite {
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Body:       http.NoBody,
				Header:     make(http.Header),
			}, nil
		}
	}
	clone := r.Clone(r.Context())
	clone.Header.Del("Authorization")
	return t.base.RoundTrip(clone)
}

func TestGitStepExportPushAPIE2E(t *testing.T) {
	remote := gitfixture.Start(t)
	f, h := setupGitStepsAPI(t, remote, true)
	const pushEndpoint = "/steps/git-export/push"
	remoteURL, err := url.Parse(remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	wantMR := "https://" + remoteURL.Host + "/team/deploy/-/merge_requests/19"
	remote.EnableMergeRequestPushOptions(t, wantMR)
	remote.Commit(t, map[string]string{"README.md": "repo\n"})

	const readUser, readPass = "ro-bot", "read-only-token"
	const writeUser, writePass = "rw-bot", "one-time-write-token"
	h.repo.ArtifactClient.HTTP.Transport = roleCheckedTransport{
		base:      remote.Transport,
		readUser:  readUser,
		readPass:  readPass,
		writeUser: writeUser,
		writePass: writePass,
	}

	f.expect(t, "POST", "/steps", map[string]any{
		"name": "Deploy", "interpreter": "bash",
		"script_body": "echo pushed\n", "container_image": gitStepsImage,
	}, 201, nil)

	// Requires a configured Git source first.
	f.expect(t, "POST", pushEndpoint, map[string]any{}, 404, nil)

	// Configure source with read-only credentials.
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
		"username":       readUser,
		"password":       readPass,
	}, 204, nil)

	// Non-admin roles must be rejected.
	for _, role := range []string{"viewer", "deployer", "maintainer"} {
		denied := f
		user := seedAPIUser(t, h.repo, "push-"+role+"@example.com", role)
		_, denied.token = seedAPIToken(t, h.repo, user.ID)
		denied.expect(t, "POST", pushEndpoint, map[string]any{}, 403, nil)
	}

	// Validation failures return 400 Bad Request without leaking credentials.
	for _, invalid := range []map[string]any{
		{"branch": "-x"},
		{"branch": "bad..name"},
		{"commit_message": strings.Repeat("a", 600)},
		{"username": "only-user"},
		{"password": "only-password"},
	} {
		f.expect(t, "POST", pushEndpoint, invalid, 400, nil)
	}

	// Reusing the read-only saved credential fails on git-receive-pack (502).
	f.expect(t, "POST", pushEndpoint, map[string]any{
		"branch": "durpdeploy/ro-blocked",
	}, 502, nil)

	// Explicit create_merge_request=false pushes branch with skipped MR status.
	var skipped gitsteps.PushResult
	f.expect(t, "POST", pushEndpoint, map[string]any{
		"branch":               "durpdeploy/export-no-mr",
		"create_merge_request": false,
		"username":             writeUser,
		"password":             writePass,
	}, 201, &skipped)
	if skipped.MergeRequestStatus != "skipped" ||
		skipped.MergeRequestURL != "" {
		t.Fatalf("expected skipped MR status, got %+v", skipped)
	}

	// Providing one-time write credentials succeeds and auto-requests MR.
	var pushed gitsteps.PushResult
	f.expect(t, "POST", pushEndpoint, map[string]any{
		"branch":               "durpdeploy/export-one-time",
		"commit_message":       "Export steps via API",
		"create_merge_request": true,
		"merge_request_title":  "Export DurpDeploy steps",
		"username":             writeUser,
		"password":             writePass,
	}, 201, &pushed)
	if pushed.Branch != "durpdeploy/export-one-time" ||
		pushed.BaseBranch != "main" ||
		pushed.CommitSHA == "" ||
		pushed.MergeRequestStatus != "created" ||
		pushed.MergeRequestURL != wantMR {
		t.Fatalf("unexpected push result: %+v", pushed)
	}

	// Saved read-only credential must remain unchanged (one-time not saved).
	f.expect(t, "POST", pushEndpoint, map[string]any{
		"branch": "durpdeploy/verify-not-persisted",
	}, 502, nil)
	row, err := h.repo.Queries.GetProjectGitSteps(t.Context(), f.projectID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(row.SourceJson, writePass) {
		t.Fatal("one-time push password leaked into stored source_json")
	}

	// Re-pushing the same branch fails with 409 Conflict.
	f.expect(t, "POST", pushEndpoint, map[string]any{
		"branch":   pushed.Branch,
		"username": writeUser,
		"password": writePass,
	}, 409, nil)

	// Polling the pushed branch yields zero step changes.
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         pushed.Branch,
	}, 204, nil)
	preview := f.awaitPreview(t, pushed.CommitSHA)
	if preview.Confirm || len(preview.Changes) != 0 {
		t.Fatalf("pushed branch changed project steps: %+v", preview)
	}
	// Pushing identical steps against the matching branch returns 409.
	f.expect(t, "POST", pushEndpoint, map[string]any{
		"branch":   "durpdeploy/export-noop",
		"username": writeUser,
		"password": writePass,
	}, 409, nil)
	// Pushing against a missing base branch returns 409.
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "nonexistent-base",
	}, 204, nil)
	f.expect(t, "POST", pushEndpoint, map[string]any{
		"branch":   "durpdeploy/export-missing-base",
		"username": writeUser,
		"password": writePass,
	}, 409, nil)
	// Audit log recorded export_git_steps_push for the two successful pushes.
	var auditCount int
	if err := h.repo.DB.QueryRowContext(
		t.Context(),
		"SELECT COUNT(*) FROM audit_log WHERE action = 'export_git_steps_push'",
	).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 2 {
		t.Fatalf("export_git_steps_push audit count = %d, want 2", auditCount)
	}
	raw, err := json.Marshal(pushed)
	if err != nil || strings.Contains(string(raw), writePass) {
		t.Fatal("push response leaked one-time credential")
	}
}

func TestGitStepWebPushAndCheckEdgesE2E(t *testing.T) {
	remote := gitfixture.Start(t)
	f, h := setupGitStepsAPI(t, remote, true)
	remoteURL, err := url.Parse(remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	wantMR := "https://" + remoteURL.Host + "/team/deploy/-/merge_requests/55"
	remote.EnableMergeRequestPushOptions(t, wantMR)
	remote.Commit(t, map[string]string{"README.md": "hello\n"})
	f.expect(t, "POST", "/steps", map[string]any{
		"name": "Deploy", "interpreter": "bash",
		"script_body": "echo web\n", "container_image": gitStepsImage,
	}, 201, nil)

	newSession := func(email, role string) (string, string) {
		user := seedAPIUser(t, h.repo, email, role)
		sid, csrf := rand.Text(), rand.Text()
		_, err := h.repo.Queries.CreateSession(
			t.Context(),
			db.CreateSessionParams{
				ID: sid, UserID: user.ID, CsrfToken: csrf,
				ExpiresAt: time.Now().Add(time.Hour).Unix(),
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		return sid, csrf
	}
	postWeb := func(
		sid, csrf, endpoint string, htmx bool, values url.Values,
	) *httptest.ResponseRecorder {
		if values == nil {
			values = url.Values{}
		}
		values.Set("csrf_token", csrf)
		req := httptest.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			fmt.Sprintf("/projects/%d%s", f.projectID, endpoint),
			strings.NewReader(values.Encode()),
		)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: "session", Value: sid})
		if htmx {
			req.Header.Set("HX-Request", "true")
		}
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		return rec
	}

	adminSID, adminCSRF := newSession("web-admin@example.com", "admin")
	// Disconnected source returns 409 with clean message (no sql.ErrNoRows).
	for _, endpoint := range []string{"/steps/git-check", "/steps/git-export/push"} {
		for _, htmx := range []bool{false, true} {
			rec := postWeb(adminSID, adminCSRF, endpoint, htmx, nil)
			body := rec.Body.String()
			if rec.Code != http.StatusConflict ||
				!strings.Contains(body, "Git source not configured.") ||
				strings.Contains(body, "sql:") {
				t.Fatalf("%s htmx=%v: %d %s", endpoint, htmx, rec.Code, body)
			}
			if htmx && rec.Header().Get("HX-Retarget") != "#git-steps" {
				t.Fatalf("%s htmx missing HX-Retarget", endpoint)
			}
		}
	}

	// Configure Git source, then check non-admin gating and push edge cases.
	f.expect(t, "PUT", "/steps/git-source", gitsteps.Source{
		RepositoryURL: remote.URL, Branch: "main",
	}, 204, nil)
	viewerSID, viewerCSRF := newSession("web-viewer@example.com", "viewer")
	rec := postWeb(viewerSID, viewerCSRF, "/steps/git-export/push", false, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer non-HTMX push = %d, want 403", rec.Code)
	}
	rec = postWeb(viewerSID, viewerCSRF, "/steps/git-export/push", true, nil)
	if rec.Code != http.StatusOK ||
		!strings.Contains(rec.Header().Get("HX-Trigger"), "makeToast") {
		t.Fatalf("viewer HTMX push = %d %v", rec.Code, rec.Header())
	}

	// Invalid branch with one-time password must return 422 without leaking it.
	const secretPass = "never-leak-this-web-password"
	rec = postWeb(
		adminSID,
		adminCSRF,
		"/steps/git-export/push",
		true,
		url.Values{
			"branch":   {"-bad"},
			"username": {"writer"},
			"password": {secretPass},
		},
	)
	if rec.Code != http.StatusUnprocessableEntity ||
		rec.Header().Get("HX-Retarget") != "#git-steps" ||
		strings.Contains(rec.Body.String(), secretPass) {
		t.Fatalf("invalid web push = %d %s", rec.Code, rec.Body.String())
	}

	// Non-HTMX push succeeds with 200 result page and MR URL.
	rec = postWeb(
		adminSID,
		adminCSRF,
		"/steps/git-export/push",
		false,
		url.Values{
			"branch":               {"durpdeploy/web-non-htmx"},
			"create_merge_request": {"true"},
		},
	)
	if rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "durpdeploy/web-non-htmx") ||
		!strings.Contains(rec.Body.String(), wantMR) {
		t.Fatalf("non-HTMX web push = %d %s", rec.Code, rec.Body.String())
	}
	// Duplicate branch returns 409 Conflict.
	rec = postWeb(
		adminSID,
		adminCSRF,
		"/steps/git-export/push",
		true,
		url.Values{
			"branch": {"durpdeploy/web-non-htmx"},
		},
	)
	if rec.Code != http.StatusConflict ||
		rec.Header().Get("HX-Retarget") != "#git-steps" {
		t.Fatalf("duplicate web push = %d %s", rec.Code, rec.Body.String())
	}

	// Verify auto-refresh attributes on #git-status-panel: omitted when closed
	// or after the immediate initial check settles, re-enabled when a manual
	// check is queued, and active while waiting for the first check.
	getEdit := func(query string) string {
		req := httptest.NewRequestWithContext(
			t.Context(),
			http.MethodGet,
			fmt.Sprintf("/projects/%d/edit%s", f.projectID, query),
			nil,
		)
		req.AddCookie(&http.Cookie{Name: "session", Value: adminSID})
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET edit%s = %d", query, rec.Code)
		}
		return rec.Body.String()
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		var status struct {
			CheckedAt int64 `json:"checked_at"`
		}
		f.expect(t, "GET", "/steps/git-source", nil, 200, &status)
		if status.CheckedAt > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for immediate Git check")
		}
		time.Sleep(25 * time.Millisecond)
	}
	if closed := getEdit(""); strings.Contains(
		closed,
		`hx-trigger="every 2s"`,
	) {
		t.Fatalf("closed Git section should not auto-poll: %s", closed)
	}
	if idle := getEdit("?section=git"); strings.Contains(
		idle,
		`hx-trigger="every 2s"`,
	) {
		t.Fatalf("idle Git panel should stop auto-polling: %s", idle)
	}
	queuedRec := postWeb(adminSID, adminCSRF, "/steps/git-check", true, nil)
	if queuedRec.Code != http.StatusOK ||
		!strings.Contains(queuedRec.Body.String(), `hx-trigger="every 2s"`) ||
		!strings.Contains(
			queuedRec.Body.String(),
			`hx-select="#git-status-panel"`,
		) ||
		!strings.Contains(
			queuedRec.Body.String(),
			"Git check queued. Status refreshes automatically.",
		) {
		t.Fatalf(
			"queued check missing auto-poll attrs: %d %s",
			queuedRec.Code,
			queuedRec.Body.String(),
		)
	}
	if err := h.repo.Queries.ReplaceProjectGitSourceCredential(
		t.Context(),
		db.ReplaceProjectGitSourceCredentialParams{
			ProjectID:  f.projectID,
			Generation: "pending-first-check",
			SourceJson: fmt.Sprintf(
				`{"repository_url":%q,"branch":"main","folder":".durpdeploy"}`,
				remote.URL,
			),
			NextCheckAt: time.Now().Add(time.Hour).Unix(),
		},
	); err != nil {
		t.Fatal(err)
	}
	if closed := getEdit(""); strings.Contains(
		closed,
		`hx-trigger="every 2s"`,
	) {
		t.Fatalf("closed pending panel should not auto-poll: %s", closed)
	}
	if openPending := getEdit("?section=git"); !strings.Contains(
		openPending,
		`id="git-status-panel"`,
	) || !strings.Contains(openPending, `hx-trigger="every 2s"`) ||
		!strings.Contains(openPending, "Waiting for the first Git check.") {
		t.Fatalf("pending Git panel missing auto-poll attrs: %s", openPending)
	}
}

func exportedGitFiles(t *testing.T, data []byte) map[string]string {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string]string)
	for _, file := range reader.File {
		r, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(r)
		closeErr := r.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("read %s: %v %v", file.Name, err, closeErr)
		}
		files[file.Name] = string(body)
	}
	return files
}
