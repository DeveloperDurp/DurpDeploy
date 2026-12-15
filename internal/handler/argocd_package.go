package handler

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/provenance"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
	"github.com/google/uuid"
)

func (h *ArgoHandler) PackageForm(w http.ResponseWriter, r *http.Request) {
	project, ok := h.project(w, r)
	if !ok {
		return
	}
	h.renderPackageForm(w, r, project, "", nil)
}

func (h *ArgoHandler) renderPackageForm(
	w http.ResponseWriter,
	r *http.Request,
	project db.Project,
	message string,
	problem error,
) {
	environmentID, ok := argoFormEnvironment(w, r)
	if !ok {
		return
	}
	returnReleaseID := argoReturnReleaseID(r)
	settings, err := h.packageFormSettings(
		r,
		project.ID,
		environmentID,
		returnReleaseID == 0,
	)
	if err != nil {
		code, message := ArgoError(err)
		http.Error(w, message, code)
		return
	}
	if returnReleaseID > 0 && settings.Connection.SourceMode == "package" {
		h.renderPackageFolder(
			w,
			r,
			project,
			settings,
			returnReleaseID,
			message,
		)
		return
	}
	saved := settings.Connection
	if r.Method == http.MethodPost {
		input := packageFormInput(r)
		settings.Connection.TokenConfigured = settings.Connection.TokenConfigured &&
			settings.Connection.URL == input.URL &&
			settings.Connection.CA == input.CA &&
			settings.Connection.Application.Project == input.Project &&
			settings.Connection.Application.Namespace == input.AppNamespace &&
			settings.Connection.Application.Name == input.Application
		settings.Connection.Revision = input.Revision
		settings.Connection.EditKey = r.PostFormValue("connection_key")
		settings.Connection.GrantID = input.GrantID
		settings.SettingsKey = input.ExpectedSettingsKey
		settings.Connection.EnvironmentID = input.EnvironmentID
		settings.Connection.URL = input.URL
		settings.Connection.CA = input.CA
		settings.Connection.Application.Name = input.Application
		settings.Connection.Application.Namespace = input.AppNamespace
		settings.Connection.Application.Project = input.Project
		settings.Connection.Application.Destination = input.Destination
		settings.ManifestPath = input.ManifestPath
	}
	environments, err := h.argoSetupEnvironments(
		r,
		project,
		settings.Connection.EnvironmentID,
		settings.Connection.Revision,
	)
	if err != nil {
		http.Error(w, "Cannot read environments", 500)
		return
	}
	_, packageErr := h.repo.Queries.GetProjectArtifactRepository(
		r.Context(),
		project.ID,
	)
	if packageErr != nil && !errors.Is(packageErr, sql.ErrNoRows) {
		http.Error(w, "Cannot read package repository", 500)
		return
	}
	_, gitSourceErr := h.repo.Queries.GetProjectGitSteps(
		r.Context(),
		project.ID,
	)
	if gitSourceErr != nil && !errors.Is(gitSourceErr, sql.ErrNoRows) {
		http.Error(w, "Cannot read Git source", 500)
		return
	}
	hasWorkloadSource := packageErr == nil || gitSourceErr == nil
	zipSetupHref := pages.ArgoSetupReturn{
		EnvironmentID: environmentID,
		NewTarget:     r.URL.Query().Get("new_target") == "1",
	}.WithTarget(fmt.Sprintf(
		"/projects/%d/package-repository/edit?from=argocd",
		project.ID,
	))
	instances, err := h.repo.ProjectArgoInstanceGrants(r.Context(), project.ID)
	if err != nil {
		http.Error(w, "Cannot read ArgoCD instances", 500)
		return
	}
	setup, err := h.projectArgoTargetSetup(r, saved, instances, problem)
	if err != nil {
		http.Error(w, "Cannot read ArgoCD instance catalog", 500)
		return
	}
	if setup.Feedback.Message != "" {
		message = ""
	}
	if err := pages.ArgoPackageForm(project, settings, environments, instances, setup, hasWorkloadSource, zipSetupHref, message, r.URL.Path).Render(r.Context(), w); err != nil {
		http.Error(w, "Cannot render Application configuration", 500)
	}
}

