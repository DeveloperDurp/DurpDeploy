package handler

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/rollout"
	"durpdeploy/internal/runner"
	"durpdeploy/views/pages"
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

func (h *RolloutHandler) List(w http.ResponseWriter, r *http.Request) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, invalidProjectIDMessage, http.StatusBadRequest)
		return
	}
	h.renderList(w, r, projectID, http.StatusOK, "")
}

// Validation errors render the current page, even on a control's POST URL.
func writeRolloutError(w http.ResponseWriter, r *http.Request, status int) {
	if isFragmentRequest(r) && status < http.StatusInternalServerError {
		w.Header().Set(hxRetargetHeader, "#page-content")
		w.Header().Set("HX-Push-Url", "false")
	}
	w.WriteHeader(status)
}

func (h *RolloutHandler) renderList(w http.ResponseWriter, r *http.Request,
	projectID int64, status int, msg string,
) {
	ctx := r.Context()
	project, err := h.repo.Queries.GetProject(ctx, projectID)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, projectNotFoundMessage, http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	preview := r.Method == http.MethodGet &&
		r.Header.Get("HX-Target") == "rollout-preview"
	start, err := h.rolloutStart(r, project, preview)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if preview {
		if err := pages.RolloutPreview(projectID, start, true).Render(ctx, w); err != nil {
			http.Error(w, "Cannot render rollout preview", 500)
		}
		return
	}
	_, offset := parseDeploymentListPagination("", r.URL.Query().Get("offset"))
	rows, err := h.repo.Queries.ListReleaseRolloutsByProject(
		ctx,
		db.ListReleaseRolloutsByProjectParams{
			ProjectID:  projectID,
			PageLimit:  pages.RolloutsPerPage + 1,
			PageOffset: offset,
		},
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if status != http.StatusOK {
		writeRolloutError(w, r, status)
	}
	if err := pages.ReleaseRolloutsPage(project, rows, start, offset, msg, r.URL.Path).Render(ctx, w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// Preview only a release from this project. Creation checks eligibility again.
func (h *RolloutHandler) rolloutStart(
	r *http.Request, project db.Project, preview bool,
) (pages.RolloutStart, error) {
	ctx, q := r.Context(), h.repo.Queries
	var start pages.RolloutStart
	if !pages.CanDeploy(ctx) || !project.LifecycleID.Valid {
		return start, nil
	}
	raw := r.FormValue("release_id")
	start.Note = r.PostForm.Get("note")
	start.Restart = isTruthy(r.FormValue("restart_from_first_stage"))
	// A picker change needs only the selected snapshot, not the option list.
	if !preview || raw == "" {
		choices, err := q.ListProjectPromotionReleases(ctx, project.ID)
		if err != nil || len(choices) == 0 {
			return start, err
		}
		start.Releases = choices
	}
	var id int64
	if raw == "" {
		id = start.Releases[0].ID
	} else {
		var err error
		if id, err = positivePreviewID(raw, "release_id"); err != nil {
			return start, nil
		}
	}
	selected, err := q.GetDeploymentRelease(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return start, nil
	}
	if err != nil {
		return start, err
	}
	if selected.ProjectID != project.ID {
		return start, nil
	}
	start.ReleaseID = selected.ID
	envs, err := q.ListEnvironments(ctx)
	if err == nil {
		start.ReleasePromotion, err = h.repo.PreviewReleaseRollout(
			ctx, project, selected, envs, start.Restart,
		)
	}
	if err != nil {
		start.Reason = rolloutMessage(err)
	}
	return start, nil
}

func rolloutMessage(err error) string {
	switch {
	case errors.Is(err, repository.ErrReleaseHasActiveDeployment):
		return "Wait for the active deployment to finish and confirm cleanup before starting a rollout."
	case errors.Is(err, repository.ErrRolloutNoStages):
		return "Add stages to the assigned lifecycle before starting a rollout."
	case errors.Is(err, repository.ErrRolloutNoRemainingStages):
		return "This release already succeeded in every environment. Select Start from stage 1 to deploy it again."
	case errors.Is(err, repository.ErrRolloutConflict):
		return "The starting environment or deployment status changed. Check the latest rollout and deployment status before trying again."
	case errors.Is(err, repository.ErrRolloutApprovalRequired):
		return "An administrator must approve the pending deployment before this rollout can continue."
	case errors.Is(err, repository.ErrRolloutNotFound),
		errors.Is(err, sql.ErrNoRows):
		return "The release or rollout is no longer available. Choose another release."
	case RolloutHTTPStatus(err) >= 500:
		return "Unable to update the rollout. Check its status before trying again."
	default:
		return err.Error()
	}
}

func (h *RolloutHandler) Create(w http.ResponseWriter, r *http.Request) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, invalidProjectIDMessage, http.StatusBadRequest)
		return
	}
	user := auth.UserFromContext(r.Context())
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form data", http.StatusBadRequest)
		return
	}
	releaseID, err := strconv.ParseInt(r.FormValue("release_id"), 10, 64)
	if err != nil || releaseID <= 0 {
		h.renderList(
			w, r, projectID, http.StatusUnprocessableEntity,
			"Select a release to start a rollout.",
		)
		return
	}
	restart := isTruthy(r.FormValue("restart_from_first_stage"))
	note := r.FormValue("note")
	var expected int64
	if raw := r.PostForm.Get("expected_environment_id"); raw != "" {
		expected, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || expected <= 0 {
			http.Error(w, "Invalid promotion target", http.StatusBadRequest)
			return
		}
	}

	res, err := h.repo.CreateReleaseRollout(
		r.Context(),
		repository.ReleaseRolloutRequest{
			ProjectID:             projectID,
			ReleaseID:             releaseID,
			ActorUserID:           user.ID,
			ActorEmail:            user.Email,
			RestartFromFirstStage: restart,
			ManualPromotion:       true,
			ExpectedEnvironmentID: expected,
			Note:                  note,
		},
		repository.IdempotencyRequest{},
		repository.TokenInvocation{},
	)
	if err != nil {
		h.renderList(
			w, r, projectID, RolloutHTTPStatus(err), rolloutMessage(err),
		)
		return
	}
	rollout.LaunchActivated(h.runner, res.ActivatedDeployment)
	audit.SetRolloutTarget(r, projectID, res.Detail.Rollout.ID)
	redirectToRollout(w, r, projectID, res.Detail.Rollout.ID)
}

