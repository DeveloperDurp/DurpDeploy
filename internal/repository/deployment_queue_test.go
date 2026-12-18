package repository

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"durpdeploy/internal/db"
)

func TestEnvironmentQueueConcurrentAdmission(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, name string) {
		// Given: two database connections and different releases in one environment.
		first, second := openDeploymentCreationEngine(t,
			newDeploymentCreationEngine(t, name))
		ctx := t.Context()
		release, err := first.Queries.CreateRelease(ctx, db.CreateReleaseParams{
			ProjectID: 1, Version: "v2", StepsJson: "[]",
		})
		if err != nil {
			t.Fatal(err)
		}
		writers := 8
		if os.Getenv("DURPDEPLOY_RESILIENCE_PROFILE") == "controlled" {
			writers = 4
		}
		start := make(chan struct{})
		ready := make(chan struct{}, writers)
		var wg sync.WaitGroup
		failures := make(chan error, writers)
		// When: requests race across both connections and releases.
		for i := range writers {
			wg.Go(func() {
				ready <- struct{}{}
				<-start
				repo, releaseID := first, int64(1)
				if i%2 == 1 {
					repo, releaseID = second, release.ID
				}
				_, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
					ReleaseID: releaseID, EnvironmentID: 1, Status: "pending",
				})
				failures <- err
			})
		}
		for range writers {
			<-ready
		}
		close(start)
		wg.Wait()
		close(failures)
		// Then: every request persists and exactly one owns the environment.
		for err := range failures {
			if err != nil {
				t.Fatal(err)
			}
		}
		assertConcurrentEnvironmentAdmission(t, first, writers)
	})
}

func TestReleaseCandidateLifecycleNoDeadlock(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, name string) {
		first, second := openDeploymentCreationEngine(t,
			newDeploymentCreationEngine(t, name))
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		lc, err := first.Queries.CreateLifecycle(
			ctx, db.CreateLifecycleParams{Name: "lock-order-lc"},
		)
		if err != nil {
			t.Fatal(err)
		}
		if err := first.Queries.SetProjectLifecycle(
			ctx,
			db.SetProjectLifecycleParams{
				LifecycleID: sql.NullInt64{Int64: lc.ID, Valid: true},
				ID:          1,
			},
		); err != nil {
			t.Fatal(err)
		}
		missing, err := second.releaseCandidateLifecycle(ctx, 999999)
		if err != nil || missing.Valid {
			t.Fatalf("missing=%+v err=%v, want invalid/nil", missing, err)
		}
		canceledCtx, cancelNow := context.WithCancel(ctx)
		cancelNow()
		if _, err := second.releaseCandidateLifecycle(
			canceledCtx, 1,
		); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled err=%v, want context.Canceled", err)
		}
		tx, err := first.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		q := first.Queries.WithTx(tx)
		if _, err := q.LockProject(ctx, 1); err != nil {
			t.Fatal(err)
		}
		var spid int
		if name == "SQLServer" {
			if err := tx.QueryRowContext(ctx, "SELECT @@SPID").
				Scan(&spid); err != nil {
				t.Fatal(err)
			}
		}
		var (
			got     sql.NullInt64
			readErr error
			wg      sync.WaitGroup
		)
		readDone := make(chan error, 1)
		wg.Go(func() {
			got, readErr = second.releaseCandidateLifecycle(ctx, 1)
			readDone <- readErr
		})
		defer func() {
			_ = tx.Rollback()
			wg.Wait()
		}()
		if name == "SQLServer" {
			waitForPollDeadlock(t, ctx, first, spid, readDone)
		}
		if _, err := q.LockRelease(ctx, 1); err != nil {
			t.Fatalf("lock release: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit project->release lock tx: %v", err)
		}
		wg.Wait()
		want := sql.NullInt64{Int64: lc.ID, Valid: true}
		if readErr != nil || got != want {
			t.Fatalf("candidate lifecycle=%+v err=%v, want %+v/nil",
				got, readErr, want)
		}
	})
}

