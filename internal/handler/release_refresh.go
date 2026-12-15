package handler

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
)

const releaseNotFoundMessage = "Release not found"

func (h *ReleaseHandler) RefreshRelease(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, "Invalid project ID", http.StatusBadRequest)
		return
	}
	releaseID, err := strconv.ParseInt(chi.URLParam(r, "releaseId"), 10, 64)
	if err != nil {
		http.Error(w, "Invalid release ID", http.StatusBadRequest)
		return
	}
	release, err := h.repo.Queries.GetDeploymentRelease(r.Context(), releaseID)
	if err != nil {
		if err == sql.ErrNoRows {
			http.Error(w, releaseNotFoundMessage, http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if release.ProjectID != projectID {
		http.Error(w, releaseNotFoundMessage, http.StatusNotFound)
		return
	}
	updated, err := RefreshReleaseSnapshot(
		r.Context(),
		h.repo,
		release,
	)
	if err != nil {
		if writeArtifactError(w, err) {
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, releaseNotFoundMessage, http.StatusNotFound)
			return
		}
		if errors.Is(err, repository.ErrReleaseHasActiveDeployment) {
			if r.Header.Get("HX-Request") == "true" {
				w.Header().Set("HX-Retarget", "#release-refresh-error")
				w.Header().Set("HX-Reswap", "outerHTML")
				w.Header().Set("HX-Push-Url", "false")
				w.WriteHeader(http.StatusConflict)
				if renderErr := pages.ReleaseRefreshConflict(projectID).
					Render(r.Context(), w); renderErr != nil {
					http.Error(
						w,
						renderErr.Error(),
						http.StatusInternalServerError,
					)
				}
			} else {
				http.Error(
					w,
					pages.ReleaseRefreshConflictMessage,
					http.StatusConflict,
				)
			}
			return
		}
		if errors.Is(err, repository.ErrLegacyServerStep) {
			http.Error(
				w,
				err.Error(),
				http.StatusConflict,
			)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	audit.SetReleaseProvenance(r, updated)
	http.Redirect(
		w,
		r,
		fmt.Sprintf("/projects/%d/releases/%d", projectID, releaseID),
		http.StatusSeeOther,
	)
}
