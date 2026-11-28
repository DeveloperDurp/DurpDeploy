package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
)

func (h *RunbookHandler) execution(
	w http.ResponseWriter,
	r *http.Request,
) (db.GetRunbookExecutionRow, bool) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, "Invalid project", http.StatusBadRequest)
		return db.GetRunbookExecutionRow{}, false
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "executionId"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "Invalid execution", http.StatusBadRequest)
		return db.GetRunbookExecutionRow{}, false
	}
	execution, err := h.repo.Queries.GetRunbookExecution(r.Context(),
		db.GetRunbookExecutionParams{ID: id, ProjectID: projectID})
	if err != nil {
		http.NotFound(w, r)
		return db.GetRunbookExecutionRow{}, false
	}
	return execution, true
}

func (h *RunbookHandler) Execution(w http.ResponseWriter, r *http.Request) {
	execution, ok := h.execution(w, r)
	if !ok {
		return
	}
	project, err := h.repo.Queries.GetProject(r.Context(), execution.ProjectID)
	if err != nil {
		http.Error(w, "Cannot read project", http.StatusInternalServerError)
		return
	}
	book, err := h.repo.Queries.GetHistoricalRunbook(
		r.Context(),
		db.GetHistoricalRunbookParams{
			ID: execution.RunbookID, ProjectID: execution.ProjectID,
		},
	)
	if err != nil {
		http.Error(w, "Cannot read runbook", http.StatusInternalServerError)
		return
	}
	before, err := LogPageCursor(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	page, err := h.repo.ReadLogPage(
		r.Context(),
		execution.DeploymentID,
		before,
	)
	if err != nil {
		http.Error(w, "Cannot read logs", http.StatusInternalServerError)
		return
	}
	queueCtx, err := pages.DeploymentQueueContext(
		r.Context(),
		h.repo,
		execution.DeploymentID,
		&execution.Status,
	)
	if err != nil {
		http.Error(
			w,
			"Cannot read execution queue",
			http.StatusInternalServerError,
		)
		return
	}
	queueCtx = pages.WithLogHistory(queueCtx, page, nil, false)
	source, err := h.repo.Queries.GetDeploymentStepSource(
		r.Context(),
		execution.DeploymentID,
	)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		http.Error(
			w,
			"Cannot read execution steps",
			http.StatusInternalServerError,
		)
		return
	}
	if err := pages.RunbookExecutionPage(project, book, execution, source.StepsJson, page.Logs(), r.URL.Path).
		Render(queueCtx, w); err != nil {
		http.Error(w, "Cannot render execution", http.StatusInternalServerError)
	}
}

func (h *RunbookHandler) Status(w http.ResponseWriter, r *http.Request) {
	execution, ok := h.execution(w, r)
	if ok {
		queueCtx, err := pages.DeploymentQueueContext(
			r.Context(),
			h.repo,
			execution.DeploymentID,
			&execution.Status,
		)
		if err != nil {
			http.Error(
				w,
				"Cannot read execution queue",
				http.StatusInternalServerError,
			)
			return
		}
		if err := pages.RunbookExecutionStatusUpdate(execution.ProjectID, execution).
			Render(queueCtx, w); err != nil {
			http.Error(
				w,
				"Cannot render execution",
				http.StatusInternalServerError,
			)
		}
	}
}

func (h *RunbookHandler) StreamLogs(w http.ResponseWriter, r *http.Request) {
	execution, ok := h.execution(w, r)
	if ok {
		NewLogHandler(h.runner.Broker(), h.repo).streamDeploymentLogs(
			w, r, execution.DeploymentID)
	}
}

func (h *RunbookHandler) ExportLogs(w http.ResponseWriter, r *http.Request) {
	execution, ok := h.execution(w, r)
	if ok {
		NewLogHandler(h.runner.Broker(), h.repo).exportDeploymentLogs(
			w, r, execution.DeploymentID,
		)
	}
}

