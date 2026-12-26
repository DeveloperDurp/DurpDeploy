package repository

import (
	"context"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/testutil/sqlitefixture"
	"github.com/stretchr/testify/require"
)

func TestDeleteEnvironmentRejectsArgoSyncHistory(t *testing.T) {
	conn := sqlitefixture.Memory(t)
	repo := New(conn)
	ctx := t.Context()

	project, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "argo-proj",
	})
	require.NoError(t, err)
	env, err := repo.Queries.CreateEnvironment(ctx, db.CreateEnvironmentParams{
		Name: "argo-env",
	})
	require.NoError(t, err)
	release, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: project.ID, Version: "v1", StepsJson: "[]",
	})
	require.NoError(t, err)
	dep, err := repo.Queries.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: release.ID, EnvironmentID: env.ID, Status: "succeeded",
	})
	require.NoError(t, err)
	_, err = repo.DB.ExecContext(
		ctx,
		`INSERT INTO argocd_sync_requests(
			deployment_id, config_ciphertext, config_key, snapshot_json,
			operation_key, actor_id, state, created_at
		) VALUES(?, 'ct', 'k', '{}', 'op-1', 1, 'finished', 1)`,
		dep.ID,
	)
	require.NoError(t, err)

	require.ErrorIs(t, repo.DeleteEnvironment(ctx, env.ID), ErrArgoHistory)
	_, err = repo.Queries.GetEnvironment(ctx, env.ID)
	require.NoError(t, err)
}

func TestAdvanceResolvedSlotTxWaitsForBufferedLogs(t *testing.T) {
	conn := sqlitefixture.Memory(t)
	repo := New(conn)
	ctx := t.Context()

	_, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "q-proj",
	})
	require.NoError(t, err)
	_, err = repo.Queries.CreateEnvironment(ctx, db.CreateEnvironmentParams{
		Name: "q-env",
	})
	require.NoError(t, err)
	_, err = repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: 1, Version: "v1", StepsJson: "[]",
	})
	require.NoError(t, err)
	_, err = repo.Queries.CreateAgent(ctx, db.CreateAgentParams{
		ID: "buf-agent", Name: "buf", Endpoint: "https://buf.invalid",
	})
	require.NoError(t, err)
	owner, next := queueRecoveryFixture(t, repo)
	_, err = repo.DB.ExecContext(
		ctx,
		`UPDATE deployments SET status='failed', cleanup_overridden_at=1 WHERE id=?`,
		owner,
	)
	require.NoError(t, err)
	_, err = repo.DB.ExecContext(
		ctx,
		`INSERT INTO deployment_steps(deployment_id, step_index, name, script_body)
		VALUES(?, 0, 'remote', 'true')`,
		owner,
	)
	require.NoError(t, err)
	_, err = repo.DB.ExecContext(
		ctx,
		`INSERT INTO remote_step_runs(
			deployment_id, step_index, agent_id, state,
			log_buffer_ciphertext, started_at, finished_at
		) VALUES(?, 0, 'buf-agent', 'failed', 'buffered', 1, 2)`,
		owner,
	)
	require.NoError(t, err)

	require.NoError(t, repo.withQueueTx(
		ctx,
		func(ctx context.Context, q *db.Queries) error {
			require.NoError(t, advanceDeploymentQueue(ctx, q, next))
			ownerID, err := q.GetDeploymentSlot(ctx, next)
			require.NoError(t, err)
			require.Equal(t, owner, ownerID)
			advanced, err := advanceResolvedSlotTx(ctx, q, next, owner, nil)
			require.NoError(t, err)
			require.False(t, advanced)
			return nil
		},
	))

	_, err = repo.DB.ExecContext(
		ctx,
		`UPDATE remote_step_runs SET log_buffer_ciphertext=NULL WHERE deployment_id=?`,
		owner,
	)
	require.NoError(t, err)

	require.NoError(t, repo.withQueueTx(
		ctx,
		func(ctx context.Context, q *db.Queries) error {
			advanced, err := advanceResolvedSlotTx(ctx, q, next, owner, nil)
			require.NoError(t, err)
			require.True(t, advanced)
			return nil
		},
	))
}
