package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

// swagger:route GET /projects/{id}/runbook-executions runbooks listRunbookExecutions
// List runbook execution history.
//
// Responses:
// 200: body:RunbookExecutionListResponse
func (h *RunbookHandler) ListExecutions(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, ok := requireProjectFromContext(w, r)
	if !ok {
		return
	}
	limit, offset, ok := parsePagination(w, r)
	if !ok {
		return
	}
	if auth.IsExecuteToken(r.Context()) {
		h.listExecuteTokenExecutions(w, r, projectID, limit, offset)
		return
	}
	items, err := h.repo.Queries.ListRunbookExecutions(r.Context(),
		db.ListRunbookExecutionsParams{
			ProjectID: projectID, Limit: limit, Offset: offset,
		})
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot list runbook executions",
		)
		return
	}
	total, err := h.repo.Queries.CountRunbookExecutions(r.Context(), projectID)
	if err != nil {
		RespondError(w, http.StatusInternalServerError,
			"Cannot count runbook executions")
		return
	}
	page := PaginatedResponse{Total: total, Limit: limit, Offset: offset,
		Items: make([]any, len(items))}
	for i := range items {
		page.Items[i] = items[i]
	}
	RespondJSON(w, http.StatusOK, page)
}

func (h *RunbookHandler) execution(
	w http.ResponseWriter,
	r *http.Request,
) (db.GetRunbookExecutionRow, bool) {
	projectID, ok := requireProjectFromContext(w, r)
	if !ok {
		return db.GetRunbookExecutionRow{}, false
	}
	id, ok := parseIDParam(w, r, "executionId")
	if !ok {
		return db.GetRunbookExecutionRow{}, false
	}
	execution, err := h.repo.Queries.GetRunbookExecution(
		r.Context(),
		db.GetRunbookExecutionParams{
			ID: id, ProjectID: projectID,
		},
	)
	if errors.Is(err, sql.ErrNoRows) {
		RespondError(w, http.StatusNotFound, "Runbook execution not found")
		return db.GetRunbookExecutionRow{}, false
	}
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot read runbook execution",
		)
		return db.GetRunbookExecutionRow{}, false
	}
	if auth.IsExecuteToken(r.Context()) {
		tokenID := auth.ExecuteTokenID(r.Context())
		if !execution.InvokingTokenID.Valid ||
			execution.InvokingTokenID.String != tokenID {
			RespondError(w, http.StatusNotFound, "Runbook execution not found")
			return db.GetRunbookExecutionRow{}, false
		}
		version, err := h.repo.Queries.GetRunbookVersion(
			r.Context(),
			db.GetRunbookVersionParams{
				ID:        execution.RunbookVersionID,
				RunbookID: execution.RunbookID,
			},
		)
		if err != nil {
			RespondError(
				w,
				http.StatusForbidden,
				"Execution grant no longer active",
			)
			return db.GetRunbookExecutionRow{}, false
		}
		release, err := h.repo.Queries.GetRelease(
			r.Context(),
			version.ReleaseID,
		)
		if err != nil {
			RespondError(
				w,
				http.StatusForbidden,
				"Execution grant no longer active",
			)
			return db.GetRunbookExecutionRow{}, false
		}
		if err := repository.VerifyExecuteTokenForRunbookTx(
			r.Context(),
			h.repo.Queries,
			auth.TokenInvocationFromContext(r.Context()),
			execution.ProjectID,
			execution.EnvironmentID,
			execution.RunbookID,
			version,
			release,
		); err != nil {
			RespondError(w, http.StatusForbidden, err.Error())
			return db.GetRunbookExecutionRow{}, false
		}
	}
	return execution, true
}

func (h *RunbookHandler) listExecuteTokenExecutions(
	w http.ResponseWriter,
	r *http.Request,
	projectID, limit, offset int64,
) {
	tokenID := sql.NullString{
		String: auth.ExecuteTokenID(r.Context()),
		Valid:  true,
	}
	token := auth.TokenFromContext(r.Context())
	if token != nil && token.Execute != nil &&
		token.Execute.Coverage == repository.ExecuteCoveragePinned {
		h.listPinnedExecuteTokenExecutions(
			w, r, projectID, tokenID, limit, offset,
		)
		return
	}
	rows, err := h.repo.Queries.ListRunbookExecutionsByToken(
		r.Context(),
		db.ListRunbookExecutionsByTokenParams{
			ProjectID:       projectID,
			InvokingTokenID: tokenID,
			Limit:           limit,
			Offset:          offset,
		},
	)
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot list runbook executions",
		)
		return
	}
	total, err := h.repo.Queries.CountRunbookExecutionsByToken(
		r.Context(),
		db.CountRunbookExecutionsByTokenParams{
			ProjectID:       projectID,
			InvokingTokenID: tokenID,
		},
	)
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot count runbook executions",
		)
		return
	}
	items := make([]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, executeRunbookExecutionSummary{
			ID:              row.ID,
			ProjectID:       row.ProjectID,
			RunbookID:       row.RunbookID,
			RunbookName:     row.RunbookName,
			VersionID:       row.RunbookVersionID,
			Version:         row.Version,
			EnvironmentID:   row.EnvironmentID,
			EnvironmentName: row.EnvironmentName,
			Status:          row.Status,
			CreatedAt:       row.CreatedAt,
			StartedAt:       nullInt64Ptr(row.StartedAt),
			FinishedAt:      nullInt64Ptr(row.FinishedAt),
		})
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items: items, Total: total, Limit: limit, Offset: offset,
	})
}

