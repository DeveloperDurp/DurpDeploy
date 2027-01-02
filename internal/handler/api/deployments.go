package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gate"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/httpstream"
	"durpdeploy/internal/provenance"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/roles"
	"durpdeploy/internal/runner"
)

const invalidDeploymentIDMessage = "Invalid deployment ID"
const deploymentNotFoundMessage = "Deployment not found"

const projectNotFoundMessage = "Project not found"

type DeploymentHandler struct {
	repo   *repository.Repository
	runner *runner.DeploymentRunner
}

func NewDeploymentHandler(
	repo *repository.Repository,
	r *runner.DeploymentRunner,
) *DeploymentHandler {
	return &DeploymentHandler{repo: repo, runner: r}
}

type optionalStepSelection struct {
	present   bool
	null      bool
	nullIndex bool
	value     repository.StepSelectionRequest
}

func (o *optionalStepSelection) UnmarshalJSON(data []byte) error {
	o.present = true
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		o.null = true
		return nil
	}
	var raw struct {
		SnapshotSHA256 string `json:"snapshot_sha256"`
		StepIndices    []*int `json:"step_indices"`
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return err
	}
	indices := make([]int, 0, len(raw.StepIndices))
	for _, ptr := range raw.StepIndices {
		if ptr == nil {
			o.nullIndex = true
			return nil
		}
		indices = append(indices, *ptr)
	}
	o.value = repository.StepSelectionRequest{
		SnapshotSHA256: raw.SnapshotSHA256,
		StepIndices:    indices,
	}
	return nil
}

func (o optionalStepSelection) normalize() (*repository.StepSelectionRequest, error) {
	switch {
	case !o.present:
		return nil, nil
	case o.null:
		return nil, errors.New("selection must not be null")
	case o.nullIndex:
		return nil, errors.New("selection step_indices must not contain null")
	}
	normalized, err := repository.NormalizedStepSelection(o.value)
	if err != nil {
		return nil, err
	}
	return &normalized, nil
}

type deploymentCreateRequest struct {
	ReleaseID        int64                 `json:"release_id"`
	EnvironmentID    int64                 `json:"environment_id"`
	AnsibleCheckMode bool                  `json:"ansible_check_mode,omitempty"`
	Selection        optionalStepSelection `json:"selection,omitempty"`
}

type deploymentCreateIdempotencyBody struct {
	ReleaseID        int64                            `json:"release_id"`
	EnvironmentID    int64                            `json:"environment_id"`
	AnsibleCheckMode bool                             `json:"ansible_check_mode,omitempty"`
	Selection        *repository.StepSelectionRequest `json:"selection,omitempty"`
}

func (h *DeploymentHandler) loadDeploymentSelectionSummary(
	ctx context.Context,
	deployment db.Deployment,
	releaseStepsJSON string,
) (*repository.FrozenStepSelection, []repository.DeploymentStepSummary, error) {
	if deployment.Operation == repository.ArgoSyncOperation {
		return nil, nil, nil
	}
	source, err := h.repo.Queries.GetDeploymentStepSource(ctx, deployment.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}
	stepsJSON := releaseStepsJSON
	selectionJSON := ""
	if err == nil {
		stepsJSON = source.StepsJson
		selectionJSON = source.SelectionJson
	}
	rows, err := h.repo.Queries.ListDeploymentSteps(ctx, deployment.ID)
	if err != nil {
		return nil, nil, err
	}
	selection := repository.ReadDeploymentStepSelection(
		stepsJSON,
		selectionJSON,
		rows,
	)
	steps := repository.BuildDeploymentStepSummaries(selection, rows)
	return &selection, steps, nil
}

func deploymentIDFromRequest(r *http.Request) (int64, error) {
	if v := chi.URLParam(r, "depId"); v != "" {
		return strconv.ParseInt(v, 10, 64)
	}
	return strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
}

