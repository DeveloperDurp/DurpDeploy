package api

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/provenance"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
)

const releaseNotFoundMessage = "Release not found"
const invalidReleaseIDMessage = "Invalid release ID"

type ReleaseHandler struct {
	repo   *repository.Repository
	runner *runner.DeploymentRunner
}

func NewReleaseHandler(repo *repository.Repository) *ReleaseHandler {
	return &ReleaseHandler{repo: repo}
}

// SetRunner attaches the deployment runner used for stage-1 auto-deployments.
func (h *ReleaseHandler) SetRunner(r *runner.DeploymentRunner) *ReleaseHandler {
	h.runner = r
	return h
}

// releaseWithVariables is the JSON shape returned by GetRelease.
type releaseWithVariables struct {
	provenance.Source
	ID                  int64                 `json:"id"`
	ProjectID           int64                 `json:"project_id"`
	Version             string                `json:"version"`
	StepsJSON           string                `json:"steps_json"`
	StepsSnapshotSHA256 string                `json:"steps_snapshot_sha256"`
	CreatedAt           int64                 `json:"created_at"`
	Variables           []releaseVariableJSON `json:"variables"`
}

type releaseVariableJSON struct {
	ID            int64         `json:"id"`
	ReleaseID     int64         `json:"release_id"`
	Name          string        `json:"name"`
	Value         string        `json:"value"`
	EnvironmentID sql.NullInt64 `json:"environment_id"`
	Secret        int64         `json:"secret"`
}

// swagger:route GET /projects/{id}/releases releases listReleases
//
// List releases for a project.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:ReleaseListResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *ReleaseHandler) ListReleases(w http.ResponseWriter, r *http.Request) {
	projectID, limit, offset, ok := projectPageParams(w, r, h.repo)
	if !ok {
		return
	}

	releases, err := h.repo.Queries.ListReleasesByProjectPaginated(
		r.Context(),
		db.ListReleasesByProjectPaginatedParams{
			ProjectID: projectID,
			Limit:     limit,
			Offset:    offset,
		},
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	total, err := h.repo.Queries.CountReleasesByProject(r.Context(), projectID)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	items := make([]any, len(releases))
	for i, r := range releases {
		items[i] = r
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	})
}

// swagger:route GET /projects/{id}/releases/{relId} releases getRelease
//
// Get a release with its variable snapshots.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:ReleaseWithVariablesResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *ReleaseHandler) GetRelease(w http.ResponseWriter, r *http.Request) {
	release, ok := h.loadProjectRelease(w, r)
	if !ok {
		return
	}

	variables, err := h.repo.ListReleaseVariablesForDisplay(
		r.Context(),
		release.ID,
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	varsJSON := make([]releaseVariableJSON, len(variables))
	for i, v := range variables {
		value := v.Value.String
		if v.Secret != 0 {
			value = maskedSecretValue
		}
		varsJSON[i] = releaseVariableJSON{
			ID:            v.ID,
			ReleaseID:     v.ReleaseID,
			Name:          v.Name,
			Value:         value,
			EnvironmentID: v.EnvironmentID,
			Secret:        v.Secret,
		}
	}

	RespondJSON(w, http.StatusOK, releaseWithVariables{
		Source:    provenance.FromRelease(release),
		ID:        release.ID,
		ProjectID: release.ProjectID,
		Version:   release.Version,
		StepsJSON: release.StepsJson,
		StepsSnapshotSHA256: repository.ReleaseStepsSnapshotSHA256(
			release.StepsJson,
		),
		CreatedAt: release.CreatedAt,
		Variables: varsJSON,
	})
}

