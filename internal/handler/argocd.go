package handler

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"durpdeploy/views/pages"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type ArgoHandler struct {
	repo        *repository.Repository
	deployments *DeploymentHandler
}

func NewArgoHandler(
	repo *repository.Repository,
	rnr *runner.DeploymentRunner,
) *ArgoHandler {
	return &ArgoHandler{
		repo:        repo,
		deployments: NewDeploymentHandler(repo, rnr),
	}
}

func ArgoError(err error) (int, string) {
	if code := ArtifactErrorStatus(err); code != 0 {
		return code, err.Error()
	}
	var field *argocd.FieldError
	var permission *argocd.PermissionError
	switch {
	case errors.As(err, &field):
		return 422, field.Message
	case errors.As(err, &permission):
		return 422, permission.Error()
	case errors.Is(err, argocd.ErrNoWorkloadYAML):
		return 422, "No workload YAML found in the selected folder."
	case errors.Is(err, argocd.ErrManifests):
		return 422, err.Error()
	case errors.Is(err, repository.ErrArgoSource):
		return 422, repository.ErrArgoSource.Error()
	case errors.Is(err, repository.ErrArgoManaged):
		return 409, repository.ErrArgoManaged.Error()
	case errors.Is(err, repository.ErrArgoAppProjectBusy):
		return 409, "Another deployment is updating this ArgoCD AppProject. Review the deployment again when it finishes."
	case errors.Is(err, repository.ErrArgoPackageReconnect):
		return 409, repository.ArgoPackageReconnectMessage
	case errors.Is(err, repository.ErrArgoTargetRequired),
		errors.Is(err, repository.ErrArgoDuplicateTarget),
		errors.Is(err, repository.ErrArgoPromotion),
		errors.Is(err, repository.ErrArgoInstanceCredentialChanged):
		return 409, err.Error()
	case errors.Is(err, repository.ErrArgoInstanceAccess):
		return 403, err.Error()
	case errors.Is(err, sql.ErrNoRows):
		return 404, "ArgoCD connection not found"
	case errors.Is(err, argocd.ErrDeploymentMissing):
		return 404, "Deployment unavailable in the linked Application"
	case errors.Is(err, argocd.ErrComponentMissing):
		return 404, argocd.ErrComponentMissing.Error()
	case errors.Is(err, argocd.ErrInvalid):
		return 422, argocd.ErrInvalid.Error()
	case errors.Is(err, argocd.ErrClusterNotReadable):
		return 422, argocd.ErrClusterNotReadable.Error()
	case errors.Is(err, argocd.ErrAuthentication),
		errors.Is(err, argocd.ErrHelmIndex),
		errors.Is(err, argocd.ErrPermissionUnverified):
		return 422, err.Error()
	case errors.Is(err, argocd.ErrDenied):
		return 422, argocd.ErrDenied.Error()
	case errors.Is(err, argocd.ErrCertificate):
		return 422, argocd.ErrCertificate.Error()
	case errors.Is(err, argocd.ErrChanged):
		return 409, argocd.ErrChanged.Error()
	case errors.Is(err, argocd.ErrComparisonPending):
		return 409, argocd.ErrComparisonPending.Error()
	case errors.Is(err, argocd.ErrPolicy):
		return 409, argocd.ErrPolicy.Error()
	case errors.Is(err, repository.ErrArgoOperation):
		return 409, repository.ErrArgoOperation.Error()
	case errors.Is(err, repository.ErrArgoEnvironment):
		return 422, repository.ErrArgoEnvironment.Error()
	case errors.Is(err, repository.ErrIdempotencyConflict):
		return 409, repository.ErrIdempotencyConflict.Error()
	case errors.Is(err, argocd.ErrUnavailable):
		return 503, argocd.ErrUnavailable.Error()
	case errors.Is(err, argocd.ErrHelmUnavailable):
		return 503, argocd.ErrHelmUnavailable.Error()
	default:
		return 500, "Cannot access ArgoCD configuration"
	}
}

func ParseArgoEnvironmentID(value string) (int64, error) {
	if value == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 {
		return 0, argocd.ErrInvalid
	}
	return id, nil
}

