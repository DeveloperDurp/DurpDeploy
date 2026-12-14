package handler_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"durpdeploy/internal/db"
)

func TestAdminMetrics_ViewAndToggle(t *testing.T) {
	h := newProjectHarness(t)

	// Default state: disabled.
	resp, err := h.authedClient().Get(h.server.URL + "/admin/metrics")
	if err != nil {
		t.Fatalf("GET /admin/metrics: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin/metrics status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(string(body), `data-metrics-status="disabled"`) {
		t.Fatalf("expected disabled badge on initial page")
	}

	// Enable via form POST.
	form := url.Values{"enabled": {"true"}}
	form.Set("csrf_token", h.csrfToken())
	postResp, err := h.authedClient().PostForm(
		h.server.URL+"/admin/metrics",
		form,
	)
	if err != nil {
		t.Fatalf("POST /admin/metrics enable: %v", err)
	}
	_, _ = io.Copy(io.Discard, postResp.Body)
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST enable status = %d, want 303", postResp.StatusCode)
	}

	settings, err := h.repo.GetMetricsSettings(context.Background())
	if err != nil {
		t.Fatalf("GetMetricsSettings: %v", err)
	}
	if !settings.Enabled || !settings.ConfiguredExplicit {
		t.Fatalf("expected enabled explicit settings, got %+v", settings)
	}

	// Reload shows enabled badge.
	resp, err = h.authedClient().Get(h.server.URL + "/admin/metrics")
	if err != nil {
		t.Fatalf("GET /admin/metrics after enable: %v", err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `data-metrics-status="enabled"`) {
		t.Fatalf("expected enabled badge after enabling")
	}

	// Disable via form POST (checkbox omitted).
	disableForm := url.Values{}
	disableForm.Set("csrf_token", h.csrfToken())
	postResp, err = h.authedClient().PostForm(
		h.server.URL+"/admin/metrics",
		disableForm,
	)
	if err != nil {
		t.Fatalf("POST /admin/metrics disable: %v", err)
	}
	_, _ = io.Copy(io.Discard, postResp.Body)
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST disable status = %d, want 303", postResp.StatusCode)
	}

	settings, err = h.repo.GetMetricsSettings(context.Background())
	if err != nil {
		t.Fatalf("GetMetricsSettings after disable: %v", err)
	}
	if settings.Enabled || !settings.ConfiguredExplicit {
		t.Fatalf("expected disabled explicit settings, got %+v", settings)
	}

	// Audit log recorded update_metrics_settings.
	entries, err := h.repo.ListAuditLogEntries(
		context.Background(),
		db.ListAuditLogEntriesParams{PageLimit: 100},
	)
	if err != nil {
		t.Fatalf("ListAuditLog: %v", err)
	}
	found := false
	for _, entry := range entries {
		if entry.Action == "update_metrics_settings" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected audit log entry for update_metrics_settings")
	}
}

func TestAdminMetrics_NonAdminForbidden(t *testing.T) {
	for _, role := range []string{"viewer", "deployer", "maintainer"} {
		t.Run(role, func(t *testing.T) {
			h := newProjectHarness(t)
			h.setRole(role)

			resp, err := h.authedClient().Get(h.server.URL + "/admin/metrics")
			if err != nil {
				t.Fatalf("GET /admin/metrics: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf(
					"GET /admin/metrics as %s = %d, want 403",
					role,
					resp.StatusCode,
				)
			}
		})
	}
}

func TestAdminMetrics_DeniedHTMXPostDoesNotAudit(t *testing.T) {
	for _, role := range []string{"maintainer", "deployer", "viewer"} {
		t.Run(role, func(t *testing.T) {
			h := newProjectHarness(t)
			h.setRole(role)

			form := url.Values{"enabled": {"true"}}
			form.Set("csrf_token", h.csrfToken())
			req, err := http.NewRequest(
				http.MethodPost,
				h.server.URL+"/admin/metrics",
				strings.NewReader(form.Encode()),
			)
			if err != nil {
				t.Fatalf("new request: %v", err)
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("HX-Request", "true")

			resp, err := h.authedClient().Do(req)
			if err != nil {
				t.Fatalf("POST /admin/metrics as %s: %v", role, err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf(
					"HTMX denied POST status = %d, want 200 toast",
					resp.StatusCode,
				)
			}

			settings, err := h.repo.GetMetricsSettings(context.Background())
			if err != nil {
				t.Fatalf("GetMetricsSettings: %v", err)
			}
			if settings.Enabled || settings.ConfiguredExplicit {
				t.Fatalf(
					"denied POST mutated settings: %+v",
					settings,
				)
			}

			entries, err := h.repo.ListAuditLogEntries(
				context.Background(),
				db.ListAuditLogEntriesParams{PageLimit: 100},
			)
			if err != nil {
				t.Fatalf("ListAuditLogEntries: %v", err)
			}
			for _, entry := range entries {
				if entry.Action == "update_metrics_settings" {
					t.Fatalf(
						"denied HTMX POST by %s created false audit entry: %+v",
						role,
						entry,
					)
				}
			}
		})
	}
}

func TestPublicMetricsPathRemainsNotFound(t *testing.T) {
	h := newProjectHarness(t)

	// Enable Prometheus metrics via admin repo; public /metrics must still 404.
	if _, err := h.repo.UpdateMetricsSettings(
		context.Background(),
		true,
	); err != nil {
		t.Fatalf("enable metrics: %v", err)
	}
	resp, err := http.Get(h.server.URL + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf(
			"GET /metrics on main listener = %d, want 404",
			resp.StatusCode,
		)
	}
}