// swagger:route POST /projects/{id}/deployments deployments createDeployment
//
// Start a deployment.
// Missing parents return 404. Parents removed during admission return 409.
//
//	Consumes:
//	- application/json
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  201: body:Deployment
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *DeploymentHandler) CreateDeployment(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		RespondError(w, http.StatusBadRequest, "Invalid project ID")
		return
	}

	var req deploymentCreateRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	if req.ReleaseID == 0 || req.EnvironmentID == 0 {
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			"release_id and environment_id are required",
		)
		return
	}
	isExecToken := auth.IsExecuteToken(r.Context())
	if isExecToken && (req.Selection.present || req.AnsibleCheckMode) {
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			"Execute tokens cannot override deployment execution settings",
		)
		return
	}
	selection, err := req.Selection.normalize()
	if err != nil {
		RespondError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	idempotencyBody := deploymentCreateIdempotencyBody{
		ReleaseID:        req.ReleaseID,
		EnvironmentID:    req.EnvironmentID,
		AnsibleCheckMode: req.AnsibleCheckMode,
		Selection:        selection,
	}
	idempotencyOp := "deployment"
	if isExecToken {
		idempotencyOp = "deployment_exec"
	}
	request, ok := creationIdempotency(
		w, r, projectID, idempotencyOp, idempotencyBody,
	)
	if !ok || replayCreation(w, r, h.repo, request) {
		return
	}

	release, err := h.repo.Queries.GetDeploymentRelease(
		r.Context(),
		req.ReleaseID,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			RespondError(w, http.StatusNotFound, releaseNotFoundMessage)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if release.ProjectID != projectID {
		RespondError(w, http.StatusNotFound, releaseNotFoundMessage)
		return
	}
	project, err := h.repo.Queries.GetProject(r.Context(), projectID)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if _, err := h.repo.Queries.GetEnvironment(
		r.Context(),
		req.EnvironmentID,
	); err != nil {
		if err == sql.ErrNoRows {
			RespondError(w, http.StatusNotFound, "Environment not found")
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	blocked, reason, requiresApproval, err := gate.CheckAndApproval(
		r.Context(), h.repo.Queries, project, release, req.EnvironmentID,
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if blocked {
		RespondError(w, http.StatusUnprocessableEntity, reason)
		return
	}
	status := "pending"
	if requiresApproval {
		status = "pending_approval"
	}

	result, err := h.repo.CreateDeploymentIdempotentWithSelectionForToken(
		r.Context(),
		db.CreateDeploymentParams{
			ReleaseID:        req.ReleaseID,
			EnvironmentID:    req.EnvironmentID,
			Status:           status,
			AnsibleCheckMode: repository.AnsibleCheckMode(req.AnsibleCheckMode),
		},
		request,
		selection,
		auth.TokenInvocationFromContext(r.Context()),
	)
	if err != nil {
		if !replayCreation(w, r, h.repo, request) {
			writeDeploymentCreateError(w, err)
		}
		return
	}

	h.startLocalDeployment(result)

	audit.SetReleaseProvenance(r, release)
	audit.SetDeploymentExecutionAudit(
		r, projectID, req.ReleaseID, req.EnvironmentID, result.Deployment.ID,
	)
	if result.StepSelection != nil {
		audit.SetDeploymentStepSelection(r, *result.StepSelection)
	}
	if isExecToken {
		RespondJSON(w, http.StatusCreated, executeDeploymentSummary{
			ID:            result.Deployment.ID,
			ProjectID:     projectID,
			ReleaseID:     result.Deployment.ReleaseID,
			EnvironmentID: result.Deployment.EnvironmentID,
			Status:        result.Deployment.Status,
			CreatedAt:     result.Deployment.CreatedAt,
			StartedAt:     nullInt64Ptr(result.Deployment.StartedAt),
			FinishedAt:    nullInt64Ptr(result.Deployment.FinishedAt),
		})
		return
	}
	RespondJSON(w, http.StatusCreated, result.APIResponse())
}

func writeDeploymentCreateError(w http.ResponseWriter, err error) {
	if writeArtifactError(w, err) {
		return
	}
	switch {
	case errors.Is(err, repository.ErrTokenExecutionDenied):
		RespondError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, repository.ErrInvalidStepSelection):
		RespondError(w, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, repository.ErrStaleStepSelection):
		RespondError(w, http.StatusConflict, err.Error())
	case errors.Is(err, sql.ErrNoRows):
		RespondError(w, http.StatusNotFound, releaseNotFoundMessage)
	case errors.Is(err, repository.ErrLegacyServerStep):
		RespondError(
			w,
			http.StatusConflict,
			repository.ErrLegacyServerStep.Error(),
		)
	default:
		RespondError(w, http.StatusInternalServerError, err.Error())
	}
}

// swagger:route GET /deployments deployments listAllDeployments
//
// List deployments in projects accessible to the caller. Global admins see all projects.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Parameters:
//	  + name: project_id
//	    in: query
//	    description: Positive project ID; inaccessible or nonexistent projects return an empty list.
//	    type: integer
//	    format: int64
//
//	Responses:
//	  200: body:DeploymentListResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  500: body:ServerError

// swagger:route GET /projects/{id}/deployments deployments listDeployments
//
// List deployments for a project.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:DeploymentListResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *DeploymentHandler) ListDeployments(
	w http.ResponseWriter,
	r *http.Request,
) {
	query, err := handler.ParseListQuery(r.URL.Query())
	if err != nil {
		RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	user := auth.UserFromContext(r.Context())
	if user == nil {
		RespondError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	var isAdmin int64
	if user.Role == "admin" {
		isAdmin = 1
	}
	fProjectID, ok := h.deploymentProjectFilter(w, r)
	if !ok {
		return
	}
	limit, offset, ok := parsePagination(w, r)
	if !ok {
		return
	}

	f, ok := parseDeploymentFilters(w, r)
	if !ok {
		return
	}

	if auth.IsExecuteToken(r.Context()) {
		h.listExecuteTokenDeployments(
			w, r, user, isAdmin, handler.ListSearchPattern(query),
			fProjectID, f.EnvID, f.Status, f.FromUnix, f.ToUnix, limit, offset,
		)
		return
	}

	deployments, total, err := h.repo.DeploymentHistoryPage(
		r.Context(),
		db.ListDeploymentsWithRefsFilteredParams{
			FQuery:     handler.ListSearchPattern(query),
			TokenID:    auth.ScopedTokenID(r.Context()),
			UserID:     user.ID,
			IsAdmin:    isAdmin,
			FProjectID: fProjectID,
			FEnvID:     f.EnvID,
			FStatus:    f.Status,
			FFromUnix:  f.FromUnix,
			FToUnix:    f.ToUnix,
			PageOffset: offset,
			PageLimit:  limit,
		},
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	items := make([]any, len(deployments))
	for i, d := range deployments {
		items[i] = d
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	})
}

func parseDeploymentFilters(
	w http.ResponseWriter,
	r *http.Request,
) (handler.DeploymentsFilter, bool) {
	var f handler.DeploymentsFilter
	q := r.URL.Query()
	if v := q.Get("env_id"); v != "" {
		envID, err := strconv.ParseInt(v, 10, 64)
		if err != nil || envID <= 0 {
			RespondError(
				w,
				http.StatusBadRequest,
				"env_id must be a positive integer",
			)
			return f, false
		}
		f.EnvID = sql.NullInt64{Int64: envID, Valid: true}
	}
	if v := q.Get("status"); v != "" {
		f.Status = sql.NullString{String: v, Valid: true}
	}
	for _, bound := range []struct {
		name string
		dest *sql.NullInt64
	}{{"from", &f.FromUnix}, {"to", &f.ToUnix}} {
		if v := q.Get(bound.name); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				RespondError(
					w,
					http.StatusBadRequest,
					bound.name+" must be a unix timestamp",
				)
				return f, false
			}
			*bound.dest = sql.NullInt64{Int64: n, Valid: true}
		}
	}
	return f, true
}

func (h *DeploymentHandler) listExecuteTokenDeployments(
	w http.ResponseWriter,
	r *http.Request,
	user *db.User,
	isAdmin int64,
	fQuery sql.NullString,
	fProjectID, fEnvID sql.NullInt64,
	fStatus sql.NullString,
	fFromUnix, fToUnix sql.NullInt64,
	limit, offset int64,
) {
	token := auth.TokenFromContext(r.Context())
	if token == nil || token.Execute == nil || !token.Execute.AllowProjects ||
		!roles.AtLeast(user.Role, "deployer") {
		RespondError(
			w,
			http.StatusForbidden,
			"token is not authorized for project deployment execution",
		)
		return
	}
	scopedOnly := int64(0)
	if token.Execute.Coverage == repository.ExecuteCoverageScoped {
		scopedOnly = 1
	}
	tokenID := sql.NullString{String: token.ID, Valid: true}
	rows, err := h.repo.Queries.ListDeploymentsByInvokingTokenFiltered(
		r.Context(),
		db.ListDeploymentsByInvokingTokenFilteredParams{
			InvokingTokenID: tokenID,
			FQuery:          fQuery,
			ScopedOnly:      scopedOnly,
			IsAdmin:         isAdmin,
			UserID:          user.ID,
			FProjectID:      fProjectID,
			FEnvID:          fEnvID,
			FStatus:         fStatus,
			FFromUnix:       fFromUnix,
			FToUnix:         fToUnix,
			PageLimit:       limit,
			PageOffset:      offset,
		},
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	total, err := h.repo.Queries.CountDeploymentsByInvokingTokenFiltered(
		r.Context(),
		db.CountDeploymentsByInvokingTokenFilteredParams{
			InvokingTokenID: tokenID,
			FQuery:          fQuery,
			ScopedOnly:      scopedOnly,
			IsAdmin:         isAdmin,
			UserID:          user.ID,
			FProjectID:      fProjectID,
			FEnvID:          fEnvID,
			FStatus:         fStatus,
			FFromUnix:       fFromUnix,
			FToUnix:         fToUnix,
		},
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	items := make([]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, executeDeploymentSummary{
			ID:              row.ID,
			ProjectID:       row.ProjectID,
			ProjectName:     row.ProjectName,
			ReleaseID:       row.ReleaseID,
			ReleaseVersion:  row.ReleaseVersion,
			EnvironmentID:   row.EnvironmentID,
			EnvironmentName: row.EnvironmentName,
			Status:          row.Status,
			CreatedAt:       row.CreatedAt,
			StartedAt:       nullInt64Ptr(row.StartedAt),
			FinishedAt:      nullInt64Ptr(row.FinishedAt),
		})
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	})
}

func (h *DeploymentHandler) deploymentProjectFilter(
	w http.ResponseWriter,
	r *http.Request,
) (sql.NullInt64, bool) {
	if idStr := chi.URLParam(r, "id"); idStr != "" {
		projectID, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			RespondError(w, http.StatusBadRequest, "Invalid project ID")
			return sql.NullInt64{}, false
		}
		if _, err := h.repo.Queries.GetProject(
			r.Context(),
			projectID,
		); err != nil {
			if err == sql.ErrNoRows {
				RespondError(w, http.StatusNotFound, projectNotFoundMessage)
				return sql.NullInt64{}, false
			}
			RespondError(w, http.StatusInternalServerError, err.Error())
			return sql.NullInt64{}, false
		}
		return sql.NullInt64{Int64: projectID, Valid: true}, true
	}
	if value := r.URL.Query().Get("project_id"); value != "" {
		projectID, err := strconv.ParseInt(value, 10, 64)
		if err != nil || projectID <= 0 {
			RespondError(w, http.StatusBadRequest,
				"project_id must be a positive integer")
			return sql.NullInt64{}, false
		}
		return sql.NullInt64{Int64: projectID, Valid: true}, true
	}
	return sql.NullInt64{}, true
}

// swagger:route GET /deployments/{id} deployments getDeployment
//
// Get a deployment.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:Deployment
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *DeploymentHandler) GetDeployment(
	w http.ResponseWriter,
	r *http.Request,
) {
	depID, err := deploymentIDFromRequest(r)
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidDeploymentIDMessage)
		return
	}

	deployment, err := h.repo.Queries.GetDeployment(r.Context(), depID)
	if err != nil {
		if err == sql.ErrNoRows {
			RespondError(w, http.StatusNotFound, deploymentNotFoundMessage)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	queue, err := auth.ReadDeploymentQueue(r.Context(), h.repo, depID)
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot read deployment queue",
		)
		return
	}
	deployment.Status = queue.Status
	deployment.WindowOpensAt = queue.WindowOpensAt
	deployment.WindowOverride = queue.WindowOverride
	release, err := h.repo.Queries.GetRelease(r.Context(), deployment.ReleaseID)
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot read release provenance",
		)
		return
	}
	if auth.IsExecuteToken(r.Context()) {
		RespondJSON(w, http.StatusOK, executeDeploymentSummary{
			ID:            deployment.ID,
			ProjectID:     release.ProjectID,
			ReleaseID:     deployment.ReleaseID,
			EnvironmentID: deployment.EnvironmentID,
			Status:        queue.Status,
			QueuePosition: queue.QueuePosition,
			CreatedAt:     deployment.CreatedAt,
			StartedAt:     nullInt64Ptr(deployment.StartedAt),
			FinishedAt:    nullInt64Ptr(deployment.FinishedAt),
		})
		return
	}
	stepSelection, stepSummaries, err := h.loadDeploymentSelectionSummary(
		r.Context(), deployment, release.StepsJson,
	)
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot read deployment steps",
		)
		return
	}
	lineage, err := h.repo.DeploymentStepRetryLineage(r.Context(), depID)
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot read step retry lineage",
		)
		return
	}
	RespondJSON(w, http.StatusOK, struct {
		db.Deployment
		auth.DeploymentQueueInfo
		Provenance    provenance.Source                    `json:"provenance"`
		StepSelection *repository.FrozenStepSelection      `json:"step_selection,omitempty"`
		Steps         []repository.DeploymentStepSummary   `json:"steps,omitempty"`
		StepRetry     *repository.DeploymentStepRetryInfo  `json:"step_retry,omitempty"`
		StepRetries   []repository.DeploymentStepRetryInfo `json:"step_retries,omitempty"`
	}{
		Deployment:          deployment,
		DeploymentQueueInfo: queue,
		Provenance:          provenance.FromRelease(release),
		StepSelection:       stepSelection,
		Steps:               stepSummaries,
		StepRetry:           lineage.Parent,
		StepRetries:         lineage.Retries,
	})
}

