package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"

	"durpdeploy/internal/db"
)

type queueAuditKey struct{}

// Audit after commit so an unavailable audit table cannot undo execution state.
func (r *Repository) withQueueTx(
	ctx context.Context, fn func(context.Context, *db.Queries) error,
) error {
	var entries []db.CreateAuditLogParams
	ctx = context.WithValue(ctx, queueAuditKey{}, &entries)
	if err := r.WithTx(ctx, func(q *db.Queries) error {
		if err := fn(ctx, q); err != nil {
			return err
		}
		if err := q.PurgeTerminalStaging(ctx); err != nil {
			return err
		}
		return checkWindowMinute(ctx)
	}); err != nil {
		return err
	}
	// A newly submitted deployment already has a launcher. Wake the runner
	// when releasing a slot lets an earlier submission run.
	released := false
	for _, entry := range entries {
		switch entry.Action {
		case "deployment_queue_released":
			released = true
		case "deployment_queue_admitted":
			if released {
				select {
				case r.queueReady <- struct{}{}:
				default:
				}
			}
		}
	}
	if len(entries) > 1 {
		// Creation and admission commonly produce two ordered audit entries.
		// Commit them together after the deployment transaction succeeds.
		var insertErr error
		var began bool
		err := r.WithTx(ctx, func(q *db.Queries) error {
			began = true
			for _, entry := range entries {
				_, insertErr = q.CreateAuditLog(ctx, entry)
				if insertErr != nil {
					return insertErr
				}
			}
			return nil
		})
		if err == nil {
			return nil
		}
		if began && insertErr == nil {
			// Commit may have succeeded. Do not duplicate its audit entries.
			slog.Warn("queue audit transaction failed", "err", err)
			return nil
		}
		// No batch committed. Retry the independent best-effort writes.
	}
	for _, entry := range entries {
		if _, err := r.Queries.CreateAuditLog(ctx, entry); err != nil {
			slog.Warn("queue audit insert failed", "action", entry.Action,
				"err", err)
		}
	}
	return nil
}

func queueAudit(ctx context.Context, id int64, action string) {
	entries := ctx.Value(queueAuditKey{}).(*[]db.CreateAuditLogParams)
	*entries = append(*entries, db.CreateAuditLogParams{
		Action: action, EntityType: "deployment",
		EntityID: sql.NullInt64{Int64: id, Valid: true},
	})
}

func rolloutAudit(
	ctx context.Context,
	row *db.ReleaseRollout,
	action string,
	details map[string]any,
) {
	entries, ok := ctx.Value(queueAuditKey{}).(*[]db.CreateAuditLogParams)
	if !ok || entries == nil {
		return
	}
	// All rollout audit fields are strings or integer IDs.
	encoded, _ := json.Marshal(details)
	*entries = append(*entries, db.CreateAuditLogParams{
		UserID:     row.ActorUserID,
		Action:     action,
		EntityType: "release_rollout",
		EntityID:   sql.NullInt64{Int64: row.ID, Valid: true},
		Details:    nullable(string(encoded)),
	})
}
