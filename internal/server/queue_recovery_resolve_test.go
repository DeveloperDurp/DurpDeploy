package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/handler/api"
	"github.com/stretchr/testify/require"
)

func TestQueueRecoveryResolveAPIE2E(t *testing.T) {
	h := newAgentDeleteConflictHarness(t, "")
	require.NoError(t, h.repo.ReconcileDeploymentQueues(t.Context()))
	nextDep, err := h.repo.CreateDeployment(
		t.Context(),
		db.CreateDeploymentParams{
			ReleaseID: 1, EnvironmentID: 1, Status: "pending",
		},
	)
	require.NoError(t, err)
	require.Equal(t, "queued", nextDep.Deployment.Status)

	srv := httptest.NewServer(
		NewRouter(h.repo, h.runner, h.parser, h.authHandler),
	)
	t.Cleanup(srv.Close)

	postJSON := func(path, token, body string, want int) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			srv.URL+path,
			strings.NewReader(body),
		)
		require.NoError(t, err)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := srv.Client().Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { res.Body.Close() })
		require.Equal(t, want, res.StatusCode)
		return res
	}

	adminTok := agentTestToken("delete-admin")
	path := "/api/v1/admin/maintenance/deployments/1/resolve"

	// Auth checks.
	postJSON(
		path,
		"",
		`{"acknowledge_unconfirmed_cleanup":true,"reason":"x"}`,
		401,
	)
	seedAgentRouteUser(t, h, "deployer", "resolve-deployer")
	postJSON(
		path,
		agentTestToken("resolve-deployer"),
		`{"acknowledge_unconfirmed_cleanup":true,"reason":"x"}`,
		403,
	)

	// Input validation.
	postJSON(
		"/api/v1/admin/maintenance/deployments/bad/resolve",
		adminTok,
		`{"acknowledge_unconfirmed_cleanup":true,"reason":"x"}`,
		400,
	)
	postJSON(
		path,
		adminTok,
		`{"acknowledge_unconfirmed_cleanup":true,"reason":"x","extra":1}`,
		400,
	)
	postJSON(
		path,
		adminTok,
		`{"acknowledge_unconfirmed_cleanup":false,"reason":"x"}`,
		422,
	)
	postJSON(
		path,
		adminTok,
		`{"acknowledge_unconfirmed_cleanup":true,"reason":"   "}`,
		422,
	)
	postJSON(
		path,
		adminTok,
		`{"acknowledge_unconfirmed_cleanup":true,"reason":"line1\nline2"}`,
		422,
	)
	postJSON(
		"/api/v1/admin/maintenance/deployments/999/resolve",
		adminTok,
		`{"acknowledge_unconfirmed_cleanup":true,"reason":"missing"}`,
		404,
	)

	// Active agent/deployment -> 409.
	postJSON(
		path,
		adminTok,
		`{"acknowledge_unconfirmed_cleanup":true,"reason":"too early"}`,
		409,
	)

	// Revoke agent mid-run -> stuck queue -> reconcile still 409.
	_, err = h.repo.RevokeAgent(t.Context(), "agent-a")
	require.NoError(t, err)
	postJSON(
		"/api/v1/admin/maintenance/deployments/1/reconcile",
		adminTok,
		"{}",
		409,
	)

	var diag api.QueueMaintenanceResponse
	require.NoError(
		t,
		json.NewDecoder(postJSON("/api/v1/admin/maintenance", adminTok, "", 200).Body).
			Decode(&diag),
	)
	require.Len(t, diag.Slots, 1)
	require.True(t, diag.Slots[0].CanResolveOrphaned)

	// Audit failure rolls back.
	_, err = h.repo.DB.ExecContext(
		t.Context(),
		`CREATE TRIGGER reject_resolve_api_audit BEFORE INSERT ON audit_log
WHEN NEW.action='resolve_queue_slot' BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`,
	)
	require.NoError(t, err)
	postJSON(
		path,
		adminTok,
		`{"acknowledge_unconfirmed_cleanup":true,"reason":"audit down"}`,
		500,
	)
	owner, err := h.repo.Queries.GetDeploymentSlot(t.Context(), 1)
	require.NoError(t, err)
	require.Equal(t, int64(1), owner)
	_, err = h.repo.DB.ExecContext(
		t.Context(),
		"DROP TRIGGER reject_resolve_api_audit",
	)
	require.NoError(t, err)

	// Explicit override succeeds, promotes queued work, and retry is idempotent.
	var first api.QueueResolutionResponse
	require.NoError(
		t,
		json.NewDecoder(postJSON(
			path,
			adminTok,
			`{"acknowledge_unconfirmed_cleanup":true,"reason":"Host decommissioned; workload verified stopped"}`,
			200,
		).Body).Decode(&first),
	)
	require.True(t, first.Changed)
	require.True(t, first.SlotReleased)
	require.EqualValues(t, 1, first.OverriddenRuns)
	require.Equal(t, []string{"agent-a"}, first.OverriddenAgentIDs)

	var retry api.QueueResolutionResponse
	require.NoError(
		t,
		json.NewDecoder(postJSON(
			path,
			adminTok,
			`{"acknowledge_unconfirmed_cleanup":true,"reason":"idempotent retry"}`,
			200,
		).Body).Decode(&retry),
	)
	require.False(t, retry.Changed)

	promoted, err := h.repo.Queries.GetDeployment(
		t.Context(),
		nextDep.Deployment.ID,
	)
	require.NoError(t, err)
	require.Equal(t, "pending", promoted.Status)

	var actor int64
	var details string
	require.NoError(
		t,
		h.repo.DB.QueryRowContext(
			t.Context(),
			`SELECT user_id,details FROM audit_log WHERE action='resolve_queue_slot' AND entity_id=1`,
		).Scan(&actor, &details),
	)
	require.Positive(t, actor)
	require.Contains(t, details, "api_token_id")
	require.Contains(t, details, "Host decommissioned")
	assertAuditActionCount(t, h, "resolve_queue_slot", 1)

	// Agent deletion now succeeds over the API.
	delReq, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodDelete,
		srv.URL+"/api/v1/admin/agents/agent-a",
		nil,
	)
	require.NoError(t, err)
	delReq.Header.Set("Authorization", "Bearer "+adminTok)
	delRes, err := srv.Client().Do(delReq)
	require.NoError(t, err)
	defer delRes.Body.Close()
	require.Equal(t, http.StatusNoContent, delRes.StatusCode)
}

