package repository

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"

	"durpdeploy/internal/db"
)

const LogPageLimit int64 = 2000

// LogPage uses immutable row IDs. Items run from oldest to newest in each page.
type LogPage struct {
	Items         []LogPreview `json:"items"`
	NextBefore    int64        `json:"next_before"`
	LastID        int64        `json:"last_id"`
	Limit         int64        `json:"limit"`
	Before        int64        `json:"before"`
	ByteLimit     int          `json:"byte_limit"`
	LineByteLimit int          `json:"line_byte_limit"`
}

func (page LogPage) Logs() []db.DeploymentLog {
	logs := make([]db.DeploymentLog, len(page.Items))
	for i, row := range page.Items {
		logs[i] = row.DeploymentLog
	}
	return logs
}

func (r *Repository) ReadLatestLogID(
	ctx context.Context,
	deploymentID int64,
) (int64, error) {
	var latest int64
	err := r.DB.QueryRowContext(
		ctx,
		`SELECT COALESCE(MAX(id), 0)
FROM deployment_logs
WHERE deployment_id = ?`,
		deploymentID,
	).Scan(&latest)
	return latest, err
}

func (r *Repository) ReadLogPage(
	ctx context.Context,
	deploymentID, before int64,
) (LogPage, error) {
	return r.ReadLogPageForStep(ctx, deploymentID, before, nil)
}

// ReadLogPageForStep reads a bounded preview page. A nil stepIndex returns all
// rows. -1 selects unscoped messages (step_index IS NULL).
func (r *Repository) ReadLogPageForStep(
	ctx context.Context,
	deploymentID, before int64,
	stepIndex *int64,
) (LogPage, error) {
	if before < 0 {
		return LogPage{}, errors.New("log cursor must be non-negative")
	}
	through := int64(math.MaxInt64)
	if before > 0 {
		through = before - 1
	}
	return r.readLogPageForStep(ctx, deploymentID, before, through, stepIndex)
}

// ReadLogPageForStepThrough reads up to throughID inclusive (without risking
// int64 overflow when bounding reads to a captured MAX(id) watermark).
func (r *Repository) ReadLogPageForStepThrough(
	ctx context.Context,
	deploymentID, throughID int64,
	stepIndex *int64,
) (LogPage, error) {
	if throughID < 0 {
		return LogPage{}, errors.New("log watermark must be non-negative")
	}
	return r.readLogPageForStep(ctx, deploymentID, 0, throughID, stepIndex)
}

func (r *Repository) readLogPageForStep(
	ctx context.Context,
	deploymentID, before, through int64,
	stepIndex *int64,
) (LogPage, error) {
	if stepIndex != nil && *stepIndex < -1 {
		return LogPage{}, errors.New("step_index must be -1 or greater")
	}
	limits := r.ResourceLimits().Logs
	page := LogPage{Limit: limits.PageRows, Before: before,
		ByteLimit: int(limits.PageBytes), LineByteLimit: int(limits.LineBytes),
		Items: []LogPreview{}}
	// Reserve space for the JSON envelope, counters, and final newline.
	remaining := int(limits.PageBytes) - 1024
readPages:
	for {
		rows, err := r.listDeploymentLogPageRows(
			ctx, deploymentID, through, stepIndex,
			limits.PreviewBatch, limits.LineBytes+1,
		)
		if err != nil {
			return LogPage{}, err
		}
		for _, row := range rows {
			log := logPreviewFromRow(row, int(limits.LineBytes))
			encoded, err := json.Marshal(log)
			if err != nil {
				return LogPage{}, err
			}
			if int64(len(page.Items)) == limits.PageRows ||
				len(encoded)+1 > remaining {
				page.NextBefore = page.Items[len(page.Items)-1].ID
				break readPages
			}
			remaining -= len(encoded) + 1
			page.Items = append(page.Items, log)
		}
		if int64(len(rows)) < limits.PreviewBatch {
			break
		}
		through = rows[len(rows)-1].ID - 1
	}
	slices.Reverse(page.Items)
	if len(page.Items) != 0 {
		page.LastID = page.Items[len(page.Items)-1].ID
	}
	return page, nil
}

func (r *Repository) listDeploymentLogPageRows(
	ctx context.Context,
	deploymentID, through int64,
	stepIndex *int64,
	pageLimit, previewLimit int64,
) ([]db.ListDeploymentLogPreviewsAfterRow, error) {
	if stepIndex == nil {
		rows, err := r.Queries.ListDeploymentLogsBefore(ctx,
			db.ListDeploymentLogsBeforeParams{
				DeploymentID: deploymentID, ThroughID: through,
				PageLimit:    pageLimit,
				PreviewLimit: previewLimit,
			})
		if err != nil {
			return nil, err
		}
		out := make([]db.ListDeploymentLogPreviewsAfterRow, len(rows))
		for i, row := range rows {
			out[i] = db.ListDeploymentLogPreviewsAfterRow(row)
		}
		return out, nil
	}
	var query string
	var args []any
	const projection = `-- name: ListDeploymentLogsBeforeStep :many
SELECT id, deployment_id,
    CAST(COALESCE(substr(CAST(step_name AS BLOB), 1, ?), '') AS TEXT) AS step_name,
    CAST(CASE WHEN step_name IS NULL THEN 0 ELSE 1 END AS INTEGER) AS step_name_valid,
    CAST(COALESCE(substr(CAST(line AS BLOB), 1, ?), '') AS TEXT) AS line,
    created_at, step_index,
    CAST(COALESCE(substr(CAST(step_state AS BLOB), 1, ?), '') AS TEXT) AS step_state,
    CAST(CASE WHEN step_state IS NULL THEN 0 ELSE 1 END AS INTEGER) AS step_state_valid,
    is_step_metadata
FROM deployment_logs
WHERE deployment_id = ?
  AND id <= CAST(? AS BIGINT)`
	if *stepIndex == -1 {
		query = projection + `
  AND step_index IS NULL
ORDER BY id DESC LIMIT ?`
		args = []any{
			previewLimit, previewLimit, previewLimit,
			deploymentID, through, pageLimit,
		}
	} else {
		query = projection + `
  AND step_index = ?
ORDER BY id DESC LIMIT ?`
		args = []any{
			previewLimit, previewLimit, previewLimit,
			deploymentID, through, *stepIndex, pageLimit,
		}
	}
	rows, err := r.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []db.ListDeploymentLogPreviewsAfterRow
	for rows.Next() {
		var row db.ListDeploymentLogPreviewsAfterRow
		if err := rows.Scan(
			&row.ID, &row.DeploymentID,
			&row.StepName, &row.StepNameValid,
			&row.Line, &row.CreatedAt, &row.StepIndex,
			&row.StepState, &row.StepStateValid,
			&row.IsStepMetadata,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