func argoWebEnvironment(w http.ResponseWriter, value string) (int64, bool) {
	id, err := ParseArgoEnvironmentID(value)
	if err != nil {
		code, message := ArgoError(err)
		http.Error(w, message, code)
		return 0, false
	}
	return id, true
}

func argoFormEnvironment(w http.ResponseWriter, r *http.Request) (int64, bool) {
	queryID, ok := argoWebEnvironment(w, r.URL.Query().Get("environment_id"))
	if !ok {
		return 0, false
	}
	formID, ok := argoWebEnvironment(w, r.PostFormValue("environment_id"))
	if !ok {
		return 0, false
	}
	if queryID != 0 && formID != 0 && queryID != formID {
		http.Error(
			w,
			"ArgoCD environment selection changed",
			http.StatusConflict,
		)
		return 0, false
	}
	if formID != 0 {
		return formID, true
	}
	return queryID, true
}

func (h *ArgoHandler) project(
	w http.ResponseWriter,
	r *http.Request,
) (db.Project, bool) {
	w.Header().Set("Cache-Control", "no-store")
	id, ok := auth.ProjectIDFromContext(r.Context())
	if !ok {
		http.Error(w, "Invalid project", 400)
		return db.Project{}, false
	}
	project, err := h.repo.Queries.GetProject(r.Context(), id)
	if err != nil {
		http.NotFound(w, r)
		return db.Project{}, false
	}
	return project, true
}

func (h *ArgoHandler) Page(w http.ResponseWriter, r *http.Request) {
	project, ok := h.project(w, r)
	if !ok {
		return
	}
	environmentID, ok := argoWebEnvironment(
		w,
		r.URL.Query().Get("environment_id"),
	)
	if !ok {
		return
	}
	if r.URL.Query().Get("summary") == "1" && environmentID != 0 {
		data := h.repo.ArgoTargetStatus(r.Context(), project.ID, environmentID)
		if err := pages.ArgoOverviewTargetStatus(data).Render(r.Context(), w); err != nil {
			http.Error(w, "Cannot render ArgoCD status", 500)
		}
		return
	}
	data, err := h.repo.ArgoDashboard(r.Context(), project.ID, environmentID)
	if err != nil {
		code, message := ArgoError(err)
		http.Error(w, message, code)
		return
	}
	refreshed := r.URL.Query().Get("refresh") == "1"
	progress := h.argoDeploymentProgress(r, data)
	gitStatus := h.argoGitStatus(r, project.ID)
	if err := pages.ArgoPage(project, data, environmentID, refreshed, progress, r.URL.Path, gitStatus).
		Render(r.Context(), w); err != nil {
		http.Error(w, "Cannot render ArgoCD", 500)
	}
}

func (h *ArgoHandler) argoGitStatus(
	r *http.Request,
	projectID int64,
) pages.ArgoGitStatus {
	status := pages.ArgoGitStatus{
		SettingsHref: fmt.Sprintf(
			"/projects/%d/edit?section=git#git-steps",
			projectID,
		),
	}
	row, err := h.repo.Queries.GetProjectGitSteps(r.Context(), projectID)
	if err != nil {
		return status
	}
	var stored repository.StoredGitStepSource
	if json.Unmarshal([]byte(row.SourceJson), &stored) != nil {
		return status
	}
	folder := stored.Folder
	if folder == "" {
		folder = gitsteps.DefaultFolder
	}
	status.Configured = true
	status.RepositoryURL = stored.RepositoryURL
	status.Branch = stored.Branch
	status.Folder = folder
	status.AppliedSHA = row.AppliedSha
	status.HasAppliedArgoCD = row.AppliedArgocdSnapshot != ""
	status.PendingSHA = row.PendingSha
	status.HasPendingArgoCD = row.PendingArgocdSnapshot != ""
	status.LastError = row.LastError
	return status
}

func (h *ArgoHandler) argoDeploymentProgress(
	r *http.Request, data repository.ArgoDashboard,
) string {
	if data.ActiveDeploymentID == 0 || data.Application == nil ||
		data.Application.Sync != "Synced" || data.Application.Health != "Healthy" {
		return ""
	}
	request, err := h.repo.Queries.GetArgoSyncRequest(
		r.Context(), data.ActiveDeploymentID,
	)
	if err != nil {
		// The deployment status remains available without the optional phase.
		return ""
	}
	switch request.State {
	case "observing", "uncertain":
		return "confirming_sync"
	case "finished":
		return "finalizing_deployment"
	case "submitting":
		return "waiting_for_acknowledgement"
	default:
		return ""
	}
}

