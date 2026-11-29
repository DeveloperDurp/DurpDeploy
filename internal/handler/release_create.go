package handler

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/audit"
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

	state := pages.ReleaseFormState{
		Version: strings.TrimSpace(r.FormValue("version")),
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

	release, err := CreateReleaseWithProvenance(r.Context(), h.repo,
		projectID, state.Version, state.Source, repository.IdempotencyRequest{})
	if err != nil {
		switch {
		case errors.Is(err, ErrReleaseRepositoryDefault):
			state.SourceErrors["repository_url"] = err.Error()
			state.Error = "Check the source details below."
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
	location := fmt.Sprintf("/projects/%d/releases", projectID)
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
