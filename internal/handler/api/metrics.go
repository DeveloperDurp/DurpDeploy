package api

import (
	"net/http"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/metrics"
	"durpdeploy/internal/repository"
)

// MetricsHandler serves admin Prometheus metrics settings and scrape endpoints.
type MetricsHandler struct {
	repo    *repository.Repository
	metrics *metrics.Metrics
}

func NewMetricsHandler(
	repo *repository.Repository,
	m *metrics.Metrics,
) *MetricsHandler {
	return &MetricsHandler{repo: repo, metrics: m}
}

type metricsSettingsRequest struct {
	Enabled *bool `json:"enabled"`
}

// GetSettings returns the current Prometheus metrics configuration status.
// swagger:route GET /admin/metrics/settings admin getMetricsSettings
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:MetricsSettings
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  500: body:ServerError
func (h *MetricsHandler) GetSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := h.repo.GetMetricsSettings(r.Context())
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"could not load metrics settings",
		)
		return
	}
	RespondJSON(w, http.StatusOK, settings)
}

// UpdateSettings enables or disables Prometheus metrics exposition.
// swagger:route PUT /admin/metrics/settings admin updateMetricsSettings
//
//	Consumes:
//	- application/json
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:MetricsSettings
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  413: body:RequestEntityTooLargeError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *MetricsHandler) UpdateSettings(
	w http.ResponseWriter,
	r *http.Request,
) {
	var req metricsSettingsRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			"enabled boolean is required",
		)
		return
	}
	settings, err := h.repo.UpdateMetricsSettings(r.Context(), *req.Enabled)
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"could not save metrics settings",
		)
		return
	}
	audit.SetMetricsSettingsSaved(r)
	RespondJSON(w, http.StatusOK, settings)
}

// ServeMetrics serves Prometheus text exposition when metrics are enabled.
// swagger:route GET /admin/metrics admin getMetrics
//
//	Produces:
//	- text/plain
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: description:Prometheus metrics text exposition
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *MetricsHandler) ServeMetrics(w http.ResponseWriter, r *http.Request) {
	enabled, err := h.repo.MetricsEnabled(r.Context())
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"could not check metrics settings",
		)
		return
	}
	if !enabled {
		RespondError(w, http.StatusNotFound, "Prometheus metrics are disabled")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	h.metrics.Handler().ServeHTTP(w, r)
}