// GetDeploymentStatus returns the current deployment status.
// swagger:route GET /deployments/{id}/status deployments getDeploymentStatus
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:DeploymentStatusResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *DeploymentHandler) GetDeploymentStatus(
	w http.ResponseWriter,
	r *http.Request,
) {
	depID, err := deploymentIDFromRequest(r)
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidDeploymentIDMessage)
		return
	}

	_, err = h.repo.Queries.GetDeployment(r.Context(), depID)
	if err != nil {
		if err == sql.ErrNoRows {
			RespondError(w, http.StatusNotFound, deploymentNotFoundMessage)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	waiting, err := h.repo.Queries.DeploymentWaitingForAgents(
		r.Context(),
		depID,
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	queue, err := auth.ReadDeploymentQueue(r.Context(), h.repo, depID)
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot read deployment queue",
		)
		return
	}
	if auth.IsExecuteToken(r.Context()) {
		RespondJSON(w, http.StatusOK, struct {
			Status           string `json:"status"`
			WaitingForAgents bool   `json:"waiting_for_agents"`
			QueuePosition    int64  `json:"queue_position"`
		}{
			Status:           queue.Status,
			WaitingForAgents: waiting != 0,
			QueuePosition:    queue.QueuePosition,
		})
		return
	}
	RespondJSON(w, http.StatusOK, struct {
		Status           string `json:"status"`
		WaitingForAgents bool   `json:"waiting_for_agents"`
		WindowOpensAt    int64  `json:"window_opens_at,omitempty"`
		WindowOverride   int64  `json:"window_override,omitempty"`
		auth.DeploymentQueueInfo
	}{
		WindowOpensAt:       queue.WindowOpensAt,
		WindowOverride:      queue.WindowOverride,
		Status:              queue.Status,
		WaitingForAgents:    waiting != 0,
		DeploymentQueueInfo: queue,
	})
}

