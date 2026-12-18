package handler

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"

	"github.com/a-h/templ"
	"github.com/google/uuid"
)

func isArgoDeployPage(r *http.Request) bool {
	query := r.URL.Query()
	switch query.Get(deploymentOperationField) {
	case argoDeploymentOperation:
		return true
	case scriptDeploymentOperation:
		return false
	}
	return query.Get("plan_id") != "" || query.Get("review") == "1"
}

func (h *DeploymentHandler) argoDeployEnvironments(
	r *http.Request,
	project db.Project,
	release *db.Release,
	targets []repository.ArgoTarget,
) ([]pages.AvailableEnv, error) {
	return argoDeployEnvironmentsForRelease(
		r.Context(), h.repo, project, release, targets,
	)
}

func (h *DeploymentHandler) argoDeployPage(
	w http.ResponseWriter,
	r *http.Request,
	project db.Project,
	releases []db.Release,
	release *db.Release,
	targets []repository.ArgoTarget,
) {
	query := r.URL.Query()
	planID := query.Get("plan_id")
	reviewSource := query.Get("review") == "1"
	if release == nil && len(releases) == 1 &&
		query.Get("release_id") == "" && planID == "" && !reviewSource {
		release = &releases[0]
	}
	envs, err := h.argoDeployEnvironments(r, project, release, targets)
	if err != nil {
		http.Error(w, "Cannot read ArgoCD promotion status", 500)
		return
	}
	environmentID, _ := ParseArgoEnvironmentID(query.Get("environment_id"))
	state := argoDeployGate(envs, environmentID)
	if !state.Deployable {
		environmentID = 0
	}
	wantsReview := auth.CanDeploy(r.Context()) && (planID != "" || reviewSource)
	autoSelected := false
	if !wantsReview && release != nil {
		environmentID, autoSelected = ResolveDeploymentTargetEnvironment(
			project, release, envs, environmentID,
		)
	}
	var message string
	switch {
	case wantsReview && release != nil && environmentID > 0:
		component, err := h.argoDeployReview(
			r,
			project,
			*release,
			environmentID,
			planID,
			state,
		)
		if err == nil {
			if err := component.Render(r.Context(), w); err != nil {
				http.Error(w, "Cannot render deployment review", 500)
			}
			return
		}
		code, text := ArgoError(err)
		w.WriteHeader(code)
		message = text
	case wantsReview:
		message = "Select an eligible release and environment."
	}
	showScriptAction := slices.ContainsFunc(
		targets,
		func(target repository.ArgoTarget) bool {
			return target.SourceMode == "existing_source"
		},
	)
	renderCtx := r.Context()
	if autoSelected {
		renderCtx = pages.WithDeployFormState(
			renderCtx,
			pages.DeployFormState{
				EnvironmentID:           environmentID,
				EnvironmentAutoSelected: true,
			},
		)
	}
	page := pages.ArgoDeployFormPage(
		project, releases, release, envs, r.URL.Path, environmentID, message,
		showScriptAction,
	)
	if err := page.Render(renderCtx, w); err != nil {
		http.Error(w, "Cannot render deployment", 500)
	}
}

func argoDeployGate(
	envs []pages.AvailableEnv,
	environmentID int64,
) pages.GateState {
	for _, env := range envs {
		if env.Environment.ID == environmentID {
			return env.State
		}
	}
	return pages.GateState{Reason: "Select an ArgoCD lifecycle environment."}
}

