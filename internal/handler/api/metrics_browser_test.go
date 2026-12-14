//go:build e2e && packagebrowser

package api_test

import (
	"encoding/json"
	"strings"
	"testing"

	"durpdeploy/internal/repository"
)

func TestAdminMetricsBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)

	// Initial state: disabled.
	b.navigateBackTest(t, f.baseURL+"/admin/metrics")
	b.wait(
		t,
		`document.querySelector('[data-metrics-status="disabled"]') !== null`,
	)
	b.screenshot(t, "admin-metrics-disabled")

	// Toggle Prometheus metrics on via the Admin UI form.
	b.evaluate(
		t,
		`const cb = document.querySelector('input[name="enabled"]'); cb.checked = true; cb.form.querySelector('button[type="submit"]').click(); true`,
	)
	b.wait(
		t,
		`document.querySelector('[data-metrics-status="enabled"]') !== null`,
	)
	b.screenshot(t, "admin-metrics-enabled")

	// Verify API reflects enabled state and serves Prometheus metrics.
	var settings repository.MetricsSettings
	if err := json.Unmarshal(
		f.api(t, "GET", "/api/v1/admin/metrics/settings", nil, 200),
		&settings,
	); err != nil {
		t.Fatal(err)
	}
	if !settings.Enabled || !settings.ConfiguredExplicit {
		t.Fatalf("expected enabled settings after UI save, got %+v", settings)
	}
	scrape := string(f.api(t, "GET", "/api/v1/admin/metrics", nil, 200))
	if !strings.Contains(scrape, "durpdeploy_build_info{") ||
		!strings.Contains(scrape, "durpdeploy_http_requests_total{") {
		t.Fatalf("metrics scrape missing expected families:\n%s", scrape)
	}

	// Reload confirms persistence, then toggle back off.
	b.navigateBackTest(t, f.baseURL+"/admin/metrics")
	b.wait(
		t,
		`document.querySelector('[data-metrics-status="enabled"]') !== null`,
	)
	b.evaluate(
		t,
		`const cb = document.querySelector('input[name="enabled"]'); cb.checked = false; cb.form.querySelector('button[type="submit"]').click(); true`,
	)
	b.wait(
		t,
		`document.querySelector('[data-metrics-status="disabled"]') !== null`,
	)
	f.api(t, "GET", "/api/v1/admin/metrics", nil, 404)

	// Non-admin viewer cannot access /admin/metrics or metrics API endpoints.
	user := seedAPIUser(t, f.h.repo, "metrics-viewer@example.test", "viewer")
	viewer := *f
	_, viewer.token = seedAPIToken(t, f.h.repo, user.ID)
	viewer.session = memberRoleSession(t, f.h, user.ID)
	viewer.csrf = "member-role-csrf"
	viewer.api(t, "GET", "/api/v1/admin/metrics/settings", nil, 403)
	viewer.api(t, "GET", "/api/v1/admin/metrics", nil, 403)
	viewer.web(t, "GET", "/admin/metrics", nil, 403)
}
