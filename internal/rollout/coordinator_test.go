package rollout_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/rollout"
	"durpdeploy/internal/runner"
	"github.com/stretchr/testify/require"
)

func coordinatorFixture(
	t testing.TB, names ...string,
) (*repository.Repository, repository.ReleaseRolloutRequest) {
	t.Helper()
	conn, err := migrate.Run(":memory:")
	require.NoError(t, err)
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = conn.Close() })
	repo := repository.New(conn)
	ctx := t.Context()

	user, err := repo.Queries.CreateUser(ctx, db.CreateUserParams{
		Email: "ops@example.com", PasswordHash: "hash",
		Name: "Ops", Role: "admin",
	})
	require.NoError(t, err)
	lc, err := repo.Queries.CreateLifecycle(ctx, db.CreateLifecycleParams{
		Name: "coord-lc",
	})
	require.NoError(t, err)
	for i, name := range names {
		env, err := repo.Queries.CreateEnvironment(
			ctx, db.CreateEnvironmentParams{Name: name},
		)
		require.NoError(t, err)
		_, err = repo.Queries.CreateLifecycleStage(
			ctx,
			db.CreateLifecycleStageParams{
				LifecycleID: lc.ID, EnvironmentID: env.ID, SortOrder: int64(i + 1),
			},
		)
		require.NoError(t, err)
	}
	proj, err := repo.Queries.CreateProject(
		ctx, db.CreateProjectParams{Name: "coord-proj"},
	)
	require.NoError(t, err)
	require.NoError(
		t,
		repo.Queries.SetProjectLifecycle(ctx, db.SetProjectLifecycleParams{
			LifecycleID: sql.NullInt64{Int64: lc.ID, Valid: true},
			ID:          proj.ID,
		}),
	)
	rel, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: proj.ID, Version: "1.0.0",
		StepsJson: `[{"name":"run","script_body":"echo ok","interpreter":"bash","execution_target":"local","container_image":"harbor.durp.info/dockerhub/library/bash:5.2"}]`,
	})
	require.NoError(t, err)

	return repo, repository.ReleaseRolloutRequest{
		ProjectID: proj.ID, ReleaseID: rel.ID,
		ActorUserID: user.ID, ActorEmail: user.Email,
	}
}

func createRollout(
	t testing.TB,
	repo *repository.Repository,
	req repository.ReleaseRolloutRequest,
) repository.ReleaseRolloutDetail {
	t.Helper()
	res, err := repo.CreateReleaseRollout(
		t.Context(),
		req,
		repository.IdempotencyRequest{},
		repository.TokenInvocation{},
	)
	require.NoError(t, err)
	return res.Detail
}

func succeed(t testing.TB, repo *repository.Repository, id int64) {
	t.Helper()
	now := sql.NullInt64{Int64: time.Now().Unix(), Valid: true}
	require.NoError(t, repo.WithDeploymentTx(t.Context(), id,
		func(ctx context.Context, q *db.Queries) error {
			return q.UpdateDeploymentStatus(
				ctx,
				db.UpdateDeploymentStatusParams{
					ID: id, Status: "succeeded", StartedAt: now, FinishedAt: now,
				},
			)
		}))
}

func seedHistory(b *testing.B) (*repository.Repository, db.ReleaseRollout) {
	repo, req := coordinatorFixture(b, "dev", "stage", "prod")
	req.RestartFromFirstStage = true
	for range 24 {
		detail := createRollout(b, repo, req)
		for _, stage := range detail.Stages {
			succeed(b, repo, stage.Stage.DeploymentID.Int64)
			_, err := repo.AdvanceReleaseRollout(b.Context(), detail.Rollout.ID)
			require.NoError(b, err)
		}
	}
	return repo, createRollout(b, repo, req).Rollout
}

func BenchmarkRollout(b *testing.B) {
	repo, active := seedHistory(b)
	ctx, pid := b.Context(), active.ProjectID
	coord := rollout.New(repo, runner.New(repo, runner.NewLogBroker()))
	b.Run("History25", func(b *testing.B) {
		for b.Loop() {
			rows, _, err := repo.ListRollouts(
				ctx, pid, 25, 0, repository.TokenInvocation{},
			)
			if err != nil || len(rows) != 25 || len(rows[0].Stages) != 3 {
				b.Fatal("invalid history", err)
			}
		}
	})
	b.Run("Detail", func(b *testing.B) {
		for b.Loop() {
			d, err := repo.GetReleaseRolloutDetail(ctx, pid, active.ID)
			if err != nil || len(d.Stages) != 3 {
				b.Fatal("invalid detail", err)
			}
		}
	})
	b.Run("Poll", func(b *testing.B) {
		for b.Loop() {
			coord.Step(ctx)
		}
	})
}

func startCoordinator(
	t *testing.T, repo *repository.Repository, rnr *runner.DeploymentRunner,
) *rollout.Coordinator {
	t.Helper()
	c := rollout.New(repo, rnr)
	c.SetPollInterval(25 * time.Millisecond)
	c.Start(t.Context())
	return c
}