func assertConcurrentEnvironmentAdmission(
	t *testing.T, repo *Repository, writers int,
) {
	t.Helper()
	ctx := t.Context()
	var admitted, queued int
	if err := repo.DB.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM deployments WHERE status='pending'`,
	).Scan(&admitted); err != nil {
		t.Fatal(err)
	}
	if err := repo.DB.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM deployments WHERE status='queued'`,
	).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if admitted != 1 || queued != writers-1 {
		t.Fatalf("admitted=%d queued=%d, want 1 and %d",
			admitted, queued, writers-1)
	}
	var pendingID int64
	if err := repo.DB.QueryRowContext(ctx,
		`SELECT id FROM deployments WHERE status='pending'`,
	).Scan(&pendingID); err != nil {
		t.Fatal(err)
	}
	slot, err := repo.Queries.GetDeploymentSlot(ctx, pendingID)
	if err != nil || slot != pendingID {
		t.Fatalf("slot=%d pending deployment=%d: %v", slot, pendingID, err)
	}
}

func TestEnvironmentQueueFIFOApprovalCancellationAndRecovery(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, name string) {
		// Given: approval work, an owner, and two queued requests.
		repo, restarted := openDeploymentCreationEngine(t,
			newDeploymentCreationEngine(t, name))
		ctx := t.Context()
		create := func(status string) db.Deployment {
			t.Helper()
			result, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
				ReleaseID: 1, EnvironmentID: 1, Status: status,
			})
			if err != nil {
				t.Fatal(err)
			}
			return result.Deployment
		}
		approval := create("pending_approval")
		owner := create("pending")
		cancelled := create("pending")
		next := create("pending")
		if owner.Status != "pending" || next.Status != "queued" {
			t.Fatalf("owner=%s next=%s", owner.Status, next.Status)
		}
		state, err := repo.Queries.GetDeploymentQueueState(ctx,
			db.GetDeploymentQueueStateParams{DeploymentID: next.ID, IsAdmin: 1})
		if err != nil || state.Status != "queued" ||
			state.QueuePosition != 2 || state.ActiveDeploymentID.Int64 != owner.ID {
			t.Fatalf("queue snapshot=%+v error=%v", state, err)
		}
		otherEnvironment, err := repo.Queries.CreateEnvironment(ctx,
			db.CreateEnvironmentParams{Name: "independent"})
		if err != nil {
			t.Fatal(err)
		}
		independent, err := repo.CreateDeployment(
			ctx,
			db.CreateDeploymentParams{
				ReleaseID:     1,
				EnvironmentID: otherEnvironment.ID,
				Status:        "pending",
			},
		)
		if err != nil || independent.Deployment.Status != "pending" {
			t.Fatalf("independent admission=%+v: %v", independent, err)
		}
		if err := repo.CancelQueuedDeployment(ctx, cancelled.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.ApproveDeployment(ctx, db.CreateApprovalParams{
			DeploymentID: approval.ID, ApprovedBy: "admin",
		}); err != nil {
			t.Fatal(err)
		}
		verifyEnvironmentQueueRecovery(
			t,
			repo,
			restarted,
			owner.ID,
			approval.ID,
			next.ID,
			cancelled.ID,
		)
	})
}

func TestEnvironmentQueueKeepsUnconfirmedCleanup(t *testing.T) {
	// Given: an environment with unconfirmed local cleanup and queued work.
	repo, _ := openDeploymentCreationEngine(t,
		newDeploymentCreationEngine(t, "SQLite"))
	ctx := t.Context()
	first, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: 1, EnvironmentID: 1, Status: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: 1, EnvironmentID: 1, Status: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	// When: cleanup cannot confirm that execution stopped.
	finishQueueFixture(t, repo, first.Deployment.ID, "cleanup_unconfirmed")
	// Then: the environment remains owned by the uncertain deployment.
	active, err := repo.Queries.GetDeploymentSlot(ctx, first.Deployment.ID)
	if err != nil || active != first.Deployment.ID {
		t.Fatalf("active=%d, want %d: %v", active, first.Deployment.ID, err)
	}
}

