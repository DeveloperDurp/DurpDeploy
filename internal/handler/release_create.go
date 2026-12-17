package handler

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/audit"
	"durpdeploy/internal/db"
	"durpdeploy/internal/logscrub"
	"durpdeploy/internal/provenance"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
)

func (h *ReleaseHandler) CreateRelease(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, "Invalid project ID", http.StatusBadRequest)
		return
	}

	gitPreviewToken := strings.TrimSpace(r.FormValue("git_preview_token"))
	state := pages.ReleaseFormState{
		Version:               strings.TrimSpace(r.FormValue("version")),
		GitPreviewToken:       gitPreviewToken,
		ApproveGitRevision:    r.FormValue("approve_git_revision") == "true",
		ConfirmGitReplacement: r.FormValue("confirm_git_replacement") == "true",
	}
	var returnEnvironmentID int64
	if r.FormValue("return_to") == repository.ArgoSyncOperation {
		environmentID, ok := argoFormEnvironment(w, r)
		if !ok {
			return
		}
		connection, err := h.repo.ArgoConnection(
			r.Context(), projectID, environmentID,
		)
		if err != nil {
			code, message := ArgoError(err)
			http.Error(w, message, code)
			return
		}
		state.ArgoMode = connection.SourceMode
		state.ArgoEnvironmentID = connection.EnvironmentID
		returnEnvironmentID = environmentID
	}
	state.Source, state.SourceErrors = validateReleaseSourceFields(
		provenance.Source{
			RepositoryURL: r.FormValue("repository_url"),
			CommitSHA:     r.FormValue("commit_sha"),
			ArtifactRef:   r.FormValue("artifact_ref"),
			CIRunURL:      r.FormValue("ci_run_url"),
		},
		h.repo.NewScrubber(nil),
	)
	if len(state.SourceErrors) != 0 {
		state.Error = "Check the source details below."
		h.renderReleaseCreateForm(w, r, projectID, state)
		return
	}

	if state.Version == "" {
		state.Error = "Version is required"
		state.VersionInvalid = true
		h.renderReleaseCreateForm(w, r, projectID, state)
		return
	}

	var gitImport *ReleaseGitImport
	if state.ApproveGitRevision {
		if gitPreviewToken == "" {
			state.Error = "No pending Git revision is ready to approve. Refresh the Git preview and try again."
			h.renderReleaseCreateForm(w, r, projectID, state)
			return
		}
		gitImport = &ReleaseGitImport{
			PreviewToken:       gitPreviewToken,
			ConfirmReplacement: state.ConfirmGitReplacement,
			Apply:              h.gitHooks.ApplyImport,
		}
	}

	release, err := CreateReleaseWithGitImport(r.Context(), h.repo,
		projectID, state.Version, state.Source, repository.IdempotencyRequest{},
		"", gitImport)
	if err != nil {
		switch {
		case errors.Is(err, ErrReleaseRepositoryDefault):
			state.SourceErrors["repository_url"] = err.Error()
			state.Error = "Check the source details below."
		case errors.Is(err, ErrReleaseGitImportNotFound),
			errors.Is(err, ErrReleaseGitImportConflict):
			state.Error = err.Error()
		case ArtifactErrorStatus(err) == http.StatusUnprocessableEntity:
			state.Error = err.Error()
			state.VersionInvalid = errors.Is(err, artifact.ErrInvalid)
		case IsUniqueViolation(err):
			state.Error = "A release with this version already exists. " +
				"Enter a different version to create a new release."
			state.VersionInvalid = true
		default:
			if !writeArtifactError(w, err) {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
			return
		}
		h.renderReleaseCreateForm(w, r, projectID, state)
		return
	}

	audit.SetReleaseProvenance(r, release)
	if gitImport != nil && gitImport.AppliedSHA != "" {
		audit.SetReleaseGitImport(
			r,
			gitImport.AppliedSHA,
			gitImport.ConfirmReplacement,
		)
	}
	AutoDeployNewRelease(r.Context(), h.repo, h.runner, projectID, release)
	h.renderCreatedRelease(w, r, release, state, returnEnvironmentID)
}

func (h *ReleaseHandler) renderCreatedRelease(
	w http.ResponseWriter,
	r *http.Request,
	release db.Release,
	state pages.ReleaseFormState,
	returnEnvironmentID int64,
) {
	location := fmt.Sprintf("/projects/%d/releases", release.ProjectID)
	if state.ArgoEnvironmentID != 0 {
		if state.ArgoMode == "package" {
			settings, err := h.repo.ArgoPackageSettings(
				r.Context(), release.ProjectID, state.ArgoEnvironmentID,
			)
			if err == nil {
				renderArgoPackageReview(
					w,
					r,
					h.repo,
					settings,
					release.ID,
					false,
				)
				return
			}
			returnEnvironmentID = state.ArgoEnvironmentID
		}
		location = pages.ArgoEnvironmentPath(fmt.Sprintf(
			"/projects/%d/argocd/sync?release_id=%d",
			release.ProjectID,
			release.ID,
		), returnEnvironmentID)
	}
	if r.Header.Get(hxRequestHeader) == "true" {
		w.Header().Set(hxRedirectHeader, location)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, location, http.StatusSeeOther)
}

func validateReleaseSourceFields(
	source provenance.Source, scrubber *logscrub.Scrubber,
) (provenance.Source, map[string]string) {
	fieldErrors := make(map[string]string)
	for _, field := range []struct {
		name  string
		value *string
		only  provenance.Source
	}{
		{"repository_url", &source.RepositoryURL, provenance.Source{RepositoryURL: source.RepositoryURL}},
		{"commit_sha", &source.CommitSHA, provenance.Source{CommitSHA: source.CommitSHA}},
		{"artifact_ref", &source.ArtifactRef, provenance.Source{ArtifactRef: source.ArtifactRef}},
		{"ci_run_url", &source.CIRunURL, provenance.Source{CIRunURL: source.CIRunURL}},
	} {
		if err := field.only.ValidateWithScrubber(scrubber); err != nil {
			fieldErrors[field.name] = err.Error()
			*field.value = ""
		}
	}
	return source, fieldErrors
}
