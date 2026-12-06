package api

import (
	"errors"
	"net/http"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
)

// swagger:route GET /projects/{id}/argocd/application argocd getArgoPackageApplication
// Read package-backed Application configuration without credentials.
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:ArgoPackageSettings
//	404: body:NotFoundError
func (h *ArgoHandler) PackageApplication(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, environmentID, ok := h.target(w, r)
	if !ok {
		return
	}
	settings, err := h.repo.ArgoPackageSettings(r.Context(), id, environmentID)
	if err != nil {
		argoError(w, err)
		return
	}
	RespondJSON(w, 200, settings)
}

// swagger:route PUT /projects/{id}/argocd/application argocd saveArgoPackageApplication
// Configure a managed Application using YAML from release packages.
// Global administrators can authorize and bind a target with new_target.
// Consumes:
//   - application/json
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:ArgoPackageSettings
//	403: body:ForbiddenError
//	409: body:ConflictError
//	422: body:ErrorResponse
func (h *ArgoHandler) SavePackageApplication(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, ok := h.project(w, r)
	if !ok {
		return
	}
	var input repository.ArgoPackageInput
	if !readJSONBool(w, r, &input) {
		return
	}
	if input.NewTarget != nil && !canAuthorizeArgoTarget(r.Context()) {
		RespondError(w, 403, "Global administrator permission required")
		return
	}
	settings, err := h.repo.SaveArgoPackageSettings(r.Context(), id, input)
	if err != nil {
		argoError(w, err)
		return
	}
	if input.NewTarget != nil {
		audit.SetArgoTargetAuthorization(r, settings.Connection)
	}
	RespondJSON(w, 200, settings)
}

// swagger:route POST /projects/{id}/argocd/application-plan argocd prepareArgoPackageApplication
// Pull, validate, and freeze a release package before deployment approval.
// Consumes:
//   - application/json
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:ArgoPackagePlan
//	409: body:ConflictError
//	422: body:ArgoPackageValidationError
func (h *ArgoHandler) PreparePackage(w http.ResponseWriter, r *http.Request) {
	id, ok := h.project(w, r)
	if !ok {
		return
	}
	if !auth.CanDeploy(r.Context()) {
		RespondError(w, 403, "Deployment permission required")
		return
	}
	var input struct {
		ReleaseID     int64 `json:"release_id"`
		EnvironmentID int64 `json:"environment_id"`
	}
	if !readJSONBool(w, r, &input) {
		return
	}
	if input.EnvironmentID < 0 {
		argoError(w, argocd.ErrInvalid)
		return
	}
	plan, err := h.repo.PrepareArgoPackage(
		r.Context(), id, input.ReleaseID, input.EnvironmentID,
	)
	if err != nil {
		var folderError *argocd.ManifestFolderError
		if auth.CanAuthor(r.Context()) && errors.As(err, &folderError) {
			code, message := handler.ArgoError(err)
			RespondJSON(w, code, argoPackageValidationError{
				Error: message, YAMLFolderOptions: folderError.Folders,
			})
			return
		}
		argoError(w, err)
		return
	}
	RespondJSON(w, 200, plan)
}

// swagger:model ArgoPackageValidationError
type argoPackageValidationError struct {
	Error             string             `json:"error"`
	YAMLFolderOptions []string           `json:"yaml_folder_options,omitempty"`
	Permission        *argocd.Permission `json:"permission,omitempty"`
}
