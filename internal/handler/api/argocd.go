package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"github.com/go-chi/chi/v5"
)

type ArgoHandler struct {
	repo        *repository.Repository
	deployments *DeploymentHandler
}

func NewArgoHandler(
	repo *repository.Repository,
	rnr *runner.DeploymentRunner,
) *ArgoHandler {
	return &ArgoHandler{
		repo:        repo,
		deployments: NewDeploymentHandler(repo, rnr),
	}
}

type argoConnectionRequest struct {
	argocd.Config
	Revision      int64                          `json:"revision"`
	EnvironmentID int64                          `json:"environment_id"`
	GrantID       string                         `json:"instance_target_id,omitempty"`
	NewTarget     *repository.ArgoNewTargetInput `json:"new_target,omitempty"`
}

func argoError(w http.ResponseWriter, err error) {
	code, message := handler.ArgoError(err)
	var permission *argocd.PermissionError
	if errors.As(err, &permission) {
		RespondJSON(
			w,
			code,
			swaggerErrorResponse{
				Error:      message,
				Permission: &permission.Permission,
			},
		)
		return
	}
	RespondError(w, code, message)
}

func (h *ArgoHandler) project(
	w http.ResponseWriter,
	r *http.Request,
) (int64, bool) {
	w.Header().Set("Cache-Control", "no-store")
	id, ok := auth.ProjectIDFromContext(r.Context())
	if !ok {
		RespondError(w, 400, "Invalid project")
		return 0, false
	}
	if _, err := h.repo.Queries.GetProject(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, 404, "Project not found")
		} else {
			RespondError(w, 500, "Cannot read project")
		}
		return 0, false
	}
	return id, true
}

func (h *ArgoHandler) target(
	w http.ResponseWriter,
	r *http.Request,
) (int64, int64, bool) {
	projectID, ok := h.project(w, r)
	if !ok {
		return 0, 0, false
	}
	environmentID, err := handler.ParseArgoEnvironmentID(
		r.URL.Query().Get("environment_id"),
	)
	if err != nil {
		argoError(w, err)
		return 0, 0, false
	}
	return projectID, environmentID, true
}

// swagger:route GET /projects/{id}/argocd argocd getArgoDashboard
//
// Read the linked ArgoCD Application destination, status, and resources.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:ArgoDashboard
//	401: body:UnauthorizedError
//	404: body:NotFoundError
func (h *ArgoHandler) Dashboard(w http.ResponseWriter, r *http.Request) {
	id, environmentID, ok := h.target(w, r)
	if !ok {
		return
	}
	data, err := h.repo.ArgoDashboard(r.Context(), id, environmentID)
	if err != nil {
		argoError(w, err)
		return
	}
	RespondJSON(w, 200, data)
}

// swagger:route GET /projects/{id}/argocd/connection argocd getArgoConnection
//
// Read connection metadata. Credentials are never returned.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:ArgoConnection
//	401: body:UnauthorizedError
//	404: body:NotFoundError
func (h *ArgoHandler) Connection(w http.ResponseWriter, r *http.Request) {
	id, environmentID, ok := h.target(w, r)
	if !ok {
		return
	}
	data, err := h.repo.ArgoConnection(r.Context(), id, environmentID)
	if errors.Is(err, sql.ErrNoRows) {
		RespondJSON(w, 200, nil)
		return
	}
	if err != nil {
		argoError(w, err)
		return
	}
	RespondJSON(w, 200, data)
}

// swagger:route PUT /projects/{id}/argocd/connection argocd saveArgoConnection
//
// Link an existing ArgoCD Application and derive its destination.
// Global administrators can authorize and link a target with new_target.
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
//	200: body:ArgoConnection
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	409: body:ConflictError
//	422: body:ErrorResponse
func (h *ArgoHandler) Save(w http.ResponseWriter, r *http.Request) {
	id, ok := h.project(w, r)
	if !ok {
		return
	}
	var input argoConnectionRequest
	if !readJSONBool(w, r, &input) {
		return
	}
	if input.Revision < 0 {
		argoError(w, argocd.ErrInvalid)
		return
	}
	if input.NewTarget != nil {
		h.authorizeConnection(w, r, id, input)
		return
	}
	data, err := h.repo.SaveArgoConnection(
		r.Context(),
		id,
		input.Revision,
		input.EnvironmentID,
		input.Config,
		input.GrantID,
	)
	if err != nil {
		argoError(w, err)
		return
	}
	RespondJSON(w, 200, data)
}

func (h *ArgoHandler) authorizeConnection(
	w http.ResponseWriter,
	r *http.Request,
	id int64,
	input argoConnectionRequest,
) {
	if !canAuthorizeArgoTarget(r.Context()) {
		RespondError(w, 403, "Global administrator permission required")
		return
	}
	if input.GrantID != "" || input.Config != (argocd.Config{}) {
		argoError(w, argocd.ErrInvalid)
		return
	}
	connection, err := h.repo.AuthorizeArgoConnection(
		r.Context(), id, input.Revision, input.EnvironmentID, *input.NewTarget,
	)
	if err != nil {
		argoError(w, err)
		return
	}
	audit.SetArgoTargetAuthorization(r, connection)
	RespondJSON(w, 200, connection)
}

func canAuthorizeArgoTarget(ctx context.Context) bool {
	return auth.RoleFromContext(ctx) == "admin" && auth.ScopedTokenID(ctx) == ""
}

