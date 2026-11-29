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
	h.renderReleaseCreateForm(w, r, projectID, pages.ReleaseFormState{})
}

func (h *ReleaseHandler) renderReleaseCreateForm(
	w http.ResponseWriter,
	r *http.Request,
	projectID int64,
	state pages.ReleaseFormState,
) {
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
