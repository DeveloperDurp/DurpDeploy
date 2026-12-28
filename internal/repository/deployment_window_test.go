package repository

import (
	"database/sql"
	"database/sql/driver"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/window"
	"github.com/stretchr/testify/require"
	"modernc.org/sqlite"
)

func TestDeploymentWindowQueue(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, name string) {
		a, b := openDeploymentCreationEngine(
			t,
			newDeploymentCreationEngine(t, name),
		)
		ctx := t.Context()
		actor, err := a.Queries.CreateUser(ctx, db.CreateUserParams{
			Email: "admin@example.test", Name: "Operator", Role: "admin", PasswordHash: "unused",
		})
		require.NoError(t, err)
		entry := db.CreateAuditLogParams{
			UserID: sql.NullInt64{Int64: actor.ID, Valid: true},
		}
		day := int(time.Now().AddDate(0, 0, 2).Weekday())
		closed := window.Policy{Mode: window.Custom, Windows: []window.Window{
			{Days: []int{day}, Start: "22:00", End: "02:00"},
		}}
		set := func(project int64, p window.Policy) {
			require.NoError(t, a.SetDeploymentWindows(ctx, 1, project, p))
		}
		create := func() db.Deployment {
			r, err := a.CreateDeployment(
				ctx,
				db.CreateDeploymentParams{
					ReleaseID:     1,
					EnvironmentID: 1,
					Status:        "pending",
				},
			)
			require.NoError(t, err)
			return r.Deployment
		}
		get := func(id int64) db.Deployment {
			d, err := a.Queries.GetDeployment(ctx, id)
			require.NoError(t, err)
			return d
		}
		// Even a pending start must recheck the current policy under the slot lock.
		first := create()
		set(0, closed)
		started, err := a.StartLocalDeployment(ctx, first.ID)
		require.NoError(t, err)
		require.False(t, started)
		require.Positive(t, get(first.ID).WindowOpensAt)
		_, err = a.Queries.GetDeploymentSlot(ctx, first.ID)
		require.ErrorIs(t, err, sql.ErrNoRows)
		set(1, window.Policy{Mode: window.Unrestricted})
		require.NoError(t, b.ReconcileDeploymentQueues(ctx))
		require.Equal(t, "pending", get(first.ID).Status)
		started, err = a.StartLocalDeployment(ctx, first.ID)
		require.NoError(t, err)
		require.True(t, started)
		set(1, window.Policy{Mode: window.Inherit})
		second := create()
		require.Positive(t, second.WindowOpensAt)
		require.Equal(t, "running", get(first.ID).Status)
		// A missing audit actor must roll back the override.
		invalid := entry
		invalid.UserID.Int64 = -1
		require.Error(t, a.RunDeploymentNow(ctx, second.ID, invalid))
		require.Positive(t, get(second.ID).WindowOpensAt)
		require.Zero(t, get(second.ID).WindowOverride)
		require.NoError(t, a.RunDeploymentNow(ctx, second.ID, entry))
		require.Equal(t, "queued", get(second.ID).Status)
		require.ErrorIs(
			t,
			b.RunDeploymentNow(ctx, second.ID, entry),
			ErrDeploymentQueueConflict,
		)
		require.NoError(t, a.CancelQueuedDeployment(ctx, second.ID))
		require.NoError(
			t,
			a.Queries.UpdateDeploymentStatus(
				ctx,
				db.UpdateDeploymentStatusParams{
					ID:     first.ID,
					Status: "succeeded",
				},
			),
		)
		third := create()
		require.Positive(t, third.WindowOpensAt)
		set(0, window.Policy{Mode: window.Unrestricted})
		var wg sync.WaitGroup
		var override, tick error
		wg.Go(func() { override = a.RunDeploymentNow(ctx, third.ID, entry) })
		wg.Go(func() { tick = b.ReconcileDeploymentQueues(ctx) })
		wg.Wait()
		require.NoError(t, tick)
		require.ErrorIs(t, override, ErrDeploymentQueueConflict)
		require.Zero(t, get(third.ID).WindowOverride)
		require.Equal(t, "pending", get(third.ID).Status)
		set(0, closed)
		require.NoError(t, b.ReconcileDeploymentQueues(ctx))
		require.Positive(t, get(third.ID).WindowOpensAt)
		set(0, window.Policy{Mode: window.Unrestricted})
		require.ErrorIs(
			t,
			a.RunDeploymentNow(ctx, third.ID, entry),
			ErrDeploymentQueueConflict,
		)
		require.Zero(t, get(third.ID).WindowOverride)
		require.Equal(t, "pending", get(third.ID).Status)
		started, err = a.StartLocalDeployment(ctx, third.ID)
		require.NoError(t, err)
		require.True(t, started)
		started, err = b.StartLocalDeployment(ctx, third.ID)
		require.NoError(t, err)
		require.False(t, started)
	})
}

// The trigger below runs during the last SQL statement before commit.
func init() {
	sqlite.MustRegisterScalarFunction("test_close_window", 0,
		func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
			time.Sleep(time.Minute)
			return nil, nil
		})
}

func TestDeploymentWindowClosingBoundary(t *testing.T) {
	engine := newDeploymentCreationEngine(t, "SQLite")
	synctest.Test(t, func(t *testing.T) {
		repo, _ := openDeploymentCreationEngine(t, engine)
		ctx := t.Context()
		now := time.Now()
		end := now.Add(time.Minute).Truncate(time.Minute)
		require.NoError(t, repo.SetDeploymentWindows(ctx, 1, 0, window.Policy{
			Mode: window.Custom, Windows: []window.Window{{
				Days: []int{
					int(now.Weekday()),
				}, Start: now.Format("15:04"), End: end.Format("15:04"),
			}},
		}))
		create := func() int64 {
			result, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
				ReleaseID: 1, EnvironmentID: 1, Status: "pending",
			})
			require.NoError(t, err)
			return result.Deployment.ID
		}
		finished := create()
		require.NoError(t, repo.CancelQueuedDeployment(ctx, finished))
		id := create()
		_, err := repo.DB.ExecContext(ctx, `
			INSERT INTO deployment_staging_snapshots
				(deployment_id, step_index, producer, sha256, size)
			VALUES (?, 0, '', 'hash', 1)`, finished)
		require.NoError(t, err)
		_, err = repo.DB.ExecContext(ctx, `
			CREATE TRIGGER delay_window_purge BEFORE DELETE ON deployment_staging_snapshots
			WHEN EXISTS (SELECT 1 FROM deployments WHERE status = 'running')
			BEGIN SELECT test_close_window(); END`)
		require.NoError(t, err)
		started, err := repo.StartLocalDeployment(ctx, id)
		require.NoError(t, err)
		require.False(t, started)
		require.Equal(t, end, time.Now())
		d, err := repo.Queries.GetDeployment(ctx, id)
		require.NoError(t, err)
		require.Equal(t, "queued", d.Status)
		require.False(t, d.StartedAt.Valid)
		require.Positive(t, d.WindowOpensAt)
	})
}
