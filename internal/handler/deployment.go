package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gate"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"durpdeploy/views/pages"
)

const (
	deploymentCannotCancelMessage = "Deployment cannot be cancelled in its current state"
	projectNotFoundMessage        = "Project not found"
)

type DeploymentHandler struct {
	repo   *repository.Repository
	runner *runner.DeploymentRunner
}

const (
	deploymentOperationField  = "operation"
	scriptDeploymentOperation = "script"
	argoDeploymentOperation   = "argocd"
)

func NewDeploymentHandler(
	repo *repository.Repository,
	runner *runner.DeploymentRunner,
) *DeploymentHandler {
	return &DeploymentHandler{repo: repo, runner: runner}
}

// gateViolation describes a single reason a deployment is blocked by a project's
// lifecycle. The message is shown verbatim in the 422 response and as the body
// of the confirm() dialog when force=true is being used.
type gateViolation struct {
	project    db.Project
	reason     string
	bypassable bool // true = force=true can override; false = hard restriction
}

// NewDeploymentPage renders the dedicated /projects/{id}/deploy page.
// Loads the project, its releases (newest first), and the per-env gate
// state for the env dropdown. 404s on missing project.
//
// Optional query: ?release_id=N pre-selects the release and computes
// release-aware gate state (an env is deployable only when its prior
// stage has succeeded with the same release). Without release_id, every
// lifecycle stage is shown as deployable.
func (h *DeploymentHandler) NewDeploymentPage(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, "Invalid project ID", http.StatusBadRequest)
		return
	}

	project, err := h.repo.Queries.GetProject(r.Context(), projectID)
	if err != nil {
		if err == sql.ErrNoRows {
			http.Error(w, projectNotFoundMessage, http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	targets, err := h.argoDeployTargets(r, projectID)
	if err != nil {
		http.Error(w, "Cannot read ArgoCD targets", 500)
		return
	}
	query := r.URL.Query()
	operation := query.Get(deploymentOperationField)
	if len(targets) > 0 && operation != argoDeploymentOperation {
		releaseID, _ := strconv.ParseInt(query.Get("release_id"), 10, 64)
		environmentID, _ := ParseArgoEnvironmentID(query.Get("environment_id"))
		href := pages.ArgoDeployPath(project.ID, releaseID, environmentID)
		if planID := query.Get("plan_id"); planID != "" {
			href += "&plan_id=" + url.QueryEscape(planID)
		} else if query.Get("review") == "1" {
			href += "&review=1"
		}
		http.Redirect(w, r, href, http.StatusSeeOther)
		return
	}
	if len(targets) == 0 && isArgoDeployPage(r) {
		var releaseID int64
		if raw := r.URL.Query().Get("release_id"); raw != "" {
			if id, pErr := positivePreviewID(raw, "release_id"); pErr == nil {
				if sel, rErr := h.repo.Queries.GetDeploymentRelease(
					r.Context(),
					id,
				); rErr == nil && sel.ProjectID == projectID {
					releaseID = sel.ID
				}
			}
		}
		w.WriteHeader(http.StatusConflict)
		page := pages.DeployErrorPage(
			project,
			releaseID,
			r.URL.Path,
			fmt.Sprintf("/projects/%d", project.ID),
			"This project has no ArgoCD deployment targets.",
		)
		if err := page.Render(r.Context(), w); err != nil {
			http.Error(w, "Cannot render deployment", 500)
		}
		return
	}

	releases, err := h.repo.Queries.ListReleasesByProject(
		r.Context(),
		projectID,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	selectedRelease := selectedDeploymentRelease(
		releases, r.URL.Query().Get("release_id"),
	)
	if len(targets) > 0 {
		h.argoDeployPage(w, r, project, releases, selectedRelease, targets)
		return
	}

	envs, err := h.availableEnvsForDeployPage(r, project, selectedRelease)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	renderCtx := r.Context()
	requestedEnvID, _ := strconv.ParseInt(query.Get("environment_id"), 10, 64)
	if selectedEnvID, autoSelected := ResolveDeploymentTargetEnvironment(
		project, selectedRelease, envs, requestedEnvID,
	); selectedEnvID > 0 {
		renderCtx = pages.WithDeployFormState(
			renderCtx,
			pages.DeployFormState{
				EnvironmentID:           selectedEnvID,
				EnvironmentAutoSelected: autoSelected,
			},
		)
	}
	if err := pages.DeployFormPage(project, releases, selectedRelease, envs, r.URL.Path, r.FormValue(deploymentOperationField) == scriptDeploymentOperation).
		Render(renderCtx, w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func selectedDeploymentRelease(
	releases []db.Release,
	value string,
) *db.Release {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return nil
	}
	for i := range releases {
		if releases[i].ID == id {
			return &releases[i]
		}
	}
	return nil
}

// availableEnvsForDeployPage computes the per-env gate state for the
// deploy page's env dropdown. The behaviour splits three ways:
//   - Free-floating project (no lifecycle): every env is deployable.
//   - Lifecycle-bound, no release picked: every lifecycle stage is
//     shown as deployable. The user has to pick a release first; once
//     they do, the URL reloads with ?release_id= and the per-release
//     gate is applied.
//   - Lifecycle-bound, release picked: only stages whose prior stage
//     has succeeded with this release (or which is the first stage)
//     are deployable. Other stages are bypassable via force. Stages
//     already at this version are hidden — there's nothing to do.
//
// On a lifecycle-bound project the envs are returned in lifecycle stage
// order (dev before test before prod) so the dropdown reads as a deploy
// path. Non-stage envs are always hidden.
func (h *DeploymentHandler) availableEnvsForDeployPage(
	r *http.Request,
	project db.Project,
	release *db.Release,
) ([]pages.AvailableEnv, error) {
	return availableEnvsForRelease(r.Context(), h.repo, project, release)
}

// ScheduleDeployment handles POST /projects/{id}/deploy. The body is
// {release_id, environment_id, force}. It validates the release belongs
// to this project, runs the existing promotion gate (with force as the
// override), and creates + dispatches a deployment just like
// CreateDeployment — but reached via a project-scoped URL.
func (h *DeploymentHandler) ScheduleDeployment(
	w http.ResponseWriter,
	r *http.Request,
) {
	project, release, environmentID, ok := h.deploymentSelection(w, r)
	if !ok {
		return
	}
	targets, err := h.argoDeployTargets(r, project.ID)
	if err != nil {
		http.Error(w, "Cannot read ArgoCD targets", 500)
		return
	}
	if len(targets) > 0 {
		if hasWebStepSelectionInput(r) {
			http.Error(
				w,
				"Step selection is not supported for ArgoCD sync deployments",
				http.StatusUnprocessableEntity,
			)
			return
		}
		h.prepareArgoDeploy(w, r, project, release, environmentID, targets)
		return
	}
	if r.FormValue(deploymentOperationField) == argoDeploymentOperation {
		http.Error(
			w,
			"Configure an ArgoCD target before deploying",
			http.StatusUnprocessableEntity,
		)
		return
	}
	force := isTruthy(r.FormValue("force"))
	note := r.FormValue("note")
	noteParam := sql.NullString{String: note, Valid: note != ""}

	violation, blocked := h.checkPromotionGate(
		r,
		project,
		release,
		environmentID,
	)
	if blocked {
		if !violation.bypassable || !force {
			h.renderDeployGateError(
				w, r, project, release, violation.reason, environmentID,
			)
			return
		}
		// Only admins may override a bypassable promotion gate.
		if u := auth.UserFromContext(
			r.Context(),
		); u == nil ||
			u.Role != "admin" {
			http.Error(
				w,
				"only admins can force deployments past lifecycle gates",
				http.StatusForbidden,
			)
			return
		}
	}

	requiresApproval, err := gate.RequiresApproval(
		r.Context(),
		h.repo.Queries,
		project,
		environmentID,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	initialStatus := "pending"
	if requiresApproval {
		initialStatus = "pending_approval"
	}

	forcedFlag := int64(0)
	if force && violation != nil && violation.bypassable {
		forcedFlag = 1
	}

	selection, selectedIndices, hasSelection, selErr := parseWebStepSelection(r)
	state := pages.DeployFormState{
		SelectedIndices: selectedIndices,
		HasSelection:    hasSelection,
		EnvironmentID:   environmentID,
	}
	if selErr != nil {
		state.Message = stepSelectionUserError(selErr)
		h.renderDeploySelectionError(
			w, r, project, release, http.StatusUnprocessableEntity, state,
		)
		return
	}

	audit.SetReleaseProvenance(r, release)
	result, err := h.repo.CreateDeploymentWithSelection(
		r.Context(),
		db.CreateDeploymentParams{
			ReleaseID:     release.ID,
			EnvironmentID: environmentID,
			Status:        initialStatus,
			StartedAt:     sql.NullInt64{},
			FinishedAt:    sql.NullInt64{},
			Forced:        forcedFlag,
			Note:          noteParam,
			AnsibleCheckMode: repository.AnsibleCheckMode(
				isTruthy(r.FormValue("ansible_check_mode")),
			),
		},
		selection,
	)
	if err != nil {
		h.renderScriptDeploymentError(w, r, project, release, state, err)
		return
	}
	if result.StepSelection != nil {
		audit.SetDeploymentStepSelection(r, *result.StepSelection)
	}

	h.startLocalDeployment(result)

	http.Redirect(
		w,
		r,
		fmt.Sprintf("/deployments/%d", result.Deployment.ID),
		http.StatusSeeOther,
	)
}

func (h *DeploymentHandler) renderScriptDeploymentError(
	w http.ResponseWriter,
	r *http.Request,
	project db.Project,
	release db.Release,
	state pages.DeployFormState,
	err error,
) {
	switch {
	case errors.Is(err, repository.ErrInvalidStepSelection):
		state.Message = stepSelectionUserError(err)
		h.renderDeploySelectionError(
			w, r, project, release, http.StatusUnprocessableEntity, state,
		)
	case errors.Is(err, repository.ErrStaleStepSelection):
		latest, relErr := h.repo.Queries.GetDeploymentRelease(
			r.Context(),
			release.ID,
		)
		if relErr == nil {
			release = latest
		}
		state.Message = "This release snapshot changed. Review the updated steps and select which steps to run."
		state.SelectedIndices = nil
		state.HasSelection = true
		h.renderDeploySelectionError(
			w,
			r,
			project,
			release,
			http.StatusConflict,
			state,
		)
	default:
		writeDeploymentCreationError(w, err)
	}
}

func (h *DeploymentHandler) argoDeployTargets(
	r *http.Request, projectID int64,
) ([]repository.ArgoTarget, error) {
	if r.FormValue(deploymentOperationField) == scriptDeploymentOperation {
		return nil, nil
	}
	return h.repo.ArgoTargets(r.Context(), projectID)
}

func (h *DeploymentHandler) deploymentSelection(
	w http.ResponseWriter,
	r *http.Request,
) (db.Project, db.Release, int64, bool) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, "Invalid project ID", http.StatusBadRequest)
		return db.Project{}, db.Release{}, 0, false
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return db.Project{}, db.Release{}, 0, false
	}

	releaseID, err := strconv.ParseInt(r.FormValue("release_id"), 10, 64)
	if err != nil {
		http.Error(w, "Invalid release ID", http.StatusBadRequest)
		return db.Project{}, db.Release{}, 0, false
	}

	environmentID, err := strconv.ParseInt(
		r.FormValue("environment_id"),
		10,
		64,
	)
	if err != nil {
		http.Error(w, "Invalid environment ID", http.StatusBadRequest)
		return db.Project{}, db.Release{}, 0, false
	}

	if _, err := h.repo.Queries.GetEnvironment(
		r.Context(),
		environmentID,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			SetToastError(w, "Environment not found")
			http.Error(
				w,
				"Environment not found",
				http.StatusUnprocessableEntity,
			)
			return db.Project{}, db.Release{}, 0, false
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return db.Project{}, db.Release{}, 0, false
	}

	release, err := h.repo.Queries.GetDeploymentRelease(r.Context(), releaseID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, releaseNotFoundMessage, http.StatusBadRequest)
		} else {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return db.Project{}, db.Release{}, 0, false
	}

	if release.ProjectID != projectID {
		http.Error(
			w,
			"Release does not belong to this project",
			http.StatusBadRequest,
		)
		return db.Project{}, db.Release{}, 0, false
	}

	project, err := h.repo.Queries.GetProject(r.Context(), projectID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, projectNotFoundMessage, http.StatusBadRequest)
		} else {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return db.Project{}, db.Release{}, 0, false
	}
	return project, release, environmentID, true
}

