package api

import (
	"database/sql"
	"durpdeploy/internal/audit"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/provenance"
	"errors"
	"github.com/go-chi/chi/v5"
	"net/http"
	"strconv"
)

// swagger:route POST /projects/{id}/releases releases createRelease
//
// Create a release snapshot for a project.
// For Git steps without Git ArgoCD workloads, creation checks the branch and updates project steps atomically with the release. A failed check or required confirmation returns 409.
//
//	Consumes:
//	- application/json
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  201: body:Release
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *ReleaseHandler) CreateRelease(w http.ResponseWriter, r *http.Request) {
	projectID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		RespondError(w, http.StatusBadRequest, "Invalid project ID")
		return
	}

	if _, err := h.repo.Queries.GetProject(r.Context(), projectID); err != nil {
		if err == sql.ErrNoRows {
			RespondError(w, http.StatusNotFound, "Project not found")
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	var body struct {
		Version string `json:"version"`
		provenance.Source
		StepsRevision         string `json:"steps_revision,omitempty"`
		GitPreviewToken       string `json:"git_preview_token,omitempty"`
		ConfirmGitReplacement bool   `json:"confirm_git_replacement,omitempty"`
	}
	if !readJSONBool(w, r, &body) {
		return
	}
	if body.Version == "" {
		RespondError(w, http.StatusUnprocessableEntity, "version is required")
		return
	}
	if body.GitPreviewToken != "" && body.StepsRevision != "" {
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			"cannot combine steps_revision with git_preview_token",
		)
		return
	}
	if body.ConfirmGitReplacement && body.GitPreviewToken == "" {
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			"git_preview_token is required when confirm_git_replacement is true",
		)
		return
	}

	if err := body.ValidateWithScrubber(h.repo.NewScrubber(nil)); err != nil {
		RespondError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	request, ok := creationIdempotency(w, r, projectID, "release", body)
	if !ok || replayCreation(w, r, h.repo, request) {
		return
	}
	steps := NewStepHandler(h.repo)
	gitImport := &handler.ReleaseGitImport{
		PreviewToken:       body.GitPreviewToken,
		ConfirmReplacement: body.ConfirmGitReplacement,
		Check:              steps.CheckReleaseGit,
		Apply:              steps.ApplyGitImportInTx,
	}
	release, err := handler.CreateReleaseWithGitImport(
		r.Context(), h.repo, projectID, body.Version, body.Source, request,
		body.StepsRevision, gitImport,
	)
	if err != nil {
		if replayCreation(w, r, h.repo, request) {
			return
		}
		if errors.Is(err, handler.ErrReleaseRepositoryDefault) {
			RespondError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		if errors.Is(err, handler.ErrReleaseGitImportNotFound) {
			RespondError(w, http.StatusNotFound, err.Error())
			return
		}
		if errors.Is(err, handler.ErrReleaseStepsRevision) ||
			errors.Is(err, handler.ErrReleaseGitImportConflict) {
			RespondError(w, http.StatusConflict, err.Error())
			return
		}
		if writeArtifactError(w, err) {
			return
		}
		if handler.IsUniqueViolation(err) {
			RespondError(
				w,
				http.StatusConflict,
				"A release with this version already exists. "+
					"Enter a different version to create a new release.",
			)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	audit.SetReleaseProvenance(r, release)
	if gitImport.AppliedSHA != "" {
		audit.SetReleaseGitImport(
			r,
			gitImport.AppliedSHA,
			gitImport.ConfirmReplacement,
		)
	}
	handler.AutoDeployNewRelease(
		r.Context(), h.repo, h.runner, projectID, release,
	)
	RespondJSON(w, http.StatusCreated, release)
}