func (h *RunbookHandler) listPinnedExecuteTokenExecutions(
	w http.ResponseWriter,
	r *http.Request,
	projectID int64,
	tokenID sql.NullString,
	limit, offset int64,
) {
	rows, err := h.repo.Queries.ListRunbookExecutionsByTokenPinned(
		r.Context(),
		db.ListRunbookExecutionsByTokenPinnedParams{
			ProjectID:       projectID,
			InvokingTokenID: tokenID,
		},
	)
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot list runbook executions",
		)
		return
	}
	digestByVersion := make(map[int64]string)
	items := make([]any, 0, min(int(limit), len(rows)))
	var total int64
	for _, row := range rows {
		digest, cached := digestByVersion[row.RunbookVersionID]
		if !cached {
			version, err := h.repo.Queries.GetRunbookVersion(
				r.Context(),
				db.GetRunbookVersionParams{
					ID:        row.RunbookVersionID,
					RunbookID: row.RunbookID,
				},
			)
			if err != nil {
				digestByVersion[row.RunbookVersionID] = ""
				continue
			}
			release, err := h.repo.Queries.GetRelease(
				r.Context(), version.ReleaseID,
			)
			if err != nil {
				digestByVersion[row.RunbookVersionID] = ""
				continue
			}
			computed, err := repository.ComputeRunbookVersionDigest(
				r.Context(), h.repo.Queries, version, release,
			)
			if err != nil {
				digestByVersion[row.RunbookVersionID] = ""
				continue
			}
			digest = computed
			digestByVersion[row.RunbookVersionID] = digest
		}
		if digest == "" || digest != row.GrantVersionDigest {
			continue
		}
		if total >= offset && int64(len(items)) < limit {
			items = append(items, executeRunbookExecutionSummary{
				ID:              row.ID,
				ProjectID:       row.ProjectID,
				RunbookID:       row.RunbookID,
				RunbookName:     row.RunbookName,
				VersionID:       row.RunbookVersionID,
				Version:         row.Version,
				EnvironmentID:   row.EnvironmentID,
				EnvironmentName: row.EnvironmentName,
				Status:          row.Status,
				CreatedAt:       row.CreatedAt,
				StartedAt:       nullInt64Ptr(row.StartedAt),
				FinishedAt:      nullInt64Ptr(row.FinishedAt),
			})
		}
		total++
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items: items, Total: total, Limit: limit, Offset: offset,
	})
}

// swagger:route GET /projects/{id}/runbook-executions/{executionId} runbooks getRunbookExecution
// Read a runbook execution.
//
// Responses:
// 200: body:RunbookExecutionDetail
func (h *RunbookHandler) GetExecution(w http.ResponseWriter, r *http.Request) {
	execution, ok := h.execution(w, r)
	if ok {
		queue, err := auth.ReadDeploymentQueue(
			r.Context(),
			h.repo,
			execution.DeploymentID,
		)
		if err != nil {
			RespondError(
				w,
				http.StatusInternalServerError,
				"Cannot read execution queue",
			)
			return
		}
		execution.Status = queue.Status
		if auth.IsExecuteToken(r.Context()) {
			RespondJSON(w, http.StatusOK, executeRunbookExecutionSummary{
				ID:              execution.ID,
				ProjectID:       execution.ProjectID,
				RunbookID:       execution.RunbookID,
				RunbookName:     execution.RunbookName,
				VersionID:       execution.RunbookVersionID,
				Version:         execution.Version,
				EnvironmentID:   execution.EnvironmentID,
				EnvironmentName: execution.EnvironmentName,
				Status:          queue.Status,
				QueuePosition:   queue.QueuePosition,
				CreatedAt:       execution.CreatedAt,
				StartedAt:       nullInt64Ptr(execution.StartedAt),
				FinishedAt:      nullInt64Ptr(execution.FinishedAt),
			})
			return
		}
		RespondJSON(w, http.StatusOK, struct {
			db.GetRunbookExecutionRow
			auth.DeploymentQueueInfo
		}{execution, queue})
	}
}

