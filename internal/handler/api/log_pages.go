package api

import (
	"net/http"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/httpstream"
)

// swagger:route GET /deployments/{id}/logs/page logs pageDeploymentLogs
// Read log previews within configured row and byte budgets, ordered by increasing ID.
// Defaults are 2000 rows, 4 MiB per page, and 16 KiB per text field.
// Read limit, byte_limit, and line_byte_limit for effective budgets.
// Use next_before for older rows. Full exports preserve complete output.
// The before cursor is exclusive. Query limit does not override server budgets.
//
// Responses:
// 200: body:LogPage
// 400: body:BadRequestError
// 401: body:UnauthorizedError
// 403: body:ForbiddenError
// 404: body:NotFoundError
// 500: body:ServerError
func (h *LogHandler) Page(w http.ResponseWriter, r *http.Request) {
	id, err := deploymentIDFromRequest(r)
	if err != nil {
		RespondError(w, 400, "Invalid deployment ID")
		return
	}
	stepIndex, err := handler.LogPageStepIndex(r)
	if err != nil {
		RespondError(w, 400, err.Error())
		return
	}
	h.page(w, r, id, stepIndex)
}

func (h *LogHandler) page(
	w http.ResponseWriter,
	r *http.Request,
	deploymentID int64,
	stepIndex *int64,
) {
	before, err := handler.LogPageCursor(r)
	if err != nil {
		RespondError(w, 400, err.Error())
		return
	}
	page, err := h.repo.ReadLogPageForStep(
		r.Context(),
		deploymentID,
		before,
		stepIndex,
	)
	if err != nil {
		RespondError(w, 500, "Cannot read log page")
		return
	}
	RespondJSON(w, 200, page)
}

// swagger:route GET /projects/{id}/runbook-executions/{executionId}/logs/page runbooks pageRunbookLogs
// Read a bounded runbook log page. Use next_before for older rows.
//
// Responses:
// 200: body:LogPage
// 400: body:BadRequestError
// 401: body:UnauthorizedError
// 403: body:ForbiddenError
// 404: body:NotFoundError
// 500: body:ServerError
func (h *RunbookHandler) LogPage(w http.ResponseWriter, r *http.Request) {
	execution, ok := h.execution(w, r)
	if !ok {
		return
	}
	if auth.IsExecuteToken(r.Context()) {
		before, err := handler.LogPageCursor(r)
		if err != nil {
			RespondError(w, 400, err.Error())
			return
		}
		page, err := h.repo.ReadLogPage(
			r.Context(), execution.DeploymentID, before,
		)
		if err != nil {
			RespondError(w, 500, "Cannot read log page")
			return
		}
		items := make([]executeRunbookLogEntry, len(page.Items))
		for i, row := range page.Items {
			items[i] = executeRunbookLogEntry{
				ID:        row.ID,
				StepName:  row.StepName,
				Line:      row.Line,
				CreatedAt: row.CreatedAt,
				StepIndex: row.StepIndex,
				StepState: row.StepState,
				Truncated: row.Truncated,
			}
		}
		RespondJSON(w, 200, executeRunbookLogPage{
			Items:         items,
			NextBefore:    page.NextBefore,
			LastID:        page.LastID,
			Limit:         page.Limit,
			Before:        page.Before,
			ByteLimit:     page.ByteLimit,
			LineByteLimit: page.LineByteLimit,
		})
		return
	}
	NewLogHandler(h.runner.Broker(), h.repo).page(
		w, r, execution.DeploymentID, nil,
	)
}

// swagger:route GET /projects/{id}/runbook-executions/{executionId}/logs.txt runbooks exportRunbookLogs
// Export all persisted runbook logs as text.
//
// Produces:
// - text/plain
//
// Responses:
// 200: body:TextResponse
// 401: body:UnauthorizedError
// 403: body:ForbiddenError
// 404: body:NotFoundError
// 500: body:ServerError
func (h *RunbookHandler) ExportLogs(w http.ResponseWriter, r *http.Request) {
	execution, ok := h.execution(w, r)
	if !ok {
		return
	}
	if auth.IsExecuteToken(r.Context()) {
		httpstream.ExportRunbookExecutionTextLogs(
			w, r, h.repo,
			execution.ID, execution.DeploymentID,
			execution.RunbookName, execution.Version,
			func(status int, message string) {
				RespondError(w, status, message)
			},
		)
		return
	}
	NewLogHandler(h.runner.Broker(), h.repo).exportDeploymentLogs(
		w, r, execution.DeploymentID,
	)
}
