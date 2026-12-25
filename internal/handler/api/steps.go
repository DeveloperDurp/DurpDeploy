package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/stepdefinition"
)

const invalidStepIDMessage = "Invalid step ID"
const stepNotFoundMessage = "Step not found"

type gitCommitFetcher func(
	ctx context.Context,
	transport http.RoundTripper,
	source gitsteps.Source,
	knownSHA string,
	credential gitsteps.HTTPSCredential,
	read func(sha string, reader *gitsteps.CommitReader) error,
) (string, error)

type StepHandler struct {
	repo        *repository.Repository
	fetchCommit gitCommitFetcher
}

func NewStepHandler(repo *repository.Repository) *StepHandler {
	return &StepHandler{repo: repo}
}

type stepRequest = stepdefinition.Definition

var errIncompleteStepOrder = errors.New(
	"step_ids must include every step exactly once",
)

var errInvalidStepOrder = errors.New(
	"step_ids contains an unknown or duplicate step",
)

type reorderStepsRequest struct {
	StepIDs []int64 `json:"step_ids"`
}

// swagger:route GET /projects/{id}/steps steps listSteps
//
// List steps for a project.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:PaginatedResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *StepHandler) ListSteps(w http.ResponseWriter, r *http.Request) {
	projectID, ok := requireExistingProject(w, r, h.repo)
	if !ok {
		return
	}
	limit, offset, ok := parsePagination(w, r)
	if !ok {
		return
	}

	steps, err := h.repo.Queries.ListStepsByProjectPaginated(
		r.Context(),
		db.ListStepsByProjectPaginatedParams{
			ProjectID: projectID,
			Limit:     limit,
			Offset:    offset,
		},
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	total, err := h.repo.Queries.CountStepsByProject(r.Context(), projectID)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	responses, err := newStepResponses(r.Context(), h.repo, steps)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	items := make([]any, len(responses))
	for index, response := range responses {
		items[index] = response
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	})
}

// swagger:route POST /projects/{id}/steps steps createStep
//
// Create a project step.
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
//	  201: body:Step
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  500: body:ServerError
func (h *StepHandler) CreateStep(w http.ResponseWriter, r *http.Request) {
	projectID, ok := auth.ProjectIDFromContext(r.Context())
	if !ok {
		RespondError(w, http.StatusBadRequest, "Invalid project ID")
		return
	}

	var req stepRequest
	if !readJSONBool(w, r, &req) {
		return
	}

	prepared, ok := prepareStepFields(w, r, h.repo, req)
	if !ok {
		return
	}

	step, err := h.repo.CreateStepWithPlacement(
		r.Context(),
		prepared.CreateStepParams(
			projectID,
			marshalVariableNames(prepared.VariableNames),
		),
		prepared.ExecutionTarget,
		prepared.AgentSelectors,
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	response, err := newStepResponse(r.Context(), h.repo, step)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	RespondJSON(w, http.StatusCreated, response)
}

// swagger:route GET /projects/{id}/steps/{stepId} steps getStep
//
// Get a project step.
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
//	200: body:Step
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *StepHandler) GetStep(w http.ResponseWriter, r *http.Request) {
	stepID, err := parseParamInt(r, "stepId")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidStepIDMessage)
		return
	}

	step, err := h.repo.Queries.GetStep(r.Context(), stepID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, stepNotFoundMessage)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	// R2: refuse to serve a step that belongs to a different project
	// than the URL {id}. 404 (not 403) so we don't leak existence.
	projectID, ok := requireProjectFromContext(w, r)
	if !ok {
		return
	}
	if step.ProjectID != projectID {
		RespondError(w, http.StatusNotFound, stepNotFoundMessage)
		return
	}

	response, err := newStepResponse(r.Context(), h.repo, step)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	RespondJSON(w, http.StatusOK, response)
}

// swagger:route PUT /projects/{id}/steps/{stepId} steps updateStep
//
// Update a project step.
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
//	  200: body:Step
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *StepHandler) UpdateStep(w http.ResponseWriter, r *http.Request) {
	stepID, ok := h.loadProjectStepForMutation(w, r)
	if !ok {
		return
	}

	var req stepRequest
	if !readJSONBool(w, r, &req) {
		return
	}

	prepared, ok := prepareStepFields(w, r, h.repo, req)
	if !ok {
		return
	}

	step, err := h.repo.UpdateStepWithPlacement(
		r.Context(),
		prepared.UpdateStepParams(
			stepID,
			marshalVariableNames(prepared.VariableNames),
		),
		prepared.ExecutionTarget,
		prepared.AgentSelectors,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, stepNotFoundMessage)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	response, err := newStepResponse(r.Context(), h.repo, step)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	RespondJSON(w, http.StatusOK, response)
}