func (h *RolloutHandler) Get(w http.ResponseWriter, r *http.Request) {
	h.detail(w, r, false, nil)
}

func (h *RolloutHandler) Status(w http.ResponseWriter, r *http.Request) {
	h.detail(w, r, true, nil)
}

func (h *RolloutHandler) detail(
	w http.ResponseWriter, r *http.Request, fragment bool, problem error,
) {
	projectID, id, ok := parseWebRolloutParams(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	detail, err := h.repo.GetReleaseRolloutDetail(ctx, projectID, id)
	if err != nil {
		http.Error(w, err.Error(), RolloutHTTPStatus(err))
		return
	}
	if fragment {
		err = pages.ReleaseRolloutStatusFragment(detail).Render(ctx, w)
	} else {
		msg, path := "", r.URL.Path
		if problem != nil {
			writeRolloutError(w, r, RolloutHTTPStatus(problem))
			msg = rolloutMessage(problem)
			path = fmt.Sprintf("/projects/%d/rollouts/%d", projectID, id)
		}
		err = pages.ReleaseRolloutDetailPage(detail, msg, path).Render(ctx, w)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *RolloutHandler) Control(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		projectID, id, ok := parseWebRolloutParams(w, r)
		if !ok {
			return
		}
		user := auth.UserFromContext(r.Context())
		if user == nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if err := ApplyRolloutControl(
			r, h.repo, h.runner, action, projectID, id, user.ID,
		); err != nil {
			h.detail(w, r, false, err)
			return
		}
		audit.SetRolloutTarget(r, projectID, id)
		redirectToRollout(w, r, projectID, id)
	}
}

// ApplyRolloutControl uses the same durable transition for web and API requests.
// The coordinator retries any work left after the transaction commits.
func ApplyRolloutControl(r *http.Request, repo *repository.Repository,
	rnr *runner.DeploymentRunner, action string, projectID, id, userID int64,
) error {
	ctx := r.Context()
	inv := auth.TokenInvocationFromContext(ctx)
	switch action {
	case "pause":
		_, err := repo.PauseReleaseRollout(ctx, projectID, id, userID, inv)
		return err
	case "resume", "redeploy":
		redeploy := action == "redeploy"
		revision, stageID, err := parseRolloutTarget(r, redeploy)
		if err != nil {
			return err
		}
		if redeploy {
			_, err = repo.RedeployReleaseRolloutStage(
				ctx, projectID, id, userID, inv, revision, stageID,
			)
		} else {
			_, err = repo.ResumeReleaseRolloutAtRevision(
				ctx, projectID, id, userID, inv, revision,
			)
		}
		if err != nil {
			return err
		}
		if adv, err := repo.AdvanceReleaseRollout(ctx, id); err == nil {
			rollout.LaunchActivated(rnr, adv.ActivatedDeployment)
		}
	case "cancel":
		res, err := repo.CancelReleaseRollout(ctx, projectID, id, inv)
		if err != nil {
			return err
		}
		if res.ActiveDeployment != nil && rnr != nil {
			_, _ = rnr.CancelDeployment(ctx, *res.ActiveDeployment)
			_, _ = repo.AdvanceReleaseRollout(ctx, id)
		}
	default:
		return repository.ErrRolloutConflict
	}
	return nil
}

func parseRolloutTarget(
	r *http.Request, redeploy bool,
) (revision, stageID int64, err error) {
	query := r.URL.Query()
	if raw := query.Get("revision"); raw != "" || redeploy {
		revision, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || revision <= 0 {
			return 0, 0, repository.ErrRolloutConflict
		}
	}
	if redeploy {
		stageID, err = strconv.ParseInt(query.Get("stage_id"), 10, 64)
		if err != nil || stageID <= 0 {
			return 0, 0, repository.ErrRolloutConflict
		}
	}
	return revision, stageID, nil
}

func redirectToRollout(
	w http.ResponseWriter, r *http.Request, projectID, rolloutID int64,
) {
	http.Redirect(
		w,
		r,
		fmt.Sprintf("/projects/%d/rollouts/%d", projectID, rolloutID),
		http.StatusSeeOther,
	)
}

func parseWebRolloutParams(
	w http.ResponseWriter, r *http.Request,
) (int64, int64, bool) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, invalidProjectIDMessage, http.StatusBadRequest)
		return 0, 0, false
	}
	rolloutID, err := strconv.ParseInt(chi.URLParam(r, "rolloutId"), 10, 64)
	if err != nil || rolloutID <= 0 {
		http.Error(w, "Invalid rollout ID", http.StatusBadRequest)
		return 0, 0, false
	}
	return projectID, rolloutID, true
}

func RolloutHTTPStatus(err error) int {
	switch {
	case errors.Is(err, repository.ErrRolloutNotFound),
		errors.Is(err, sql.ErrNoRows):
		return http.StatusNotFound
	case errors.Is(err, repository.ErrRolloutAuthorizationDenied),
		errors.Is(err, repository.ErrTokenExecutionDenied):
		return http.StatusForbidden
	case errors.Is(err, repository.ErrIdempotencyConflict),
		errors.Is(err, repository.ErrRolloutConflict),
		errors.Is(err, repository.ErrRolloutApprovalRequired):
		return http.StatusConflict
	case errors.Is(err, repository.ErrRolloutNoLifecycle),
		errors.Is(err, repository.ErrRolloutNoStages),
		errors.Is(err, repository.ErrRolloutNoRemainingStages),
		errors.Is(err, repository.ErrRolloutMissingArgoTarget),
		errors.Is(err, repository.ErrRolloutMissingArgoPackage),
		errors.Is(err, repository.ErrRolloutArgoStageIncompatible),
		errors.Is(err, repository.ErrLegacyServerStep):
		return http.StatusUnprocessableEntity
	default:
		return http.StatusInternalServerError
	}
}