func (h *DeploymentHandler) argoDeployReview(
	r *http.Request,
	project db.Project,
	release db.Release,
	environmentID int64,
	planID string,
	state pages.GateState,
) (templ.Component, error) {
	ctx := r.Context()
	if planID == "" {
		plan, err := h.repo.ArgoSyncPlan(ctx, project.ID, environmentID)
		if err != nil {
			return nil, err
		}
		return pages.ArgoSharedSourceReview(
			project,
			release,
			plan,
			uuid.NewString(),
			state.RequiresApproval,
			r.URL.Path,
		), nil
	}
	if _, err := uuid.Parse(planID); err != nil {
		return nil, argocd.ErrChanged
	}
	settings, err := h.repo.ArgoPackageSettings(ctx, project.ID, environmentID)
	if err != nil {
		return nil, err
	}
	plan, err := h.repo.ArgoPackageReview(ctx, settings, release.ID, planID)
	if err != nil {
		return nil, err
	}
	return pages.ArgoSharedPackageReview(
		project, settings, plan, state,
		argoPackageReviewLiveState(ctx, h.repo, project.ID, plan, state),
		r.URL.Path,
	), nil
}

func argoPackageReviewLiveState(
	ctx context.Context, repo *repository.Repository, projectID int64,
	plan repository.ArgoPackagePlan, state pages.GateState,
) string {
	if !state.AlreadyDeployed || plan.Action != "update" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	current := repo.ArgoTargetStatus(ctx, projectID, plan.EnvironmentID)
	if current.Stale || current.Application == nil {
		return "unknown"
	}
	snapshot, err := current.Application.Snapshot()
	if err != nil || len(snapshot.Revisions) != 1 {
		return "unknown"
	}
	if snapshot.Revisions[0] != plan.SourceVersion ||
		snapshot.Destination != plan.Destination {
		return "different"
	}
	return current.Application.Sync
}

func (h *DeploymentHandler) prepareArgoDeploy(
	w http.ResponseWriter,
	r *http.Request,
	project db.Project,
	release db.Release,
	environmentID int64,
	targets []repository.ArgoTarget,
) {
	ctx := r.Context()
	if !auth.CanDeploy(ctx) {
		auth.RenderUnauthorized(w, r)
		return
	}
	envs, err := h.argoDeployEnvironments(r, project, &release, targets)
	if err != nil {
		http.Error(w, "Cannot read ArgoCD promotion status", 500)
		return
	}
	if state := argoDeployGate(envs, environmentID); !state.Deployable {
		SetToastError(w, state.Reason)
		http.Error(w, state.Reason, http.StatusUnprocessableEntity)
		return
	}
	index := slices.IndexFunc(targets, func(target repository.ArgoTarget) bool {
		return target.EnvironmentID == environmentID
	})
	if index < 0 {
		http.Error(w, "ArgoCD target not found", http.StatusUnprocessableEntity)
		return
	}
	href := pages.ArgoDeployPath(project.ID, release.ID, environmentID)
	if targets[index].SourceMode == "package" {
		settings, err := h.repo.ArgoPackageSettings(
			ctx,
			project.ID,
			environmentID,
		)
		if err != nil {
			code, message := ArgoError(err)
			http.Error(w, message, code)
			return
		}
		plan, err := h.repo.PrepareArgoPackage(
			ctx,
			project.ID,
			release.ID,
			environmentID,
		)
		if err != nil {
			renderArgoPreparationError(
				w,
				r,
				project,
				release,
				settings,
				err,
			)
			return
		}
		audit.SetArgoPackagePreparation(r, project.ID)
		href += "&plan_id=" + url.QueryEscape(plan.ID)
	} else {
		audit.Suppress(r)
		href += "&review=1"
	}
	href += pages.ArgoDeployFocus
	if r.Header.Get(hxRequestHeader) == "true" {
		w.Header().Set(hxRedirectHeader, href)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, href, http.StatusSeeOther)
}

func renderArgoPreparationError(
	w http.ResponseWriter, r *http.Request, project db.Project,
	release db.Release, settings repository.ArgoPackageSettings, err error,
) {
	code, message, folders := argoPackagePreparationError(
		err,
		settings.ManifestPath,
	)
	w.WriteHeader(code)
	page := pages.ArgoSharedPackageError(
		project, settings, release.ID, message, folders, r.URL.Path,
		canRepairArgoFolder(err),
	)
	if err := page.Render(r.Context(), w); err != nil {
		http.Error(w, "Cannot render deployment review", 500)
	}
}
