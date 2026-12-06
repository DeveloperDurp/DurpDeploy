package api

import (
	"net/http"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
	"github.com/go-chi/chi/v5"
)

type ArgoInstanceHandler struct {
	repo *repository.Repository
}

func NewArgoInstanceHandler(repo *repository.Repository) *ArgoInstanceHandler {
	return &ArgoInstanceHandler{repo: repo}
}

// swagger:model ArgoInstances
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoInstances []db.ArgocdInstance

// swagger:model ArgoInstanceDetail
type argoInstanceDetail struct {
	db.ArgocdInstance
	Credentials []argoInstanceCredential       `json:"credentials"`
	Grants      []repository.ArgoInstanceGrant `json:"grants"`
}

// swagger:model ArgoInstanceCredential
type argoInstanceCredential struct {
	ID         string `json:"id"`
	InstanceID string `json:"instance_id"`
	Name       string `json:"name"`
}

type argoInstanceRename struct {
	Name string `json:"name"`
}

type argoInstanceRotation struct {
	Token string `json:"token"`
}

type argoInstanceGrantRequest struct {
	ProjectID     int64  `json:"project_id"`
	EnvironmentID int64  `json:"environment_id"`
	CredentialID  string `json:"credential_id"`
	Application   struct {
		Project string `json:"project"`
		// Defaults to argocd when omitted.
		Namespace   string             `json:"namespace,omitempty"`
		Name        string             `json:"name"`
		Destination argocd.Destination `json:"destination"`
	} `json:"application"`
}

func argoInstanceError(w http.ResponseWriter, err error) {
	code, message := handler.ArgoInstanceError(err)
	RespondError(w, code, message)
}

// swagger:route GET /admin/argocd/instances/{id}/clusters admin-argocd listArgoInstanceClusters
//
// List cluster names the selected instance credential can read.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:[]string
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	422: body:ValidationError
//	500: body:ServerError
//	503: body:ServerError
func (h *ArgoInstanceHandler) Clusters(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	names, err := h.repo.ArgoInstanceClusterNames(
		r.Context(), chi.URLParam(r, "id"), r.URL.Query().Get("credential_id"),
	)
	if err != nil {
		argoInstanceError(w, err)
		return
	}
	RespondJSON(w, http.StatusOK, names)
}

// swagger:route GET /admin/argocd/instances admin-argocd listArgoInstances
//
// List global ArgoCD instances.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:ArgoInstances
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	500: body:ServerError
func (h *ArgoInstanceHandler) List(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	instances, err := h.repo.ArgoInstances(r.Context())
	if err != nil {
		argoInstanceError(w, err)
		return
	}
	RespondJSON(w, http.StatusOK, instances)
}

// swagger:route POST /admin/argocd/instances admin-argocd createArgoInstance
//
// Verify an ArgoCD token before registering the instance.
//
// Consumes:
//   - application/json
//
// Security:
//
//	bearer:
//
// Responses:
//
//	201: body:ArgocdInstance
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	409: body:ConflictError
//	413: body:RequestEntityTooLargeError
//	422: body:ValidationError
//	500: body:ServerError
//	503: body:ServerError
func (h *ArgoInstanceHandler) Create(w http.ResponseWriter, r *http.Request) {
	var input repository.ArgoInstanceInput
	if !readJSONBool(w, r, &input) {
		return
	}
	instance, err := h.repo.CreateArgoInstance(r.Context(), input)
	if err != nil {
		argoInstanceError(w, err)
		return
	}
	RespondJSON(w, http.StatusCreated, instance)
}

// swagger:route GET /admin/argocd/instances/{id} admin-argocd getArgoInstance
//
// Read an ArgoCD instance, credential metadata, and project grants.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:ArgoInstanceDetail
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *ArgoInstanceHandler) Detail(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	detail, err := h.repo.ArgoInstance(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		argoInstanceError(w, err)
		return
	}
	credentials := make([]argoInstanceCredential, 0, len(detail.Credentials))
	for _, credential := range detail.Credentials {
		credentials = append(credentials, argoInstanceCredential{
			ID: credential.ID, InstanceID: credential.InstanceID,
			Name: credential.Name,
		})
	}
	RespondJSON(w, http.StatusOK, argoInstanceDetail{
		ArgocdInstance: detail.ArgocdInstance,
		Credentials:    credentials,
		Grants:         detail.Grants,
	})
}

// swagger:route PUT /admin/argocd/instances/{id} admin-argocd renameArgoInstance
//
// Rename an ArgoCD instance. The endpoint and CA certificate are immutable.
//
// Consumes:
//   - application/json
//
// Security:
//
//	bearer:
//
// Responses:
//
//	204: body:EmptyResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	409: body:ConflictError
//	413: body:RequestEntityTooLargeError
//	422: body:ValidationError
//	500: body:ServerError
func (h *ArgoInstanceHandler) Rename(w http.ResponseWriter, r *http.Request) {
	var input argoInstanceRename
	if !readJSONBool(w, r, &input) {
		return
	}
	err := h.repo.RenameArgoInstance(
		r.Context(), chi.URLParam(r, "id"), input.Name,
	)
	finishArgoInstanceWrite(w, err)
}