// swagger:route DELETE /projects/{id}/steps/{stepId} steps deleteStep
//
// Delete a project step.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  204: body:EmptyResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  500: body:ServerError
func (h *StepHandler) DeleteStep(w http.ResponseWriter, r *http.Request) {
	stepID, ok := h.loadProjectStepForMutation(w, r)
	if !ok {
		return
	}

	projectID, _ := auth.ProjectIDFromContext(r.Context())
	if err := h.repo.DeleteProjectStep(r.Context(), projectID, stepID); err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *StepHandler) loadProjectStepForMutation(
	w http.ResponseWriter,
	r *http.Request,
) (int64, bool) {
	stepID, err := parseParamInt(r, "stepId")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidStepIDMessage)
		return 0, false
	}

	// Match the URL project before mutation. Mask foreign steps as missing.
	existing, err := h.repo.Queries.GetStep(r.Context(), stepID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, stepNotFoundMessage)
			return 0, false
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return 0, false
	}
	projectID, ok := requireProjectFromContext(w, r)
	if !ok {
		return 0, false
	}
	if existing.ProjectID != projectID {
		RespondError(w, http.StatusNotFound, stepNotFoundMessage)
		return 0, false
	}
	return stepID, true
}

// swagger:route PATCH /projects/{id}/steps/reorder steps reorderSteps
//
// Reorder project steps.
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
//	  200: body:StepListResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  500: body:ServerError
func (h *StepHandler) ReorderSteps(w http.ResponseWriter, r *http.Request) {
	projectID, ok := auth.ProjectIDFromContext(r.Context())
	if !ok {
		RespondError(w, http.StatusBadRequest, "Invalid project ID")
		return
	}

	var req reorderStepsRequest
	if !readJSONBool(w, r, &req) {
		return
	}

	ctx := r.Context()
	var steps []db.Step
	err := h.repo.WithProjectStepsTx(ctx, projectID, func(q *db.Queries) error {
		current, err := q.ListStepsByProject(ctx, projectID)
		if err != nil {
			return err
		}
		existing := make(map[int64]db.Step, len(current))
		for _, step := range current {
			existing[step.ID] = step
		}
		if len(req.StepIDs) != len(existing) {
			return errIncompleteStepOrder
		}
		for i, id := range req.StepIDs {
			step, exists := existing[id]
			if !exists {
				return errInvalidStepOrder
			}
			delete(existing, id)
			step.SortOrder = int64(i + 1)
			params := db.UpdateStepParams{
				ID: step.ID, Name: step.Name,
				Kind: step.Kind, AnsibleJson: step.AnsibleJson,
				ScriptBody: step.ScriptBody, SortOrder: step.SortOrder,
				TimeoutSeconds: step.TimeoutSeconds, MaxRetries: step.MaxRetries,
				Interpreter: step.Interpreter, ContainerImage: step.ContainerImage,
				AgentExecutionMode: step.AgentExecutionMode, NetworkMode: step.NetworkMode,
				ApprovalArtifactPath:      step.ApprovalArtifactPath,
				ApprovalReviewPath:        step.ApprovalReviewPath,
				ApprovalReviewFormat:      step.ApprovalReviewFormat,
				SkipApprovalWhenNoChanges: step.SkipApprovalWhenNoChanges,
				RequiresPreviousStaging: sql.NullInt64{
					Int64: step.RequiresPreviousStaging,
					Valid: true,
				},
				VariableNames: step.VariableNames,
			}
			if _, err := q.UpdateStep(ctx, params); err != nil {
				return err
			}
		}
		steps, err = q.ListStepsByProject(ctx, projectID)
		return err
	})
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errIncompleteStepOrder) ||
			errors.Is(err, errInvalidStepOrder) {
			status = http.StatusBadRequest
		}
		RespondError(w, status, err.Error())
		return
	}
	responses, err := newStepResponses(r.Context(), h.repo, steps)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	RespondJSON(w, http.StatusOK, responses)
}