// swagger:route GET /projects/{id}/releases/{relId}/deployment-targets releases getReleaseDeploymentTargets
//
// List ordered deployment targets for a release and identify the default
// next lifecycle environment when the project has a lifecycle.
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:ReleaseDeploymentTargetsResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  500: body:ServerError
func (h *ReleaseHandler) DeploymentTargets(
	w http.ResponseWriter,
	r *http.Request,
) {
	release, ok := h.loadProjectRelease(w, r)
	if !ok {
		return
	}
	project, err := h.repo.Queries.GetProject(r.Context(), release.ProjectID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, projectNotFoundMessage)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	operation := r.URL.Query().Get("operation")
	targets, err := handler.DeploymentTargetsForRelease(
		r.Context(), h.repo, project, release, operation,
	)
	if err != nil {
		switch {
		case errors.Is(err, handler.ErrInvalidDeploymentOperation):
			RespondError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, handler.ErrNoArgoTargets):
			RespondError(w, http.StatusConflict, err.Error())
		default:
			RespondError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	RespondJSON(w, http.StatusOK, targets)
}

// swagger:route DELETE /projects/{id}/releases/{relId} releases deleteRelease
//
// Delete a release, its schedules, and completed deployment history.
// Active or unconfirmed deployments prevent deletion.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	413: body:RequestEntityTooLargeError
//
//	204: body:EmptyResponse
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	404: body:NotFoundError
//	409: body:ConflictError
//	500: body:ServerError
func (h *ReleaseHandler) DeleteRelease(w http.ResponseWriter, r *http.Request) {
	projectID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidProjectIDMessage)
		return
	}
	releaseID, err := strconv.ParseInt(chi.URLParam(r, "relId"), 10, 64)
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidReleaseIDMessage)
		return
	}
	if err := h.repo.DeleteRelease(
		r.Context(), projectID, releaseID,
	); err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			RespondError(w, http.StatusNotFound, releaseNotFoundMessage)
		case errors.Is(err, repository.ErrReleaseHasActiveDeployment),
			errors.Is(err, repository.ErrArgoHistory):
			RespondError(w, http.StatusConflict, err.Error())
		default:
			RespondError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// swagger:route POST /projects/{id}/releases/{relId}/refresh releases refreshRelease
//
// Refresh a release snapshot from current project steps and variables.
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
//	  200: body:Release
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *ReleaseHandler) RefreshRelease(
	w http.ResponseWriter,
	r *http.Request,
) {
	release, ok := h.loadProjectRelease(w, r)
	if !ok {
		return
	}

	updated, err := handler.RefreshReleaseSnapshot(r.Context(), h.repo, release)
	if err != nil {
		if writeArtifactError(w, err) {
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			RespondError(w, http.StatusNotFound, releaseNotFoundMessage)
			return
		}
		if errors.Is(err, repository.ErrLegacyServerStep) ||
			errors.Is(err, repository.ErrReleaseHasActiveDeployment) {
			RespondError(
				w,
				http.StatusConflict,
				err.Error(),
			)
			return
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}
	audit.SetReleaseProvenance(r, updated)
	RespondJSON(w, http.StatusOK, struct {
		db.Release
		StepsSnapshotSHA256 string `json:"steps_snapshot_sha256"`
	}{
		Release: updated,
		StepsSnapshotSHA256: repository.ReleaseStepsSnapshotSHA256(
			updated.StepsJson,
		),
	})
}

func (h *ReleaseHandler) loadProjectRelease(
	w http.ResponseWriter,
	r *http.Request,
) (db.Release, bool) {
	projectID, err := parseParamInt(r, "id")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidProjectIDMessage)
		return db.Release{}, false
	}
	releaseID, err := parseParamInt(r, "relId")
	if err != nil {
		RespondError(w, http.StatusBadRequest, invalidReleaseIDMessage)
		return db.Release{}, false
	}

	release, err := h.repo.Queries.GetDeploymentRelease(r.Context(), releaseID)
	if err != nil {
		if err == sql.ErrNoRows {
			RespondError(w, http.StatusNotFound, releaseNotFoundMessage)
			return db.Release{}, false
		}
		RespondError(w, http.StatusInternalServerError, err.Error())
		return db.Release{}, false
	}
	if release.ProjectID != projectID {
		RespondError(w, http.StatusNotFound, releaseNotFoundMessage)
		return db.Release{}, false
	}
	return release, true
}
