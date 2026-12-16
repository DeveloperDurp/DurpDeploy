package repository

import (
	"context"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
)

func TestSQLiteQueueMaintenanceReservesWriterOnEmptyQueue(t *testing.T) {
	engine := newDeploymentCreationEngine(t, "SQLite")
	engine.dsn = strings.Replace(
		engine.dsn, "busy_timeout(5000)", "busy_timeout(0)", 1,
	)
	maintenance, competing := openDeploymentCreationEngine(t, engine)
	err := maintenance.WithQueueMaintenanceTx(
		t.Context(), func(ctx context.Context, _ *db.Queries) error {
			// An agent poll must not take the writer between the queue
			// snapshot and the first maintenance update.
			_, err := competing.DB.ExecContext(ctx,
				"UPDATE agents SET updated_at=updated_at WHERE id='race-agent'")
			if !IsSQLiteBusy(err) {
				t.Errorf("competing write returned %v, want SQLITE_BUSY", err)
			}
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
}

func TestCreateDeploymentRetriesSQLiteBusyUpgrade(t *testing.T) {
	engine := newDeploymentCreationEngine(t, "SQLite")
	creator, locker := openDeploymentCreationEngine(t, engine)
	ctx := context.Background()
	tx, err := locker.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(
		ctx,
		"UPDATE agents SET updated_at=updated_at WHERE id='race-agent'",
	); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	released := make(chan error, 1)
	go func() {
		time.Sleep(25 * time.Millisecond)
		released <- tx.Rollback()
	}()

	result, err := creator.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: 1, EnvironmentID: 1, Status: "pending",
	})
	if err != nil {
		t.Fatalf("create deployment while SQLite writer releases: %v", err)
	}
	if err := <-released; err != nil {
		t.Fatal(err)
	}
	if result.Mode != ExecutionLocal {
		t.Fatalf("execution mode=%q, want %q", result.Mode, ExecutionLocal)
	}
}
