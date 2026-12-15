package handler

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"

	"durpdeploy/internal/provenance"
	"durpdeploy/views/pages"
)

func (h *ReleaseHandler) NewRelease(w http.ResponseWriter, r *http.Request) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, "Invalid project ID", http.StatusBadRequest)
		return
	}
	h.renderReleaseCreateForm(w, r, projectID, pages.ReleaseFormState{
		AutoCheckGit: r.URL.Query().Get("git_poll") != "1",
	})
}

func (h *ReleaseHandler) renderReleaseCreateForm(
	w http.ResponseWriter,
	r *http.Request,
	projectID int64,
	state pages.ReleaseFormState,
) {
	if state.ArgoEnvironmentID != 0 && state.ArgoMode == "package" {
		h.renderArgoPackageCreateError(w, r, projectID, state)
		return
	}
	if state.ArgoMode == "" {
		mode, ok := h.argoReleaseMode(w, r, projectID)
		if !ok {
			return
		}
		state.ArgoMode = mode
	}
	project, err := h.repo.Queries.GetProject(r.Context(), projectID)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "Project not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "Cannot read project", http.StatusInternalServerError)
		return
	}
	project.DefaultRepositoryUrl = provenance.PublicRepositoryURL(
		project.DefaultRepositoryUrl, h.repo.NewScrubber(nil),
	)
	if h.gitHooks.ReviewPanel != nil {
		state.GitReview = h.gitHooks.ReviewPanel(
			r.Context(),
			projectID,
			state.AutoCheckGit,
			state.GitPreviewToken,
			state.ApproveGitRevision,
			state.ConfirmGitReplacement,
		)
	}
	page := pages.NewReleasePage(project, state)
	if state.Error != "" {
		path := fmt.Sprintf("/projects/%d/releases", projectID)
		fragment := pages.ReleaseCreationForm(
			path,
			project.DefaultRepositoryUrl,
			state,
		)
		if r.Header.Get(formDialogHeader) == "true" {
			fragment = pages.ReleaseCreationContent(
				path,
				project.DefaultRepositoryUrl,
				state,
			)
		} else {
			w.Header().Set(hxRetargetHeader, "#release-create-form")
			w.Header().Set(hxReswapHeader, "outerHTML")
		}
		WriteFormError(w, r, fragment, page)
		return
	}
	if err := page.Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *ReleaseHandler) renderArgoPackageCreateError(
	w http.ResponseWriter,
	r *http.Request,
	projectID int64,
	state pages.ReleaseFormState,
) {
	settings, err := h.repo.ArgoPackageSettings(
		r.Context(), projectID, state.ArgoEnvironmentID,
	)
	if err != nil {
		code, message := ArgoError(err)
		http.Error(w, message, code)
		return
	}
	w.Header().Set(hxRetargetHeader, "#argo-package-deploy")
	w.Header().Set(hxReswapHeader, "outerHTML")
	w.Header().Set("HX-Reselect", "#argo-package-deploy")
	w.WriteHeader(http.StatusUnprocessableEntity)
	renderArgoPackageDeployForm(
		w, r, h.repo, settings, argoPackageDeployView{draft: &state},
	)
}