func (h *ArgoHandler) Form(w http.ResponseWriter, r *http.Request) {
	project, ok := h.project(w, r)
	if ok {
		h.renderForm(w, r, project, "", nil)
	}
}

func (h *ArgoHandler) renderForm(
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
	var connection repository.ArgoConnection
	var err error
	if r.URL.Query().Get("new_target") != "1" || environmentID != 0 {
		connection, err = h.repo.ArgoConnection(
			r.Context(),
			project.ID,
			environmentID,
		)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) &&
		!errors.Is(err, repository.ErrArgoTargetRequired) {
		http.Error(w, "Cannot read ArgoCD connection", 500)
		return
	}
	saved := connection
	if r.Method == http.MethodPost {
		connection.GrantID = r.FormValue("instance_target_id")
		connection.EditKey = r.PostFormValue("connection_key")
		connection.TokenConfigured = connection.TokenConfigured &&
			connection.URL == r.FormValue("url") &&
			connection.CA == r.FormValue("ca") &&
			connection.Application.Project == r.FormValue("argo_project") &&
			connection.Application.Namespace == r.FormValue("app_namespace") &&
			connection.Application.Name == r.FormValue("application")
		connection.Revision, _ = strconv.ParseInt(
			r.FormValue("revision"), 10, 64,
		)
		connection.EnvironmentID, _ = strconv.ParseInt(
			r.FormValue("environment_id"), 10, 64,
		)
		connection.URL = r.FormValue("url")
		connection.CA = r.FormValue("ca")
		connection.Application.Project = r.FormValue("argo_project")
		connection.Application.Namespace = r.FormValue("app_namespace")
		connection.Application.Name = r.FormValue("application")
	}
	environments, err := h.argoSetupEnvironments(
		r,
		project,
		connection.EnvironmentID,
		connection.Revision,
	)
	if err != nil {
		http.Error(w, "Cannot read environments", 500)
		return
	}
	if r.Method == http.MethodGet && connection.Revision == 0 {
		for _, environment := range environments {
			if environment.ID == environmentID {
				connection.EnvironmentID = environmentID
				break
			}
		}
	}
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
	if err := pages.ArgoConnectionForm(project, connection, environments, instances, setup, message, r.URL.Path).Render(r.Context(), w); err != nil {
		http.Error(w, "Cannot render ArgoCD connection", 500)
	}
}

func (h *ArgoHandler) Save(w http.ResponseWriter, r *http.Request) {
	project, ok := h.project(w, r)
	if !ok {
		return
	}
	revision, err := strconv.ParseInt(r.FormValue("revision"), 10, 64)
	environmentID, ok := argoFormEnvironment(w, r)
	if !ok {
		return
	}
	target := projectArgoNewTarget(r)
	switch {
	case target != nil && auth.RoleFromContext(r.Context()) != "admin":
		auth.RenderUnauthorized(w, r)
		return
	case err != nil || revision < 0 || environmentID <= 0:
		err = argocd.ErrInvalid
	case target != nil && r.PostFormValue("instance_target_id") != "":
		err = argocd.ErrInvalid
	case target != nil:
		var connection repository.ArgoConnection
		connection, err = h.repo.AuthorizeArgoConnection(
			r.Context(), project.ID, revision, environmentID, *target,
		)
		if err == nil && connection.GrantCreated {
			audit.SetArgoTargetAuthorization(r, connection)
		}
	default:
		_, err = h.repo.SaveArgoConnection(
			r.Context(),
			project.ID,
			revision,
			environmentID,
			argocd.Config{
				URL: r.FormValue("url"), Project: r.FormValue("argo_project"),
				AppNamespace: r.FormValue(
					"app_namespace",
				), Application: r.FormValue("application"),
				CA: r.FormValue("ca"), Token: r.FormValue("token"),
			},
			r.FormValue("instance_target_id"),
		)
	}
	if err != nil {
		code, message := ArgoError(err)
		w.WriteHeader(code)
		h.renderForm(w, r, project, message, err)
		return
	}
	audit.SetArgoConfigSaved(r)
	h.redirect(w, r, project.ID, environmentID)
}

