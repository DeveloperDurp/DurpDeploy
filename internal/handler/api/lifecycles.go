package api

import (
	"database/sql"
	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"errors"
	"net/http"

	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
)

const invalidLifecycleIDMessage = "Invalid lifecycle ID"

const lifecycleNotFoundMessage = "Lifecycle not found"

type LifecycleHandler struct {
	repo *repository.Repository
}

// swagger:route DELETE /lifecycles/{id} lifecycles deleteLifecycle
// Delete a lifecycle and its shared variables. Global admin only.
//
// Responses:
// 204: body:EmptyResponse
// 400: body:BadRequestError
// 401: body:UnauthorizedError
// 403: body:ForbiddenError
// 404: body:NotFoundError
// 500: body:ServerError
func (h *LifecycleHandler) DeleteLifecycle(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := parseParamInt(r, "id")
	if err != nil || id <= 0 {
		RespondError(w, http.StatusBadRequest, invalidLifecycleIDMessage)
		return
	}
	if _, err := h.repo.Queries.GetLifecycle(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, lifecycleNotFoundMessage)
		} else {
			RespondError(w, 500, "Could not read lifecycle")
		}
		return
	}
	if err := h.repo.DeleteLifecycle(r.Context(), id); err != nil {
		if errors.Is(err, repository.ErrLifecycleInUse) {
			RespondError(w, http.StatusConflict, err.Error())
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, lifecycleNotFoundMessage)
			return
		}
		RespondError(w, 500, "Could not delete lifecycle")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func NewLifecycleHandler(repo *repository.Repository) *LifecycleHandler {
	return &LifecycleHandler{repo: repo}
}

type lifecycleRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type lifecycleStageRequest struct {
	EnvironmentID    *int64 `json:"environment_id"`
	SortOrder        *int64 `json:"sort_order"`
	RequiresApproval *bool  `json:"requires_approval"`
	AutoDeploy       *bool  `json:"auto_deploy"`
}

type reorderStagesRequest struct {
	StageIDs []int64 `json:"stage_ids"`
}

type lifecycleResponse struct {
	Lifecycle lifecycleData       `json:"lifecycle"`
	Stages    []db.LifecycleStage `json:"stages"`
}

type lifecycleData struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	CreatedAt   int64  `json:"created_at"`
}

func toLifecycleData(lc db.Lifecycle) lifecycleData {
	return lifecycleData{
		ID:          lc.ID,
		Name:        lc.Name,
		Description: lc.Description.String,
		CreatedAt:   lc.CreatedAt,
	}
}

// swagger:route GET /lifecycles lifecycles listLifecycles
//
// List all lifecycles.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:LifecycleListResponse
//	  401: body:UnauthorizedError
//	  500: body:ServerError
func (h *LifecycleHandler) ListLifecycles(
	w http.ResponseWriter,
	r *http.Request,
) {
	limit, offset, ok := parsePagination(w, r)
	if !ok {
		return
	}
	if auth.ScopedTokenID(r.Context()) != "" {
		h.listTokenLifecycles(w, r, limit, offset)
		return
	}

	lifecycles, err := h.repo.Queries.ListLifecyclesPaginated(
		r.Context(),
		db.ListLifecyclesPaginatedParams{
			Limit:  limit,
			Offset: offset,
		},
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	total, err := h.repo.Queries.CountLifecycles(r.Context())
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	items := make([]any, len(lifecycles))
	for i, lc := range lifecycles {
		items[i] = lc
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	})
}

