package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/rollout"
	"durpdeploy/internal/runner"
)

const (
	invalidRolloutIDMessage = "Invalid rollout ID"
	rolloutNotFoundMessage  = "Rollout not found"
)

type RolloutHandler struct {
	repo   *repository.Repository
	runner *runner.DeploymentRunner
}

func NewRolloutHandler(
	repo *repository.Repository, rnr *runner.DeploymentRunner,
) *RolloutHandler {
	return &RolloutHandler{repo: repo, runner: rnr}
}

type rolloutCreateRequest struct {
	ReleaseID             int64  `json:"release_id"`
	RestartFromFirstStage bool   `json:"restart_from_first_stage,omitempty"`
	ExpectedEnvironmentID int64  `json:"expected_environment_id,omitempty"`
	Note                  string `json:"note,omitempty"`
}

// swagger:model RolloutListResponse
type rolloutListResponse struct {
	Rollouts []repository.ReleaseRolloutDetail `json:"rollouts"`
	Total    int64                             `json:"total"`
}

// swagger:route POST /projects/{id}/rollouts rollouts createRollout
//
// Promote a release to its first eligible stage. Resume for each later stage.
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
//	  201: body:ReleaseRolloutDetail
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  413: body:RequestEntityTooLargeError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *RolloutHandler) CreateRollout(w http.ResponseWriter, r *http.Request) {
	projectID, ok := requireProjectFromContext(w, r)
	if !ok {
		return
	}
	user := auth.UserFromContext(r.Context())
	if user == nil {
		RespondError(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	var req rolloutCreateRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	if req.ExpectedEnvironmentID < 0 {
		RespondError(w, 422, "Invalid promotion target")
		return
	}
	if req.ReleaseID <= 0 {
		RespondError(
			w, http.StatusUnprocessableEntity, "release_id is required",
		)
		return
	}
	idempOp := "release_rollout"
	if auth.IsExecuteToken(r.Context()) {
		idempOp = "release_rollout_exec"
	}
	idempReq, ok := creationIdempotency(w, r, projectID, idempOp, req)
	if !ok || replayRolloutCreation(w, r, h.repo, projectID, idempReq) {
		return
	}

	res, err := h.repo.CreateReleaseRollout(
		r.Context(),
		repository.ReleaseRolloutRequest{
			ProjectID:             projectID,
			ReleaseID:             req.ReleaseID,
			ActorUserID:           user.ID,
			ActorEmail:            user.Email,
			RestartFromFirstStage: req.RestartFromFirstStage,
			ManualPromotion:       true,
			ExpectedEnvironmentID: req.ExpectedEnvironmentID,
			Note:                  req.Note,
		},
		idempReq,
		auth.TokenInvocationFromContext(r.Context()),
	)
	if err != nil {
		if !replayRolloutCreation(w, r, h.repo, projectID, idempReq) {
			writeRolloutError(w, err)
		}
		return
	}
	rollout.LaunchActivated(h.runner, res.ActivatedDeployment)
	audit.SetRolloutTarget(r, projectID, res.Detail.Rollout.ID)
	RespondJSON(w, http.StatusCreated, res.Detail)
}

// swagger:route GET /projects/{id}/rollouts rollouts listRollouts
//
// List release rollouts for a project.
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:RolloutListResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  500: body:ServerError
func (h *RolloutHandler) ListRollouts(w http.ResponseWriter, r *http.Request) {
	projectID, ok := requireProjectFromContext(w, r)
	if !ok {
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		RespondError(w, http.StatusBadRequest, "Invalid query parameters")
		return
	}
	var limit int64
	if query.Has("limit") {
		var err error
		limit, err = strconv.ParseInt(query.Get("limit"), 10, 64)
		if err != nil || limit < 1 || limit > 100 {
			RespondError(w, http.StatusBadRequest, "Invalid limit")
			return
		}
	}
	var offset int64
	if query.Has("offset") {
		var err error
		offset, err = strconv.ParseInt(query.Get("offset"), 10, 64)
		if err != nil || offset < 0 {
			RespondError(w, http.StatusBadRequest, "Invalid offset")
			return
		}
	}
	items, total, err := h.repo.ListRollouts(
		r.Context(), projectID, limit, offset,
		auth.TokenInvocationFromContext(r.Context()),
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	RespondJSON(w, http.StatusOK, rolloutListResponse{
		Rollouts: items,
		Total:    total,
	})
}

// swagger:route GET /projects/{id}/rollouts/{rolloutId} rollouts getRollout
//
// Get a release rollout and its ordered stage statuses.
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:ReleaseRolloutDetail
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *RolloutHandler) GetRollout(w http.ResponseWriter, r *http.Request) {
	h.detail(w, r, "")
}

// swagger:route POST /projects/{id}/rollouts/{rolloutId}/pause rollouts pauseRollout
//
// Pause a release rollout between stages or after the current stage finishes.
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:ReleaseRolloutDetail
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  500: body:ServerError
func (h *RolloutHandler) PauseRollout(w http.ResponseWriter, r *http.Request) {
	h.detail(w, r, "pause")
}

// swagger:route POST /projects/{id}/rollouts/{rolloutId}/resume rollouts resumeRollout
//
// Advance one manual stage or resume a paused automatic rollout.
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:ReleaseRolloutDetail
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  500: body:ServerError
func (h *RolloutHandler) ResumeRollout(w http.ResponseWriter, r *http.Request) {
	h.detail(w, r, "resume")
}

// swagger:route POST /projects/{id}/rollouts/{rolloutId}/redeploy rollouts redeployRollout
//
// Restart a paused rollout or one awaiting approval at a successful or skipped stage.
// Cancel the pending approval and run later stages again.
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:ReleaseRolloutDetail
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  500: body:ServerError
func (h *RolloutHandler) RedeployRollout(
	w http.ResponseWriter,
	r *http.Request,
) {
	h.detail(w, r, "redeploy")
}

// swagger:route POST /projects/{id}/rollouts/{rolloutId}/cancel rollouts cancelRollout
//
// Cancel a release rollout and any active stage deployment.
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:ReleaseRolloutDetail
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  500: body:ServerError
func (h *RolloutHandler) CancelRollout(w http.ResponseWriter, r *http.Request) {
	h.detail(w, r, "cancel")
}

func (h *RolloutHandler) detail(
	w http.ResponseWriter, r *http.Request, action string,
) {
	projectID, id, ok := parseRolloutParams(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if action != "" {
		user := auth.UserFromContext(ctx)
		if user == nil {
			RespondError(w, http.StatusUnauthorized, "Unauthorized")
			return
		}
		if err := handler.ApplyRolloutControl(
			r, h.repo, h.runner, action, projectID, id, user.ID,
		); err != nil {
			writeRolloutError(w, err)
			return
		}
		audit.SetRolloutTarget(r, projectID, id)
	}
	detail, err := h.repo.GetReleaseRolloutDetailForInvocation(
		ctx, projectID, id, auth.TokenInvocationFromContext(ctx),
	)
	if err != nil {
		writeRolloutError(w, err)
		return
	}
	RespondJSON(w, http.StatusOK, detail)
}

func replayRolloutCreation(
	w http.ResponseWriter,
	r *http.Request,
	repo *repository.Repository,
	projectID int64,
	request repository.IdempotencyRequest,
) bool {
	body, err := repo.LookupIdempotency(r.Context(), request)
	if errors.Is(err, repository.ErrIdempotencyConflict) {
		RespondError(w, http.StatusConflict, err.Error())
		return true
	}
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Unable to read idempotent result",
		)
		return true
	}
	if body == nil {
		return false
	}
	audit.Suppress(r)
	var response any = body
	if auth.IsExecuteToken(r.Context()) {
		var cached repository.ReleaseRolloutDetail
		if json.Unmarshal(body, &cached) != nil ||
			!ownsRolloutReplay(r, repo, projectID, cached.Rollout.ID) {
			RespondError(
				w,
				http.StatusForbidden,
				repository.ErrTokenExecutionDenied.Error(),
			)
			return true
		}
		cached.HidePriorDeployments()
		response = cached
	}
	w.Header().Set("Idempotency-Replayed", "true")
	RespondJSON(w, http.StatusCreated, response)
	return true
}

func ownsRolloutReplay(
	r *http.Request, repo *repository.Repository, projectID, id int64,
) bool {
	current, err := repo.Queries.GetReleaseRolloutForProject(
		r.Context(),
		db.GetReleaseRolloutForProjectParams{
			ID:        id,
			ProjectID: projectID,
		},
	)
	owner := current.ReleaseRollout.InvokingTokenID
	return err == nil && owner.Valid &&
		owner.String == auth.ExecuteTokenID(r.Context())
}

func parseRolloutParams(
	w http.ResponseWriter, r *http.Request,
) (int64, int64, bool) {
	projectID, ok := requireProjectFromContext(w, r)
	if !ok {
		return 0, 0, false
	}
	rolloutID, err := parseParamInt(r, "rolloutId")
	if err != nil || rolloutID <= 0 {
		RespondError(w, http.StatusBadRequest, invalidRolloutIDMessage)
		return 0, 0, false
	}
	return projectID, rolloutID, true
}

func writeRolloutError(w http.ResponseWriter, err error) {
	status, msg := handler.RolloutHTTPStatus(err), err.Error()
	if status == http.StatusNotFound {
		msg = rolloutNotFoundMessage
	}
	RespondError(w, status, msg)
}