func (h *ArgoHandler) Delete(w http.ResponseWriter, r *http.Request) {
	project, ok := h.project(w, r)
	if !ok {
		return
	}
	revision, err := strconv.ParseInt(r.FormValue("revision"), 10, 64)
	if err != nil || revision <= 0 {
		http.Error(
			w,
			"Invalid connection revision",
			http.StatusUnprocessableEntity,
		)
		return
	}
	environmentID, ok := argoFormEnvironment(w, r)
	if !ok {
		return
	}
	if err := h.repo.RemoveArgoConnectionFromForm(r.Context(), project.ID, revision, environmentID, r.PostFormValue("connection_key")); err != nil {
		code, message := ArgoError(err)
		http.Error(w, message, code)
		return
	}
	h.redirect(w, r, project.ID, 0)
}

func (h *ArgoHandler) Record(w http.ResponseWriter, r *http.Request) {
	project, ok := h.project(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "syncId"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "Invalid synchronization ID", 400)
		return
	}
	record, err := h.repo.ArgoSyncRecord(r.Context(), project.ID, id)
	if err != nil {
		code, message := ArgoError(err)
		http.Error(w, message, code)
		return
	}
	if err := pages.ArgoDeploymentInfo(project.ID, record).Render(r.Context(), w); err != nil {
		http.Error(w, "Cannot render ArgoCD operation", 500)
	}
}

func (h *ArgoHandler) SyncForm(w http.ResponseWriter, r *http.Request) {
	project, ok := h.project(w, r)
	if !ok {
		return
	}
	environmentID, ok := argoWebEnvironment(
		w,
		r.URL.Query().Get("environment_id"),
	)
	if !ok {
		return
	}
	if r.URL.Query().Get("choose_environment") == "1" {
		h.chooseArgoEnvironment(w, r, project)
		return
	}
	if settings, err := h.repo.ArgoPackageSettings(r.Context(), project.ID, environmentID); err == nil {
		h.packageSyncForm(w, r, settings)
		return
	} else if errors.Is(err, repository.ErrArgoTargetRequired) {
		h.chooseArgoEnvironment(w, r, project)
		return
	} else if !errors.Is(err, sql.ErrNoRows) {
		code, message := ArgoError(err)
		http.Error(w, message, code)
		return
	}
	var plan repository.ArgoSyncPlan
	var releases []db.Release
	if auth.CanDeploy(r.Context()) {
		var err error
		plan, err = h.repo.ArgoSyncPlan(r.Context(), project.ID, environmentID)
		if err != nil {
			code, message := ArgoError(err)
			http.Error(w, message, code)
			return
		}
		releases, err = h.repo.Queries.ListReleasesByProject(
			r.Context(),
			project.ID,
		)
		if err != nil {
			http.Error(w, "Cannot read project releases", 500)
			return
		}
	}
	var selectedReleaseID int64
	if selected := selectedDeploymentRelease(releases, r.URL.Query().Get("release_id")); selected != nil {
		selectedReleaseID = selected.ID
	}
	if err := pages.ArgoSyncForm(project, plan, releases, selectedReleaseID, uuid.NewString(), r.URL.Path).Render(r.Context(), w); err != nil {
		http.Error(w, "Cannot render ArgoCD sync", 500)
	}
}

