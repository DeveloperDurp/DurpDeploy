package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/window"
)

func readWindowPolicy(raw string) (window.Policy, error) {
	var policy window.Policy
	if err := json.Unmarshal([]byte(raw), &policy); err != nil {
		return policy, err
	}
	// Inheritance is represented by the absence of a row.
	return policy, policy.Validate(false)
}

func (r *Repository) DeploymentWindows(
	ctx context.Context,
	environmentID, projectID int64,
) (window.Policy, error) {
	return deploymentWindows(ctx, r.Queries, environmentID, projectID)
}

func deploymentWindows(
	ctx context.Context,
	q *db.Queries,
	environmentID, projectID int64,
) (window.Policy, error) {
	raw, err := q.GetDeploymentWindowPolicy(
		ctx,
		db.GetDeploymentWindowPolicyParams{
			EnvironmentID: environmentID,
			ScopeID:       sql.NullInt64{Int64: projectID, Valid: true},
		},
	)
	if errors.Is(err, sql.ErrNoRows) {
		mode := window.Unrestricted
		if projectID != 0 {
			mode = window.Inherit
		}
		return window.Policy{Mode: mode, Windows: []window.Window{}}, nil
	}
	if err != nil {
		return window.Policy{}, err
	}
	return readWindowPolicy(raw)
}

func (r *Repository) DeploymentWindowOverrides(
	ctx context.Context,
	projectID int64,
) (map[int64]window.Policy, error) {
	rows, err := r.Queries.ListDeploymentWindowOverrides(
		ctx,
		sql.NullInt64{Int64: projectID, Valid: true},
	)
	if err != nil {
		return nil, err
	}
	policies := make(map[int64]window.Policy, len(rows))
	for _, row := range rows {
		p, err := readWindowPolicy(row.Policy)
		if err != nil {
			return nil, err
		}
		policies[row.EnvironmentID] = p
	}
	return policies, nil
}

func (r *Repository) SetDeploymentWindows(
	ctx context.Context,
	environmentID, projectID int64,
	p window.Policy,
) error {
	if err := p.Validate(projectID != 0); err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return r.WithTx(ctx, func(q *db.Queries) error {
		n, err := q.LockDeploymentEnvironment(ctx, environmentID)
		if err != nil {
			return err
		}
		if n == 0 {
			return sql.ErrNoRows
		}
		if projectID != 0 {
			if _, err := q.GetProject(ctx, projectID); err != nil {
				return err
			}
		}
		if err := q.DeleteDeploymentWindowPolicy(ctx, db.DeleteDeploymentWindowPolicyParams{
			EnvironmentID: environmentID,
			ScopeID:       sql.NullInt64{Int64: projectID, Valid: true},
		}); err != nil {
			return err
		}
		if p.Mode == window.Inherit ||
			projectID == 0 && p.Mode == window.Unrestricted {
			return nil
		}
		return q.InsertDeploymentWindowPolicy(
			ctx,
			db.InsertDeploymentWindowPolicyParams{
				EnvironmentID: environmentID,
				ProjectID: sql.NullInt64{
					Int64: projectID,
					Valid: projectID != 0,
				},
				Policy: string(raw),
			},
		)
	})
}

// The environment lock serializes policy changes, admission, start and override.
// Never re-hold a deployment resuming after an artifact approval.
func refreshWindowHolds(
	ctx context.Context,
	q *db.Queries,
	environmentID int64,
) error {
	rows, err := q.ListWindowCandidates(ctx, environmentID)
	if err != nil || len(rows) == 0 {
		return err
	}
	now := time.Now()
	openings := make(map[int64]int64)
	for _, row := range rows {
		// A NULL project ID means that the environment default applies.
		scope := row.ProjectID.Int64
		opens, ok := openings[scope]
		if !ok {
			p, err := deploymentWindows(ctx, q, environmentID, scope)
			if err != nil {
				return err
			}
			if next := p.NextOpen(now); !next.IsZero() {
				opens = next.Unix()
			}
			openings[scope] = opens
		}
		if opens == row.WindowOpensAt {
			continue
		}
		if row.Status == "pending" {
			if err := q.ReturnWindowClaim(ctx, row.ID); err != nil {
				return err
			}
		}
		n, err := q.SetWindowHold(
			ctx,
			db.SetWindowHoldParams{ID: row.ID, WindowOpensAt: opens},
		)
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrDeploymentQueueConflict
		}
	}
	return nil
}

type windowMinuteKey struct{}

var errWindowMinuteChanged = errors.New("deployment window minute changed")

// Windows have minute precision. Check the server clock after the last
// queue write. Database clocks can stay fixed at transaction start.
func checkWindowMinute(ctx context.Context) error {
	if minute, ok := ctx.Value(windowMinuteKey{}).(int64); ok &&
		time.Now().Unix()/60 != minute {
		return errWindowMinuteChanged
	}
	return nil
}

// Retry the entire decision, including any remote claim or override audit.
func (r *Repository) withWindowDecisionTx(
	ctx context.Context, id int64, fn func(context.Context, *db.Queries) error,
) error {
	for {
		decision := context.WithValue(
			ctx,
			windowMinuteKey{},
			time.Now().Unix()/60,
		)
		err := r.WithDeploymentTx(decision, id, fn)
		if !errors.Is(err, errWindowMinuteChanged) {
			return err
		}
	}
}

func (r *Repository) RunDeploymentNow(
	ctx context.Context,
	id int64,
	entry db.CreateAuditLogParams,
) error {
	var overridden bool
	err := r.withWindowDecisionTx(
		ctx,
		id,
		func(ctx context.Context, q *db.Queries) error {
			overridden = false
			d, err := q.GetDeployment(ctx, id)
			if err != nil {
				return err
			}
			if d.WindowOpensAt == 0 {
				return ErrDeploymentQueueConflict
			}
			if err := refreshWindowHolds(ctx, q, d.EnvironmentID); err != nil {
				return err
			}
			n, err := q.OverrideDeploymentWindow(ctx, id)
			if err != nil || n == 0 {
				// Commit the refreshed state even if the hold has expired.
				return err
			}
			entry.Action = "deployment_window_run_now"
			entry.EntityType = "deployment"
			entry.EntityID = sql.NullInt64{Int64: id, Valid: true}
			if _, err := q.CreateAuditLog(ctx, entry); err != nil {
				return err
			}
			overridden = true
			return nil
		},
	)
	if err != nil {
		return err
	}
	select {
	case r.queueReady <- struct{}{}:
	default:
	}
	if !overridden {
		return ErrDeploymentQueueConflict
	}
	return nil
}
