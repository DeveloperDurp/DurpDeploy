package handler

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"durpdeploy/views/pages"
)

const invalidRunbookProject = "Invalid project"

type RunbookHandler struct {
	repo   *repository.Repository
	runner *runner.DeploymentRunner
}

func NewRunbookHandler(
	repo *repository.Repository,
	r *runner.DeploymentRunner,
) *RunbookHandler {
	return &RunbookHandler{repo: repo, runner: r}
}

func (h *RunbookHandler) List(w http.ResponseWriter, r *http.Request) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, invalidRunbookProject, http.StatusBadRequest)
		return
	}
	project, err := h.repo.Queries.GetProject(r.Context(), projectID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	books, err := h.repo.Queries.ListRunbooks(r.Context(), projectID)
	if err != nil {
		http.Error(w, "Cannot list runbooks", http.StatusInternalServerError)
		return
	}
	const pageLimit int64 = 50
	offset := int64(0)
	if raw := r.URL.Query().Get("offset"); raw != "" {
		offset, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || offset < 0 {
			http.Error(w, "Invalid offset", http.StatusBadRequest)
			return
		}
	}
	executions, err := h.repo.Queries.ListRunbookExecutions(
		r.Context(),
		db.ListRunbookExecutionsParams{
			ProjectID: projectID, Limit: pageLimit,
			Offset: offset,
		},
	)
	if err != nil {
		http.Error(w, "Cannot list executions", http.StatusInternalServerError)
		return
	}
	total, err := h.repo.Queries.CountRunbookExecutions(r.Context(), projectID)
	if err != nil {
		http.Error(w, "Cannot count executions", http.StatusInternalServerError)
		return
	}
	if err := pages.RunbooksPage(project, books, executions, offset,
		pageLimit, total, r.URL.Path).
		Render(r.Context(), w); err != nil {
		http.Error(w, "Cannot render runbooks", http.StatusInternalServerError)
	}
}

func (h *RunbookHandler) Form(w http.ResponseWriter, r *http.Request) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, invalidRunbookProject, http.StatusBadRequest)
		return
	}
	project, err := h.repo.Queries.GetProject(r.Context(), projectID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	book := db.Runbook{}
	selectedArtifactReleaseID := int64(0)
	stepsJSON := `[{
		"name":"","script_body":"","interpreter":"bash",
		"timeout_seconds":0,"max_retries":0,
		"execution_target":"local","agent_selectors":[],
		"container_image":"","variable_names":[]
	}]`
	if idStr := chi.URLParam(r, "runbookId"); idStr != "" {
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			http.Error(w, "Invalid runbook", http.StatusBadRequest)
			return
		}
		book, err = h.repo.Queries.GetRunbook(r.Context(), db.GetRunbookParams{
			ID: id, ProjectID: projectID,
		})
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if book.GitManaged != 0 {
			redirectToRunbook(w, r, book)
			return
		}
		version, err := h.repo.Queries.GetLatestRunbookVersion(
			r.Context(),
			book.ID,
		)
		if err != nil {
			http.Error(w, "Cannot read version", http.StatusInternalServerError)
			return
		}
		release, err := h.repo.Queries.GetRelease(
			r.Context(),
			version.ReleaseID,
		)
		if err != nil {
			http.Error(w, "Cannot read steps", http.StatusInternalServerError)
			return
		}
		stepsJSON = release.StepsJson
		pin, pinErr := h.repo.Queries.GetReleaseArtifact(
			r.Context(),
			release.ID,
		)
		if pinErr != nil && !errors.Is(pinErr, sql.ErrNoRows) {
			http.Error(w, "Cannot read package pin", 500)
			return
		}
		selectedArtifactReleaseID = pin.SourceReleaseID.Int64
		if pinErr == nil && !pin.SourceReleaseID.Valid {
			selectedArtifactReleaseID = -1
		}
	}
	artifactReleases, err := h.repo.Queries.ListArtifactReleases(
		r.Context(),
		projectID,
	)
	if err != nil {
		http.Error(w, "Cannot list package releases", 500)
		return
	}
	editorJSON, err := runbookEditorSteps(stepsJSON)
	if err != nil {
		http.Error(w, "Cannot read steps", http.StatusInternalServerError)
		return
	}
	if err := pages.RunbookFormPage(project, book, editorJSON, artifactReleases, selectedArtifactReleaseID, "", r.URL.Path).
		Render(r.Context(), w); err != nil {
		http.Error(
			w,
			"Cannot render runbook form",
			http.StatusInternalServerError,
		)
	}
}

func (h *RunbookHandler) Save(w http.ResponseWriter, r *http.Request) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, invalidRunbookProject, http.StatusBadRequest)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	stepsJSON, err := h.formSteps(r, projectID)
	if err != nil {
		var lookupErr runbookLookupError
		if errors.As(err, &lookupErr) {
			if errors.Is(err, sql.ErrNoRows) {
				http.NotFound(w, r)
				return
			}
			http.Error(
				w,
				"Failed to validate runbook step",
				http.StatusInternalServerError,
			)
			return
		}
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	id := int64(0)
	if idStr := chi.URLParam(r, "runbookId"); idStr != "" {
		id, err = strconv.ParseInt(idStr, 10, 64)
		if err != nil || id <= 0 {
			http.Error(w, "Invalid runbook", http.StatusBadRequest)
			return
		}
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if id == 0 && name == "" {
		http.Error(w, "Name is required", http.StatusUnprocessableEntity)
		return
	}
	artifactReleaseID := int64(0)
	if raw := r.FormValue("artifact_release_id"); raw != "" {
		artifactReleaseID, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || artifactReleaseID < -1 {
			http.Error(
				w,
				"Invalid package release",
				http.StatusUnprocessableEntity,
			)
			return
		}
	}
	book, _, err := h.repo.SaveRunbook(r.Context(), repository.RunbookSave{
		ProjectID: projectID, RunbookID: id, Name: name,
		Description: r.FormValue("description"), StepsJSON: stepsJSON,
		ArtifactReleaseID: max(artifactReleaseID, 0),
		KeepArtifactPin:   artifactReleaseID == -1,
	})
	switch {
	case errors.Is(err, repository.ErrGitManaged):
		http.Error(w, repository.ErrGitManaged.Error(), http.StatusConflict)
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
	case err != nil:
		http.Error(
			w,
			fmt.Sprintf("Cannot save runbook: %v", err),
			http.StatusUnprocessableEntity,
		)
	default:
		redirectToRunbook(w, r, book)
	}
}

func redirectToRunbook(
	w http.ResponseWriter,
	r *http.Request,
	book db.Runbook,
) {
	http.Redirect(
		w,
		r,
		fmt.Sprintf("/projects/%d/runbooks/%d", book.ProjectID, book.ID),
		http.StatusSeeOther,
	)
}