func (h *ArgoHandler) Sync(w http.ResponseWriter, r *http.Request) {
	project, ok := h.project(w, r)
	if !ok {
		return
	}
	if !auth.CanDeploy(r.Context()) {
		auth.RenderUnauthorized(w, r)
		return
	}
	if hasWebStepSelectionInput(r) {
		http.Error(
			w,
			"Step selection is not supported for ArgoCD sync deployments",
			http.StatusUnprocessableEntity,
		)
		return
	}
	releaseID, err1 := strconv.ParseInt(r.FormValue("release_id"), 10, 64)
	environmentID, err2 := strconv.ParseInt(
		r.FormValue("environment_id"),
		10,
		64,
	)
	revision, err3 := strconv.ParseInt(
		r.FormValue("connection_revision"),
		10,
		64,
	)
	if err1 != nil || err2 != nil || err3 != nil {
		http.Error(w, "Invalid sync request", http.StatusUnprocessableEntity)
		return
	}
	input := repository.ArgoSyncInput{
		PlanID:             r.FormValue("plan_id"),
		ReleaseID:          releaseID,
		EnvironmentID:      environmentID,
		ConnectionRevision: revision,
		Fingerprint:        r.FormValue("fingerprint"),
		Revisions: strings.Split(
			r.FormValue("revisions"),
			",",
		),
		ActorID: auth.UserFromContext(r.Context()).ID,
	}
	key := r.FormValue("request_key")
	if _, err := uuid.Parse(key); err != nil {
		http.Error(
			w,
			"Invalid sync request key",
			http.StatusUnprocessableEntity,
		)
		return
	}
	request, err := repository.NewIdempotencyRequest(
		input.ActorID,
		project.ID,
		"argocd_sync",
		key,
		input,
	)
	if err != nil {
		http.Error(w, "Cannot prepare sync request", 500)
		return
	}
	if h.replaySync(w, r, request) {
		return
	}
	result, err := h.repo.CreateArgoSync(
		r.Context(),
		project.ID,
		input,
		request,
	)
	if err != nil {
		h.renderSyncError(w, r, project.ID, input, request, err)
		return
	}
	h.deployments.startLocalDeployment(result)
	href := fmt.Sprintf("/deployments/%d", result.Deployment.ID)
	if r.Header.Get(hxRequestHeader) == "true" {
		w.Header().Set(hxRedirectHeader, href)
		w.WriteHeader(200)
		return
	}
	http.Redirect(w, r, href, http.StatusSeeOther)
}

func (h *ArgoHandler) renderSyncError(
	w http.ResponseWriter,
	r *http.Request,
	projectID int64,
	input repository.ArgoSyncInput,
	request repository.IdempotencyRequest,
	err error,
) {
	if h.replaySync(w, r, request) {
		return
	}
	code, message := ArgoError(err)
	if r.FormValue("return_to_deploy") == "1" {
		project, projectErr := h.repo.Queries.GetProject(r.Context(), projectID)
		if projectErr == nil {
			w.WriteHeader(code)
			_ = pages.DeployErrorPage(
				project,
				input.ReleaseID,
				r.URL.Path,
				pages.ArgoDeployPath(
					projectID,
					input.ReleaseID,
					input.EnvironmentID,
				),
				message,
			).Render(r.Context(), w)
			return
		}
	}
	if input.PlanID != "" {
		if settings, readErr := h.repo.ArgoPackageSettings(r.Context(), projectID, input.EnvironmentID); readErr == nil {
			w.WriteHeader(code)
			h.packageDeployForm(w, r, settings, nil, message)
			return
		}
	}
	http.Error(w, message, code)
}

func (h *ArgoHandler) replaySync(
	w http.ResponseWriter,
	r *http.Request,
	request repository.IdempotencyRequest,
) bool {
	body, err := h.repo.LookupIdempotency(r.Context(), request)
	if err != nil {
		code, message := ArgoError(err)
		http.Error(w, message, code)
		return true
	}
	if body == nil {
		return false
	}
	var deployment db.Deployment
	if json.Unmarshal(body, &deployment) != nil {
		http.Error(w, "Cannot read sync result", 500)
		return true
	}
	audit.Suppress(r)
	href := fmt.Sprintf("/deployments/%d", deployment.ID)
	if r.Header.Get(hxRequestHeader) == "true" {
		w.Header().Set(hxRedirectHeader, href)
		w.WriteHeader(200)
	} else {
		http.Redirect(w, r, href, http.StatusSeeOther)
	}
	return true
}

func (h *ArgoHandler) redirect(
	w http.ResponseWriter,
	r *http.Request,
	projectID, environmentID int64,
) {
	href := fmt.Sprintf("/projects/%d/argocd", projectID)
	// Keep legacy single-target links while making multi-target redirects explicit.
	targets, err := h.repo.ArgoTargets(r.Context(), projectID)
	if err == nil && len(targets) > 1 {
		href = pages.ArgoEnvironmentPath(href, environmentID)
	}
	if r.Header.Get(hxRequestHeader) == "true" {
		w.Header().Set(hxRedirectHeader, href)
		w.WriteHeader(200)
		return
	}
	http.Redirect(w, r, href, http.StatusSeeOther)
}
