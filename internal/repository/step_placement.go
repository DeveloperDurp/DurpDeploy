package repository

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"durpdeploy/internal/db"
	"durpdeploy/internal/mssqldriver"

	"github.com/jackc/pgx/v5/pgconn"
)

func (r *Repository) SetStepPlacement(
	ctx context.Context,
	stepID int64,
	target string,
	selectors []string,
) error {
	step, err := r.Queries.GetStep(ctx, stepID)
	if err != nil {
		return err
	}
	return r.WithProjectStepsTx(ctx, step.ProjectID, func(q *db.Queries) error {
		return setStepPlacement(ctx, q, stepID, target, selectors)
	})
}

// WithProjectStepsTx serializes edits to the same project's ordered step list.
func (r *Repository) WithProjectStepsTx(
	ctx context.Context, projectID int64, fn func(*db.Queries) error,
) error {
	return r.WithCreationTx(ctx, func(q *db.Queries) error {
		return withProjectStepsLock(ctx, q, projectID, fn)
	})
}

// WithProjectStepApprovalTx reads the step list and placement and variable
// catalogs in the same serializable transaction that applies the revision.
func (r *Repository) WithProjectStepApprovalTx(
	ctx context.Context, projectID int64, fn func(*db.Queries) error,
) error {
	return mssqldriver.RetryDeadlock(ctx, func() error {
		for attempt := 0; ; attempt++ {
			err := r.withSerializableTx(ctx, func(q *db.Queries) error {
				return withProjectStepsLock(ctx, q, projectID, fn)
			})
			var conflict *pgconn.PgError
			if attempt >= 2 || !errors.As(err, &conflict) ||
				conflict.Code != "40001" {
				return err
			}
			if !waitForRetryBackoff(ctx, attempt) {
				return ctx.Err()
			}
		}
	})
}

// WithReadTx runs read queries in one transaction without acquiring a write lock.
func (r *Repository) WithReadTx(
	ctx context.Context, fn func(*db.Queries) error,
) error {
	return r.WithCreationTx(ctx, fn)
}

func withProjectStepsLock(
	ctx context.Context, q *db.Queries, projectID int64,
	fn func(*db.Queries) error,
) error {
	count, err := q.LockProject(ctx, projectID)
	if err != nil {
		return err
	}
	if count == 0 {
		return sql.ErrNoRows
	}
	return fn(q)
}

func (r *Repository) CreateStepWithPlacement(
	ctx context.Context,
	params db.CreateStepParams,
	target string,
	selectors []string,
) (db.Step, error) {
	var step db.Step
	err := r.WithProjectStepsTx(
		ctx,
		params.ProjectID,
		func(q *db.Queries) error {
			var err error
			params := params
			if params.SortOrder <= 0 {
				steps, err := q.ListStepsByProject(ctx, params.ProjectID)
				if err != nil {
					return err
				}
				for _, current := range steps {
					if current.SortOrder >= params.SortOrder {
						params.SortOrder = current.SortOrder + 1
					}
				}
			}
			step, err = CreatePlacedStep(ctx, q, params, target, selectors)
			return err
		},
	)
	return step, err
}

func CreatePlacedStep(
	ctx context.Context, q *db.Queries, params db.CreateStepParams,
	target string, selectors []string,
) (db.Step, error) {
	step, err := q.CreateStep(ctx, params)
	if err != nil {
		return step, err
	}
	step.ExecutionTarget = target
	return step, setStepPlacement(ctx, q, step.ID, target, selectors)
}

func (r *Repository) UpdateStepWithPlacement(
	ctx context.Context,
	params db.UpdateStepParams,
	target string,
	selectors []string,
) (db.Step, error) {
	existing, err := r.Queries.GetStep(ctx, params.ID)
	if err != nil {
		return db.Step{}, err
	}
	var step db.Step
	err = r.WithProjectStepsTx(
		ctx,
		existing.ProjectID,
		func(q *db.Queries) error {
			var err error
			step, err = UpdatePlacedStep(ctx, q, params, target, selectors)
			return err
		},
	)
	return step, err
}

func UpdatePlacedStep(
	ctx context.Context, q *db.Queries, params db.UpdateStepParams,
	target string, selectors []string,
) (db.Step, error) {
	step, err := q.UpdateStep(ctx, params)
	if err != nil {
		return step, err
	}
	step.ExecutionTarget = target
	return step, setStepPlacement(ctx, q, step.ID, target, selectors)
}

func (r *Repository) DeleteProjectStep(
	ctx context.Context, projectID, stepID int64,
) error {
	return r.WithProjectStepsTx(ctx, projectID, func(q *db.Queries) error {
		return q.DeleteStep(ctx, stepID)
	})
}

func setStepPlacement(
	ctx context.Context,
	q *db.Queries,
	stepID int64,
	target string,
	selectors []string,
) error {
	changed, err := q.SetStepExecutionTarget(
		ctx,
		db.SetStepExecutionTargetParams{
			ExecutionTarget: target,
			ID:              stepID,
		},
	)
	if err != nil {
		return err
	}
	if changed != 1 {
		return sql.ErrNoRows
	}
	if err := q.DeleteStepAgentSelectors(ctx, stepID); err != nil {
		return err
	}
	if target != "agent" {
		return nil
	}
	for _, selector := range selectors {
		selector = strings.ToLower(strings.TrimSpace(selector))
		if selector == "" {
			continue
		}
		if err := q.AddStepAgentSelector(
			ctx,
			db.AddStepAgentSelectorParams{
				StepID: stepID,
				Label:  selector,
			},
		); err != nil {
			return err
		}
	}
	return nil
}
