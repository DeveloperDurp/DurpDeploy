//go:build e2e

package api_test

import (
	"encoding/json"
	"strings"
	"testing"

	"durpdeploy/internal/repository"
)

func TestAdminMetricsParityAcrossBackendsAPIE2E(t *testing.T) {
	for _, backend := range []string{"SQLite", "PostgreSQL", "SQLServer"} {
		t.Run(backend, func(t *testing.T) {
			f, _ := newProvenanceE2E(t, provenanceDSN(t, backend))
			var settings repository.MetricsSettings
			if err := json.Unmarshal(
				f.api(t, "GET", "/api/v1/admin/metrics/settings", nil, 200),
				&settings,
			); err != nil {
				t.Fatal(err)
			}
			if settings.Enabled || settings.ConfiguredExplicit {
				t.Fatalf(
					"unexpected initial settings on %s: %+v",
					backend,
					settings,
				)
			}
			f.api(t, "GET", "/api/v1/admin/metrics", nil, 404)

			if err := json.Unmarshal(
				f.api(
					t,
					"PUT",
					"/api/v1/admin/metrics/settings",
					map[string]bool{"enabled": true},
					200,
				),
				&settings,
			); err != nil {
				t.Fatal(err)
			}
			if !settings.Enabled || !settings.ConfiguredExplicit {
				t.Fatalf(
					"expected enabled settings on %s: %+v",
					backend,
					settings,
				)
			}
			scrape := string(f.api(t, "GET", "/api/v1/admin/metrics", nil, 200))
			for _, want := range []string{
				"durpdeploy_build_info{",
				`durpdeploy_deployments_active{status="running"}`,
				`durpdeploy_agents{status="online"}`,
			} {
				if !strings.Contains(scrape, want) {
					t.Errorf("%s scrape missing %q", backend, want)
				}
			}
		})
	}
}