// ApproveDeployment approves a deployment pending approval.
// swagger:route POST /deployments/{id}/approve deployments approveDeployment
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  200: body:DeploymentActionStatusResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  500: body:ServerError
func (h *DeploymentHandler) ApproveDeployment(
	w http.ResponseWriter,
	r *http.Request,
) {
	user := auth.UserFromContext(r.Context())
	if user == nil || user.Role != "admin" {
		RespondError(w, http.StatusForbidden, "Admin access required")
		return
	}

	depID, err := deploymentIDFromRequest(r)
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidDeploymentIDMessage)
		return
	}

	deployment, err := h.repo.Queries.GetDeployment(r.Context(), depID)
	if err != nil {
		if err == sql.ErrNoRows {
			RespondError(w, http.StatusNotFound, deploymentNotFoundMessage)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if deployment.Status != "pending_approval" {
		RespondError(
			w,
			http.StatusBadRequest,
			"Deployment is not pending approval",
		)
		return
	}
	approve := h.repo.ApproveDeployment
	if canAuthorizeArgoTarget(r.Context()) {
		approve = h.repo.ApproveDeploymentAsGlobalAdmin
	}

	result, err := approve(
		r.Context(),
		db.CreateApprovalParams{
			DeploymentID: depID,
			ApprovedBy:   user.Name,
			ApproverUserID: sql.NullInt64{
				Int64: user.ID,
				Valid: true,
			},
			RequiredApproverRole: "admin",
		},
	)
	if err != nil {
		if errors.Is(err, repository.ErrArgoInstanceAccess) {
			RespondError(
				w,
				http.StatusForbidden,
				"Global administrator permission required for AppProject updates",
			)
			return
		}
		if errors.Is(err, repository.ErrDeploymentApprovalConflict) {
			RespondError(w, http.StatusConflict, err.Error())
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.startLocalDeployment(result)

	RespondJSON(
		w,
		http.StatusOK,
		map[string]string{"status": result.Deployment.Status},
	)
}

// RedeployDeployment creates a new deployment from a terminal one.
// swagger:route POST /deployments/{id}/redeploy deployments redeployDeployment
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  201: body:Deployment
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *DeploymentHandler) RedeployDeployment(
	w http.ResponseWriter,
	r *http.Request,
) {
	deployment, ok := h.loadRepeatDeployment(w, r)
	if !ok {
		return
	}
	if deployment.Status != "succeeded" && deployment.Status != "failed" &&
		deployment.Status != "cancelled" && deployment.Status != "rejected" &&
		deployment.Status != "expired" && deployment.Status != "cleanup_unconfirmed" {
		RespondError(
			w,
			http.StatusConflict,
			"Can only redeploy terminal deployments",
		)
		return
	}
	h.createDeploymentFromSource(w, r, deployment, sql.NullString{})
}

// swagger:route POST /deployments/{id}/cancel deployments cancelDeployment
//
// Cancel a queued, held, or running deployment.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  200: body:DeploymentActionStatusResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *DeploymentHandler) CancelDeployment(
	w http.ResponseWriter,
	r *http.Request,
) {
	depID, err := deploymentIDFromRequest(r)
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidDeploymentIDMessage)
		return
	}

	deployment, err := h.repo.Queries.GetDeployment(r.Context(), depID)
	if err != nil {
		if err == sql.ErrNoRows {
			RespondError(w, http.StatusNotFound, deploymentNotFoundMessage)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	result, err := h.runner.CancelDeployment(r.Context(), deployment)
	switch {
	case result.Kind == runner.CancellationIneligible:
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			"Cannot cancel a deployment that is not running",
		)
		return
	case err != nil:
		respondDeploymentCancellationError(w, result.Kind, err)
		return
	case result.Kind == runner.CancellationRemote,
		deployment.Operation == repository.ArgoSyncOperation:
		updated, err := h.repo.Queries.GetDeployment(r.Context(), depID)
		if err != nil {
			RespondError(w, http.StatusInternalServerError, err.Error())
			return
		}
		result.Status = updated.Status
	}
	if release, err := h.repo.Queries.GetRelease(
		r.Context(), deployment.ReleaseID,
	); err == nil {
		audit.SetDeploymentExecutionAudit(
			r, release.ProjectID, deployment.ReleaseID,
			deployment.EnvironmentID, deployment.ID,
		)
	}
	RespondJSON(w, http.StatusOK, map[string]string{"status": result.Status})
}