// swagger:route DELETE /admin/argocd/instances/{id} admin-argocd deleteArgoInstance
//
// Delete an unused ArgoCD instance.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	204: body:EmptyResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	409: body:ConflictError
//	413: body:RequestEntityTooLargeError
//	500: body:ServerError
func (h *ArgoInstanceHandler) Delete(w http.ResponseWriter, r *http.Request) {
	err := h.repo.DeleteArgoInstance(r.Context(), chi.URLParam(r, "id"))
	finishArgoInstanceWrite(w, err)
}

// swagger:route PUT /admin/argocd/instances/{id}/credentials/{credentialID} admin-argocd rotateArgoInstanceCredential
//
// Verify and replace a credential's token while keeping its grants.
//
// Consumes:
//   - application/json
//
// Security:
//
//	bearer:
//
// Responses:
//
//	204: body:EmptyResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	409: body:ConflictError
//	413: body:RequestEntityTooLargeError
//	422: body:ValidationError
//	500: body:ServerError
//	503: body:ServerError
func (h *ArgoInstanceHandler) RotateCredential(
	w http.ResponseWriter, r *http.Request,
) {
	var input argoInstanceRotation
	if !readJSONBool(w, r, &input) {
		return
	}
	err := h.repo.RotateArgoInstanceCredential(
		r.Context(),
		chi.URLParam(r, "id"),
		chi.URLParam(r, "credentialID"),
		input.Token,
	)
	finishArgoInstanceWrite(w, err)
}

// swagger:route POST /admin/argocd/instances/{id}/grants admin-argocd createArgoInstanceGrant
//
// Grant a project environment access to an exact ArgoCD Application and destination.
//
// Consumes:
//   - application/json
//
// Security:
//
//	bearer:
//
// Responses:
//
//	201: body:ArgoInstanceGrant
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	409: body:ConflictError
//	413: body:RequestEntityTooLargeError
//	422: body:ValidationError
//	500: body:ServerError
//	503: body:ServerError
func (h *ArgoInstanceHandler) CreateGrant(
	w http.ResponseWriter, r *http.Request,
) {
	var input argoInstanceGrantRequest
	if !readJSONBool(w, r, &input) {
		return
	}
	grant, err := h.repo.CreateArgoInstanceGrant(
		r.Context(), chi.URLParam(r, "id"), repository.ArgoInstanceGrantInput{
			ProjectID: input.ProjectID, EnvironmentID: input.EnvironmentID,
			CredentialID: input.CredentialID,
			Application: argocd.Identity{
				Name:        input.Application.Name,
				Namespace:   input.Application.Namespace,
				Project:     input.Application.Project,
				Destination: input.Application.Destination,
			},
		},
	)
	if err != nil {
		argoInstanceError(w, err)
		return
	}
	RespondJSON(w, http.StatusCreated, grant)
}

// swagger:route DELETE /admin/argocd/instances/{id}/grants/{grantID} admin-argocd revokeArgoInstanceGrant
//
// Revoke a project's access to an ArgoCD Application.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	204: body:EmptyResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	409: body:ConflictError
//	413: body:RequestEntityTooLargeError
//	500: body:ServerError
func (h *ArgoInstanceHandler) RevokeGrant(
	w http.ResponseWriter, r *http.Request,
) {
	err := h.repo.DeleteArgoInstanceGrant(
		r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "grantID"),
	)
	finishArgoInstanceWrite(w, err)
}

func finishArgoInstanceWrite(w http.ResponseWriter, err error) {
	if err != nil {
		argoInstanceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// swagger:parameters createArgoInstance
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoInstanceCreate struct {
	// in: body
	// required: true
	Body repository.ArgoInstanceInput
}

// swagger:parameters getArgoInstance listArgoInstanceClusters renameArgoInstance deleteArgoInstance rotateArgoInstanceCredential createArgoInstanceGrant revokeArgoInstanceGrant
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoInstanceID struct {
	// in: path
	// required: true
	ID string `json:"id"`
}

// swagger:parameters listArgoInstanceClusters
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoInstanceClusterCredential struct {
	// in: query
	// required: true
	CredentialID string `json:"credential_id"`
}

// swagger:parameters renameArgoInstance
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoInstanceRename struct {
	// in: body
	// required: true
	Body argoInstanceRename
}

// swagger:parameters rotateArgoInstanceCredential
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoInstanceCredentialID struct {
	// in: path
	// required: true
	CredentialID string `json:"credentialID"`
}

// swagger:parameters rotateArgoInstanceCredential
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoInstanceCredentialRotate struct {
	// in: body
	// required: true
	Body argoInstanceRotation
}

// swagger:parameters createArgoInstanceGrant
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoInstanceGrantCreate struct {
	// in: body
	// required: true
	Body argoInstanceGrantRequest
}

// swagger:parameters revokeArgoInstanceGrant
//
//nolint:unused // Used by Swagger specification generation.
type swaggerArgoInstanceGrantID struct {
	// in: path
	// required: true
	GrantID string `json:"grantID"`
}