func (h *ArgoHandler) packageFormSettings(
	r *http.Request, projectID, environmentID int64, allowUnselected bool,
) (repository.ArgoPackageSettings, error) {
	empty := repository.ArgoPackageSettings{ManifestPath: "."}
	empty.Connection.EnvironmentID = environmentID
	if environmentID == 0 && r.URL.Query().Get("new_target") == "1" {
		return empty, nil
	}
	settings, err := h.repo.ArgoPackageSettings(
		r.Context(),
		projectID,
		environmentID,
	)
	if err == nil {
		return settings, nil
	}
	if allowUnselected && errors.Is(err, repository.ErrArgoTargetRequired) {
		return empty, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return settings, err
	}
	connection, err := h.repo.ArgoConnection(
		r.Context(),
		projectID,
		environmentID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return empty, nil
	}
	empty.Connection = connection
	return empty, err
}

func (h *ArgoHandler) renderPackageFolder(
	w http.ResponseWriter,
	r *http.Request,
	project db.Project,
	settings repository.ArgoPackageSettings,
	releaseID int64,
	message string,
) {
	shared := r.FormValue("return_to_deploy") == "1"
	if r.Method == http.MethodPost {
		input := packageFormInput(r)
		if input.Revision != settings.Connection.Revision ||
			input.ExpectedSettingsKey != settings.SettingsKey {
			const changed = "Application settings changed. Prepare the package again."
			if shared {
				_ = pages.ArgoSharedPackageError(
					project, settings, releaseID, changed, nil, r.URL.Path,
					false,
				).Render(r.Context(), w)
				return
			}
			renderArgoPackageDeployForm(
				w,
				r,
				h.repo,
				settings,
				argoPackageDeployView{
					message:   changed,
					releaseID: releaseID,
				},
			)
			return
		}
		settings.ManifestPath = input.ManifestPath
	}
	if err := pages.ArgoPackageFolderForm(project, settings, releaseID, message, r.URL.Path, shared).Render(r.Context(), w); err != nil {
		http.Error(w, "Cannot render YAML folder", 500)
	}
}

