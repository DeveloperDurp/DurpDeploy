package api

import (
	"database/sql"
	"errors"
	"net/http"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/verification"
)

const invalidEnvironmentIDMessage = "Invalid environment ID"

type EnvironmentHandler struct {
	repo *repository.Repository
}

func NewEnvironmentHandler(repo *repository.Repository) *EnvironmentHandler {
	return &EnvironmentHandler{repo: repo}
}

type environmentRequest struct {
	Name                       string  `json:"name"`
	Description                string  `json:"description"`
	Tags                       string  `json:"tags"`
	VerificationType           *string `json:"verification_type"`
	VerificationTarget         *string `json:"verification_target"`
	VerificationTimeoutSeconds *int64  `json:"verification_timeout_seconds"`
}

type environmentResponse struct {
	db.Environment
	VerificationTarget *string `json:"verification_target,omitempty"`
}

func environmentForUser(
	r *http.Request,
	env db.Environment,
) environmentResponse {
	response := environmentResponse{Environment: env}
	if auth.RoleFromContext(r.Context()) == "admin" &&
		auth.ScopedTokenID(r.Context()) == "" {
		response.VerificationTarget = &env.VerificationTarget
	}
	return response
}

func (req environmentRequest) hasVerification() bool {
	return req.VerificationType != nil || req.VerificationTarget != nil ||
		req.VerificationTimeoutSeconds != nil
}

func (req environmentRequest) verification(
	env db.Environment,
) (verification.Settings, error) {
	if req.VerificationType != nil {
		env.VerificationType = *req.VerificationType
	}
	if req.VerificationTarget != nil {
		env.VerificationTarget = *req.VerificationTarget
	}
	if req.VerificationTimeoutSeconds != nil {
		if *req.VerificationTimeoutSeconds < 1 ||
			*req.VerificationTimeoutSeconds > 300 {
			return verification.Settings{}, verification.ErrInvalid
		}
		env.VerificationTimeoutSeconds = *req.VerificationTimeoutSeconds
	}
	return verification.Parse(
		env.VerificationType,
		env.VerificationTarget,
		env.VerificationTimeoutSeconds,
	)
}

