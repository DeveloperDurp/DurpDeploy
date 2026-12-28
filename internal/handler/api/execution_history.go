package api

import (
	"net/http"

	"durpdeploy/internal/handler"
)

// swagger:model ExecutionHistoryPage
type executionHistoryPage struct {
	Items      []executionHistoryItem `json:"items"`
	Total      int64                  `json:"total"`
	Limit      int64                  `json:"limit"`
	Offset     int64                  `json:"offset"`
	SnapshotID int64                  `json:"snapshot_id"`
	NextCursor string                 `json:"next_cursor,omitempty"`
}

// swagger:model ExecutionHistoryItem
type executionHistoryItem struct {
	Kind            string `json:"kind"`
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	Version         string `json:"version"`
	EnvironmentID   int64  `json:"environment_id"`
	EnvironmentName string `json:"environment_name"`
	Status          string `json:"status"`
	CreatedAt       int64  `json:"created_at"`
	Note            string `json:"note,omitempty"`
}

// swagger:route GET /projects/{id}/execution-history deployments listExecutionHistory
//
// List project deployments and runbook executions, newest first.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:ExecutionHistoryPage
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	500: body:ServerError
func (h *DeploymentHandler) ExecutionHistory(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, limit, offset, ok := projectPageParams(w, r, h.repo)
	if !ok {
		return
	}
	f, ok := parseDeploymentFilters(w, r)
	if !ok {
		return
	}
	f.ProjectID.Int64, f.ProjectID.Valid = id, true
	f.Limit, f.Offset = limit, offset
	q := r.URL.Query()
	query, err := handler.ParseListQuery(q)
	if err != nil {
		RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	params, err := handler.ExecutionHistoryParams(q, query, f)
	if err != nil {
		RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	rows, total, err := h.repo.ProjectExecutionHistory(r.Context(), params)
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot list project history",
		)
		return
	}
	page := executionHistoryPage{
		Items:  make([]executionHistoryItem, len(rows)),
		Total:  total,
		Limit:  f.Limit,
		Offset: f.Offset,
	}
	page.NextCursor, page.SnapshotID = handler.ExecutionHistoryCursor(
		rows,
		params.SnapshotID,
	)
	for i, row := range rows {
		page.Items[i] = executionHistoryItem{
			Kind: row.Kind, ID: row.ID, Name: row.Name, Version: row.Version,
			EnvironmentID: row.EnvironmentID, EnvironmentName: row.EnvironmentName,
			Status: row.Status, CreatedAt: row.CreatedAt, Note: row.Note.String,
		}
	}
	RespondJSON(w, http.StatusOK, page)
}

// swagger:parameters listExecutionHistory
//
//nolint:unused // Used by Swagger specification generation.
type executionHistoryParams struct {
	// in: path
	// required: true
	ID int64 `json:"id"`
	// Filter by type. The default is all.
	// in: query
	// enum: all,deployment,runbook
	Type string `json:"type"`
	// Search project, environment, release, runbook, or note. Use #ID for an exact public ID.
	// in: query
	Q string `json:"q"`
	// in: query
	EnvID int64 `json:"env_id"`
	// in: query
	Status string `json:"status"`
	// Inclusive start in Unix seconds.
	// in: query
	From int64 `json:"from"`
	// Inclusive end in Unix seconds.
	// in: query
	To int64 `json:"to"`
	// in: query
	Limit int64 `json:"limit"`
	// in: query
	Offset int64 `json:"offset"`
	// Continue after the last row with next_cursor and snapshot_id. Omit offset.
	// in: query
	Cursor string `json:"cursor"`
	// Reuse the first page value to exclude newer runs.
	// in: query
	SnapshotID int64 `json:"snapshot_id"`
}