func (h *RunbookHandler) Cancel(w http.ResponseWriter, r *http.Request) {
	execution, ok := h.execution(w, r)
	if !ok {
		return
	}
	dep, err := h.repo.Queries.GetDeployment(
		r.Context(),
		execution.DeploymentID,
	)
	if err != nil {
		http.Error(w, "Cannot read execution", http.StatusInternalServerError)
		return
	}
	if dep.Status == "queued" ||
		!dep.AssignedAgentID.Valid &&
			(dep.Status == "pending" || dep.Status == "pending_approval") {
		_, err = h.runner.CancelPrestart(r.Context(), dep.ID)
	} else if dep.AssignedAgentID.Valid {
		err = h.repo.CancelAssignedRemoteDeployment(r.Context(),
			repository.RemoteAssignedDeployment{
				DeploymentID: dep.ID, AgentID: dep.AssignedAgentID.String,
			})
	} else if dep.Status == "running" {
		err = h.runner.Cancel(dep.ID)
	} else {
		http.Error(w, "Execution is not running", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "Cannot cancel execution", http.StatusConflict)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/projects/%d/runbooks/executions/%d",
		execution.ProjectID, execution.ID), http.StatusSeeOther)
}

func (h *RunbookHandler) Approve(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil || user.Role != "admin" {
		http.Error(w, "Admin access required", http.StatusForbidden)
		return
	}
	execution, ok := h.execution(w, r)
	if !ok {
		return
	}
	result, err := h.repo.ApproveDeployment(
		r.Context(),
		db.CreateApprovalParams{
			DeploymentID: execution.DeploymentID, ApprovedBy: user.Name,
			ApproverUserID:       sql.NullInt64{Int64: user.ID, Valid: true},
			RequiredApproverRole: "admin",
		},
	)
	if err != nil {
		http.Error(w, "Cannot approve execution", http.StatusConflict)
		return
	}
	go h.runner.Run(context.Background(), result.Deployment.ID,
		result.Deployment.ReleaseID, result.Deployment.EnvironmentID)
	http.Redirect(w, r, fmt.Sprintf("/projects/%d/runbooks/executions/%d",
		execution.ProjectID, execution.ID), http.StatusSeeOther)
}

func (h *RunbookHandler) Retry(w http.ResponseWriter, r *http.Request) {
	execution, ok := h.execution(w, r)
	if !ok {
		return
	}
	if execution.Status != "failed" && execution.Status != "cancelled" &&
		execution.Status != "succeeded" && execution.Status != "cleanup_unconfirmed" {
		http.Error(w, "Execution is not complete", http.StatusConflict)
		return
	}
	user := auth.UserFromContext(r.Context())
	actor := sql.NullInt64{}
	if user != nil {
		actor = sql.NullInt64{Int64: user.ID, Valid: true}
	}
	retried, result, err := h.repo.CreateRunbookExecution(r.Context(),
		repository.RunbookExecutionRequest{
			ProjectID: execution.ProjectID, RunbookID: execution.RunbookID,
			VersionID:               execution.RunbookVersionID,
			EnvironmentID:           execution.EnvironmentID,
			ActorUserID:             actor,
			RetrySourceDeploymentID: execution.DeploymentID,
		})
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if errors.Is(err, repository.ErrRunbookRemoteOutcomeUnconfirmed) ||
		errors.Is(err, repository.ErrContainerCleanupUnconfirmed) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if errors.Is(err, repository.ErrRunbookGate) {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if errors.Is(err, repository.ErrLegacyServerStep) {
		http.Error(
			w,
			repository.ErrLegacyServerStep.Error(),
			http.StatusConflict,
		)
		return
	}
	if err != nil {
		if writeArtifactError(w, err) {
			return
		}
		http.Error(w, "Cannot retry execution", http.StatusInternalServerError)
		return
	}
	if result.Deployment.Status == "pending" {
		go h.runner.Run(context.Background(), result.Deployment.ID,
			result.Deployment.ReleaseID, result.Deployment.EnvironmentID)
	}
	http.Redirect(w, r, fmt.Sprintf("/projects/%d/runbooks/executions/%d",
		execution.ProjectID, retried.ID), http.StatusSeeOther)
}