// swagger:route POST /lifecycles lifecycles createLifecycle
//
// Create a new lifecycle.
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
//	  201: body:Lifecycle
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  409: body:ConflictError
//	  500: body:ServerError
func (h *LifecycleHandler) CreateLifecycle(
	w http.ResponseWriter,
	r *http.Request,
) {
	var req lifecycleRequest
	if !readJSONBool(w, r, &req) {
		return
	}

	name := trimSpace(req.Name)
	if name == "" {
		RespondError(w, http.StatusBadRequest, "Name is required")
		return
	}

	lc, err := h.repo.Queries.CreateLifecycle(
		r.Context(),
		db.CreateLifecycleParams{
			Name: name,
			Description: sql.NullString{
				String: req.Description,
				Valid:  req.Description != "",
			},
		},
	)
	if err != nil {
		if handler.IsUniqueViolation(err) {
			RespondError(
				w,
				http.StatusConflict,
				"A lifecycle with this name already exists",
			)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	RespondJSON(w, http.StatusCreated, toLifecycleData(lc))
}

// swagger:route GET /lifecycles/{id} lifecycles getLifecycle
//
// Get a lifecycle with its stages.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//
// 413: body:RequestEntityTooLargeError
//
//	200: body:LifecycleResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *LifecycleHandler) GetLifecycle(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidLifecycleIDMessage)
		return
	}

	if auth.ScopedTokenID(r.Context()) != "" &&
		!h.tokenLifecycleAllowed(w, r, id) {
		return
	}
	lc, err := h.repo.Queries.GetLifecycle(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, lifecycleNotFoundMessage)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	stages, err := h.repo.Queries.ListLifecycleStages(r.Context(), id)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	RespondJSON(
		w,
		http.StatusOK,
		lifecycleResponse{Lifecycle: toLifecycleData(lc), Stages: stages},
	)
}

// swagger:route POST /lifecycles/{id}/save lifecycles saveLifecycle
//
// Save a lifecycle name and description.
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
//	  200: body:LifecycleResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  500: body:ServerError
func (h *LifecycleHandler) SaveLifecycle(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidLifecycleIDMessage)
		return
	}

	var req lifecycleRequest
	if !readJSONBool(w, r, &req) {
		return
	}

	name := trimSpace(req.Name)
	if name == "" {
		RespondError(w, http.StatusBadRequest, "Name is required")
		return
	}

	lc, err := h.repo.Queries.UpdateLifecycle(
		r.Context(),
		db.UpdateLifecycleParams{
			ID:   id,
			Name: name,
			Description: sql.NullString{
				String: req.Description,
				Valid:  req.Description != "",
			},
		},
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, "Lifecycle not found")
			return
		}
		if handler.IsUniqueViolation(err) {
			RespondError(
				w,
				http.StatusConflict,
				"A lifecycle with this name already exists",
			)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	stages, err := h.repo.Queries.ListLifecycleStages(r.Context(), id)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	RespondJSON(
		w,
		http.StatusOK,
		lifecycleResponse{Lifecycle: toLifecycleData(lc), Stages: stages},
	)
}

// swagger:route POST /lifecycles/{id}/stages lifecycles addLifecycleStage
//
// Add a stage to a lifecycle. Global admin only.
// Positive sort_order values select an unoccupied position, including gaps.
// Omitted, zero, and negative sort_order values append after the highest position.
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
//	  201: body:LifecycleStage
//	  403: body:ForbiddenError
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  409: body:ConflictError
//	  404: body:NotFoundError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *LifecycleHandler) AddStage(w http.ResponseWriter, r *http.Request) {
	id, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidLifecycleIDMessage)
		return
	}

	var req lifecycleStageRequest
	if !readJSONBool(w, r, &req) {
		return
	}

	if req.EnvironmentID == nil || *req.EnvironmentID <= 0 {
		RespondError(w, http.StatusBadRequest, "environment_id is required")
		return
	}

	sortOrder := int64(0)
	if req.SortOrder != nil {
		sortOrder = *req.SortOrder
	}

	requiresApproval := lifecycleStageApproval(req.RequiresApproval, 0)
	autoDeploy := lifecycleStageApproval(req.AutoDeploy, 0)

	stage, err := h.repo.CreateLifecycleStage(
		r.Context(),
		db.CreateLifecycleStageParams{
			LifecycleID:      id,
			EnvironmentID:    *req.EnvironmentID,
			SortOrder:        sortOrder,
			RequiresApproval: requiresApproval,
			AutoDeploy:       autoDeploy,
		},
	)
	if err != nil {
		switch {
		case errors.Is(err, repository.ErrLifecycleAutoDeployStageNotFirst):
			RespondError(w, http.StatusUnprocessableEntity, err.Error())
		case errors.Is(err, repository.ErrLifecycleEnvironmentExists),
			errors.Is(err, repository.ErrLifecycleSortOrderConflict):
			RespondError(w, http.StatusConflict, err.Error())
		case handler.IsUniqueViolation(err):
			RespondError(
				w,
				http.StatusConflict,
				"environment_id or sort_order is already in this lifecycle",
			)
		case errors.Is(err, sql.ErrNoRows):
			RespondError(w, http.StatusNotFound, lifecycleNotFoundMessage)
		default:
			RespondError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}

	audit.SetLifecycleStagePolicy(r, stage)
	RespondJSON(w, http.StatusCreated, stage)
}

