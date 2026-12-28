package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"durpdeploy/internal/db"
	"durpdeploy/views/pages"
)

func ExecutionHistoryParams(
	q url.Values, query string, f DeploymentsFilter,
) (db.ListProjectExecutionHistoryParams, error) {
	p := db.ListProjectExecutionHistoryParams{
		ProjectID: f.ProjectID.Int64, Kind: q.Get("type"),
		EnvID: f.EnvID, Status: f.Status, FromUnix: f.FromUnix, ToUnix: f.ToUnix,
		PageLimit: f.Limit, PageOffset: f.Offset,
	}
	switch p.Kind {
	case "", "all":
		p.Kind = ""
	case "deployment", "runbook":
	default:
		return p, errors.New("type must be all, deployment, or runbook")
	}
	if raw := q.Get("snapshot_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			return p, errors.New("snapshot_id must be a positive integer")
		}
		p.SnapshotID = id
	}
	if raw := q.Get("cursor"); raw != "" {
		stamp, id, _ := strings.Cut(raw, ".")
		at, timeErr := strconv.ParseInt(stamp, 10, 64)
		before, idErr := strconv.ParseInt(id, 10, 64)
		if timeErr != nil || idErr != nil || before <= 0 || f.Offset != 0 {
			return p, errors.New("use a valid history cursor without an offset")
		}
		p.BeforeTime, p.BeforeID = at, before
	}
	if number, found := strings.CutPrefix(query, "#"); found {
		if id, err := strconv.ParseInt(number, 10, 64); err == nil && id > 0 {
			p.PublicID = id
			return p, nil
		}
	}
	p.FQuery = ListSearchPattern(query)
	return p, nil
}

// ExecutionHistoryCursor keeps the insertion ceiling and follows the last
// sort key even if earlier rows enter or leave the status filter.
func ExecutionHistoryCursor(
	rows []db.ListProjectExecutionHistoryRow, snapshot int64,
) (string, int64) {
	if len(rows) == 0 {
		return "", snapshot
	}
	last := rows[len(rows)-1]
	if snapshot == 0 {
		snapshot = last.SnapshotID
	}
	if last.RowNum == last.Total {
		return "", snapshot
	}
	return fmt.Sprintf("%d.%d", last.CreatedAt, last.DeploymentID), snapshot
}

func (h *DeploymentHandler) projectExecutionHistory(
	ctx context.Context,
	params db.ListProjectExecutionHistoryParams,
	view *pages.DeploymentsView,
) error {
	rows, total, err := h.repo.ProjectExecutionHistory(ctx, params)
	if err != nil {
		return err
	}
	view.FilterType, view.Total = params.Kind, total
	view.NextCursor, view.SnapshotID = ExecutionHistoryCursor(
		rows,
		params.SnapshotID,
	)
	view.Items = make([]pages.DeploymentListItem, len(rows))
	for i, row := range rows {
		var windowOpensAt int64
		// ponytail: per-row lookup for queued deployments; select window_opens_at
		// in ListProjectExecutionHistory with sqlc when regenerating queries.
		if row.Kind == "deployment" && row.Status == "queued" {
			dep, err := h.repo.Queries.GetDeployment(ctx, row.DeploymentID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err == nil && dep.Status == "queued" {
				windowOpensAt = dep.WindowOpensAt
			}
		}
		view.Items[i] = pages.DeploymentListItem{
			ProjectID: params.ProjectID, ProjectName: row.Name,
			ReleaseVersion: row.Version, EnvironmentName: row.EnvironmentName,
			Deployment: db.Deployment{
				ID: row.ID, Kind: row.Kind, CreatedAt: row.CreatedAt,
				Status: row.Status, Note: row.Note, Operation: row.Operation,
				AnsibleCheckMode: row.AnsibleCheckMode,
				WindowOpensAt:    windowOpensAt,
			},
		}
	}
	return nil
}