// swagger:route GET /environments environments listEnvironments
//
// List all environments.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:EnvironmentListResponse
//	  401: body:UnauthorizedError
//	  500: body:ServerError
func (h *EnvironmentHandler) ListEnvironments(
	w http.ResponseWriter,
	r *http.Request,
) {
	query, err := handler.ParseListQuery(r.URL.Query())
	if err != nil {
		RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	limit, offset, ok := parsePagination(w, r)
	if !ok {
		return
	}
	if auth.ScopedTokenID(r.Context()) != "" {
		h.listTokenEnvironments(w, r, limit, offset)
		return
	}

	envs, err := h.repo.ListEnvironmentsForDisplay(
		r.Context(),
		db.ListEnvironmentsPaginatedParams{
			FQuery: handler.ListSearchPattern(query),
			Limit:  limit,
			Offset: offset,
		},
		auth.RoleFromContext(r.Context()) == "admin",
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	total, err := h.repo.Queries.CountEnvironmentsMatching(
		r.Context(),
		handler.ListSearchPattern(query),
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	items := make([]any, len(envs))
	for i, e := range envs {
		items[i] = environmentForUser(r, e)
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	})
}

// swagger:route POST /environments environments createEnvironment
//
// Create a new environment.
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
//	  201: body:Environment
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  409: body:ConflictError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *EnvironmentHandler) CreateEnvironment(
	w http.ResponseWriter,
	r *http.Request,
) {
	var req environmentRequest
	if !readJSONBool(w, r, &req) {
		return
	}

	name := trimSpace(req.Name)
	if name == "" {
		RespondError(w, http.StatusBadRequest, "Name is required")
		return
	}

	if req.hasVerification() && auth.RoleFromContext(r.Context()) != "admin" {
		RespondError(
			w,
			http.StatusForbidden,
			"Only admins can configure verification",
		)
		return
	}
	check, err := req.verification(db.Environment{})
	if err != nil {
		RespondError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	env, err := h.repo.CreateEnvironment(
		r.Context(),
		db.CreateEnvironmentParams{
			Name:                       name,
			VerificationType:           string(check.Kind),
			VerificationTarget:         check.Target,
			VerificationTimeoutSeconds: check.TimeoutSeconds,
			Description: sql.NullString{
				String: req.Description,
				Valid:  req.Description != "",
			},
			Tags: sql.NullString{
				String: req.Tags,
				Valid:  req.Tags != "",
			},
		},
	)
	if err != nil {
		if handler.IsUniqueViolation(err) {
			RespondError(
				w,
				http.StatusConflict,
				"An environment with this name already exists",
			)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	RespondJSON(w, http.StatusCreated, environmentForUser(r, env))
}

// swagger:route GET /environments/{id} environments getEnvironment
//
// Get an environment by ID.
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
//	200: body:Environment
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *EnvironmentHandler) GetEnvironment(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidEnvironmentIDMessage)
		return
	}

	if auth.ScopedTokenID(r.Context()) != "" {
		h.getTokenEnvironment(w, r, id)
		return
	}
	env, err := h.repo.GetEnvironmentForDisplay(
		r.Context(), id, auth.RoleFromContext(r.Context()) == "admin",
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, "Environment not found")
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	RespondJSON(w, http.StatusOK, environmentForUser(r, env))
}

// swagger:route PUT /environments/{id} environments updateEnvironment
//
// Update an environment.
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
//	  200: body:Environment
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *EnvironmentHandler) UpdateEnvironment(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidEnvironmentIDMessage)
		return
	}

	var req environmentRequest
	if !readJSONBool(w, r, &req) {
		return
	}

	name := trimSpace(req.Name)
	if name == "" {
		RespondError(w, http.StatusBadRequest, "Name is required")
		return
	}

	if req.hasVerification() && auth.RoleFromContext(r.Context()) != "admin" {
		RespondError(
			w,
			http.StatusForbidden,
			"Only admins can configure verification",
		)
		return
	}
	current, err := h.repo.GetEnvironment(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, "Environment not found")
		} else {
			RespondError(
				w,
				http.StatusInternalServerError,
				"Cannot load environment",
			)
		}
		return
	}
	check, err := req.verification(current)
	if err != nil {
		RespondError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	var configure int64
	if req.hasVerification() {
		configure = 1
	}
	params := db.UpdateEnvironmentParams{
		ID:                         id,
		ConfigureVerification:      configure,
		Name:                       name,
		VerificationType:           string(check.Kind),
		VerificationTarget:         check.Target,
		VerificationTimeoutSeconds: check.TimeoutSeconds,
		Description: sql.NullString{
			String: req.Description,
			Valid:  req.Description != "",
		},
		Tags: sql.NullString{
			String: req.Tags,
			Valid:  req.Tags != "",
		},
	}
	var env db.Environment
	if req.VerificationTimeoutSeconds != nil &&
		req.VerificationType == nil && req.VerificationTarget == nil {
		env, err = h.repo.UpdateEnvironmentTimeoutOnly(r.Context(), params)
	} else {
		env, err = h.repo.UpdateEnvironment(r.Context(), params)
	}
	if err != nil {
		if handler.IsUniqueViolation(err) {
			RespondError(
				w,
				http.StatusConflict,
				"An environment with this name already exists",
			)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	RespondJSON(w, http.StatusOK, environmentForUser(r, env))
}

// swagger:route DELETE /environments/{id} environments deleteEnvironment
// Global admin only; deletion also removes scoped shared variables.
//
// Delete an environment.
// Referenced lifecycle stages block deletion with 409 and a stage count.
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
//	  409: body:ConflictError
//	  500: body:ServerError
func (h *EnvironmentHandler) DeleteEnvironment(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidEnvironmentIDMessage)
		return
	}

	if err := h.repo.DeleteEnvironment(r.Context(), id); err != nil {
		if errors.Is(err, repository.ErrArgoHistory) {
			RespondError(
				w,
				http.StatusConflict,
				"environment cannot be deleted while ArgoCD sync history exists",
			)
			return
		}
		if errors.Is(err, repository.ErrEnvironmentHasActiveDeployment) ||
			errors.Is(err, repository.ErrEnvironmentReferenced) {
			RespondError(w, http.StatusConflict, err.Error())
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