// swagger:route DELETE /projects/{id}/argocd/connection argocd removeArgoConnection
//
// Unlink a connection without deleting its Application or workloads.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	204: description:Connection removed
//	401: body:UnauthorizedError
//	409: body:ConflictError
func (h *ArgoHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id, environmentID, ok := h.target(w, r)
	if !ok {
		return
	}
	revision, err := strconv.ParseInt(r.URL.Query().Get("revision"), 10, 64)
	if err != nil || revision <= 0 {
		argoError(w, argocd.ErrInvalid)
		return
	}
	if err := h.repo.RemoveArgoConnection(r.Context(), id, revision, environmentID); err != nil {
		argoError(w, err)
		return
	}
	w.WriteHeader(204)
}

// swagger:route POST /projects/{id}/argocd/applications argocd discoverArgoApplications
//
// List existing Applications visible to the supplied scoped credential.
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
//	200: body:ArgoApplications
//	401: body:UnauthorizedError
//	422: body:ValidationError
func (h *ArgoHandler) Discover(w http.ResponseWriter, r *http.Request) {
	id, ok := h.project(w, r)
	if !ok {
		return
	}
	var input argoConnectionRequest
	if !readJSONBool(w, r, &input) {
		return
	}
	if input.NewTarget != nil || input.EnvironmentID < 0 {
		argoError(w, argocd.ErrInvalid)
		return
	}
	environmentID, err := handler.ParseArgoEnvironmentID(
		r.URL.Query().Get("environment_id"),
	)
	if err != nil {
		argoError(w, err)
		return
	}
	if input.EnvironmentID > 0 {
		if environmentID > 0 && environmentID != input.EnvironmentID {
			argoError(w, argocd.ErrInvalid)
			return
		}
		environmentID = input.EnvironmentID
	}
	if input.GrantID != "" {
		if input.Config != (argocd.Config{}) {
			argoError(w, argocd.ErrInvalid)
			return
		}
		apps, err := h.repo.DiscoverArgoInstanceApplication(
			r.Context(), id, environmentID, input.GrantID,
		)
		if err != nil {
			argoError(w, err)
			return
		}
		RespondJSON(w, 200, apps)
		return
	}
	apps, err := h.repo.DiscoverArgoApplications(
		r.Context(),
		id,
		input.Config,
		environmentID,
	)
	if err != nil {
		argoError(w, err)
		return
	}
	RespondJSON(w, 200, apps)
}

// swagger:route GET /projects/{id}/argocd/instances argocd listProjectArgoInstances
//
// List the instance and Application targets allowed for this project.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:[]ArgoInstanceGrant
//	401: body:UnauthorizedError
func (h *ArgoHandler) InstanceTargets(w http.ResponseWriter, r *http.Request) {
	id, ok := h.project(w, r)
	if !ok {
		return
	}
	targets, err := h.repo.ProjectArgoInstanceGrants(r.Context(), id)
	if err != nil {
		argoError(w, err)
		return
	}
	RespondJSON(w, 200, targets)
}

// swagger:route GET /projects/{id}/argocd/sync-plan argocd getArgoSyncPlan
//
// Read the exact Application identity, destination, and resolved source revisions.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:ArgoSyncPlan
//	401: body:UnauthorizedError
//	409: body:ConflictError
//	422: body:ErrorResponse
func (h *ArgoHandler) Plan(w http.ResponseWriter, r *http.Request) {
	id, environmentID, ok := h.target(w, r)
	if !ok {
		return
	}
	if !auth.CanDeploy(r.Context()) {
		RespondError(w, 403, "Deployment permission required")
		return
	}
	plan, err := h.repo.ArgoSyncPlan(r.Context(), id, environmentID)
	if err != nil {
		argoError(w, err)
		return
	}
	RespondJSON(w, 200, plan)
}

// swagger:route GET /projects/{id}/argocd/syncs/{syncId} argocd getArgoSyncRecord
//
// Read the approved destination, source revision, and operation acknowledgement.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:ArgoSyncRecord
//	401: body:UnauthorizedError
//	404: body:NotFoundError
func (h *ArgoHandler) Record(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.project(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "syncId"), 10, 64)
	if err != nil || id <= 0 {
		RespondError(w, 400, "Invalid synchronization ID")
		return
	}
	record, err := h.repo.ArgoSyncRecord(r.Context(), projectID, id)
	if err != nil {
		argoError(w, err)
		return
	}
	RespondJSON(w, 200, record)
}

// swagger:route POST /projects/{id}/argocd/sync argocd createArgoSync
//
// Request an approved sync through ArgoCD using an existing or frozen package source.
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
//	201: body:Deployment
//	401: body:UnauthorizedError
//	409: body:ConflictError
//	422: body:ValidationError
func (h *ArgoHandler) Sync(w http.ResponseWriter, r *http.Request) {
	id, ok := h.project(w, r)
	if !ok {
		return
	}
	if !auth.CanDeploy(r.Context()) {
		RespondError(w, 403, "Deployment permission required")
		return
	}
	var input repository.ArgoSyncInput
	if !readJSONBool(w, r, &input) {
		return
	}
	input.ActorID = auth.UserFromContext(r.Context()).ID
	request, ok := creationIdempotency(w, r, id, "argocd_sync", input)
	if !ok || replayCreation(w, r, h.repo, request) {
		return
	}
	result, err := h.repo.CreateArgoSync(r.Context(), id, input, request)
	if err != nil {
		if replayCreation(w, r, h.repo, request) {
			return
		}
		argoError(w, err)
		return
	}
	h.deployments.startLocalDeployment(result)
	RespondJSON(w, 201, result.Deployment)
}
