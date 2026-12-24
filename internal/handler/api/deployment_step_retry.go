package api

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gate"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
)

// swagger:parameters retryDeploymentStep
//
//nolint:unused // Used by Swagger specification generation.
type retryDeploymentStepParams struct {
	// Source deployment ID
	// in: path
	// required: true
	ID int64 `json:"id"`
	// Zero-based step index to retry
	// in: path
	// required: true
	StepIndex int64 `json:"stepIndex"`
	// Optional single-step retry payload
	// in: body
	Body deploymentStepRetryRequest
}

type deploymentStepRetryRequest struct {
	AgentID string `json:"agent_id,omitempty"`
}

type deploymentStepRetryResponse struct {
	db.Deployment
	StepRetry     repository.DeploymentStepRetryInfo       `json:"step_retry"`
	StepSelection []repository.DeploymentStepSelectionInfo `json:"step_selection,omitempty"`
}

// swagger:route POST /deployments/{id}/steps/{stepIndex}/retry deployments retryDeploymentStep
//
// Retry a failed deployment step and continue any following scheduled steps
// without rerunning earlier successful steps. Requests that specify agent_id
// retry only that failed remote agent target. Creates a linked child deployment
// using the source deployment's immutable execution inputs.
//
//	Consumes:
//	- application/json
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  201: body:DeploymentStepRetryResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *DeploymentHandler) RetryDeploymentStep(
	w http.ResponseWriter,
	r *http.Request,
) {
	depID, err := deploymentIDFromRequest(r)
	if err != nil || depID <= 0 {
		RespondError(w, http.StatusBadRequest, invalidDeploymentIDMessage)
		return
	}
	stepIndex, err := strconv.ParseInt(chi.URLParam(r, "stepIndex"), 10, 64)
	if err != nil || stepIndex < 0 {
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			"Invalid step index",
		)
		return
	}

	var req deploymentStepRetryRequest
	if !handler.ReadOptionalJSON(w, r, &req) {
		return
	}
	req.AgentID = strings.TrimSpace(req.AgentID)

	source, err := h.repo.Queries.GetDeployment(r.Context(), depID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, deploymentNotFoundMessage)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if source.Kind != "deployment" {
		writeStepRetryAPIError(w, repository.ErrStepRetryUnsupportedKind)
		return
	}
	release, err := h.repo.Queries.GetDeploymentRelease(
		r.Context(),
		source.ReleaseID,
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

	idempBody := struct {
		SourceDeploymentID int64  `json:"source_deployment_id"`
		StepIndex          int64  `json:"step_index"`
		AgentID            string `json:"agent_id,omitempty"`
	}{
		SourceDeploymentID: depID,
		StepIndex:          stepIndex,
		AgentID:            req.AgentID,
	}
	idempReq, ok := creationIdempotency(
		w, r, release.ProjectID, "step_retry", idempBody,
	)
	if !ok || replayCreation(w, r, h.repo, idempReq) {
		return
	}

	blocked, reason, requiresApproval, err := gate.CheckAndApproval(
		r.Context(),
		h.repo.Queries,
		project,
		release,
		source.EnvironmentID,
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if blocked {
		RespondError(w, http.StatusUnprocessableEntity, reason)
		return
	}

	var actorUserID sql.NullInt64
	if u := auth.UserFromContext(r.Context()); u != nil {
		actorUserID = sql.NullInt64{Int64: u.ID, Valid: true}
	}

	formatResp := func(res repository.DeploymentStepRetryResult) any {
		return deploymentStepRetryResponse{
			Deployment:    res.Deployment,
			StepRetry:     res.Retry,
			StepSelection: res.Selection,
		}
	}
	result, err := h.repo.CreateDeploymentStepRetry(
		r.Context(),
		repository.DeploymentStepRetryRequest{
			SourceDeploymentID: depID,
			StepIndex:          stepIndex,
			AgentID:            req.AgentID,
			ActorUserID:        actorUserID,
			RequiresApproval:   requiresApproval,
			Idempotency:        idempReq,
			FormatResponse:     formatResp,
		},
	)
	if err != nil {
		if replayCreation(w, r, h.repo, idempReq) {
			return
		}
		writeStepRetryAPIError(w, err)
		return
	}

	h.startLocalDeployment(result.DeploymentResult)
	audit.SetStepRetryProvenance(
		r,
		result.Retry.SourceDeploymentID,
		result.Retry.RootDeploymentID,
		result.Retry.ChildDeploymentID,
		result.Retry.OriginalStepIndex,
		result.Retry.RetrySequence,
		result.Retry.OriginalAgentID,
	)
	RespondJSON(w, http.StatusCreated, formatResp(result))
}

func writeStepRetryAPIError(w http.ResponseWriter, err error) {
	status, message := handler.StepRetryErrorStatus(err)
	if status == http.StatusInternalServerError && writeArtifactError(w, err) {
		return
	}
	RespondError(w, status, message)
}
