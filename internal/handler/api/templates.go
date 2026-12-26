package api

import (
	"database/sql"
	"errors"
	"net/http"

	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/stepdefinition"
)

const (
	invalidTemplateIDMessage = "Invalid template ID"
	templateNotFoundMessage  = "Template not found"
)

type StepTemplateHandler struct {
	repo *repository.Repository
}

func NewStepTemplateHandler(repo *repository.Repository) *StepTemplateHandler {
	return &StepTemplateHandler{repo: repo}
}

type stepTemplateRequest struct {
	Kind                      string                  `json:"kind"`
	Ansible                   *stepdefinition.Ansible `json:"ansible,omitempty"`
	Name                      string                  `json:"name"`
	ScriptBody                string                  `json:"script_body"`
	Interpreter               string                  `json:"interpreter"`
	ExecutionTarget           string                  `json:"execution_target"`
	AgentExecutionMode        string                  `json:"agent_execution_mode"`
	AgentSelectors            []string                `json:"agent_selectors"`
	ContainerImage            string                  `json:"container_image"`
	NetworkMode               string                  `json:"network_mode"`
	ApprovalArtifactPath      string                  `json:"approval_artifact_path"`
	ApprovalReviewPath        string                  `json:"approval_review_path"`
	ApprovalReviewFormat      string                  `json:"approval_review_format"`
	SkipApprovalWhenNoChanges bool                    `json:"skip_approval_when_no_changes"`
	RequiresPreviousStaging   *bool                   `json:"requires_previous_staging,omitempty"`
	VariableNames             []string                `json:"variable_names"`
}

func (req stepTemplateRequest) definition() stepdefinition.Definition {
	return stepdefinition.Definition{
		Kind: req.Kind, Ansible: req.Ansible,
		Name: req.Name, ScriptBody: req.ScriptBody,
		Interpreter: req.Interpreter, ExecutionTarget: req.ExecutionTarget,
		AgentExecutionMode: req.AgentExecutionMode, AgentSelectors: req.AgentSelectors,
		ContainerImage: req.ContainerImage, NetworkMode: req.NetworkMode,
		ApprovalArtifactPath:      req.ApprovalArtifactPath,
		ApprovalReviewPath:        req.ApprovalReviewPath,
		ApprovalReviewFormat:      req.ApprovalReviewFormat,
		SkipApprovalWhenNoChanges: req.SkipApprovalWhenNoChanges,
		RequiresPreviousStaging:   req.RequiresPreviousStaging,
		VariableNames:             req.VariableNames,
	}
}

// swagger:route GET /templates templates listTemplates
//
// List all step templates.
// Global tokens can read full scripts without source-project membership.
// Stored scripts are not redacted. Project-scoped tokens are rejected.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:StepTemplateListResponse
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  500: body:ServerError
func (h *StepTemplateHandler) ListTemplates(
	w http.ResponseWriter,
	r *http.Request,
) {
	limit, offset, ok := parsePagination(w, r)
	if !ok {
		return
	}

	templates, err := h.repo.Queries.ListStepTemplatesPaginated(
		r.Context(),
		db.ListStepTemplatesPaginatedParams{
			Limit:  limit,
			Offset: offset,
		},
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	total, err := h.repo.Queries.CountStepTemplates(r.Context())
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	responses, err := newStepTemplateResponses(r.Context(), h.repo, templates)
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

// swagger:route GET /projects/{id}/templates-picker templates templatesPicker
//
// List step templates for the picker.
// Requires destination-project access and a global token.
// Returns shared full scripts without source-project membership checks.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:StepTemplateListResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  500: body:ServerError
func (h *StepTemplateHandler) TemplatesPicker(
	w http.ResponseWriter,
	r *http.Request,
) {
	templates, err := h.repo.Queries.ListStepTemplates(r.Context())
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	responses, err := newStepTemplateResponses(r.Context(), h.repo, templates)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	RespondJSON(w, http.StatusOK, responses)
}

// swagger:route POST /templates templates createTemplate
//
// Create a step template.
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
//	  201: body:StepTemplate
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  409: body:ConflictError
//	  500: body:ServerError
func (h *StepTemplateHandler) CreateTemplate(
	w http.ResponseWriter,
	r *http.Request,
) {
	var req stepTemplateRequest
	if !readJSONBool(w, r, &req) {
		return
	}

	prepared, ok := prepareStepFields(w, r, h.repo, req.definition())
	if !ok {
		return
	}

	tpl, err := h.repo.CreateStepTemplateWithPlacement(
		r.Context(),
		prepared.CreateTemplateParams(
			marshalVariableNames(prepared.VariableNames),
		),
		prepared.ExecutionTarget,
		prepared.AgentSelectors,
	)
	if err != nil {
		if handler.IsUniqueViolation(err) {
			RespondError(
				w,
				http.StatusConflict,
				"A template with this name already exists",
			)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	response, err := newStepTemplateResponse(r.Context(), h.repo, tpl)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	RespondJSON(w, http.StatusCreated, response)
}

// swagger:route GET /templates/{id} templates getTemplate
//
// Get a step template.
// Global tokens can read the full script without source-project membership.
// Stored scripts are not redacted. Project-scoped tokens are rejected.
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
//	200: body:StepTemplate
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *StepTemplateHandler) GetTemplate(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidTemplateIDMessage)
		return
	}

	tpl, err := h.repo.Queries.GetStepTemplate(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, templateNotFoundMessage)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	response, err := newStepTemplateResponse(r.Context(), h.repo, tpl)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	RespondJSON(w, http.StatusOK, response)
}

// swagger:route PUT /templates/{id} templates updateTemplate
//
// Update a step template.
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
//	  200: body:StepTemplate
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  500: body:ServerError
func (h *StepTemplateHandler) UpdateTemplate(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidTemplateIDMessage)
		return
	}

	var req stepTemplateRequest
	if !readJSONBool(w, r, &req) {
		return
	}

	prepared, ok := prepareStepFields(w, r, h.repo, req.definition())
	if !ok {
		return
	}

	updated, err := h.repo.UpdateStepTemplateWithPlacement(
		r.Context(),
		prepared.UpdateTemplateParams(
			id,
			marshalVariableNames(prepared.VariableNames),
		),
		prepared.ExecutionTarget,
		prepared.AgentSelectors,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, templateNotFoundMessage)
			return
		}
		if handler.IsUniqueViolation(err) {
			RespondError(
				w,
				http.StatusConflict,
				"A template with this name already exists",
			)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	response, err := newStepTemplateResponse(r.Context(), h.repo, updated)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	RespondJSON(w, http.StatusOK, response)
}

// swagger:route DELETE /templates/{id} templates deleteTemplate
//
// Delete a step template.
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
func (h *StepTemplateHandler) DeleteTemplate(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidTemplateIDMessage)
		return
	}

	if err := h.repo.DeleteStepTemplate(r.Context(), id); err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// swagger:route GET /templates/{id}/history templates getTemplateHistory
//
// List version history for a step template.
// Global tokens can read full historical scripts without source membership.
// Historical scripts are not redacted. Project-scoped tokens are rejected.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:StepTemplateVersionListResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *StepTemplateHandler) ListTemplateHistory(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidTemplateIDMessage)
		return
	}

	if _, err := h.repo.Queries.GetStepTemplate(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, templateNotFoundMessage)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	versions, err := h.repo.Queries.ListStepTemplateVersions(r.Context(), id)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	responses, err := newStepTemplateVersionResponses(
		r.Context(),
		h.repo,
		versions,
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	RespondJSON(w, http.StatusOK, responses)
}