func respondDeploymentCancellationError(
	w http.ResponseWriter,
	kind runner.DeploymentCancellationKind,
	err error,
) {
	switch {
	case kind == runner.CancellationPrestart:
		RespondError(w, http.StatusConflict,
			"Cannot cancel deployment in its current state")
	case kind == runner.CancellationArtifact:
		RespondError(w, http.StatusConflict, "Artifact cancellation failed")
	case kind == runner.CancellationRemote &&
		errors.Is(err, repository.ErrRemoteLifecycleConflict):
		RespondError(w, http.StatusUnprocessableEntity,
			"Cannot cancel a deployment in its current state")
	case kind == runner.CancellationLocal:
		RespondError(w, http.StatusBadRequest, err.Error())
	default:
		RespondError(w, http.StatusInternalServerError, err.Error())
	}
}

// swagger:route POST /deployments/{id}/retry deployments retryDeployment
//
// Retry a failed or cancelled deployment.
// Recheck lifecycle promotion and approval gates before retrying.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  201: body:Deployment
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *DeploymentHandler) RetryDeployment(
	w http.ResponseWriter,
	r *http.Request,
) {
	deployment, ok := h.loadRepeatDeployment(w, r)
	if !ok {
		return
	}
	if deployment.Status != "failed" && deployment.Status != "cancelled" &&
		deployment.Status != "rejected" &&
		deployment.Status != "expired" && deployment.Status != "cleanup_unconfirmed" {
		RespondError(
			w,
			http.StatusBadRequest,
			"Can only retry failed or cancelled deployments",
		)
		return
	}

	h.createDeploymentFromSource(w, r, deployment, sql.NullString{
		String: fmt.Sprintf("Retry of #%d", deployment.ID),
		Valid:  true,
	})
}

