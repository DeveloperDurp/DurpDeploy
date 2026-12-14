package handler

import (
	"net/http"
	"net/url"
	"strings"

	"durpdeploy/internal/audit"
	"durpdeploy/views/pages"
)

// GetMetricsSettings renders /admin/metrics: the admin-only Prometheus metrics
// configuration toggle and scrape reference page.
func (h *AdminHandler) GetMetricsSettings(
	w http.ResponseWriter,
	r *http.Request,
) {
	settings, err := h.repo.GetMetricsSettings(r.Context())
	if err != nil {
		http.Error(
			w,
			"could not load metrics settings",
			http.StatusInternalServerError,
		)
		return
	}
	host := h.metricsScrapeHost(r)
	if err := pages.AdminMetricsPage(settings, host, r.URL.Path).
		Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// UpdateMetricsSettings persists the admin Prometheus metrics toggle and
// redirects back to /admin/metrics.
func (h *AdminHandler) UpdateMetricsSettings(
	w http.ResponseWriter,
	r *http.Request,
) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form submission", http.StatusBadRequest)
		return
	}
	raw := strings.ToLower(strings.TrimSpace(r.FormValue("enabled")))
	enabled := raw == "true" || raw == "on" || raw == "1"
	if _, err := h.repo.UpdateMetricsSettings(r.Context(), enabled); err != nil {
		http.Error(
			w,
			"could not save metrics settings",
			http.StatusInternalServerError,
		)
		return
	}
	audit.SetMetricsSettingsSaved(r)
	http.Redirect(w, r, "/admin/metrics", http.StatusSeeOther)
}

func (h *AdminHandler) metricsScrapeHost(r *http.Request) string {
	if configured, _ := h.repo.StartupLookup("DURPDEPLOY_URL"); configured != "" {
		if parsed, err := url.Parse(strings.TrimSpace(configured)); err == nil &&
			parsed.Host != "" {
			return parsed.Host
		}
	}
	return r.Host
}
