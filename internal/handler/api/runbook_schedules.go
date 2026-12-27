package api

import (
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
)

type runbookScheduleRequest struct {
	EnvironmentID int64  `json:"environment_id"`
	VersionID     int64  `json:"version_id"`
	Cron          string `json:"cron"`
}

// swagger:route GET /projects/{id}/runbooks/{runbookId}/schedules runbooks listRunbookSchedules
// List runbook schedules.
//
// Responses:
// 200: body:RunbookScheduleListResponse
func (h *RunbookHandler) ListSchedules(w http.ResponseWriter, r *http.Request) {
	projectID, ok := requireProjectFromContext(w, r)
	if !ok {
		return
	}
	id, ok := parseIDParam(w, r, "runbookId")
	if !ok {
		return
	}
	if _, err := h.repo.Queries.GetRunbook(r.Context(), db.GetRunbookParams{
		ID: id, ProjectID: projectID,
	}); err != nil {
		RespondError(w, http.StatusNotFound, runbookNotFoundMessage)
		return
	}
	items, err := h.repo.Queries.ListRunbookSchedules(r.Context(), id)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, "Cannot list schedules")
		return
	}
	items = slices.DeleteFunc(
		items,
		func(row db.RunbookSchedule) bool { return row.GitRemoved != 0 },
	)
	RespondJSON(w, http.StatusOK, items)
}

// swagger:route POST /projects/{id}/runbooks/{runbookId}/schedules runbooks createRunbookSchedule
// Schedule a pinned version or the latest saved version.
//
// Consumes:
// - application/json
//
// Responses:
// 400: body:BadRequestError
// 413: body:RequestEntityTooLargeError
// 201: body:RunbookSchedule
// 409: body:ConflictError
// 422: body:ValidationError
func (h *RunbookHandler) CreateSchedule(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, ok := requireProjectFromContext(w, r)
	if !ok {
		return
	}
	id, ok := parseIDParam(w, r, "runbookId")
	if !ok {
		return
	}
	var req runbookScheduleRequest
	if !readJSONBool(w, r, &req) {
		return
	}
	if req.EnvironmentID <= 0 || req.VersionID < 0 {
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			"Invalid environment or version",
		)
		return
	}
	if _, err := h.repo.Queries.GetRunbook(r.Context(), db.GetRunbookParams{
		ID: id, ProjectID: projectID,
	}); err != nil {
		RespondError(w, http.StatusNotFound, runbookNotFoundMessage)
		return
	}
	if _, ok := h.projectEnvironment(w, r, projectID, req.EnvironmentID); !ok {
		return
	}
	version := sql.NullInt64{}
	if req.VersionID != 0 {
		pinned, err := h.repo.Queries.GetRunbookVersion(
			r.Context(),
			db.GetRunbookVersionParams{
				ID:        req.VersionID,
				RunbookID: id,
			},
		)
		if err != nil {
			RespondError(w, http.StatusNotFound, "Version not found")
			return
		}
		if err := h.repo.ValidateExecutableRelease(
			r.Context(),
			pinned.ReleaseID,
		); err != nil {
			if writeArtifactError(w, err) {
				return
			}
			if errors.Is(err, repository.ErrLegacyServerStep) {
				RespondError(
					w,
					http.StatusConflict,
					repository.ErrLegacyServerStep.Error(),
				)
			} else {
				RespondError(w, http.StatusInternalServerError, err.Error())
			}
			return
		}
		version = sql.NullInt64{Int64: req.VersionID, Valid: true}
	}
	parsed, err := handler.ParseAndValidateCron(req.Cron)
	if err != nil {
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			"Invalid cron expression",
		)
		return
	}
	schedule, err := h.repo.CreateRunbookSchedule(r.Context(), projectID,
		db.CreateRunbookScheduleParams{
			RunbookID: id, VersionID: version,
			EnvironmentID: req.EnvironmentID,
			Cron:          req.Cron, NextRunAt: parsed.Next(time.Now()).Unix(),
		})
	if errors.Is(err, repository.ErrGitManaged) {
		RespondError(w, http.StatusConflict, repository.ErrGitManaged.Error())
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		RespondError(w, http.StatusNotFound, "Runbook or version not found")
		return
	}
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot create schedule",
		)
		return
	}
	RespondJSON(w, http.StatusCreated, schedule)
}

// swagger:route POST /projects/{id}/runbooks/{runbookId}/schedules/{scheduleId}/disable runbooks disableRunbookSchedule
// Disable a runbook schedule.
//
// Responses:
// 400: body:BadRequestError
// 413: body:RequestEntityTooLargeError
// 200: body:RunbookScheduleStateResponse
func (h *RunbookHandler) DisableSchedule(
	w http.ResponseWriter,
	r *http.Request,
) {
	h.updateSchedule(w, r, "disable")
}

// swagger:route POST /projects/{id}/runbooks/{runbookId}/schedules/{scheduleId}/pause runbooks pauseRunbookSchedule
// Pause a Git-managed schedule until an explicit resume.
//
// Responses:
// 204: body:EmptyResponse
// 404: body:NotFoundError
// 409: body:ConflictError
func (h *RunbookHandler) PauseSchedule(w http.ResponseWriter, r *http.Request) {
	h.updateSchedule(w, r, "pause")
}

// swagger:route POST /projects/{id}/runbooks/{runbookId}/schedules/{scheduleId}/resume runbooks resumeRunbookSchedule
// Resume a paused schedule enabled in Git.
//
// Responses:
// 204: body:EmptyResponse
// 404: body:NotFoundError
// 409: body:ConflictError
func (h *RunbookHandler) ResumeSchedule(
	w http.ResponseWriter,
	r *http.Request,
) {
	h.updateSchedule(w, r, "resume")
}

func (h *RunbookHandler) updateSchedule(
	w http.ResponseWriter,
	r *http.Request,
	action string,
) {
	projectID, ok := requireProjectFromContext(w, r)
	if !ok {
		return
	}
	id, ok := parseIDParam(w, r, "runbookId")
	if !ok {
		return
	}
	scheduleID, ok := parseIDParam(w, r, "scheduleId")
	if !ok {
		return
	}
	var err error
	if action == "disable" {
		err = h.repo.DisableLocalRunbookSchedule(
			r.Context(),
			projectID,
			id,
			scheduleID,
		)
	} else {
		err = h.repo.SetGitSchedulePause(r.Context(), projectID, id, scheduleID, action == "pause")
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		RespondError(w, http.StatusNotFound, "Schedule not found")
	case errors.Is(err, repository.ErrGitManaged):
		RespondError(w, http.StatusConflict, repository.ErrGitManaged.Error())
	case err != nil:
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot update schedule",
		)
	case action == "disable":
		RespondJSON(w, http.StatusOK, map[string]bool{"enabled": false})
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