// swagger:route POST /lifecycles/{id}/stages/reorder lifecycles reorderLifecycleStages
//
// Reorder lifecycle stages. Global admin only.
// Only order changes. Stage environments and approval requirements are preserved.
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
//	  200: body:LifecycleStageListResponse
//	  403: body:ForbiddenError
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *LifecycleHandler) ReorderStages(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidLifecycleIDMessage)
		return
	}

	var req reorderStagesRequest
	if !readJSONBool(w, r, &req) {
		return
	}

	stages, err := h.repo.ReorderLifecycleStages(r.Context(), id, req.StageIDs)
	if err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			RespondError(w, http.StatusNotFound, lifecycleNotFoundMessage)
		case errors.Is(err, repository.ErrLifecycleAutoDeployStageNotFirst):
			RespondError(w, http.StatusUnprocessableEntity, err.Error())
		case errors.Is(err, repository.ErrLifecycleStageIDsIncomplete),
			errors.Is(err, repository.ErrLifecycleStageUnknown),
			errors.Is(err, repository.ErrLifecycleStageDuplicate):
			RespondError(w, http.StatusBadRequest, err.Error())
		default:
			RespondError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	RespondJSON(w, http.StatusOK, stages)
}

// swagger:route PATCH /lifecycles/{id}/stages/{stageId} lifecycles updateLifecycleStage
//
// Update a lifecycle stage. Global admin only.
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
//	  200: body:LifecycleStage
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *LifecycleHandler) UpdateStage(w http.ResponseWriter, r *http.Request) {
	lifecycleID, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidLifecycleIDMessage)
		return
	}
	stageID, err := parseParamInt(r, "stageId")
	if err != nil {
		RespondError(w, http.StatusBadRequest, "Invalid stage ID")
		return
	}

	var req lifecycleStageRequest
	if !readJSONBool(w, r, &req) {
		return
	}

	update := repository.LifecycleStageUpdate{
		EnvironmentID: req.EnvironmentID,
		SortOrder:     req.SortOrder,
	}
	if req.RequiresApproval != nil {
		v := lifecycleStageApproval(req.RequiresApproval, 0)
		update.RequiresApproval = &v
	}
	if req.AutoDeploy != nil {
		v := lifecycleStageApproval(req.AutoDeploy, 0)
		update.AutoDeploy = &v
	}

	updated, err := h.repo.UpdateLifecycleStage(
		r.Context(), lifecycleID, stageID, update,
	)
	if err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			RespondError(w, http.StatusNotFound, "Stage not found")
		case errors.Is(err, repository.ErrLifecycleAutoDeployStageNotFirst):
			RespondError(w, http.StatusUnprocessableEntity, err.Error())
		case handler.IsUniqueViolation(err):
			RespondError(
				w,
				http.StatusConflict,
				"environment_id or sort_order is already in this lifecycle",
			)
		default:
			RespondError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}

	audit.SetLifecycleStagePolicy(r, updated)
	RespondJSON(w, http.StatusOK, updated)
}

func lifecycleStageApproval(value *bool, fallback int64) int64 {
	if value == nil {
		return fallback
	}
	if *value {
		return 1
	}
	return 0
}

// swagger:route POST /lifecycles/{id}/stages/{stageId}/delete lifecycles deleteLifecycleStage
//
// Delete a lifecycle stage. Global admin only.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  204: body:EmptyResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *LifecycleHandler) DeleteStage(w http.ResponseWriter, r *http.Request) {
	lifecycleID, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, "Invalid lifecycle ID")
		return
	}

	stageID, err := parseParamInt(r, "stageId")
	if err != nil {
		RespondError(w, http.StatusBadRequest, "Invalid stage ID")
		return
	}

	if err := h.repo.DeleteLifecycleStage(
		r.Context(),
		lifecycleID,
		stageID,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, "Stage not found")
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