// swagger:route GET /projects/{id}/runbook-executions/{executionId}/logs runbooks listRunbookLogs
// Read persisted runbook logs in execution order.
//
// Responses:
// 200: body:DeploymentLogListResponse
func (h *RunbookHandler) Logs(w http.ResponseWriter, r *http.Request) {
	execution, ok := h.execution(w, r)
	if !ok {
		return
	}
	logs, err := h.repo.ListRunbookLogs(
		r.Context(),
		execution.DeploymentID,
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, "Cannot read logs")
		return
	}
	if auth.IsExecuteToken(r.Context()) {
		safe := make([]executeRunbookLogEntry, len(logs))
		for i, lg := range logs {
			safe[i] = executeRunbookLogEntry{
				ID:        lg.ID,
				StepName:  lg.StepName,
				Line:      lg.Line,
				CreatedAt: lg.CreatedAt,
				StepIndex: lg.StepIndex,
				StepState: lg.StepState,
			}
		}
		RespondJSON(w, http.StatusOK, safe)
		return
	}
	RespondJSON(w, http.StatusOK, logs)
}

// swagger:route GET /projects/{id}/runbook-executions/{executionId}/logs/stream runbooks streamRunbookLogs
// Stream persisted and live runbook logs.
//
// Produces:
// - text/event-stream
// - application/x-ndjson
//
// Responses:
// 200: body:StreamResponse
func (h *RunbookHandler) StreamLogs(w http.ResponseWriter, r *http.Request) {
	execution, ok := h.execution(w, r)
	if ok {
		NewLogHandler(h.runner.Broker(), h.repo).streamDeploymentLogs(
			w, r, execution.DeploymentID,
		)
	}
}

// swagger:route POST /projects/{id}/runbook-executions/{executionId}/cancel runbooks cancelRunbookExecution
// Cancel a running runbook execution.
//
// Responses:
// 400: body:BadRequestError
// 413: body:RequestEntityTooLargeError
// 200: body:RunbookStateResponse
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
		RespondError(w, http.StatusInternalServerError, "Cannot read execution")
		return
	}
	status := "cancellation_requested"
	if dep.Status == "queued" ||
		!dep.AssignedAgentID.Valid &&
			(dep.Status == "pending" || dep.Status == "pending_approval") {
		status, err = h.runner.CancelPrestart(r.Context(), dep.ID)
	} else if dep.AssignedAgentID.Valid {
		status, err = h.repo.CancelAssignedRemoteDeploymentStatus(r.Context(),
			repository.RemoteAssignedDeployment{
				DeploymentID: dep.ID, AgentID: dep.AssignedAgentID.String,
			})
	} else if dep.Status == "running" {
		err = h.runner.Cancel(dep.ID)
	} else {
		RespondError(w, http.StatusConflict, "Execution is not running")
		return
	}
	if err != nil {
		RespondError(w, http.StatusConflict, "Cannot cancel execution")
		return
	}
	audit.SetRunbookExecutionAudit(
		r, execution.ProjectID, execution.RunbookID, execution.RunbookVersionID,
		execution.EnvironmentID, execution.ID,
	)
	RespondJSON(
		w,
		http.StatusOK,
		map[string]string{"status": status},
	)
}

// swagger:route POST /projects/{id}/runbook-executions/{executionId}/approve runbooks approveRunbookExecution
// Approve and start a pending runbook execution.
//
// Responses:
// 400: body:BadRequestError
// 413: body:RequestEntityTooLargeError
// 200: body:RunbookStateResponse
func (h *RunbookHandler) Approve(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil || user.Role != "admin" {
		RespondError(w, http.StatusForbidden, "Admin access required")
		return
	}
	execution, ok := h.execution(w, r)
	if !ok {
		return
	}
	result, err := h.repo.ApproveDeployment(
		r.Context(),
		db.CreateApprovalParams{
			DeploymentID: execution.DeploymentID,
			ApprovedBy:   user.Name,
			ApproverUserID: sql.NullInt64{
				Int64: user.ID, Valid: true,
			},
			RequiredApproverRole: "admin",
		},
	)
	if errors.Is(err, repository.ErrDeploymentApprovalConflict) {
		RespondError(
			w,
			http.StatusConflict,
			"Execution is not pending approval",
		)
		return
	}
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot approve execution",
		)
		return
	}
	go h.runner.Run(context.Background(), result.Deployment.ID,
		result.Deployment.ReleaseID, result.Deployment.EnvironmentID)
	RespondJSON(
		w,
		http.StatusOK,
		map[string]string{"status": result.Deployment.Status},
	)
}
