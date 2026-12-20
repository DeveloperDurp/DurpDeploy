package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/repository"
)

type runbookExecuteRequest struct {
	EnvironmentID    int64 `json:"environment_id"`
	VersionID        int64 `json:"version_id"`
	AnsibleCheckMode bool  `json:"ansible_check_mode,omitempty"`
}

// swagger:route POST /projects/{id}/runbooks/{runbookId}/executions runbooks executeRunbook
// Run one concrete version against a project environment.
//
// Consumes:
// - application/json
//
// Responses:
// 400: body:BadRequestError
// 413: body:RequestEntityTooLargeError
// 201: body:RunbookExecution
// 403: body:ForbiddenError
// 409: body:ConflictError
// 422: body:ValidationError
func (h *RunbookHandler) Execute(w http.ResponseWriter, r *http.Request) {
	projectID, ok := requireProjectFromContext(w, r)
	if !ok {
		return
	}
	id, ok := parseIDParam(w, r, "runbookId")
	if !ok {
		return
	}
	var req runbookExecuteRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	if req.EnvironmentID <= 0 || req.VersionID < 0 {
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			"Invalid environment or version",
		)
		return
	}
	isExecToken := auth.IsExecuteToken(r.Context())
	if isExecToken {
		if req.AnsibleCheckMode {
			RespondError(
				w,
				http.StatusUnprocessableEntity,
				"Execute tokens cannot override execution settings",
			)
			return
		}
		tok := auth.TokenFromContext(r.Context())
		if tok != nil && tok.Execute != nil &&
			tok.Execute.Coverage == repository.ExecuteCoveragePinned &&
			req.VersionID <= 0 {
			RespondError(
				w,
				http.StatusUnprocessableEntity,
				"Explicit positive version_id is required for pinned execute tokens",
			)
			return
		}
	}
	_, ok = h.projectEnvironment(w, r, projectID, req.EnvironmentID)
	if !ok {
		return
	}
	user := auth.UserFromContext(r.Context())
	actor := sql.NullInt64{}
	if user != nil {
		actor = sql.NullInt64{Int64: user.ID, Valid: true}
	}
	execution, result, err := h.repo.CreateRunbookExecution(
		r.Context(), repository.RunbookExecutionRequest{
			ProjectID: projectID, RunbookID: id,
			VersionID: req.VersionID, EnvironmentID: req.EnvironmentID,
			ActorUserID:      actor,
			AnsibleCheckMode: req.AnsibleCheckMode,
			InvokingToken:    auth.TokenInvocationFromContext(r.Context()),
		})
	if errors.Is(err, repository.ErrTokenVersionDigestMismatch) ||
		errors.Is(err, repository.ErrTokenExecutionDenied) {
		RespondError(w, http.StatusForbidden, err.Error())
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		RespondError(w, http.StatusNotFound, "Runbook or version not found")
		return
	}
	if errors.Is(err, repository.ErrRunbookGate) {
		RespondError(w, http.StatusUnprocessableEntity, err.Error())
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
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot execute runbook",
		)
		return
	}
	if result.Deployment.Status == "pending" {
		go h.runner.Run(context.Background(), result.Deployment.ID,
			result.Deployment.ReleaseID, result.Deployment.EnvironmentID)
	}
	audit.SetRunbookExecutionAudit(
		r, projectID, id, execution.RunbookVersionID, req.EnvironmentID,
		execution.ID,
	)
	if isExecToken {
		RespondJSON(w, http.StatusCreated, executeRunbookExecutionSummary{
			ID:            execution.ID,
			ProjectID:     projectID,
			RunbookID:     id,
			VersionID:     execution.RunbookVersionID,
			EnvironmentID: req.EnvironmentID,
			Status:        result.Deployment.Status,
			CreatedAt:     execution.CreatedAt,
		})
		return
	}
	RespondJSON(w, http.StatusCreated, execution)
}