func (h *DeploymentHandler) loadRepeatDeployment(
	w http.ResponseWriter,
	r *http.Request,
) (db.Deployment, bool) {
	depID, err := deploymentIDFromRequest(r)
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidDeploymentIDMessage)
		return db.Deployment{}, false
	}

	deployment, err := h.repo.Queries.GetDeployment(r.Context(), depID)
	if err != nil {
		if err == sql.ErrNoRows {
			RespondError(w, http.StatusNotFound, deploymentNotFoundMessage)
			return db.Deployment{}, false
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return db.Deployment{}, false
	}
	return deployment, true
}

func (h *DeploymentHandler) createDeploymentFromSource(
	w http.ResponseWriter,
	r *http.Request,
	deployment db.Deployment,
	note sql.NullString,
) {
	if deployment.Operation == repository.ArgoSyncOperation {
		RespondError(
			w,
			http.StatusConflict,
			repository.ErrArgoOperation.Error(),
		)
		return
	}
	release, err := h.repo.Queries.GetDeploymentRelease(
		r.Context(),
		deployment.ReleaseID,
	)
	if err != nil {
		RespondError(w, http.StatusNotFound, releaseNotFoundMessage)
		return
	}
	project, err := h.repo.Queries.GetProject(r.Context(), release.ProjectID)
	if err != nil {
		RespondError(w, http.StatusNotFound, projectNotFoundMessage)
		return
	}
	blocked, reason, requiresApproval, err := gate.CheckAndApproval(
		r.Context(),
		h.repo.Queries,
		project,
		release,
		deployment.EnvironmentID,
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if blocked {
		RespondError(w, http.StatusUnprocessableEntity, reason)
		return
	}

	initialStatus := "pending"
	if requiresApproval {
		initialStatus = "pending_approval"
	}
	result, err := h.repo.CreateDeploymentFromDeploymentForToken(
		r.Context(),
		db.CreateDeploymentParams{
			ReleaseID:     deployment.ReleaseID,
			EnvironmentID: deployment.EnvironmentID,
			Status:        initialStatus,
			Note:          note,
		},
		deployment.ID,
		auth.TokenInvocationFromContext(r.Context()),
	)
	if err != nil {
		if errors.Is(err, repository.ErrTokenExecutionDenied) {
			RespondError(w, http.StatusForbidden, err.Error())
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(
				w,
				http.StatusNotFound,
				"Release or source deployment not found",
			)
			return
		}
		if errors.Is(err, repository.ErrStepRetryWholeDeploymentRepeat) {
			RespondError(
				w,
				http.StatusUnprocessableEntity,
				repository.ErrStepRetryWholeDeploymentRepeat.Error(),
			)
			return
		}
		if errors.Is(err, repository.ErrContainerCleanupUnconfirmed) {
			RespondError(
				w,
				http.StatusConflict,
				repository.ErrContainerCleanupUnconfirmed.Error(),
			)
			return
		}
		if writeArtifactError(w, err) {
			return
		}
		if errors.Is(err, repository.ErrLegacyServerStep) {
			RespondError(
				w,
				http.StatusConflict,
				repository.ErrLegacyServerStep.Error(),
			)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	h.startLocalDeployment(result)
	audit.SetDeploymentExecutionAudit(
		r, release.ProjectID, result.Deployment.ReleaseID,
		result.Deployment.EnvironmentID, result.Deployment.ID,
	)
	if result.StepSelection != nil {
		audit.SetDeploymentStepSelection(r, *result.StepSelection)
	}
	if auth.IsExecuteToken(r.Context()) {
		RespondJSON(w, http.StatusCreated, executeDeploymentSummary{
			ID:            result.Deployment.ID,
			ProjectID:     release.ProjectID,
			ReleaseID:     result.Deployment.ReleaseID,
			EnvironmentID: result.Deployment.EnvironmentID,
			Status:        result.Deployment.Status,
			CreatedAt:     result.Deployment.CreatedAt,
			StartedAt:     nullInt64Ptr(result.Deployment.StartedAt),
			FinishedAt:    nullInt64Ptr(result.Deployment.FinishedAt),
		})
		return
	}
	RespondJSON(w, http.StatusCreated, result.APIResponse())
}

func (h *DeploymentHandler) startLocalDeployment(
	result repository.DeploymentResult,
) {
	if result.Mode != repository.ExecutionLocal ||
		result.Deployment.Status != "pending" {
		return
	}
	deployment := result.Deployment
	go h.runner.Run(
		context.Background(),
		deployment.ID,
		deployment.ReleaseID,
		deployment.EnvironmentID,
	)
}

// swagger:route GET /deployments/{id}/logs deployments listDeploymentLogs
//
// List all deployment logs as a complete JSON array.
// Unscoped rows come first by created_at descending, then id descending.
// Legacy remote rows follow in producer sequence order, then scoped step rows
// by created_at descending, then id descending. This is not global ID order.
// Query parameters, including limit, do not bound this route.
// Use /deployments/{id}/logs/page for bounded previews and ID cursors.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:DeploymentLogListResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  500: body:ServerError
func (h *DeploymentHandler) ListDeploymentLogs(
	w http.ResponseWriter,
	r *http.Request,
) {
	depID, err := deploymentIDFromRequest(r)
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidDeploymentIDMessage)
		return
	}

	logs, err := h.repo.Queries.ListDeploymentLogsByDeployment(
		r.Context(),
		depID,
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	RespondJSON(w, http.StatusOK, logs)
}

// swagger:route GET /deployments/{id}/events deployments deploymentEvents
//
// Stream deployment events as Server-Sent Events.
//
//	Produces:
//	- text/event-stream
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:StreamResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
func (h *DeploymentHandler) DeploymentEvents(
	w http.ResponseWriter,
	r *http.Request,
) {
	depID, err := deploymentIDFromRequest(r)
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidDeploymentIDMessage)
		return
	}

	httpstream.StreamTextLogs(w, r, h.repo, h.runner.Broker(), depID, false)
}

func (h *DeploymentHandler) RunNow(w http.ResponseWriter, r *http.Request) {
	id, err := deploymentIDFromRequest(r)
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidDeploymentIDMessage)
		return
	}
	if err := h.repo.RunDeploymentNow(r.Context(), id, audit.WindowOverride(r, http.StatusNoContent)); err != nil {
		handler.RunNowError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
