package repository

import (
	"context"

	"durpdeploy/internal/db"
	"durpdeploy/internal/mssqldriver"
)

func (r *Repository) DeploymentHistoryPage(
	ctx context.Context,
	params db.ListDeploymentsWithRefsFilteredParams,
) ([]db.ListDeploymentsWithRefsFilteredRow, int64, error) {
	count := db.CountDeploymentsWithRefsFilteredParams{
		FQuery:     params.FQuery,
		TokenID:    params.TokenID,
		IsAdmin:    params.IsAdmin,
		UserID:     params.UserID,
		FProjectID: params.FProjectID,
		FEnvID:     params.FEnvID,
		FStatus:    params.FStatus,
		FFromUnix:  params.FFromUnix,
		FToUnix:    params.FToUnix,
	}
	var rows []db.ListDeploymentsWithRefsFilteredRow
	var total int64
	// Queue writes can make a deployment history read a deadlock victim.
	err := mssqldriver.RetryDeadlock(ctx, func() error {
		var err error
		rows, err = r.Queries.ListDeploymentsWithRefsFiltered(ctx, params)
		if err != nil {
			return err
		}
		total, err = r.Queries.CountDeploymentsWithRefsFiltered(ctx, count)
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

func (r *Repository) ProjectExecutionHistory(
	ctx context.Context, params db.ListProjectExecutionHistoryParams,
) ([]db.ListProjectExecutionHistoryRow, int64, error) {
	var rows []db.ListProjectExecutionHistoryRow
	var total int64
	err := mssqldriver.RetryDeadlock(ctx, func() error {
		var err error
		rows, err = r.Queries.ListProjectExecutionHistory(ctx, params)
		if err != nil {
			return err
		}
		countRows := rows
		if len(rows) == 0 && (params.PageOffset > 0 || params.BeforeID > 0) {
			// An exhausted page cannot carry its window count.
			first := params
			first.PageLimit, first.PageOffset = 1, 0
			first.BeforeTime, first.BeforeID = 0, 0
			countRows, err = r.Queries.ListProjectExecutionHistory(ctx, first)
			if err != nil {
				return err
			}
		}
		if len(countRows) > 0 {
			total = countRows[0].Total
		}
		return nil
	})
	return rows, total, err
}