func argoReturnReleaseID(r *http.Request) int64 {
	id, err := strconv.ParseInt(r.URL.Query().Get("release_id"), 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

func packageFormInput(r *http.Request) repository.ArgoPackageInput {
	input := repository.ArgoPackageInput{
		Config: argocd.Config{
			URL:          r.FormValue("url"),
			Project:      r.FormValue("argo_project"),
			AppNamespace: r.FormValue("app_namespace"),
			Application:  r.FormValue("application"),
			Token:        r.FormValue("token"),
			CA:           r.FormValue("ca"),
		},
		ManifestPath: r.FormValue(
			"manifest_path",
		),
		ExpectedSettingsKey: r.FormValue("settings_key"),
		GrantID:             r.FormValue("instance_target_id"),
		NewTarget:           projectArgoNewTarget(r),
		Destination: argocd.Destination{
			Server:    r.FormValue("destination_server"),
			Namespace: r.FormValue("destination_namespace"),
		},
	}
	if input.NewTarget != nil {
		input.Config = argocd.Config{}
		input.Destination = argocd.Destination{}
	}
	input.Revision, _ = strconv.ParseInt(r.FormValue("revision"), 10, 64)
	input.EnvironmentID, _ = strconv.ParseInt(
		r.FormValue("environment_id"),
		10,
		64,
	)
	return input
}

func (h *ArgoHandler) SavePackage(w http.ResponseWriter, r *http.Request) {
	project, ok := h.project(w, r)
	if !ok {
		return
	}
	if !auth.CanAuthor(r.Context()) {
		auth.RenderUnauthorized(w, r)
		return
	}
	environmentID, ok := argoFormEnvironment(w, r)
	if !ok {
		return
	}
	input := packageFormInput(r)
	if input.NewTarget != nil && auth.RoleFromContext(r.Context()) != "admin" {
		auth.RenderUnauthorized(w, r)
		return
	}
	input.EnvironmentID = environmentID
	if _, err := strconv.ParseInt(r.FormValue("revision"), 10, 64); err != nil {
		w.WriteHeader(422)
		h.renderPackageForm(
			w,
			r,
			project,
			"Invalid configuration revision. Reload the configuration form.",
			nil,
		)
		return
	}
	releaseID := argoReturnReleaseID(r)
	if releaseID > 0 {
		if input.NewTarget != nil {
			http.Error(w, "Configure the target from the project first.",
				http.StatusUnprocessableEntity,
			)
			return
		}
		if input.ExpectedSettingsKey == "" {
			http.Error(
				w,
				"Reload the YAML folder form before saving.",
				http.StatusConflict,
			)
			return
		}
		settings, err := h.repo.ArgoPackageSettings(
			r.Context(),
			project.ID,
			environmentID,
		)
		if err != nil {
			code, message := ArgoError(err)
			http.Error(w, message, code)
			return
		}
		connection := settings.Connection
		input.GrantID = connection.GrantID
		input.Config = argocd.Config{}
		input.Destination = argocd.Destination{}
		if input.GrantID == "" {
			input.Config = argocd.Config{
				URL:          connection.URL,
				Project:      connection.Application.Project,
				AppNamespace: connection.Application.Namespace,
				Application:  connection.Application.Name,
				CA:           connection.CA,
			}
			input.Destination = connection.Application.Destination
		}
		input.EnvironmentID = connection.EnvironmentID
	}
	settings, err := h.repo.SaveArgoPackageSettings(
		r.Context(),
		project.ID,
		input,
	)
	if err != nil {
		code, message := ArgoError(err)
		w.WriteHeader(code)
		h.renderPackageForm(w, r, project, message, err)
		return
	}
	audit.SetArgoConfigSaved(r)
	if settings.Connection.GrantCreated {
		audit.SetArgoTargetAuthorization(r, settings.Connection)
	}
	if releaseID > 0 {
		renderArgoPackageReview(w, r, h.repo, settings, releaseID, false)
		return
	}
	h.redirect(w, r, project.ID, settings.Connection.EnvironmentID)
}

func (h *ArgoHandler) PreparePackage(w http.ResponseWriter, r *http.Request) {
	project, ok := h.project(w, r)
	if !ok {
		return
	}
	if !auth.CanDeploy(r.Context()) {
		auth.RenderUnauthorized(w, r)
		return
	}
	environmentID, ok := argoFormEnvironment(w, r)
	if !ok {
		return
	}
	settings, err := h.repo.ArgoPackageSettings(
		r.Context(),
		project.ID,
		environmentID,
	)
	if err != nil {
		code, message := ArgoError(err)
		http.Error(w, message, code)
		return
	}
	releaseID, err := strconv.ParseInt(r.FormValue("release_id"), 10, 64)
	if err != nil {
		w.WriteHeader(422)
		h.packageDeployForm(
			w,
			r,
			settings,
			nil,
			"Select a package version.",
		)
		return
	}
	renderArgoPackageReview(w, r, h.repo, settings, releaseID, true)
}

func renderArgoPackageReview(
	w http.ResponseWriter,
	r *http.Request,
	repo *repository.Repository,
	settings repository.ArgoPackageSettings,
	releaseID int64,
	standalone bool,
) {
	shared := r.FormValue("return_to_deploy") == "1"
	backPath := pages.ArgoEnvironmentPath(fmt.Sprintf(
		"/projects/%d/argocd/sync?release_id=%d",
		settings.Connection.ProjectID, releaseID,
	), settings.Connection.EnvironmentID)
	if shared {
		backPath = pages.ArgoDeployPath(
			settings.Connection.ProjectID,
			releaseID,
			settings.Connection.EnvironmentID,
		)
	}
	if r.Header.Get(hxRequestHeader) == "true" {
		w.Header().Set("HX-Replace-Url", backPath)
	}
	plan, err := repo.PrepareArgoPackage(
		r.Context(), settings.Connection.ProjectID, releaseID,
		settings.Connection.EnvironmentID,
	)
	if err == nil {
		plan, err = repo.ArgoPackageReview(
			r.Context(),
			settings,
			releaseID,
			plan.ID,
		)
	}
	if err != nil {
		code, message, folders := argoPackagePreparationError(
			err,
			settings.ManifestPath,
		)
		// A combined action already saved its release or folder.
		// Keep that successful write visible to the audit middleware.
		if standalone {
			w.WriteHeader(code)
		}
		if shared {
			project, readErr := repo.Queries.GetProject(
				r.Context(),
				settings.Connection.ProjectID,
			)
			if readErr == nil {
				_ = pages.ArgoSharedPackageError(
					project, settings, releaseID, message, folders, r.URL.Path,
					canRepairArgoFolder(err),
				).Render(r.Context(), w)
				return
			}
		}
		renderArgoPackageDeployForm(
			w,
			r,
			repo,
			settings,
			argoPackageDeployView{
				message: message, releaseID: releaseID, yamlFolders: folders,
			},
		)
		return
	}
	if r.FormValue("return_to_review") == "1" {
		href := pages.ArgoEnvironmentPath(fmt.Sprintf(
			"/projects/%d/argocd/sync?release_id=%d&plan_id=%s",
			settings.Connection.ProjectID, releaseID, plan.ID,
		), settings.Connection.EnvironmentID)
		if shared {
			href = backPath + "&plan_id=" + plan.ID
		}
		http.Redirect(
			w,
			r,
			href,
			http.StatusSeeOther,
		)
		return
	}
	renderArgoPackageDeployForm(w, r, repo, settings, argoPackageDeployView{
		plan: &plan, releaseID: releaseID,
	})
}

func argoPackagePreparationError(
	err error,
	path string,
) (int, string, []string) {
	code, message := ArgoError(err)
	var folderError *argocd.ManifestFolderError
	var folders []string
	if errors.As(err, &folderError) {
		folders = folderError.Folders
		if folderError.Path != "" {
			path = folderError.Path
		}
	}
	if errors.Is(err, argocd.ErrNoWorkloadYAML) {
		message = fmt.Sprintf("No workload YAML found in %q.", path)
	}
	return code, message, folders
}

func canRepairArgoFolder(err error) bool {
	return errors.Is(err, argocd.ErrManifests) ||
		errors.Is(err, argocd.ErrNoWorkloadYAML)
}

func (h *ArgoHandler) packageSyncForm(
	w http.ResponseWriter,
	r *http.Request,
	settings repository.ArgoPackageSettings,
) {
	planID := r.URL.Query().Get("plan_id")
	if planID == "" || !auth.CanDeploy(r.Context()) {
		h.packageDeployForm(w, r, settings, nil, "")
		return
	}
	if _, err := uuid.Parse(planID); err == nil {
		plan, err := h.repo.ArgoPackageReview(
			r.Context(),
			settings,
			argoReturnReleaseID(r),
			planID,
		)
		if err == nil {
			h.packageDeployForm(w, r, settings, &plan, "")
			return
		}
	}
	h.packageDeployForm(
		w,
		r,
		settings,
		nil,
		"Prepare the package again to review the current settings.",
	)
}

func (h *ArgoHandler) packageDeployForm(
	w http.ResponseWriter,
	r *http.Request,
	settings repository.ArgoPackageSettings,
	plan *repository.ArgoPackagePlan,
	message string,
) {
	renderArgoPackageDeployForm(
		w,
		r,
		h.repo,
		settings,
		argoPackageDeployView{plan: plan, message: message},
	)
}

type argoPackageDeployView struct {
	plan        *repository.ArgoPackagePlan
	message     string
	yamlFolders []string
	draft       *pages.ReleaseFormState
	releaseID   int64
}

func renderArgoPackageDeployForm(
	w http.ResponseWriter,
	r *http.Request,
	repo *repository.Repository,
	settings repository.ArgoPackageSettings,
	view argoPackageDeployView,
) {
	project, err := repo.Queries.GetProject(
		r.Context(),
		settings.Connection.ProjectID,
	)
	if err != nil {
		http.Error(w, "Cannot read project", 500)
		return
	}
	if view.draft != nil {
		project.DefaultRepositoryUrl = provenance.PublicRepositoryURL(
			project.DefaultRepositoryUrl, repo.NewScrubber(nil),
		)
	}
	releases, err := repo.Queries.ListReleasesByProject(
		r.Context(),
		project.ID,
	)
	if err != nil {
		http.Error(w, "Cannot read package releases", 500)
		return
	}
	selected := ""
	if view.releaseID > 0 {
		selected = strconv.FormatInt(view.releaseID, 10)
	} else {
		selected = r.FormValue("release_id")
	}
	if selected == "" {
		selected = r.URL.Query().Get("release_id")
	}
	requestKey := ""
	if view.plan != nil {
		requestKey = view.plan.ID
		selected = strconv.FormatInt(view.plan.ReleaseID, 10)
	}
	release := selectedDeploymentRelease(releases, selected)
	var selectedID int64
	if release != nil {
		selectedID = release.ID
	}
	targets, err := repo.ArgoTargets(r.Context(), project.ID)
	if err != nil {
		http.Error(w, "Cannot read ArgoCD targets", 500)
		return
	}
	var state pages.GateState
	var liveState string
	if view.plan != nil {
		deploy := DeploymentHandler{repo: repo}
		envs, err := deploy.argoDeployEnvironments(r, project, release, targets)
		if err != nil {
			http.Error(w, "Cannot read ArgoCD promotion status", 500)
			return
		}
		state = argoDeployGate(envs, settings.Connection.EnvironmentID)
		liveState = argoPackageReviewLiveState(
			r.Context(), repo, project.ID, *view.plan, state,
		)
	}
	page := pages.ArgoPackageDeployForm(
		project,
		settings,
		releases,
		selectedID,
		view.plan,
		requestKey,
		view.message,
		r.URL.Path,
		view.draft,
		view.yamlFolders,
		len(targets) > 1,
		state,
		liveState,
	)
	if err := page.Render(r.Context(), w); err != nil {
		http.Error(w, "Cannot render package deployment", 500)
	}
}
