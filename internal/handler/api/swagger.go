package api

import (
	"log/slog"
	"net/http"

	"durpdeploy/internal/swagger"
	"durpdeploy/views/pages"
)

// SwaggerHandler serves the generated OpenAPI spec and swagger-ui.
type SwaggerHandler struct{}

// NewSwaggerHandler creates a new SwaggerHandler.
func NewSwaggerHandler() *SwaggerHandler {
	return &SwaggerHandler{}
}

// Spec serves the generated OpenAPI 2.0 spec as JSON.
func (h *SwaggerHandler) Spec(w http.ResponseWriter, r *http.Request) {
	spec, err := swagger.ReadSpec()
	if err != nil {
		slog.Error("failed to read swagger spec", "error", err)
		RespondError(w, http.StatusInternalServerError, "spec not available")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	// The response is committed; a disconnected client cannot receive an error.
	_, _ = w.Write(spec)
}

// UI serves API documentation in the shared application layout.
func (h *SwaggerHandler) UI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := pages.APIDocs(r.URL.Path).Render(r.Context(), w); err != nil {
		slog.Error("render API documentation", "error", err)
	}
}

// SpecResponse is the raw OpenAPI JSON spec.
// swagger:model SpecResponse
//
//nolint:unused // Used by Swagger specification generation.
type swaggerSpecResponse struct {
	// swagger:ignore
	Body []byte
}

// SwaggerUIResponse is the swagger-ui HTML page.
// swagger:model SwaggerUIResponse
//
//nolint:unused // Used by Swagger specification generation.
type swaggerUIResponse struct {
	// swagger:ignore
	Body string
}
