package api

import (
	"net/http"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/handler"

	"github.com/go-chi/chi/v5"
)

// swagger:parameters getArgoComponent getArgoComponentManifest
//
//nolint:unused // Used by Swagger specification generation.
type argoComponentParams struct {
	// in: path
	// required: true
	ProjectID int64 `json:"id"`
	// in: query
	EnvironmentID int64 `json:"environment_id"`
	// API group. Omit for core Kubernetes resources.
	// in: query
	Group string `json:"group"`
	// in: query
	// required: true
	Kind string `json:"kind"`
	// in: query
	// required: true
	Name string `json:"name"`
}

// swagger:route GET /projects/{id}/argocd/resources argocd getArgoComponent
//
// Read live details of a namespaced component tracked by the linked Application.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:ArgoComponentView
//	401: body:UnauthorizedError
//	404: body:NotFoundError
//	409: body:ConflictError
//	422: body:ValidationError
//	503: body:ServerError
func (h *ArgoHandler) Component(w http.ResponseWriter, r *http.Request) {
	id, environmentID, ok := h.target(w, r)
	if !ok {
		return
	}
	key := handler.ArgoComponentKey(r.URL.Query())
	data, err := h.repo.ReadArgoComponent(r.Context(), id, environmentID, key)
	if err != nil {
		argoError(w, err)
		return
	}
	RespondJSON(w, http.StatusOK, data)
}

// swagger:route GET /projects/{id}/argocd/resources/manifest argocd getArgoComponentManifest
//
// Read redacted live and desired YAML and inspect ArgoCD drift as a Maintainer.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:ArgoComponentManifest
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	409: body:ConflictError
//	422: body:ValidationError
//	503: body:ServerError
func (h *ArgoHandler) Manifest(w http.ResponseWriter, r *http.Request) {
	id, environmentID, ok := h.target(w, r)
	if !ok {
		return
	}
	if !auth.CanAuthor(r.Context()) {
		RespondError(
			w,
			http.StatusForbidden,
			"YAML comparison requires Maintainer access",
		)
		return
	}
	key := handler.ArgoComponentKey(r.URL.Query())
	data, err := h.repo.ReadArgoComponentManifest(
		r.Context(), id, environmentID, key,
	)
	if err != nil {
		argoError(w, err)
		return
	}
	RespondJSON(w, http.StatusOK, data)
}

// swagger:parameters getArgoDeployment
//
//nolint:unused // Used by Swagger specification generation.
type argoDeploymentParams struct {
	// in: path
	// required: true
	ProjectID int64 `json:"id"`
	// in: path
	// required: true
	Name string `json:"resourceName"`
	// in: query
	EnvironmentID int64 `json:"environment_id"`
}

// swagger:route GET /projects/{id}/argocd/deployments/{resourceName} argocd getArgoDeployment
//
// Read rollout, container, and pod information for a tracked Deployment.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:ArgoDeploymentView
//	401: body:UnauthorizedError
//	404: body:NotFoundError
//	409: body:ConflictError
//	422: body:ValidationError
func (h *ArgoHandler) Workload(w http.ResponseWriter, r *http.Request) {
	id, environmentID, ok := h.target(w, r)
	if !ok {
		return
	}
	data, err := h.repo.ReadArgoDeployment(
		r.Context(), id, environmentID, chi.URLParam(r, "resourceName"),
	)
	if err != nil {
		argoError(w, err)
		return
	}
	RespondJSON(w, http.StatusOK, data)
}