func TestQueueWakesAfterCommittedPromotion(t *testing.T) {
	repo, _ := openDeploymentCreationEngine(
		t,
		newDeploymentCreationEngine(t, "SQLite"),
	)
	ctx := t.Context()
	params := db.CreateDeploymentParams{
		ReleaseID: 1, EnvironmentID: 1, Status: "pending",
	}
	first, err := repo.CreateDeployment(ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	next, err := repo.CreateDeployment(ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-repo.QueueReady():
		t.Fatal("woke before releasing the active slot")
	default:
	}
	finishQueueFixture(t, repo, first.Deployment.ID, "succeeded")
	select {
	case <-repo.QueueReady():
	default:
		t.Fatal("promotion did not wake the queue runner")
	}
	row, err := repo.Queries.GetDeployment(ctx, next.Deployment.ID)
	if err != nil || row.Status != "pending" {
		t.Fatalf("promoted deployment at wake: %s, %v", row.Status, err)
	}
}

func finishQueueFixture(
	t *testing.T, repo *Repository, id int64, status string,
) {
	t.Helper()
	if err := repo.WithDeploymentTx(
		t.Context(),
		id,
		func(ctx context.Context, q *db.Queries) error {
			return q.UpdateDeploymentStatus(context.WithoutCancel(t.Context()),
				db.UpdateDeploymentStatusParams{ID: id, Status: status})
		},
	); err != nil {
		t.Fatal(err)
	}
}

func TestEnvironmentQueueAuditFailureDoesNotUndoState(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, name string) {
		repo, _ := openDeploymentCreationEngine(t,
			newDeploymentCreationEngine(t, name))
		if _, err := repo.DB.ExecContext(t.Context(),
			`DROP TABLE audit_log`); err != nil {
			t.Fatal(err)
		}
		create := func() db.Deployment {
			t.Helper()
			result, err := repo.CreateDeployment(t.Context(),
				db.CreateDeploymentParams{
					ReleaseID: 1, EnvironmentID: 1, Status: "pending",
				})
			if err != nil {
				t.Fatal(err)
			}
			return result.Deployment
		}
		owner, next := create(), create()
		if err := repo.CancelQueuedDeployment(
			t.Context(),
			owner.ID,
		); err != nil {
			t.Fatal(err)
		}
		persisted, err := repo.Queries.GetDeployment(t.Context(), next.ID)
		if err != nil || persisted.Status != "pending" {
			t.Fatalf("next=%+v error=%v", persisted, err)
		}
	})
}

func TestQueueAuditBatchKeepsAcceptedEntries(t *testing.T) {
	repo, _ := openDeploymentCreationEngine(t,
		newDeploymentCreationEngine(t, "SQLite"))
	ctx := t.Context()
	_, err := repo.DB.ExecContext(ctx, `CREATE TRIGGER reject_admission
BEFORE INSERT ON audit_log WHEN NEW.action = 'deployment_queue_admitted'
BEGIN SELECT RAISE(ABORT, 'admission audit rejected'); END`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: 1, EnvironmentID: 1, Status: "pending",
	})
	if err != nil || result.Deployment.Status != "pending" {
		t.Fatalf("deployment=%+v error=%v", result.Deployment, err)
	}
	var count int
	err = repo.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log
WHERE entity_id = ? AND action = 'deployment_queue_created'`,
		result.Deployment.ID).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("creation audit entries=%d error=%v", count, err)
	}
}

func verifyEnvironmentQueueRecovery(
	t *testing.T,
	repo, restarted *Repository,
	ownerID, approvalID, nextID, cancelledID int64,
) {
	t.Helper()
	ctx := t.Context()
	// When: another connection recovers the queue and completes its owner.
	if err := restarted.ReconcileDeploymentQueues(ctx); err != nil {
		t.Fatal(err)
	}
	finishQueueFixture(t, restarted, ownerID, "succeeded")
	// Then: approval retains creation order, without preempting the owner.
	active, err := repo.Queries.GetDeploymentSlot(ctx, nextID)
	if err != nil || active != approvalID {
		t.Fatalf("active=%d, want %d: %v", active, approvalID, err)
	}
	state, err := repo.Queries.GetDeploymentQueueState(ctx,
		db.GetDeploymentQueueStateParams{DeploymentID: nextID})
	if err != nil || state.QueuePosition != 1 {
		t.Fatalf("position=%d, want 1: %v", state.QueuePosition, err)
	}
	finishQueueFixture(t, restarted, approvalID, "failed")
	active, err = repo.Queries.GetDeploymentSlot(ctx, nextID)
	if err != nil || active != nextID {
		t.Fatalf("active=%d, want %d: %v", active, nextID, err)
	}
	d, err := repo.Queries.GetDeployment(ctx, cancelledID)
	if err != nil || d.Status != "cancelled" {
		t.Fatalf("cancelled status=%s: %v", d.Status, err)
	}
}