func retryCancellation(
	t *testing.T,
	repo *repository.Repository,
	id int64,
	rnr *runner.DeploymentRunner,
) {
	t.Helper()
	// Simulate a crash after persisting the request and before cancelling.
	_, err := repo.DB.ExecContext(t.Context(),
		"UPDATE release_rollouts SET cancel_requested = 1 WHERE id = ?", id)
	require.NoError(t, err)
	t.Cleanup(startCoordinator(t, repo, rnr).Stop)
}

func TestRolloutCoordinator_RestartAndAdvancement(t *testing.T) {
	repo, req := coordinatorFixture(t, "dev", "prod")
	ctx := t.Context()
	created := createRollout(t, repo, req)
	// Finish the first stage while the coordinator is down.
	startCoordinator(t, repo, nil).Stop()
	succeed(t, repo, created.Stages[0].Stage.DeploymentID.Int64)
	defer startCoordinator(t, repo, nil).Stop()

	require.Eventually(t, func() bool {
		detail, err := repo.GetReleaseRolloutDetail(
			ctx, req.ProjectID, created.Rollout.ID,
		)
		if err != nil {
			return false
		}
		return detail.Stages[0].Stage.State == repository.RolloutStageSucceeded &&
			detail.Stages[1].Stage.State == repository.RolloutStageActive &&
			detail.Stages[1].DeploymentStatus == "pending"
	}, 3*time.Second, 25*time.Millisecond)

	// Complete stage 2 and verify wakeup drives rollout to succeeded.
	succeed(t, repo, created.Stages[1].Stage.DeploymentID.Int64)
	repo.NotifyRollout()

	require.Eventually(t, func() bool {
		detail, err := repo.GetReleaseRolloutDetail(
			ctx, req.ProjectID, created.Rollout.ID,
		)
		return err == nil &&
			detail.Rollout.State == repository.RolloutStateSucceeded
	}, 3*time.Second, 25*time.Millisecond)
}

func TestRolloutCoordinator_DurableCancellationRetry(t *testing.T) {
	repo, req := coordinatorFixture(t, "dev")
	ctx := t.Context()
	created := createRollout(t, repo, req)

	retryCancellation(t, repo, created.Rollout.ID, nil)

	require.Eventually(t, func() bool {
		detail, err := repo.GetReleaseRolloutDetail(
			ctx, req.ProjectID, created.Rollout.ID,
		)
		if err != nil {
			return false
		}
		return detail.Rollout.State == repository.RolloutStateCancelled &&
			detail.Stages[0].DeploymentStatus == "cancelled"
	}, 3*time.Second, 25*time.Millisecond)
}

func TestRolloutCoordinator_DurableCancellationRetryWithRunner(t *testing.T) {
	repo, req := coordinatorFixture(t, "dev")
	ctx := t.Context()
	rnr := runner.New(repo, runner.NewLogBroker())
	_, err := repo.Queries.CreateAgent(ctx, db.CreateAgentParams{
		ID: "coord-cancel-agent", Name: "Coord Cancel Agent",
	})
	require.NoError(t, err)
	_, err = repo.DB.ExecContext(
		ctx,
		`UPDATE agents SET status = 'active', certificate_pem = 'cert', certificate_fingerprint = ?, encrypted_identity = 'enc' WHERE id = 'coord-cancel-agent'`,
		repository.ReleaseStepsSnapshotSHA256("coord-cancel-agent"),
	)
	require.NoError(t, err)
	_, err = repo.DB.ExecContext(
		ctx,
		`INSERT INTO agent_pairings(agent_id,pairing_code_hash,agent_public_identity,agent_pin,state,expires_at,paired_at,server_public_identity,server_pin,encrypted_identity) VALUES('coord-cancel-agent',randomblob(32),'agent-pub',?,'paired',1,1,'server-pub',?,'enc')`,
		repository.ReleaseStepsSnapshotSHA256("agent-coord"),
		repository.ReleaseStepsSnapshotSHA256("server-coord"),
	)
	require.NoError(t, err)

	created := createRollout(t, repo, req)
	depID := created.Stages[0].Stage.DeploymentID.Int64
	now := time.Now().Unix()
	claimHash := []byte("coord-runner-cancel-hash-32byte!")
	_, err = repo.DB.ExecContext(
		ctx,
		`UPDATE deployments SET status = 'running', assigned_agent_id = 'coord-cancel-agent', started_at = ? WHERE id = ?`,
		now,
		depID,
	)
	require.NoError(t, err)
	_, err = repo.DB.ExecContext(
		ctx,
		`INSERT INTO remote_deployment_claims (
			deployment_id, agent_id, state, claim_token_hash, ciphertext,
			claim_expires_at, last_heartbeat_at, started_at, created_at, updated_at
		) VALUES (?, 'coord-cancel-agent', 'started', ?, 'cipher', ?, ?, ?, ?, ?)`,
		depID, claimHash, now+300, now, now, now, now,
	)
	require.NoError(t, err)
	retryCancellation(t, repo, created.Rollout.ID, rnr)

	require.Eventually(t, func() bool {
		var claimState string
		if err := repo.DB.QueryRowContext(
			ctx,
			`SELECT state FROM remote_deployment_claims WHERE deployment_id = ?`,
			depID,
		).Scan(&claimState); err != nil {
			return false
		}
		return claimState == "cancel_requested"
	}, 3*time.Second, 25*time.Millisecond)
}