func writeDeploymentCreationError(w http.ResponseWriter, err error) {
	if writeArtifactError(w, err) {
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, releaseNotFoundMessage, http.StatusNotFound)
		return
	}
	if errors.Is(err, repository.ErrLegacyServerStep) {
		http.Error(
			w,
			repository.ErrLegacyServerStep.Error(),
			http.StatusConflict,
		)
		return
	}
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

func (h *DeploymentHandler) renderDeploySelectionError(
	w http.ResponseWriter,
	r *http.Request,
	project db.Project,
	release db.Release,
	status int,
	state pages.DeployFormState,
) {
	releases, err := h.repo.Queries.ListReleasesByProject(
		r.Context(),
		project.ID,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	envs, err := h.availableEnvsForDeployPage(r, project, &release)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	state.AnsibleCheckMode = isTruthy(r.FormValue("ansible_check_mode"))
	state.Note = r.FormValue("note")
	ctx := pages.WithDeployFormState(r.Context(), state)
	if r.Header.Get(hxBoostedHeader) == "true" {
		w.Header().Set("HX-Retarget", "#page-content")
		w.Header().Set("HX-Reselect", "#page-content")
		w.Header().Set("HX-Reswap", "outerHTML")
	}
	w.WriteHeader(status)
	if err := pages.DeployFormPage(
		project,
		releases,
		&release,
		envs,
		r.URL.Path,
		r.FormValue(deploymentOperationField) == scriptDeploymentOperation,
	).Render(ctx, w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func hasWebStepSelectionInput(r *http.Request) bool {
	if r.Form == nil {
		_ = r.ParseForm()
	}
	return r.Form.Has("step_selection_present") ||
		r.Form.Has("step_indices") ||
		r.Form.Has("steps_snapshot_sha256")
}

func parseWebStepSelection(
	r *http.Request,
) (*repository.StepSelectionRequest, []int, bool, error) {
	if !hasWebStepSelectionInput(r) {
		return nil, nil, false, nil
	}
	rawValues := r.Form["step_indices"]
	indices := make([]int, 0, len(rawValues))
	for _, raw := range rawValues {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		idx, err := strconv.Atoi(trimmed)
		if err != nil {
			return nil, indices, true, fmt.Errorf(
				"%w: invalid step index %q",
				repository.ErrInvalidStepSelection,
				trimmed,
			)
		}
		indices = append(indices, idx)
	}
	req := repository.StepSelectionRequest{
		SnapshotSHA256: r.FormValue("steps_snapshot_sha256"),
		StepIndices:    indices,
	}
	normalized, err := repository.NormalizedStepSelection(req)
	if err != nil {
		return nil, indices, true, err
	}
	return &normalized, normalized.StepIndices, true, nil
}

func stepSelectionUserError(err error) string {
	msg := err.Error()
	msg = strings.TrimPrefix(msg, "create deployment: ")
	msg = strings.TrimPrefix(
		msg,
		repository.ErrInvalidStepSelection.Error()+": ",
	)
	return msg
}

// renderDeployGateError preserves selections from the current release snapshot.
func (h *DeploymentHandler) renderDeployGateError(
	w http.ResponseWriter,
	r *http.Request,
	project db.Project,
	release db.Release,
	reason string,
	environmentID int64,
) {
	if r.Header.Get(hxBoostedHeader) == "true" {
		http.Error(w, reason, http.StatusUnprocessableEntity)
		return
	}
	selection, indices, hasSelection, _ := parseWebStepSelection(r)
	if selection == nil || selection.SnapshotSHA256 !=
		repository.ReleaseStepsSnapshotSHA256(release.StepsJson) {
		indices = nil
	}
	h.renderDeploySelectionError(
		w, r, project, release, http.StatusUnprocessableEntity,
		pages.DeployFormState{
			Message:         reason,
			SelectedIndices: indices,
			HasSelection:    hasSelection,
			EnvironmentID:   environmentID,
		},
	)
}

// checkPromotionGate enforces two rules when a project has a lifecycle:
//  1. The target environment must be a stage in the lifecycle (force cannot bypass).
//  2. There must be a successful deployment of the same release to the previous stage.
//
// Returns the violation (for the message) and true if blocked. Returns nil, false if
// the deploy is allowed. Free-floating projects (no lifecycle) always return nil, false.
func (h *DeploymentHandler) checkPromotionGate(
	r *http.Request,
	project db.Project,
	release db.Release,
	environmentID int64,
) (*gateViolation, bool) {
	state, err := evaluateGate(
		r.Context(),
		h.repo,
		project,
		release,
		environmentID,
	)
	if err != nil {
		return &gateViolation{
			project:    project,
			reason:     err.Error(),
			bypassable: false,
		}, true
	}
	if state.deployable {
		return nil, false
	}
	return &gateViolation{
		project:    project,
		reason:     state.reason,
		bypassable: state.bypassable,
	}, true
}

func isTruthy(s string) bool {
	switch s {
	case "true", "1", "on", "yes":
		return true
	}
	return false
}

func (h *DeploymentHandler) CancelDeployment(
	w http.ResponseWriter,
	r *http.Request,
) {
	deployment, ok := h.deploymentFromRequest(w, r)
	if !ok {
		return
	}
	result, err := h.runner.CancelDeployment(r.Context(), deployment)
	switch {
	case result.Kind == runner.CancellationIneligible,
		result.Kind == runner.CancellationRemote &&
			errors.Is(err, repository.ErrRemoteLifecycleConflict):
		http.Error(w, deploymentCannotCancelMessage, http.StatusBadRequest)
	case err == nil:
		if r.URL.Query().Get("stay") == "1" && isFragmentRequest(r) {
			w.Header().Set("HX-Refresh", "true")
			w.WriteHeader(http.StatusOK)
			return
		}
		h.renderCancellationStatus(w, r, deployment.ID)
	case result.Kind == runner.CancellationPrestart:
		http.Error(w, deploymentCannotCancelMessage, http.StatusConflict)
	case result.Kind == runner.CancellationArtifact:
		http.Error(w, "Artifact cancellation failed", http.StatusConflict)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *DeploymentHandler) renderCancellationStatus(
	w http.ResponseWriter,
	r *http.Request,
	id int64,
) {
	deployment, err := h.repo.Queries.GetDeployment(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if r.Header.Get(hxRequestHeader) == "true" {
		renderCtx := r.Context()
		if retryView, err := h.deploymentStepRetryView(
			renderCtx,
			deployment.ID,
		); err == nil {
			renderCtx = pages.WithDeploymentStepRetry(renderCtx, retryView)
		}
		rollbackID := h.rollbackActionID(renderCtx, deployment)
		if err := pages.DeploymentStatusUpdate(deployment, false, rollbackID).
			Render(renderCtx, w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	} else {
		http.Redirect(
			w,
			r,
			fmt.Sprintf("/deployments/%d", deployment.ID),
			http.StatusSeeOther,
		)
	}
}

// ApproveDeployment handles POST /deployments/{id}/approve. Marks the
// deployment as approved and dispatches the runner. Only valid when
// the deployment is in pending_approval status.
func (h *DeploymentHandler) ApproveDeployment(
	w http.ResponseWriter,
	r *http.Request,
) {
	deployment, ok := h.deploymentFromRequest(w, r)
	if !ok {
		return
	}
	id := deployment.ID

	if deployment.Status != "pending_approval" {
		http.Error(w, "Deployment is not pending approval", http.StatusConflict)
		return
	}

	// Gate: only admins can approve. The stored `required_approver_role` in
	// `deployment_approvals` is descriptive only — the real gate is here.
	u := auth.UserFromContext(r.Context())
	if u == nil || u.Role != "admin" {
		http.Error(
			w,
			"only admins can approve deployments",
			http.StatusForbidden,
		)
		return
	}
	approvedBy := u.Name
	approverUserID := sql.NullInt64{Int64: u.ID, Valid: true}

	result, err := h.repo.ApproveDeploymentAsGlobalAdmin(
		r.Context(),
		db.CreateApprovalParams{
			DeploymentID:         id,
			ApprovedBy:           approvedBy,
			ApproverUserID:       approverUserID,
			RequiredApproverRole: "admin",
		},
	)
	if err != nil {
		if errors.Is(err, repository.ErrDeploymentApprovalConflict) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	h.startLocalDeployment(result)

	if r.FormValue("stay") == "1" {
		// Dashboard initiated: stay on the list and refresh it.
		w.Header().Set("HX-Trigger", "home-deployments-refreshed")
		w.WriteHeader(http.StatusOK)
		return
	}
	// The rollout form opens the deployment. Its own approval button stays put.
	navigateProjectPage(w, r, fmt.Sprintf("/deployments/%d", id),
		r.Header.Get(hxBoostedHeader) == "true")
}

func (h *DeploymentHandler) RedeployDeployment(
	w http.ResponseWriter,
	r *http.Request,
) {
	idStr := chi.URLParam(r, "id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, "Invalid deployment ID", http.StatusBadRequest)
		return
	}

	source, err := h.repo.Queries.GetDeployment(r.Context(), id)
	if err != nil {
		if err == sql.ErrNoRows {
			http.Error(w, "Deployment not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if source.Status != "succeeded" && source.Status != "failed" &&
		source.Status != "cancelled" && source.Status != "rejected" &&
		source.Status != "expired" && source.Status != "cleanup_unconfirmed" {
		http.Error(
			w,
			"Source deployment is not in a terminal state",
			http.StatusConflict,
		)
		return
	}
	if source.Operation == repository.ArgoSyncOperation {
		http.Error(w, repository.ErrArgoOperation.Error(), http.StatusConflict)
		return
	}

	release, err := h.repo.Queries.GetDeploymentRelease(
		r.Context(),
		source.ReleaseID,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			http.Error(w, releaseNotFoundMessage, http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	project, err := h.repo.Queries.GetProject(r.Context(), release.ProjectID)
	if err != nil {
		http.Error(w, projectNotFoundMessage, http.StatusNotFound)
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
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if blocked {
		http.Error(w, reason, http.StatusUnprocessableEntity)
		return
	}

	note := sql.NullString{
		String: fmt.Sprintf("Re-run of #%d", source.ID),
		Valid:  true,
	}
	initialStatus := "pending"
	if requiresApproval {
		initialStatus = "pending_approval"
	}
	result, err := h.repo.CreateDeploymentFromDeployment(
		r.Context(),
		db.CreateDeploymentParams{
			ReleaseID:     source.ReleaseID,
			EnvironmentID: source.EnvironmentID,
			Status:        initialStatus,
			StartedAt:     sql.NullInt64{},
			FinishedAt:    sql.NullInt64{},
			Forced:        0,
			Note:          note,
		},
		source.ID,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(
				w,
				"Release or source deployment not found",
				http.StatusNotFound,
			)
			return
		}
		if errors.Is(err, repository.ErrStepRetryWholeDeploymentRepeat) {
			http.Error(
				w,
				repository.ErrStepRetryWholeDeploymentRepeat.Error(),
				http.StatusUnprocessableEntity,
			)
			return
		}
		if errors.Is(err, repository.ErrContainerCleanupUnconfirmed) {
			http.Error(
				w,
				repository.ErrContainerCleanupUnconfirmed.Error(),
				http.StatusConflict,
			)
			return
		}
		if writeArtifactError(w, err) {
			return
		}
		if errors.Is(err, repository.ErrLegacyServerStep) {
			http.Error(
				w,
				repository.ErrLegacyServerStep.Error(),
				http.StatusConflict,
			)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if result.StepSelection != nil {
		audit.SetDeploymentStepSelection(r, *result.StepSelection)
	}
	h.startLocalDeployment(result)

	if r.FormValue("stay") == "1" {
		// Dashboard initiated: stay on the list and refresh it.
		w.Header().Set("HX-Trigger", "home-deployments-refreshed")
		w.WriteHeader(http.StatusOK)
		return
	}
	navigateProjectPage(
		w,
		r,
		fmt.Sprintf("/deployments/%d", result.Deployment.ID),
		true,
	)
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

func assignProjectIDs(items []pages.DeploymentListItem, projects []db.Project) {
	// Projects have unique names, so reuse the list query to build links.
	byName := make(map[string]int64, len(projects))
	for _, p := range projects {
		byName[p.Name] = p.ID
	}
	for i := range items {
		if items[i].ProjectID == 0 {
			items[i].ProjectID = byName[items[i].ProjectName]
		}
	}
}

func (h *DeploymentHandler) ListDeployments(
	w http.ResponseWriter,
	r *http.Request,
) {
	h.listDeployments(w, r, 0, "")
}

func (h *DeploymentHandler) ListProjectDeployments(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "Invalid project ID", http.StatusBadRequest)
		return
	}
	project, err := h.repo.Queries.GetProject(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	h.listDeployments(w, r, project.ID, project.Name)
}

func (h *DeploymentHandler) listDeployments(
	w http.ResponseWriter,
	r *http.Request,
	projectID int64,
	projectName string,
) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	var isAdmin int64
	if user.Role == "admin" {
		isAdmin = 1
	}
	f := ParseDeploymentsFilter(r)
	if projectID > 0 {
		f.ProjectID = sql.NullInt64{Int64: projectID, Valid: true}
	}
	q := r.URL.Query()
	if (strings.TrimSpace(q.Get("from")) != "" && !f.FromUnix.Valid) ||
		(strings.TrimSpace(q.Get("to")) != "" && !f.ToUnix.Valid) {
		http.Error(
			w,
			"Enter valid dates in YYYY-MM-DD format.",
			http.StatusBadRequest,
		)
		return
	}
	if f.FromUnix.Valid && f.ToUnix.Valid && f.FromUnix.Int64 > f.ToUnix.Int64 {
		http.Error(
			w,
			"From date must be on or before To date.",
			http.StatusBadRequest,
		)
		return
	}
	query, err := ParseListQuery(q)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	view := pages.DeploymentsView{
		Query:         query,
		Limit:         f.Limit,
		Offset:        f.Offset,
		ProjectID:     projectID,
		ProjectName:   projectName,
		FilterProject: f.ProjectID,
		FilterEnv:     f.EnvID,
		FilterStatus:  f.Status,
		FilterFrom:    f.FromUnix,
		FilterTo:      f.ToUnix,
	}
	ctx := r.Context()
	if projectID > 0 {
		params, parseErr := ExecutionHistoryParams(q, query, f)
		if parseErr != nil {
			http.Error(w, parseErr.Error(), http.StatusBadRequest)
			return
		}
		err = h.projectExecutionHistory(ctx, params, &view)
	} else {
		view.Items, view.Total, err = h.deploymentHistoryResults(
			r, user, isAdmin, f, query,
		)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if projectID == 0 {
		if isAdmin == 1 {
			view.Projects, err = h.repo.Queries.ListProjects(ctx)
		} else {
			view.Projects, err = h.repo.Queries.ListProjectsForUser(
				ctx,
				user.ID,
			)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		assignProjectIDs(view.Items, view.Projects)
	}
	permissions := make(map[int64]bool)
	for i, item := range view.Items {
		if item.Deployment.Kind == "runbook" ||
			item.Deployment.WindowOpensAt == 0 || !auth.CanDeploy(ctx) {
			continue
		}
		if user.Role == "admin" || projectID > 0 {
			view.Items[i].CanCancel = true
			continue
		}
		if allowed, ok := permissions[item.ProjectID]; ok {
			view.Items[i].CanCancel = allowed
			continue
		}
		member, err := h.repo.Queries.GetEffectiveProjectMember(
			ctx,
			db.GetEffectiveProjectMemberParams{
				ProjectID: item.ProjectID, UserID: user.ID,
			},
		)
		if err != nil {
			http.Error(
				w,
				"Cannot check project permission",
				http.StatusInternalServerError,
			)
			return
		}
		view.Items[i].CanCancel = auth.CanDeploy(
			auth.WithProjectRole(ctx, member.Role),
		)
		permissions[item.ProjectID] = view.Items[i].CanCancel
	}
	appendOnly := isFragmentRequest(r) &&
		r.Header.Get("HX-Target") != "deployments-content"
	if isFragmentRequest(r) {
		if err := pages.DeploymentsList(view, appendOnly).
			Render(ctx, w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}
	if isAdmin == 1 {
		view.Envs, err = h.repo.Queries.ListEnvironments(ctx)
	} else if projectID > 0 {
		view.Envs, err = h.repo.Queries.ListProjectExecutionEnvironments(ctx, projectID)
	} else {
		view.Envs, err = h.repo.Queries.ListDeploymentEnvironmentsForUser(
			ctx,
			user.ID,
		)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := pages.DeploymentsListPage(view, r.URL.Path).
		Render(ctx, w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *DeploymentHandler) deploymentHistoryResults(
	r *http.Request,
	user *db.User,
	isAdmin int64,
	f DeploymentsFilter,
	query string,
) ([]pages.DeploymentListItem, int64, error) {
	if number, found := strings.CutPrefix(query, "#"); found {
		if id, err := strconv.ParseInt(number, 10, 64); err == nil && id > 0 {
			return h.deploymentHistoryByID(r.Context(), user, f, id)
		}
	}
	rows, total, err := h.repo.DeploymentHistoryPage(
		r.Context(),
		db.ListDeploymentsWithRefsFilteredParams{
			FQuery:     ListSearchPattern(query),
			UserID:     user.ID,
			IsAdmin:    isAdmin,
			FProjectID: f.ProjectID,
			FEnvID:     f.EnvID,
			FStatus:    f.Status,
			FFromUnix:  f.FromUnix,
			FToUnix:    f.ToUnix,
			PageOffset: f.Offset,
			PageLimit:  f.Limit,
		},
	)
	if err != nil {
		return nil, 0, err
	}

	items := make([]pages.DeploymentListItem, len(rows))
	for i, row := range rows {
		items[i] = pages.DeploymentListItem{
			Deployment: db.Deployment{
				ID:               row.ID,
				ReleaseID:        row.ReleaseID,
				EnvironmentID:    row.EnvironmentID,
				Status:           row.Status,
				WindowOpensAt:    row.WindowOpensAt,
				StartedAt:        row.StartedAt,
				FinishedAt:       row.FinishedAt,
				CreatedAt:        row.CreatedAt,
				Forced:           row.Forced,
				Note:             row.Note,
				AnsibleCheckMode: row.AnsibleCheckMode,
				Operation:        row.Operation,
			},
			ProjectName:     row.ProjectName,
			ReleaseVersion:  row.ReleaseVersion,
			EnvironmentName: row.EnvironmentName,
		}
	}

	return items, total, nil
}

func (h *DeploymentHandler) deploymentHistoryByID(
	ctx context.Context, user *db.User, f DeploymentsFilter, id int64,
) ([]pages.DeploymentListItem, int64, error) {
	q := h.repo.Queries
	d, err := q.GetDeployment(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if d.Kind != "deployment" ||
		(f.EnvID.Valid && f.EnvID.Int64 != d.EnvironmentID) ||
		(f.Status.Valid && f.Status.String != d.Status) ||
		(f.FromUnix.Valid && d.CreatedAt < f.FromUnix.Int64) ||
		(f.ToUnix.Valid && d.CreatedAt > f.ToUnix.Int64) {
		return nil, 0, nil
	}
	release, err := q.GetDeploymentRelease(ctx, d.ReleaseID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if f.ProjectID.Valid && f.ProjectID.Int64 != release.ProjectID {
		return nil, 0, nil
	}
	if user.Role != "admin" {
		_, err := q.GetEffectiveProjectMember(
			ctx,
			db.GetEffectiveProjectMemberParams{
				ProjectID: release.ProjectID, UserID: user.ID,
			},
		)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, 0, nil
		}
		if err != nil {
			return nil, 0, err
		}
	}
	if f.Offset > 0 {
		return nil, 1, nil
	}
	project, err := q.GetProject(ctx, release.ProjectID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	env, err := q.GetEnvironment(ctx, d.EnvironmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	return []pages.DeploymentListItem{{
		Deployment: d, ProjectID: project.ID, ProjectName: project.Name,
		ReleaseVersion: release.Version, EnvironmentName: env.Name,
	}}, 1, nil
}

// ponytail: matches the StatusBadge switch; adding a new status here means
// adding it to the switch in views/pages/deployments.templ too.
var allowedStatuses = map[string]struct{}{
	"queued":                     {},
	"pending":                    {},
	"running":                    {},
	"succeeded":                  {},
	"failed":                     {},
	"cancelled":                  {},
	"pending_approval":           {},
	"publishing_artifact":        {},
	"awaiting_artifact_approval": {},
	"rejected":                   {},
	"expired":                    {},
	"cleanup_unconfirmed":        {},
}

const (
	deploymentsDefaultLimit = 10
	deploymentsMaxLimit     = 100
)

// DeploymentsFilter is the parsed query-parameter filter for the deployments
// list endpoint. Exported so the JSON API handler can reuse the same parsing.
type DeploymentsFilter struct {
	ProjectID sql.NullInt64
	EnvID     sql.NullInt64
	Status    sql.NullString
	FromUnix  sql.NullInt64
	ToUnix    sql.NullInt64
	Limit     int64
	Offset    int64
}

// ParseDeploymentsFilter parses deployments list query parameters into a
// typed filter. Exported for use by the JSON API handler.
func ParseDeploymentsFilter(r *http.Request) DeploymentsFilter {
	q := r.URL.Query()
	f := DeploymentsFilter{
		ProjectID: parseDeploymentFilterID(q.Get("project_id")),
		EnvID:     parseDeploymentFilterID(q.Get("env_id")),
	}
	if s := strings.TrimSpace(q.Get("status")); s != "" {
		if _, ok := allowedStatuses[s]; ok {
			f.Status = sql.NullString{String: s, Valid: true}
		}
	}
	if s := strings.TrimSpace(q.Get("from")); s != "" {
		if t, ok := parseDateStart(s); ok {
			f.FromUnix = sql.NullInt64{Int64: t, Valid: true}
		}
	}
	if s := strings.TrimSpace(q.Get("to")); s != "" {
		if t, ok := parseDateEnd(s); ok {
			f.ToUnix = sql.NullInt64{Int64: t, Valid: true}
		}
	}
	f.Limit, f.Offset = parseDeploymentListPagination(
		q.Get("limit"), q.Get("offset"),
	)
	return f
}

func parseDeploymentFilterID(value string) sql.NullInt64 {
	if s := strings.TrimSpace(value); s != "" {
		if v, err := strconv.ParseInt(s, 10, 64); err == nil && v > 0 {
			return sql.NullInt64{Int64: v, Valid: true}
		}
	}
	return sql.NullInt64{}
}

func parseDeploymentListPagination(
	rawLimit, rawOffset string,
) (limit, offset int64) {
	limit = deploymentsDefaultLimit
	if s := strings.TrimSpace(rawLimit); s != "" {
		if v, err := strconv.ParseInt(s, 10, 64); err == nil && v > 0 {
			if v > deploymentsMaxLimit {
				v = deploymentsMaxLimit
			}
			limit = v
		}
	}
	if s := strings.TrimSpace(rawOffset); s != "" {
		if v, err := strconv.ParseInt(s, 10, 64); err == nil && v >= 0 {
			offset = v
		}
	}
	return limit, offset
}

const dateOnlyLayout = "2006-01-02"

func parseDateStart(s string) (int64, bool) {
	y, m, d, ok := parseDateParts(s)
	if !ok {
		return 0, false
	}
	start, ok := localDayStart(y, m, d)
	if !ok {
		return 0, false
	}
	return start.Unix(), true
}

func parseDateEnd(s string) (int64, bool) {
	y, m, d, ok := parseDateParts(s)
	if !ok {
		return 0, false
	}
	// End at the last valid instant of the day: one second before the
	// first valid instant of the next existing calendar day. A zone
	// change can skip the following calendar day entirely.
	ny, nm, nd := time.Date(y, m, d, 12, 0, 0, 0, time.UTC).
		AddDate(0, 0, 1).
		Date()
	next, ok := localDayStart(ny, nm, nd)
	for skip := 0; !ok && skip < 8; skip++ {
		ny, nm, nd = time.Date(ny, nm, nd, 12, 0, 0, 0, time.UTC).
			AddDate(0, 0, 1).Date()
		next, ok = localDayStart(ny, nm, nd)
	}
	if !ok {
		return 0, false
	}
	end := next.Add(-time.Second)
	// A zone change can skip the typed calendar day entirely; its end
	// bound would silently redisplay as the preceding calendar day, so
	// reject it the same way parseDateStart does.
	wantDate := time.Date(y, m, d, 12, 0, 0, 0, time.UTC).Format(dateOnlyLayout)
	if end.In(time.Local).Format(dateOnlyLayout) != wantDate {
		return 0, false
	}
	return end.Unix(), true
}

// parseDateParts validates the YYYY-MM-DD shape and returns the typed
// calendar date. Parsing in UTC keeps the typed date intact; zone
// normalization happens in localDayStart.
func parseDateParts(s string) (int, time.Month, int, bool) {
	t, err := time.Parse(dateOnlyLayout, s)
	if err != nil {
		return 0, 0, 0, false
	}
	y, m, d := t.Date()
	return y, m, d, true
}

// localDayStart returns the first valid instant of the local calendar day,
// or false when the calendar day does not exist. A daylight-saving
// transition at midnight can skip or repeat wall clocks, and rare zone
// changes can skip an entire calendar day, so the search is bounded.
func localDayStart(year int, month time.Month, day int) (time.Time, bool) {
	inDate := func(t time.Time) bool {
		y, m, d := t.In(time.Local).Date()
		return y == year && m == month && d == day
	}
	start := time.Date(year, month, day, 12, 0, 0, 0, time.Local).
		Add(-12 * time.Hour)
	for i := 0; i < 48 && !inDate(start); i++ {
		// Midnight transitions shift the absolute start by at most one
		// hour; 30-minute zones need the same steps.
		start = start.Add(time.Hour)
	}
	if !inDate(start) {
		return time.Time{}, false
	}
	for prev := start.Add(-time.Minute); inDate(prev); prev = prev.Add(-time.Minute) {
		start = prev
	}
	return start, true
}

func RunNowError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, repository.ErrDeploymentQueueConflict):
		auth.RenderRequestError(
			w,
			r,
			http.StatusConflict,
			"Deployment is not waiting for a window",
		)
	case errors.Is(err, sql.ErrNoRows):
		auth.RenderRequestError(
			w,
			r,
			http.StatusNotFound,
			"Deployment not found",
		)
	default:
		auth.RenderRequestError(
			w,
			r,
			http.StatusInternalServerError,
			"Cannot override deployment window",
		)
	}
}

func (h *DeploymentHandler) RunNow(w http.ResponseWriter, r *http.Request) {
	d, ok := h.deploymentFromRequest(w, r)
	if !ok {
		return
	}
	status := http.StatusSeeOther
	if isFragmentRequest(r) {
		status = http.StatusOK
	}
	if err := h.repo.RunDeploymentNow(r.Context(), d.ID, audit.WindowOverride(r, status)); err != nil {
		RunNowError(w, r, err)
		return
	}
	navigateProjectPage(w, r, fmt.Sprintf("/deployments/%d", d.ID), false)
}
