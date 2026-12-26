package api_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/server"
	"github.com/robfig/cron/v3"
	"golang.org/x/crypto/ssh"
)

type mr320APIFixture struct {
	h      *testHarness
	router http.Handler
	admin  db.User
	token  string
	proj   db.Project
}

func newMR320APIFixture(t *testing.T) mr320APIFixture {
	t.Helper()
	h := newHarness(t)
	rnr := runner.New(h.repo, runner.NewLogBroker())
	router := server.NewRouter(
		h.repo,
		rnr,
		cron.NewParser(cron.Minute|cron.Hour|cron.Dom|cron.Month|cron.Dow),
		nil,
	)
	ctx := t.Context()
	admin, err := h.repo.Queries.CreateUser(ctx, db.CreateUserParams{
		Email: "mr320-admin@example.com", PasswordHash: "x",
		Name: "Admin", Role: "admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, token := seedAPIToken(t, h.repo, admin.ID)
	proj, err := h.repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "mr320-proj",
	})
	if err != nil {
		t.Fatal(err)
	}
	return mr320APIFixture{
		h: h, router: router, admin: admin, token: token, proj: proj,
	}
}

func (f mr320APIFixture) req(
	method, path, body string,
) *httptest.ResponseRecorder {
	buf := bytes.NewBufferString(body)
	r := httptest.NewRequest(method, path, buf)
	r.Header.Set("Authorization", "Bearer "+f.token)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, r)
	return rec
}