func TestQueueMaintenanceWebE2E(t *testing.T) {
	h := newAgentDeleteConflictHarness(t, "")
	require.NoError(t, h.repo.ReconcileDeploymentQueues(t.Context()))
	nextDep, err := h.repo.CreateDeployment(
		t.Context(),
		db.CreateDeploymentParams{
			ReleaseID: 1, EnvironmentID: 1, Status: "pending",
		},
	)
	require.NoError(t, err)

	adminUser, err := h.repo.Queries.CreateUser(
		t.Context(),
		db.CreateUserParams{
			Email: "web-admin@example.test", PasswordHash: "hash",
			Name: "Web Admin", Role: "admin",
		},
	)
	require.NoError(t, err)
	_, err = h.repo.Queries.CreateSession(t.Context(), db.CreateSessionParams{
		ID: "web-admin-sess", UserID: adminUser.ID, CsrfToken: "web-csrf",
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	})
	require.NoError(t, err)

	viewerUser, err := h.repo.Queries.CreateUser(
		t.Context(),
		db.CreateUserParams{
			Email: "web-viewer@example.test", PasswordHash: "hash",
			Name: "Web Viewer", Role: "viewer",
		},
	)
	require.NoError(t, err)
	_, err = h.repo.Queries.CreateSession(t.Context(), db.CreateSessionParams{
		ID: "web-viewer-sess", UserID: viewerUser.ID, CsrfToken: "viewer-csrf",
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	})
	require.NoError(t, err)

	srv := httptest.NewServer(
		NewRouter(h.repo, h.runner, h.parser, h.authHandler),
	)
	t.Cleanup(srv.Close)
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// Non-admin blocked from /admin/maintenance.
	vReq, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		srv.URL+"/admin/maintenance",
		nil,
	)
	require.NoError(t, err)
	vReq.AddCookie(&http.Cookie{Name: "session", Value: "web-viewer-sess"})
	vRes, err := client.Do(vReq)
	require.NoError(t, err)
	vRes.Body.Close()
	require.Equal(t, http.StatusForbidden, vRes.StatusCode)

	// Revoke agent so the slot becomes eligible for admin override.
	_, err = h.repo.RevokeAgent(t.Context(), "agent-a")
	require.NoError(t, err)

	// GET renders the maintenance page with the orphaned slot.
	gReq, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		srv.URL+"/admin/maintenance",
		nil,
	)
	require.NoError(t, err)
	gReq.AddCookie(&http.Cookie{Name: "session", Value: "web-admin-sess"})
	gRes, err := client.Do(gReq)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, gRes.StatusCode)
	var bodyBuf strings.Builder
	buf := make([]byte, 32*1024)
	for {
		n, rErr := gRes.Body.Read(buf)
		if n > 0 {
			bodyBuf.Write(buf[:n])
		}
		if rErr != nil {
			break
		}
	}
	gRes.Body.Close()
	require.Contains(t, bodyBuf.String(), "Resolve orphaned slot")
	require.Contains(
		t,
		bodyBuf.String(),
		"/admin/maintenance/deployments/1/resolve",
	)

	postForm := func(values url.Values, want int) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			srv.URL+"/admin/maintenance/deployments/1/resolve",
			strings.NewReader(values.Encode()),
		)
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: "session", Value: "web-admin-sess"})
		res, err := client.Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { res.Body.Close() })
		require.Equal(t, want, res.StatusCode)
		return res
	}

	// Missing CSRF -> 403.
	postForm(url.Values{
		"acknowledge_unconfirmed_cleanup": {"true"},
		"reason":                          {"no csrf"},
	}, http.StatusForbidden)

	// Missing acknowledgment -> 422.
	postForm(url.Values{
		"csrf_token": {"web-csrf"},
		"reason":     {"no ack"},
	}, http.StatusUnprocessableEntity)

	// Valid submission -> 303 redirect to resolved status.
	okRes := postForm(url.Values{
		"csrf_token":                      {"web-csrf"},
		"acknowledge_unconfirmed_cleanup": {"true"},
		"reason": {
			"Web UI operator verified host stopped",
		},
	}, http.StatusSeeOther)
	require.Equal(
		t,
		"/admin/maintenance?status=resolved",
		okRes.Header.Get("Location"),
	)

	promoted, err := h.repo.Queries.GetDeployment(
		t.Context(),
		nextDep.Deployment.ID,
	)
	require.NoError(t, err)
	require.Equal(t, "pending", promoted.Status)

	var details string
	require.NoError(t, h.repo.DB.QueryRowContext(
		t.Context(),
		`SELECT details FROM audit_log WHERE action='resolve_queue_slot' AND entity_id=1`,
	).Scan(&details))
	require.Contains(t, details, `"source":"web"`)
	require.Contains(t, details, "Web UI operator verified host stopped")
}
