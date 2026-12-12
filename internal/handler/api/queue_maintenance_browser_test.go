//go:build e2e && agentbrowser

package api_test

import (
	"bytes"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/server"
	"github.com/robfig/cron/v3"
	"github.com/stretchr/testify/require"
)

func TestQueueMaintenanceBrowserE2E(t *testing.T) {
	h := newAPIHarness(t)
	ctx := t.Context()

	projectA := seedProject(t, h.repo)
	projectB, err := h.repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "active-agent-project"},
	)
	require.NoError(t, err)
	env := seedEnv(t, h.repo)
	relA := seedRelease(t, h.repo, projectA.ID)
	relB := seedRelease(t, h.repo, projectB.ID)

	for idx, id := range []string{"lost-agent", "live-agent"} {
		_, err := h.repo.Queries.CreateAgent(ctx, db.CreateAgentParams{
			ID: id, Name: id, Endpoint: "https://fixture.invalid/" + id,
		})
		require.NoError(t, err)
		fp := fmt.Sprintf("%064d", idx+1)
		_, err = h.repo.DB.ExecContext(
			ctx,
			"UPDATE agents SET status='active', certificate_pem='pem', certificate_fingerprint=?, encrypted_identity='id' WHERE id=?",
			fp,
			id,
		)
		require.NoError(t, err)
	}

	// Deployment 1 on projectA: started on lost-agent, then revoked mid-run.
	ownerA, err := h.repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: relA.ID, EnvironmentID: env.ID, Status: "pending",
	})
	require.NoError(t, err)
	_, err = h.repo.DB.ExecContext(
		ctx,
		"UPDATE deployments SET status='running', assigned_agent_id='lost-agent' WHERE id=?",
		ownerA.Deployment.ID,
	)
	require.NoError(t, err)
	_, err = h.repo.DB.ExecContext(ctx, `INSERT INTO remote_deployment_claims
(deployment_id,agent_id,state,claim_token_hash,ciphertext,claim_expires_at,last_heartbeat_at,started_at)
VALUES(?,'lost-agent','started',?,'fixture',unixepoch()+60,unixepoch(),unixepoch())`,
		ownerA.Deployment.ID, bytes.Repeat([]byte{1}, 32))
	require.NoError(t, err)
	queuedA, err := h.repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: relA.ID, EnvironmentID: env.ID, Status: "pending",
	})
	require.NoError(t, err)
	require.Equal(t, "queued", queuedA.Deployment.Status)
	_, err = h.repo.RevokeAgent(ctx, "lost-agent")
	require.NoError(t, err)

	// Deployment on projectB: still blocked by an active (non-revoked) agent.
	ownerB, err := h.repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: relB.ID, EnvironmentID: env.ID, Status: "pending",
	})
	require.NoError(t, err)
	_, err = h.repo.DB.ExecContext(
		ctx,
		"UPDATE deployments SET status='failed', assigned_agent_id='live-agent' WHERE id=?",
		ownerB.Deployment.ID,
	)
	require.NoError(t, err)
	_, err = h.repo.DB.ExecContext(ctx, `INSERT INTO remote_deployment_claims
(deployment_id,agent_id,state,claim_token_hash,ciphertext,claim_expires_at,last_heartbeat_at,started_at,finished_at)
VALUES(?,'live-agent','lost',?,'fixture',unixepoch()+60,unixepoch(),unixepoch(),unixepoch())`,
		ownerB.Deployment.ID, bytes.Repeat([]byte{2}, 32))
	require.NoError(t, err)
	require.NoError(t, h.repo.ReconcileDeploymentQueues(ctx))

	user := seedAPIUser(t, h.repo, "queue-browser@example.test", "admin")
	_, err = h.repo.Queries.CreateSession(ctx, db.CreateSessionParams{
		ID: fmt.Sprint(user.ID), UserID: user.ID, CsrfToken: "queue-csrf",
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	})
	require.NoError(t, err)

	srv := httptest.NewServer(server.NewRouter(
		h.repo,
		h.runner,
		cron.NewParser(cron.Minute|cron.Hour|cron.Dom|cron.Month|cron.Dow),
		handler.NewAuthHandler(h.repo),
	))
	t.Cleanup(srv.Close)

	browser := startPackageBrowser(t)
	fleetBrowserSession(t, browser, srv.URL, user.ID)
	browser.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	}, &struct{}{})
	fleetBrowserNavigate(t, browser, srv.URL+"/admin/maintenance")
	browser.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('[data-resolve-disclosure="%d"]') !== null`,
			ownerA.Deployment.ID,
		),
	)
	browser.screenshot(t, "queue-maintenance-blocked-desktop")

	// Open the disclosure and fill acknowledgment + reason.
	browser.evaluate(t, fmt.Sprintf(`(() => {
		const row = document.querySelector('[data-maintenance-desktop="slots"] [data-slot-deployment="%d"]');
		const d = row.querySelector('[data-resolve-disclosure="%d"]');
		d.open = true;
		row.querySelector('input[name="acknowledge_unconfirmed_cleanup"]').checked = true;
		row.querySelector('input[name="reason"]').value = 'Lost host terminated; verified stopped before override';
	})()`, ownerA.Deployment.ID, ownerA.Deployment.ID))
	browser.screenshot(t, "queue-maintenance-confirm-desktop")

	// Also capture mobile view of the page before submitting.
	browser.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 375, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	}, &struct{}{})
	browser.screenshot(t, "queue-maintenance-blocked-mobile")
	browser.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	}, &struct{}{})

	// Submit the override form and wait for redirect + success notice.
	browser.evaluate(t, fmt.Sprintf(`(() => {
		const row = document.querySelector('[data-maintenance-desktop="slots"] [data-slot-deployment="%d"]');
		row.querySelector('form[data-resolve-form="%d"] button[type="submit"]').click();
	})()`, ownerA.Deployment.ID, ownerA.Deployment.ID))
	browser.wait(
		t,
		`location.pathname === '/admin/maintenance' && location.search.includes('status=resolved') && document.querySelector('[data-maintenance-notice]') !== null`,
	)
	browser.screenshot(t, "queue-maintenance-resolved-desktop")

	// Verify queued deployment advanced to pending.
	promoted, err := h.repo.Queries.GetDeployment(ctx, queuedA.Deployment.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", promoted.Status)

	// Navigate to filtered audit log and verify resolve_queue_slot entry.
	fleetBrowserNavigate(
		t,
		browser,
		srv.URL+"/admin/audit?action=resolve_queue_slot",
	)
	browser.wait(
		t,
		`document.body.innerText.includes('Resolve queue slot') && document.querySelector('[data-disclosure="audit-details"]') !== null`,
	)
	browser.evaluate(
		t,
		`document.querySelectorAll('[data-disclosure="audit-details"]').forEach(d => { d.open = true; })`,
	)
	browser.wait(
		t,
		`document.body.innerText.includes('Lost host terminated')`,
	)
	browser.screenshot(t, "queue-maintenance-audit-desktop")
}