func TestMR320APIMissingUpdatesReturn404(t *testing.T) {
	f := newMR320APIFixture(t)
	for _, tc := range []struct {
		name, method, path, body string
	}{
		{"lifecycle", http.MethodPost, "/api/v1/lifecycles/999/save",
			`{"name":"missing"}`},
		{"project", http.MethodPut, "/api/v1/projects/999",
			`{"name":"missing"}`},
		{"template", http.MethodPut, "/api/v1/templates/999",
			`{"name":"missing","script_body":"echo hi","container_image":"alpine:3.20"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.req(tc.method, tc.path, tc.body)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d body=%s, want 404", rec.Code, rec.Body)
			}
		})
	}
}

func TestMR320APIRolloutPaginationAndErrors(t *testing.T) {
	f := newMR320APIFixture(t)
	for _, q := range []string{
		"?limit=", "?limit=%ZZ", "?limit=abc", "?limit=-1",
		"?limit=0", "?limit=101",
		"?offset=", "?offset=%ZZ", "?offset=abc", "?offset=-1",
	} {
		rec := f.req(http.MethodGet, "/api/v1/projects/1/rollouts"+q, "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("query %s: status = %d body=%s, want 400",
				q, rec.Code, rec.Body)
		}
	}
	conflict := f.req(
		http.MethodPost,
		"/api/v1/projects/1/argocd/applications?environment_id=1",
		`{"environment_id":2}`,
	)
	if conflict.Code != http.StatusUnprocessableEntity {
		t.Fatalf("conflict status = %d body=%s, want 422",
			conflict.Code, conflict.Body)
	}
	badID := f.req(http.MethodGet, "/api/v1/projects/not-a-number/rollouts", "")
	if badID.Code != http.StatusBadRequest ||
		!strings.HasPrefix(
			badID.Header().Get("Content-Type"), "application/json",
		) {
		t.Fatalf("bad id status=%d ct=%q body=%s",
			badID.Code, badID.Header().Get("Content-Type"), badID.Body)
	}
}

// TestMR320WebRunbookAnsibleValidationViaRouter exercises the authenticated
// production web route (session + CSRF + middleware) for F-0225.
func TestMR320WebRunbookAnsibleValidationViaRouter(t *testing.T) {
	f := newMR320APIFixture(t)
	const sessionID = "mr320-web-session"
	const csrfToken = "mr320-csrf-token"
	if _, err := f.h.repo.Queries.CreateSession(
		t.Context(),
		db.CreateSessionParams{
			ID:        sessionID,
			UserID:    f.admin.ID,
			CsrfToken: csrfToken,
			ExpiresAt: time.Now().Add(time.Hour).Unix(),
		},
	); err != nil {
		t.Fatal(err)
	}
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	rawAnsible, err := json.Marshal(map[string]any{
		"connection":       "ssh",
		"ssh_key_variable": "MISSING_KEY",
		"known_hosts":      "h " + string(ssh.MarshalAuthorizedKey(key)),
		"playbook":         "- hosts: all\n  tasks: []\n",
		"inventory":        "all: {hosts: {h: {}}}\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{
		"name":             {"rb"},
		"step_name":        {"ans"},
		"step_kind":        {"ansible"},
		"step_script":      {""},
		"step_interpreter": {"bash"},
		"step_timeout":     {"60"},
		"step_retries":     {"0"},
		"step_target":      {"local"},
		"step_network":     {"bridge"},
		"step_selectors":   {""},
		"step_image":       {"alpine:3.20"},
		"step_ansible":     {string(rawAnsible)},
	}
	post := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(
			http.MethodPost,
			fmt.Sprintf("/projects/%d/runbooks", f.proj.ID),
			strings.NewReader(form.Encode()),
		)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("X-CSRF-Token", csrfToken)
		r.AddCookie(&http.Cookie{Name: "session", Value: sessionID})
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, r)
		return rec
	}
	missing := post()
	if missing.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(missing.Body.String(), "credential") {
		t.Fatalf("missing ref status=%d body=%q, want 422 credential error",
			missing.Code, missing.Body.String())
	}
	if _, err := f.h.repo.DB.ExecContext(
		t.Context(), `DROP TABLE variables`,
	); err != nil {
		t.Fatal(err)
	}
	broken := post()
	if broken.Code != http.StatusInternalServerError ||
		!strings.Contains(
			broken.Body.String(), "Internal server error",
		) ||
		strings.Contains(broken.Body.String(), "no such table") {
		t.Fatalf("lookup err status=%d body=%q, want generic 500",
			broken.Code, broken.Body.String())
	}
}

// TestMR320AssignedAgentRunbookCancelAPIE2E verifies F-0145 through the public
// API cancel endpoint before and after a remote claim starts.
func TestMR320AssignedAgentRunbookCancelAPIE2E(t *testing.T) {
	f := newMR320APIFixture(t)
	ctx := t.Context()
	env, err := f.h.repo.Queries.CreateEnvironment(
		ctx, db.CreateEnvironmentParams{Name: "rb-remote-env"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.Queries.CreateAgent(ctx, db.CreateAgentParams{
		ID: "rb-agent", Name: "RB Agent", Endpoint: "https://agent.invalid",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.DB.ExecContext(ctx, `
UPDATE agents SET status = 'active', certificate_pem = 'cert',
certificate_fingerprint = '`+strings.Repeat("a", 64)+`',
encrypted_identity = 'identity' WHERE id = 'rb-agent'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.DB.ExecContext(ctx, `
INSERT INTO agent_pairings(
	agent_id, pairing_code_hash, agent_public_identity, agent_pin,
	server_public_identity, server_pin, encrypted_identity, state,
	expires_at, paired_at
) VALUES ('rb-agent', X'`+strings.Repeat("01", 32)+`', 'pub',
	'`+strings.Repeat("a", 64)+`', 'spub',
	'`+strings.Repeat("b", 64)+`', 'enc', 'paired', 9999999999, 1)`); err != nil {
		t.Fatal(err)
	}
	createRec := f.req(
		http.MethodPost,
		fmt.Sprintf("/api/v1/projects/%d/runbooks", f.proj.ID),
		`{"name":"remote-rb","steps":[{"name":"s","script_body":"echo hi","execution_target":"agent"}]}`,
	)
	if createRec.Code != http.StatusCreated {
		t.Fatalf(
			"create runbook = %d %s",
			createRec.Code,
			createRec.Body.String(),
		)
	}
	var saved struct {
		Runbook db.Runbook `json:"runbook"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	version, err := f.h.repo.Queries.GetLatestRunbookVersion(
		ctx, saved.Runbook.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	seedCase := func(claimState, depStatus string) (db.RunbookExecution, int64) {
		rel, err := f.h.repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
			ProjectID: f.proj.ID,
			Version: fmt.Sprintf(
				"rb-%s-%d",
				claimState,
				time.Now().UnixNano(),
			),
			StepsJson: "[]",
		})
		if err != nil {
			t.Fatal(err)
		}
		dep, err := f.h.repo.Queries.CreateDeployment(
			ctx,
			db.CreateDeploymentParams{
				ReleaseID:     rel.ID,
				EnvironmentID: env.ID,
				Status:        depStatus,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.repo.DB.ExecContext(ctx, `
UPDATE deployments SET kind = 'runbook', assigned_agent_id = 'rb-agent' WHERE id = ?`, dep.ID,
		); err != nil {
			t.Fatal(err)
		}
		var startedAt, tokenHash, ciphertext, expiresAt, heartbeatAt any
		if claimState == "started" {
			now := time.Now().Unix()
			startedAt = now
			tokenHash = bytes.Repeat([]byte{2}, 32)
			ciphertext = "cipher"
			expiresAt = now + 60
			heartbeatAt = now
		}
		if _, err := f.h.repo.DB.ExecContext(ctx, `
INSERT INTO remote_deployment_claims(
	deployment_id, agent_id, state, claim_token_hash, ciphertext,
	claim_expires_at, last_heartbeat_at, started_at, updated_at
) VALUES (?, 'rb-agent', ?, ?, ?, ?, ?, ?, unixepoch())`,
			dep.ID, claimState, tokenHash, ciphertext,
			expiresAt, heartbeatAt, startedAt,
		); err != nil {
			t.Fatal(err)
		}
		exec, err := f.h.repo.Queries.CreateRunbookExecution(
			ctx,
			db.CreateRunbookExecutionParams{
				RunbookVersionID: version.ID,
				DeploymentID:     dep.ID,
				ActorUserID:      sql.NullInt64{Int64: f.admin.ID, Valid: true},
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		return exec, dep.ID
	}

	preExec, preDepID := seedCase("waiting", "pending")
	preRec := f.req(
		http.MethodPost,
		fmt.Sprintf(
			"/api/v1/projects/%d/runbook-executions/%d/cancel",
			f.proj.ID, preExec.ID,
		),
		"",
	)
	if preRec.Code != http.StatusOK ||
		!strings.Contains(preRec.Body.String(), `"status":"cancelled"`) {
		t.Fatalf("pre-start cancel = %d %s, want 200 cancelled",
			preRec.Code, preRec.Body.String())
	}
	preDep, err := f.h.repo.Queries.GetDeployment(ctx, preDepID)
	if err != nil || preDep.Status != "cancelled" {
		t.Fatalf(
			"pre-start deployment = %+v err=%v, want cancelled",
			preDep,
			err,
		)
	}

	runExec, runDepID := seedCase("started", "running")
	runRec := f.req(
		http.MethodPost,
		fmt.Sprintf(
			"/api/v1/projects/%d/runbook-executions/%d/cancel",
			f.proj.ID, runExec.ID,
		),
		"",
	)
	if runRec.Code != http.StatusOK ||
		!strings.Contains(
			runRec.Body.String(), `"status":"cancellation_requested"`,
		) {
		t.Fatalf("running cancel = %d %s, want 200 cancellation_requested",
			runRec.Code, runRec.Body.String())
	}
	var claimState string
	if err := f.h.repo.DB.QueryRowContext(
		ctx,
		"SELECT state FROM remote_deployment_claims WHERE deployment_id = ?",
		runDepID,
	).Scan(&claimState); err != nil || claimState != "cancel_requested" {
		t.Fatalf("running claim state = %q err=%v, want cancel_requested",
			claimState, err)
	}
}

// TestMR320APITimeoutOnlyEnvUpdatePreservesCheck verifies F-0196 through the
// public API PUT endpoint.
func TestMR320APITimeoutOnlyEnvUpdatePreservesCheck(t *testing.T) {
	f := newMR320APIFixture(t)
	ctx := t.Context()
	env, err := f.h.repo.Queries.CreateEnvironment(
		ctx, db.CreateEnvironmentParams{Name: "api-verify-env"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.UpdateEnvironment(
		ctx,
		db.UpdateEnvironmentParams{
			ID:                         env.ID,
			Name:                       env.Name,
			VerificationType:           "http",
			VerificationTarget:         "https://example.invalid/health",
			VerificationTimeoutSeconds: 15,
			ConfigureVerification:      1,
		},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.DB.ExecContext(ctx, `
CREATE TRIGGER reject_verification_field_rewrite
BEFORE UPDATE OF verification_type, verification_target ON environments
BEGIN SELECT RAISE(FAIL, 'verification fields must not be rewritten'); END`); err != nil {
		t.Fatal(err)
	}
	rec := f.req(
		http.MethodPut,
		fmt.Sprintf("/api/v1/environments/%d", env.ID),
		fmt.Sprintf(
			`{"name":%q,"verification_timeout_seconds":75}`,
			env.Name,
		),
	)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	stored, err := f.h.repo.GetEnvironment(ctx, env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.VerificationType != "http" ||
		stored.VerificationTarget != "https://example.invalid/health" ||
		stored.VerificationTimeoutSeconds != 75 {
		t.Fatalf("verification fields clobbered: %+v", stored)
	}
}
