package repository_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/window"
	"github.com/stretchr/testify/require"
)

type rolloutDBFixture struct {
	repo     *repository.Repository
	admin    db.User
	deployer db.User
	second   db.User
	project  db.Project
	lc       db.Lifecycle
	envs     []db.Environment
	stages   []db.LifecycleStage
	release  db.Release
}

func newRolloutDBFixture(t *testing.T, backend string) rolloutDBFixture {
	t.Helper()
	var repo *repository.Repository
	if backend == "SQLite" {
		repo = newTestRepo(t)
	} else {
		repo = repository.New(repository.OpenRepositoryDatabase(t, backend))
	}
	box, err := secret.NewBox(make([]byte, 32))
	require.NoError(t, err)
	repo.SetSecretBox(box)

	ctx := t.Context()
	user := func(name, role string) db.User {
		t.Helper()
		u, err := repo.Queries.CreateUser(ctx, db.CreateUserParams{
			Email: name + "@rollout.test", PasswordHash: "hash", Name: name, Role: role,
		})
		require.NoError(t, err)
		return u
	}
	admin := user("admin", "admin")
	deployer := user("deployer", "deployer")
	second := user("second", "deployer")
	viewer := user("viewer", "viewer")

	lc, err := repo.Queries.CreateLifecycle(ctx, db.CreateLifecycleParams{
		Name: "3-Stage Rollout",
	})
	require.NoError(t, err)

	names := []string{"dev", "staging", "prod"}
	envs := make([]db.Environment, 0, len(names))
	stages := make([]db.LifecycleStage, 0, len(names))
	for i, name := range names {
		env, err := repo.Queries.CreateEnvironment(
			ctx, db.CreateEnvironmentParams{Name: name},
		)
		require.NoError(t, err)
		envs = append(envs, env)

		reqApproval := int64(0)
		if name == "prod" {
			reqApproval = 1
		}
		stage, err := repo.Queries.CreateLifecycleStage(
			ctx, db.CreateLifecycleStageParams{
				LifecycleID:      lc.ID,
				EnvironmentID:    env.ID,
				SortOrder:        int64(i + 1),
				RequiresApproval: reqApproval,
			},
		)
		require.NoError(t, err)
		stages = append(stages, stage)
	}

	project, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "rollout-app",
	})
	require.NoError(t, err)
	require.NoError(t, repo.Queries.SetProjectLifecycle(
		ctx, db.SetProjectLifecycleParams{
			LifecycleID: ni(lc.ID),
			ID:          project.ID,
		},
	))
	project, err = repo.Queries.GetProject(ctx, project.ID)
	require.NoError(t, err)

	for _, member := range []db.User{deployer, second, viewer} {
		require.NoError(t, repo.Queries.AddProjectMember(
			ctx, db.AddProjectMemberParams{
				ProjectID: project.ID, UserID: member.ID, Role: member.Role,
			},
		))
	}

	stepsJSON := `[{"name":"deploy","script_body":"echo ok","interpreter":"bash","execution_target":"local","container_image":"harbor.durp.info/dockerhub/library/bash:5.2"}]`
	release, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: project.ID, Version: "v1.0.0", StepsJson: stepsJSON,
	})
	require.NoError(t, err)

	f := rolloutDBFixture{
		repo: repo, admin: admin, deployer: deployer,
		second: second, project: project,
		lc: lc, envs: envs, stages: stages, release: release,
	}
	f.addVar(t, release.ID, "APP_COLOR", "blue", sql.NullInt64{})
	return f
}

func (f rolloutDBFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	_, err := f.repo.DB.ExecContext(t.Context(), query, args...)
	require.NoError(t, err)
}

func (f rolloutDBFixture) addVar(
	t *testing.T, releaseID int64, name, value string, env sql.NullInt64,
) {
	t.Helper()
	enc, err := f.repo.EncryptValue(ns(value))
	require.NoError(t, err)
	_, err = f.repo.Queries.CreateReleaseVariable(t.Context(),
		db.CreateReleaseVariableParams{
			ReleaseID: releaseID, Name: name, Value: enc, EnvironmentID: env,
		})
	require.NoError(t, err)
}

func (f rolloutDBFixture) newRelease(t *testing.T, version string) db.Release {
	t.Helper()
	rel, err := f.repo.Queries.CreateRelease(
		t.Context(),
		db.CreateReleaseParams{
			ProjectID: f.project.ID, Version: version, StepsJson: f.release.StepsJson,
		},
	)
	require.NoError(t, err)
	return rel
}

func (f rolloutDBFixture) deployment(t *testing.T, id int64) db.Deployment {
	t.Helper()
	d, err := f.repo.Queries.GetDeployment(t.Context(), id)
	require.NoError(t, err)
	return d
}

func (f rolloutDBFixture) deploy(
	t *testing.T, releaseID int64, stage int, status string,
) db.Deployment {
	t.Helper()
	res, err := f.repo.CreateDeployment(t.Context(), db.CreateDeploymentParams{
		ReleaseID: releaseID, EnvironmentID: f.envs[stage].ID, Status: status,
	})
	require.NoError(t, err)
	return res.Deployment
}

func (f rolloutDBFixture) ship(t *testing.T, releaseID int64, stage int) int64 {
	t.Helper()
	d := f.deploy(t, releaseID, stage, "pending")
	f.status(t, d.ID, "succeeded")
	return d.ID
}

func (f rolloutDBFixture) approve(t *testing.T, id int64) {
	t.Helper()
	approved, err := f.repo.ApproveDeploymentAsGlobalAdmin(
		t.Context(), db.CreateApprovalParams{
			DeploymentID: id, ApproverUserID: ni(f.admin.ID),
			RequiredApproverRole: "admin",
		})
	require.NoError(t, err)
	require.Equal(t, "pending", approved.Deployment.Status)
}

func (f rolloutDBFixture) status(t *testing.T, id int64, status string) {
	t.Helper()
	now := ni(time.Now().Unix())
	finished := now
	finished.Valid = status != "running"
	require.NoError(t, f.repo.WithDeploymentTx(t.Context(), id,
		func(ctx context.Context, q *db.Queries) error {
			return q.UpdateDeploymentStatus(
				ctx,
				db.UpdateDeploymentStatusParams{
					ID: id, Status: status, StartedAt: now, FinishedAt: finished,
				},
			)
		}))
}

func (f rolloutDBFixture) executeToken(
	t *testing.T, user db.User,
) repository.TokenInvocation {
	t.Helper()
	ctx := t.Context()
	expires := time.Now().Add(time.Hour).Unix()
	inv := repository.TokenInvocation{
		TokenID: "tok-" + user.Name, UserID: user.ID, Scope: repository.TokenScopeExecute,
	}
	require.NoError(t, f.repo.WithTx(ctx, func(q *db.Queries) error {
		_, err := repository.CreateTokenWithScope(
			ctx,
			q,
			db.CreateApiTokenParams{
				ID: inv.TokenID, Name: inv.TokenID, UserID: user.ID,
				TokenHash: "hash-" + user.Name, TokenPrefix: "dd_" + user.Name,
			},
			repository.TokenScope{
				Scope: inv.Scope, ProjectIDs: []int64{f.project.ID}, ExpiresAt: &expires,
				Execute: &repository.TokenExecutePolicy{
					Coverage: repository.ExecuteCoverageScoped, AllowProjects: true,
				},
			},
		)
		return err
	}))
	return inv
}

func (f rolloutDBFixture) request() repository.ReleaseRolloutRequest {
	return repository.ReleaseRolloutRequest{
		ProjectID: f.project.ID, ReleaseID: f.release.ID,
		ActorUserID: f.deployer.ID, ActorEmail: f.deployer.Email,
	}
}

func (f rolloutDBFixture) startRollout(
	t *testing.T, inv repository.TokenInvocation,
) repository.ReleaseRolloutDetail {
	t.Helper()
	return f.create(t, f.release.ID, false, inv)
}

func (f rolloutDBFixture) create(
	t *testing.T, id int64, restart bool, inv repository.TokenInvocation,
) repository.ReleaseRolloutDetail {
	t.Helper()
	req := f.request()
	req.ReleaseID, req.RestartFromFirstStage = id, restart
	res, err := f.repo.CreateReleaseRollout(
		t.Context(), req, repository.IdempotencyRequest{}, inv,
	)
	require.NoError(t, err)
	return res.Detail
}

func (f rolloutDBFixture) detail(
	t *testing.T, id int64,
) repository.ReleaseRolloutDetail {
	t.Helper()
	d, err := f.repo.GetReleaseRolloutDetail(t.Context(), f.project.ID, id)
	require.NoError(t, err)
	return d
}

func (f rolloutDBFixture) cancel(
	t *testing.T, id int64,
) repository.RolloutCancelResult {
	t.Helper()
	res, err := f.repo.CancelReleaseRollout(
		t.Context(), f.project.ID, id, repository.TokenInvocation{},
	)
	require.NoError(t, err)
	return res
}

func (f rolloutDBFixture) advance(
	t *testing.T, id int64,
) repository.RolloutAdvanceResult {
	t.Helper()
	res, err := f.repo.AdvanceReleaseRollout(t.Context(), id)
	require.NoError(t, err)
	return res
}

func TestReleaseRolloutAcrossDatabases(t *testing.T) {
	cases := []struct {
		name string
		run  func(*testing.T, string)
	}{
		{"AutoPromotion", testRolloutAutoPromotion},
		{"SerializedAndApproval", testRolloutSerializedAndApproval},
		{
			"IdempotencyAndSnapshotImmutability",
			testRolloutIdempotencyAndSnapshotImmutability,
		},
		{"SkipPriorAndRestart", testRolloutSkipPriorAndRestart},
		{"Redeploy", testRolloutRedeploy},
		{"FailureCancelAndCleanup", testRolloutFailureCancelAndCleanup},
		{
			"PauseResumeAuthRevocationAndExecuteToken",
			testRolloutPauseResumeAuthRevocationAndExecuteToken,
		},
		{"DeletionRules", testRolloutDeletionRules},
		{
			"RollbackActivationOrderAndNeverActivated",
			testRolloutRollbackActivationOrderAndNeverActivated,
		},
		{"RollbackAdmissionOrder", testRolloutRollbackAdmissionOrder},
		{
			"CancelQueueSlotAndHandoffIsolation",
			testRolloutCancelQueueSlotAndHandoffIsolation,
		},
	}
	for _, backend := range []string{"SQLite", "PostgreSQL", "SQLServer"} {
		t.Run(backend, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) { tc.run(t, backend) })
			}
		})
	}
}

func testRolloutAutoPromotion(t *testing.T, backend string) {
	f := newRolloutDBFixture(t, backend)
	ctx := t.Context()
	require.Zero(t, f.project.AutoPromote)
	f.exec(t, "UPDATE projects SET auto_promote = 1 WHERE id = ?", f.project.ID)
	f.exec(
		t,
		"UPDATE lifecycle_stages SET auto_deploy = 1, requires_approval = 1 WHERE id = ?",
		f.stages[0].ID,
	)
	first, triggered, err := f.repo.CreateAutoDeployment(
		ctx,
		f.project.ID,
		f.release.ID,
		"auto",
		repository.TokenInvocation{UserID: f.deployer.ID},
	)
	require.NoError(t, err)
	require.True(t, triggered)
	require.Equal(t, "pending_approval", first.Deployment.Status)
	active, err := f.repo.Queries.GetActiveReleasePromotion(ctx, f.release.ID)
	require.NoError(t, err)
	row := f.advance(t, active.RolloutID).Rollout
	require.Zero(t, row.ManualPromotion)
	require.Equal(t, "awaiting_approval", row.State)
	f.approve(t, first.Deployment.ID)
	f.status(t, first.Deployment.ID, "succeeded")
	next := f.advance(t, row.ID)
	require.NotNil(t, next.ActivatedDeployment)
	require.Equal(
		t, f.envs[1].ID, next.ActivatedDeployment.Deployment.EnvironmentID,
	)
	f.status(t, next.ActivatedDeployment.Deployment.ID, "failed")
	require.Equal(t, "failed", f.advance(t, row.ID).Rollout.State)
	stages, err := f.repo.Queries.ListReleaseRolloutStages(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", stages[2].State)
	require.False(t, stages[2].ActivatedAt.Valid)
}

func testRolloutSerializedAndApproval(t *testing.T, backend string) {
	f := newRolloutDBFixture(t, backend)
	ctx := t.Context()

	res := f.startRollout(t, repository.TokenInvocation{})
	checkHistory := func(env string) {
		t.Helper()
		rows, err := f.repo.Queries.ListReleaseRolloutsByProject(
			ctx, db.ListReleaseRolloutsByProjectParams{
				ProjectID: f.project.ID, PageLimit: 25,
			},
		)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.Equal(t, res.Rollout.ID, rows[0].ID)
		require.Equal(t, f.release.Version, rows[0].ReleaseVersion)
		require.Equal(t, env, rows[0].CurrentEnvironment)
	}
	checkHistory("dev")
	require.Equal(t, "running", res.Rollout.State)
	require.Len(t, res.Stages, 3)

	// Stage 1 is pending/active; stages 2 and 3 remain waiting_rollout and do
	// NOT appear in ListPendingDeployments.
	require.Equal(t, "active", res.Stages[0].Stage.State)
	require.Equal(t, "pending", res.Stages[0].DeploymentStatus)
	for _, stage := range res.Stages[1:] {
		require.Equal(t, "waiting", stage.Stage.State)
		require.Equal(t, "waiting_rollout", stage.DeploymentStatus)
	}

	pending, err := f.repo.Queries.ListPendingDeployments(ctx)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, res.Stages[0].Stage.DeploymentID.Int64, pending[0].ID)

	checkReady := func(want bool) {
		t.Helper()
		rows, err := f.repo.Queries.ListReadyReleaseRollouts(ctx)
		require.NoError(t, err)
		if want {
			require.Len(t, rows, 1)
			require.Equal(t, res.Rollout.ID, rows[0].ID)
		} else {
			require.Empty(t, rows)
		}
	}
	checkReady(false)
	// Repeated advance while stage 1 is still pending is a no-op.
	adv := f.advance(t, res.Rollout.ID)
	require.False(t, adv.Transitioned)

	// Complete stage 1 -> stage 2 activates.
	f.status(t, res.Stages[0].Stage.DeploymentID.Int64, "succeeded")
	checkReady(true)
	adv = f.advance(t, res.Rollout.ID)
	require.True(t, adv.Transitioned)
	require.NotNil(t, adv.ActivatedDeployment)
	require.Equal(
		t,
		res.Stages[1].Stage.DeploymentID.Int64,
		adv.ActivatedDeployment.Deployment.ID,
	)
	require.Equal(t, "pending", adv.ActivatedDeployment.Deployment.Status)

	// Complete stage 2 -> stage 3 enters awaiting_approval.
	f.status(t, res.Stages[1].Stage.DeploymentID.Int64, "succeeded")
	adv = f.advance(t, res.Rollout.ID)
	require.True(t, adv.Transitioned)
	require.Equal(t, "awaiting_approval", adv.Rollout.State)
	require.Equal(
		t, "pending_approval", adv.ActivatedDeployment.Deployment.Status,
	)

	checkReady(false)
	checkHistory("prod")
	// Resume cannot bypass pending approval.
	_, err = f.repo.ResumeReleaseRollout(
		ctx, f.project.ID, res.Rollout.ID, f.admin.ID,
		repository.TokenInvocation{},
	)
	require.ErrorIs(t, err, repository.ErrRolloutApprovalRequired)

	// Global admin approves stage 3 deployment -> rollout advances to running.
	stage3DepID := res.Stages[2].Stage.DeploymentID.Int64
	f.approve(t, stage3DepID)
	checkReady(true)

	adv = f.advance(t, res.Rollout.ID)
	require.Equal(t, "running", adv.Rollout.State)

	// Complete stage 3 -> rollout succeeds.
	f.status(t, stage3DepID, "succeeded")
	adv = f.advance(t, res.Rollout.ID)
	require.Equal(t, "succeeded", adv.Rollout.State)
	require.True(t, adv.Rollout.FinishedAt.Valid)
	checkHistory("")
}

func testRolloutIdempotencyAndSnapshotImmutability(
	t *testing.T, backend string,
) {
	f := newRolloutDBFixture(t, backend)
	ctx := t.Context()

	// Add an inherited lifecycle variable before rollout creation so all
	// scripted stages must capture the exact same inherited variable snapshot.
	encShared, err := f.repo.EncryptValue(ns("v1-shared"))
	require.NoError(t, err)
	lcVar, err := f.repo.Queries.CreateLifecycleVariable(
		ctx,
		db.CreateLifecycleVariableParams{
			LifecycleID: f.lc.ID,
			Name:        "SHARED_TAG",
			Value:       encShared,
			Secret:      0,
		},
	)
	require.NoError(t, err)

	idempReq, err := repository.NewIdempotencyRequest(
		f.deployer.ID, f.project.ID, "release_rollout", "key-1",
		map[string]any{"release_id": f.release.ID},
	)
	require.NoError(t, err)

	created, err := f.repo.CreateReleaseRollout(
		ctx, f.request(), idempReq, repository.TokenInvocation{},
	)
	require.NoError(t, err)
	res := created.Detail

	// Matching idempotency lookup replays saved response.
	replayed, err := f.repo.LookupIdempotency(ctx, idempReq)
	require.NoError(t, err)
	require.NotEmpty(t, replayed)

	// Conflicting body with same key fails with ErrIdempotencyConflict.
	conflictReq, err := repository.NewIdempotencyRequest(
		f.deployer.ID,
		f.project.ID,
		"release_rollout",
		"key-1",
		map[string]any{
			"release_id":               f.release.ID,
			"restart_from_first_stage": true,
		},
	)
	require.NoError(t, err)
	_, err = f.repo.LookupIdempotency(ctx, conflictReq)
	require.ErrorIs(t, err, repository.ErrIdempotencyConflict)

	// Mutate release variables and lifecycle stage approval AFTER rollout creation.
	// Stage 3 must still require approval and keep original variable value "blue".
	zero := int64(0)
	_, err = f.repo.UpdateLifecycleStage(
		ctx, f.lc.ID, f.stages[2].ID,
		repository.LifecycleStageUpdate{RequiresApproval: &zero},
	)
	require.NoError(t, err)
	require.NoError(
		t, f.repo.Queries.DeleteReleaseVariablesByRelease(ctx, f.release.ID),
	)
	f.addVar(t, f.release.ID, "APP_COLOR", "red-mutated", sql.NullInt64{})

	encMutatedLC, err := f.repo.EncryptValue(ns("v2-mutated"))
	require.NoError(t, err)
	_, err = f.repo.Queries.UpdateLifecycleVariable(
		ctx,
		db.UpdateLifecycleVariableParams{
			ID:          lcVar.ID,
			LifecycleID: f.lc.ID,
			Name:        "SHARED_TAG",
			Value:       encMutatedLC,
			Secret:      0,
		},
	)
	require.NoError(t, err)

	require.Len(t, res.Stages, 3)
	var snapshot []db.ReleaseVariable
	for i, view := range res.Stages {
		vars, err := f.repo.ListDeploymentVariables(
			ctx, view.Stage.DeploymentID.Int64,
		)
		require.NoError(t, err)
		if i == 0 {
			snapshot = vars
		}
		require.Equal(t, snapshot, vars)
	}
	varMap := map[string]string{}
	for _, v := range snapshot {
		varMap[v.Name] = v.Value.String
	}
	require.Equal(t, "blue", varMap["APP_COLOR"])
	require.Equal(t, "v1-shared", varMap["SHARED_TAG"])

	f.status(t, res.Stages[0].Stage.DeploymentID.Int64, "succeeded")
	f.advance(t, res.Rollout.ID)
	f.status(t, res.Stages[1].Stage.DeploymentID.Int64, "succeeded")
	adv := f.advance(t, res.Rollout.ID)
	// Frozen requires_approval=1 on stage 3 is preserved despite lifecycle edit!
	require.Equal(t, "awaiting_approval", adv.Rollout.State)
}

func testRolloutRedeploy(t *testing.T, backend string) {
	f := newRolloutDBFixture(t, backend)
	ctx, q := t.Context(), f.repo.Queries
	original, err := f.repo.EncryptValue(ns("true"))
	require.NoError(t, err)
	f.exec(
		t,
		`UPDATE environments SET verification_type = 'bash', verification_target = ?, verification_timeout_seconds = 10 WHERE id = ?`,
		original.String,
		f.envs[1].ID,
	)
	dev := f.ship(t, f.release.ID, 0)
	stage := f.ship(t, f.release.ID, 1)
	inv := repository.TokenInvocation{}
	d := f.startRollout(t, inv)
	row := d.Rollout
	require.Equal(t, "awaiting_approval", row.State)
	require.Equal(t, stage, d.Stages[1].Stage.SkippedPriorDeploymentID.Int64)
	old := d.Stages[2].Stage.DeploymentID.Int64

	// The new attempt must use the skipped deployment's frozen inputs.
	f.exec(
		t,
		`UPDATE environments SET verification_type = '', verification_target = '' WHERE id = ?`,
		f.envs[1].ID,
	)
	require.NoError(t, q.DeleteReleaseVariablesByRelease(ctx, f.release.ID))
	restart := func(revision int64) error {
		_, err := f.repo.RedeployReleaseRolloutStage(
			ctx,
			row.ProjectID,
			row.ID,
			f.second.ID,
			inv,
			revision,
			d.Stages[1].Stage.ID,
		)
		return err
	}
	coordinator := f.pinStageRead(t, backend, row.ID, "skipped")
	require.NoError(t, restart(row.Revision))
	require.ErrorIs(t, restart(row.Revision), repository.ErrRolloutConflict)
	require.Equal(t, "cancelled", f.deployment(t, old).Status)
	require.Equal(t, "succeeded", f.deployment(t, stage).Status)
	stages, err := q.ListReleaseRolloutStages(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, dev, stages[0].SkippedPriorDeploymentID.Int64)
	require.False(t, stages[1].SkippedPriorDeploymentID.Valid)
	for _, s := range stages[1:] {
		require.Equal(t, "waiting", s.State)
		require.False(t, s.FinishedAt.Valid || s.ActivatedAt.Valid)
		vars, err := f.repo.ListDeploymentVariables(ctx, s.DeploymentID.Int64)
		require.NoError(t, err)
		require.Len(t, vars, 1)
		require.Equal(t, "blue", vars[0].Value.String)
	}
	id := stages[1].DeploymentID.Int64
	check, err := q.GetDeploymentVerification(ctx, id)
	require.NoError(t, err)
	require.Equal(t, original.String, check.Target)
	require.Equal(t, "pending", check.Status)
	steps, err := q.ListDeploymentSteps(ctx, id)
	require.NoError(t, err)
	require.Len(t, steps, 2)
	checkLock := f.observeStageLock(t, backend)
	adv, err := coordinator.AdvanceReleaseRollout(ctx, row.ID)
	require.NoError(t, err)
	checkLock()
	require.Equal(t, f.second.ID, adv.Rollout.ActorUserID.Int64)
	require.Equal(t, id, adv.ActivatedDeployment.Deployment.ID)
	f.status(t, id, "succeeded")
	next := f.advance(t, row.ID)
	require.Equal(t, "awaiting_approval", next.Rollout.State)
	fresh := next.ActivatedDeployment.Deployment.ID
	require.NotEqual(t, old, fresh)

	// An approval can commit before the coordinator updates the rollout.
	f.approve(t, fresh)
	require.ErrorIs(
		t, restart(next.Rollout.Revision), repository.ErrRolloutConflict,
	)
	require.Equal(t, "pending", f.deployment(t, fresh).Status)
	after, err := q.ListReleaseRolloutStages(ctx, row.ID)
	require.NoError(t, err)
	require.Equal(t, stages[1].DeploymentID, after[1].DeploymentID)
	require.Equal(t, "succeeded", after[1].State)
}

func testRolloutSkipPriorAndRestart(t *testing.T, backend string) {
	f := newRolloutDBFixture(t, backend)
	ctx := t.Context()

	devID := f.ship(t, f.release.ID, 0)
	res := f.startRollout(t, repository.TokenInvocation{})
	require.Equal(t, "skipped", res.Stages[0].Stage.State)
	require.Equal(t, devID, res.Stages[0].Stage.SkippedPriorDeploymentID.Int64)
	require.Equal(t, "active", res.Stages[1].Stage.State)

	// Cancel rollout 1 and complete staging + prod manually so all 3 match.
	cancel1 := f.cancel(t, res.Rollout.ID)
	require.Nil(t, cancel1.ActiveDeployment)
	require.Equal(t, "cancelled", cancel1.Rollout.State)

	f.ship(t, f.release.ID, 1)
	f.ship(t, f.release.ID, 2)

	_, err := f.repo.CreateReleaseRollout(
		ctx, f.request(),
		repository.IdempotencyRequest{},
		repository.TokenInvocation{},
	)
	require.ErrorIs(t, err, repository.ErrRolloutNoRemainingStages)

	// With RestartFromFirstStage=true, rollout starts at stage 1.
	restarted := f.create(t, f.release.ID, true, repository.TokenInvocation{})
	require.Equal(t, "active", restarted.Stages[0].Stage.State)
	require.False(t, restarted.Stages[0].Stage.SkippedPriorDeploymentID.Valid)

	// Changing a release variable invalidates prior match even without restart flag.
	// CancelReleaseRollout immediately cancels prestart deployments transactionally.
	restartedCancel := f.cancel(t, restarted.Rollout.ID)
	require.Nil(t, restartedCancel.ActiveDeployment)
	require.Equal(t, "cancelled", restartedCancel.Rollout.State)

	f.addVar(t, f.release.ID, "NEW_INPUT", "changed", sql.NullInt64{})
	changed := f.startRollout(t, repository.TokenInvocation{})
	require.Equal(t, "active", changed.Stages[0].Stage.State)
	f.cancel(t, changed.Rollout.ID)

	rel := f.newRelease(t, "2.0.0-scope")
	dev := f.envs[0]
	setColors := func(global, local string) {
		t.Helper()
		f.addVar(t, rel.ID, "COLOR", global, sql.NullInt64{})
		f.addVar(t, rel.ID, "COLOR", local, ni(dev.ID))
	}
	runDev := func() int64 {
		t.Helper()
		d := f.create(t, rel.ID, false, repository.TokenInvocation{})
		stage := d.Stages[0].Stage
		require.Equal(t, "active", stage.State)
		require.False(t, stage.SkippedPriorDeploymentID.Valid)
		f.status(t, stage.DeploymentID.Int64, "succeeded")
		f.advance(t, d.Rollout.ID)
		f.cancel(t, d.Rollout.ID)
		return stage.DeploymentID.Int64
	}
	setColors("blue", "green")
	runDev()

	// Swapping scopes changes the effective value with the same set of colors.
	require.NoError(
		t, f.repo.Queries.DeleteReleaseVariablesByRelease(ctx, rel.ID),
	)
	setColors("green", "blue")
	runDev()

	// Renaming dev changes DURPDEPLOY_ENVIRONMENT_NAME.
	_, err = f.repo.Queries.UpdateEnvironment(ctx, db.UpdateEnvironmentParams{
		Name: "dev-renamed", Description: dev.Description,
		VerificationTarget: dev.VerificationTarget, ID: dev.ID,
	})
	require.NoError(t, err)
	renamed := runDev()

	// Legacy deployments with missing snapshots cannot prove a match.
	f.exec(
		t,
		"DELETE FROM deployment_variable_snapshots WHERE deployment_id = ?",
		renamed,
	)
	f.addVar(t, rel.ID, "LEGACY_CHANGED", "blue", sql.NullInt64{})
	legacy := runDev()
	f.exec(
		t,
		"DELETE FROM deployment_step_sources WHERE deployment_id = ?",
		legacy,
	)
	runDev()
}

func testRolloutFailureCancelAndCleanup(t *testing.T, backend string) {
	f := newRolloutDBFixture(t, backend)
	ctx := t.Context()

	// 1. Failed stage stops rollout and cancels waiting stages.
	res := f.startRollout(t, repository.TokenInvocation{})
	f.status(t, res.Stages[0].Stage.DeploymentID.Int64, "failed")
	adv := f.advance(t, res.Rollout.ID)
	require.Equal(t, "failed", adv.Rollout.State)

	detail := f.detail(t, res.Rollout.ID)
	require.Equal(t, "failed", detail.Stages[0].Stage.State)
	require.Len(t, detail.Stages, 3)
	for _, stage := range detail.Stages[1:] {
		require.Equal(t, "cancelled", stage.Stage.State)
		require.Equal(t, "cancelled", stage.DeploymentStatus)
	}

	// 2. Prestart cancellation cancels pending/queued deployment transactionally.
	prestartRes := f.startRollout(t, repository.TokenInvocation{})
	prestartCancel := f.cancel(t, prestartRes.Rollout.ID)
	require.Nil(t, prestartCancel.ActiveDeployment)
	require.Equal(t, "cancelled", prestartCancel.Rollout.State)
	prestartDep := f.deployment(
		t, prestartRes.Stages[0].Stage.DeploymentID.Int64,
	)
	require.Equal(t, "cancelled", prestartDep.Status)

	// 3. Cancellation waits for timestamp-only remote cleanup confirmation
	// while deployments.status remains cleanup_unconfirmed (Blockers #1/#2).
	res2 := f.startRollout(t, repository.TokenInvocation{})
	dep2ID := res2.Stages[0].Stage.DeploymentID.Int64
	f.status(t, dep2ID, "running")
	cancelRes := f.cancel(t, res2.Rollout.ID)
	require.NotNil(t, cancelRes.ActiveDeployment)
	require.Equal(t, int64(1), cancelRes.Rollout.CancelRequested)
	require.Equal(t, "running", cancelRes.Rollout.State)

	// Mark active stage cleanup_unconfirmed -> rollout must NOT finalize yet.
	f.status(t, dep2ID, "cleanup_unconfirmed")
	adv = f.advance(t, res2.Rollout.ID)
	require.Equal(t, "running", adv.Rollout.State)
	detailPending := f.detail(t, res2.Rollout.ID)
	require.True(t, detailPending.Stages[0].CleanupUnconfirmed)

	// Confirm cleanup via timestamp ONLY (status remains cleanup_unconfirmed,
	// matching production agent_poll.go) -> rollout MUST finalize to cancelled!
	f.exec(t, `UPDATE deployments SET cleanup_confirmed_at = ? WHERE id = ?`,
		time.Now().Unix(), dep2ID)
	adv = f.advance(t, res2.Rollout.ID)
	require.Equal(t, "cancelled", adv.Rollout.State)

	// 4. Remote cancel_unconfirmed / lost blocks cancellation finalization
	// even when deployments.status becomes failed until override is recorded.
	_, err := f.repo.Queries.CreateAgent(ctx, db.CreateAgentParams{
		ID: "rollout-cleanup-agent-" + backend, Name: "Cleanup Agent",
	})
	require.NoError(t, err)
	res3 := f.startRollout(t, repository.TokenInvocation{})
	dep3ID := res3.Stages[0].Stage.DeploymentID.Int64
	f.status(t, dep3ID, "running")
	nowTS := time.Now().Unix()
	claimHash := []byte("cancel-unconfirmed-hash-32bytes!")
	f.exec(t, `INSERT INTO remote_deployment_claims (
			deployment_id, agent_id, state, claim_token_hash, ciphertext,
			claim_expires_at, last_heartbeat_at, started_at, finished_at,
			cancel_requested_at, created_at, updated_at
		) VALUES (?, ?, 'cancel_unconfirmed', ?, 'cipher', ?, ?, ?, ?, ?, ?, ?)`,
		dep3ID,
		"rollout-cleanup-agent-"+backend,
		claimHash,
		nowTS, nowTS, nowTS, nowTS, nowTS, nowTS, nowTS)
	f.cancel(t, res3.Rollout.ID)
	f.status(t, dep3ID, "failed")
	adv = f.advance(t, res3.Rollout.ID)
	require.Equal(t, "running", adv.Rollout.State)
	detailCancelUnconf := f.detail(t, res3.Rollout.ID)
	require.True(t, detailCancelUnconf.Stages[0].CleanupUnconfirmed)

	// Override remote cleanup -> cancellation now finalizes cleanly.
	f.exec(
		t,
		`UPDATE remote_deployment_claims SET cleanup_overridden_at = ? WHERE deployment_id = ?`,
		time.Now().Unix(),
		dep3ID,
	)
	adv = f.advance(t, res3.Rollout.ID)
	require.Equal(t, "cancelled", adv.Rollout.State)

	// 5. Awaiting artifact approval gate is cancelled transactionally by
	// CancelReleaseRollout, and ApproveArtifact refuses resumption when a
	// rollout has cancel_requested=1 (Pass 2 Correctness #4).
	artPayload := "plan"
	artSHA := repository.ReleaseStepsSnapshotSHA256(artPayload)
	encChunk, err := f.repo.EncryptValue(ns(artPayload))
	require.NoError(t, err)
	awaitApproval := func(id int64) {
		t.Helper()
		f.exec(
			t,
			`UPDATE deployments SET status = 'awaiting_artifact_approval' WHERE id = ?`,
			id,
		)
		f.exec(t, `INSERT INTO artifact_gates (
			deployment_id, step_index, revision, status, artifact_path,
			artifact_sha256, bundle_sha256, bundle_size, review,
			created_at, expires_at
		) VALUES (?, 0, 1, 'awaiting', 'plan.out', ?, ?, ?, 'ok', ?, ?)`,
			id, artSHA, artSHA, len(artPayload), nowTS, nowTS+3600)
		f.exec(
			t,
			`INSERT INTO artifact_gate_chunks (deployment_id, step_index, chunk_index, ciphertext) VALUES (?, 0, 0, ?)`,
			id,
			encChunk.String,
		)
		f.exec(
			t,
			`INSERT INTO artifact_gate_runs (deployment_id, next_step) VALUES (?, 1)`,
			id,
		)

	}
	artRes := f.startRollout(t, repository.TokenInvocation{})
	artDepID := artRes.Stages[0].Stage.DeploymentID.Int64
	awaitApproval(artDepID)
	artCancel := f.cancel(t, artRes.Rollout.ID)
	require.Nil(t, artCancel.ActiveDeployment)
	require.Equal(t, "cancelled", artCancel.Rollout.State)
	artDepAfter := f.deployment(t, artDepID)
	require.Equal(t, "cancelled", artDepAfter.Status)
	artGateAfter, err := f.repo.Queries.GetArtifactGate(
		ctx, db.GetArtifactGateParams{DeploymentID: artDepID, StepIndex: 0},
	)
	require.NoError(t, err)
	require.Equal(t, "cancelled", artGateAfter.Status)

	// Committed cancel_requested=1 on a rollout MUST block ApproveArtifact even
	// if deployment is still awaiting_artifact_approval!
	artRes2 := f.startRollout(t, repository.TokenInvocation{})
	artDep2ID := artRes2.Stages[0].Stage.DeploymentID.Int64
	awaitApproval(artDep2ID)
	f.exec(t, `UPDATE release_rollouts SET cancel_requested = 1 WHERE id = ?`,
		artRes2.Rollout.ID)
	require.ErrorIs(
		t,
		f.repo.ApproveArtifact(ctx, artDep2ID, 0, 1, f.admin.ID, artSHA),
		repository.ErrArtifactGate,
	)
	// The failed resume must roll back the gate decision in the same transaction.
	gate, err := f.repo.Queries.GetArtifactGate(
		ctx, db.GetArtifactGateParams{DeploymentID: artDep2ID},
	)
	require.NoError(t, err)
	require.Equal(t, "awaiting", gate.Status)
	dep, found, err := f.repo.RolloutActiveCancellationTarget(
		ctx, artRes2.Rollout.ID,
	)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, artDep2ID, dep.ID)
	require.Equal(t, "awaiting_artifact_approval", dep.Status)
	advArt2 := f.advance(t, artRes2.Rollout.ID)
	require.Equal(t, "cancelled", advArt2.Rollout.State)

	// Verify async rollout audit events were emitted (Security #2).
	var auditActions []string
	rows, err := f.repo.DB.QueryContext(
		ctx,
		`SELECT action FROM audit_log WHERE entity_type = 'release_rollout' AND entity_id IN (?, ?)`,
		res.Rollout.ID,
		res3.Rollout.ID,
	)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var a string
		require.NoError(t, rows.Scan(&a))
		auditActions = append(auditActions, a)
	}
	require.NoError(t, rows.Err())
	require.Contains(t, auditActions, "fail_release_rollout")
	require.Contains(t, auditActions, "cancel_release_rollout_completed")
}

func testRolloutPauseResumeAuthRevocationAndExecuteToken(
	t *testing.T, backend string,
) {
	f := newRolloutDBFixture(t, backend)
	ctx := t.Context()

	execInv := f.executeToken(t, f.deployer)
	otherInv := f.executeToken(t, f.second)
	res := f.startRollout(t, execInv)

	// Another execute token cannot pause someone else's rollout.
	_, err := f.repo.PauseReleaseRollout(
		ctx, f.project.ID, res.Rollout.ID, f.second.ID, otherInv,
	)
	require.ErrorIs(t, err, repository.ErrTokenExecutionDenied)

	// Owner execute token requests pause while stage 1 is running -> completes
	// stage 1 and pauses before stage 2!
	pausedReq, err := f.repo.PauseReleaseRollout(
		ctx, f.project.ID, res.Rollout.ID, f.deployer.ID, execInv,
	)
	require.NoError(t, err)
	require.Equal(t, int64(1), pausedReq.PauseRequested)

	f.status(t, res.Stages[0].Stage.DeploymentID.Int64, "succeeded")
	adv := f.advance(t, res.Rollout.ID)
	require.Equal(t, "paused", adv.Rollout.State)

	// Revoke the execute token -> resuming with it fails; resuming directly
	// would also fail authorization check if token were still attached.
	require.NoError(t, f.repo.Queries.RevokeApiToken(ctx, execInv.TokenID))
	_, err = f.repo.ResumeReleaseRollout(
		ctx, f.project.ID, res.Rollout.ID, f.deployer.ID, execInv,
	)
	require.ErrorIs(t, err, repository.ErrTokenExecutionDenied)

	// Another authorized operator (browser / no token) resumes and assumes actor responsibility!
	resumed, err := f.repo.ResumeReleaseRollout(
		ctx, f.project.ID, res.Rollout.ID, f.second.ID,
		repository.TokenInvocation{},
	)
	require.NoError(t, err)
	require.Equal(t, "running", resumed.State)
	require.Equal(t, f.second.ID, resumed.ActorUserID.Int64)
	require.False(t, resumed.InvokingTokenID.Valid)

	// Now demote f.second to viewer BEFORE stage 2 activates -> coordinator must
	// pause safely with auth-revoked reason!
	require.NoError(t, f.repo.Queries.AddProjectMember(
		ctx, db.AddProjectMemberParams{
			Role: "viewer", ProjectID: f.project.ID, UserID: f.second.ID,
		},
	))
	adv = f.advance(t, res.Rollout.ID)
	require.Equal(t, "paused", adv.Rollout.State)
	require.True(t, adv.Rollout.PauseReason.Valid)
	require.Contains(
		t, adv.Rollout.PauseReason.String, "no longer has permission",
	)

	// Admin resumes and advances stage 2!
	// Verify stage 2 deployment no longer carries the original execute token
	// (Blocker #8: operator handoff transfers deployment token ownership).
	stage1Dep := f.deployment(t, res.Stages[0].Stage.DeploymentID.Int64)
	require.True(t, stage1Dep.InvokingTokenID.Valid)
	require.Equal(t, execInv.TokenID, stage1Dep.InvokingTokenID.String)

	stage2Before := f.deployment(t, res.Stages[1].Stage.DeploymentID.Int64)
	require.False(t, stage2Before.InvokingTokenID.Valid)

	_, err = f.repo.ResumeReleaseRollout(
		ctx, f.project.ID, res.Rollout.ID, f.admin.ID,
		repository.TokenInvocation{},
	)
	require.NoError(t, err)
	adv = f.advance(t, res.Rollout.ID)
	require.NotNil(t, adv.ActivatedDeployment)
	require.Equal(
		t,
		res.Stages[1].Stage.DeploymentID.Int64,
		adv.ActivatedDeployment.Deployment.ID,
	)
	stage2After := f.deployment(t, res.Stages[1].Stage.DeploymentID.Int64)
	require.False(t, stage2After.InvokingTokenID.Valid)

	// Verify async rollout audit trail for pause, actor change, auth revocation,
	// and stage activation (Security #2).
	var actions []string
	rows, err := f.repo.DB.QueryContext(
		ctx,
		`SELECT action FROM audit_log WHERE entity_type = 'release_rollout' AND entity_id = ?`,
		res.Rollout.ID,
	)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var a string
		require.NoError(t, rows.Scan(&a))
		actions = append(actions, a)
	}
	require.NoError(t, rows.Err())
	require.Contains(t, actions, "pause_release_rollout_completed")
	require.Contains(t, actions, "change_release_rollout_actor")
	require.Contains(t, actions, "pause_release_rollout_auth_revoked")
	require.Contains(t, actions, "activate_release_rollout_stage")
}

func testRolloutDeletionRules(t *testing.T, backend string) {
	f := newRolloutDBFixture(t, backend)
	ctx := t.Context()
	checkInUse := func() {
		t.Helper()
		err := f.repo.DeleteLifecycle(ctx, f.lc.ID)
		require.ErrorIs(t, err, repository.ErrLifecycleInUse)
	}
	setLifecycle := func(id sql.NullInt64) {
		t.Helper()
		require.NoError(t, f.repo.Queries.SetProjectLifecycle(
			ctx,
			db.SetProjectLifecycleParams{ID: f.project.ID, LifecycleID: id},
		))
	}

	res := f.startRollout(t, repository.TokenInvocation{})

	// Active rollout blocks deleting release, environment, lifecycle, and project.
	require.ErrorIs(
		t,
		f.repo.DeleteRelease(ctx, f.project.ID, f.release.ID),
		repository.ErrReleaseHasActiveDeployment,
	)
	require.ErrorIs(
		t,
		f.repo.DeleteEnvironment(ctx, f.envs[0].ID),
		repository.ErrEnvironmentHasActiveDeployment,
	)
	checkInUse()
	require.ErrorIs(
		t,
		f.repo.DeleteProject(ctx, f.project.ID),
		repository.ErrProjectHasActiveRunbook,
	)

	// Cancel and finish the rollout (prestart cancelled transactionally).
	cancelRes := f.cancel(t, res.Rollout.ID)
	require.Nil(t, cancelRes.ActiveDeployment)
	require.Equal(t, "cancelled", cancelRes.Rollout.State)

	// Non-cancelled rollout with cleanup_unconfirmed MUST continue blocking
	// DeleteLifecycle even after clearing projects.lifecycle_id (Blocker #9 / Security #1).
	unconfRes := f.startRollout(t, repository.TokenInvocation{})
	unconfDepID := unconfRes.Stages[0].Stage.DeploymentID.Int64
	f.status(t, unconfDepID, "cleanup_unconfirmed")
	advUnconf := f.advance(t, unconfRes.Rollout.ID)
	require.Equal(t, "failed", advUnconf.Rollout.State)

	// Unassign lifecycle from project; DeleteLifecycle must STILL reject while
	// cleanup is unconfirmed!
	setLifecycle(sql.NullInt64{})
	checkInUse()

	// Confirm cleanup -> lifecycle is now free to delete!
	f.exec(t, `UPDATE deployments SET cleanup_confirmed_at = ? WHERE id = ?`,
		time.Now().Unix(), unconfDepID)

	// Skipped-prior deployment with unresolved remote cleanup MUST NOT be
	// skipped, and a terminal rollout referencing an unresolved deployment via
	// skipped_prior_deployment_id MUST STILL block DeleteLifecycle (Pass 2 Security #1).
	setLifecycle(ni(f.lc.ID))
	_, err := f.repo.Queries.CreateAgent(ctx, db.CreateAgentParams{
		ID: "rollout-skip-cleanup-agent-" + backend, Name: "Skip Cleanup Agent",
	})
	require.NoError(t, err)
	priorID := f.ship(t, f.release.ID, 0)
	nowSkip := time.Now().Unix()
	skipHash := []byte("skip-lost-claim-hash-32bytes!!!!")
	f.exec(t, `INSERT INTO remote_deployment_claims (
			deployment_id, agent_id, state, claim_token_hash, ciphertext,
			claim_expires_at, last_heartbeat_at, started_at, finished_at,
			created_at, updated_at
		) VALUES (?, ?, 'lost', ?, 'cipher', ?, ?, ?, ?, ?, ?)`,
		priorID, "rollout-skip-cleanup-agent-"+backend,
		skipHash, nowSkip, nowSkip, nowSkip, nowSkip, nowSkip, nowSkip)

	// Prior succeeded deployment has unresolved 'lost' claim -> MUST NOT skip stage 1!
	noSkipRes := f.startRollout(t, repository.TokenInvocation{})
	require.Equal(t, "active", noSkipRes.Stages[0].Stage.State)
	require.False(t, noSkipRes.Stages[0].Stage.SkippedPriorDeploymentID.Valid)
	f.cancel(t, noSkipRes.Rollout.ID)

	// Attach unresolved deployment via skipped_prior_deployment_id on a terminal
	// rollout -> DeleteLifecycle MUST stay blocked even after unassigning project!
	f.exec(
		t,
		`UPDATE release_rollout_stages SET skipped_prior_deployment_id = ? WHERE id = ?`,
		priorID,
		noSkipRes.Stages[0].Stage.ID,
	)
	setLifecycle(sql.NullInt64{})
	checkInUse()
	// Override the remote claim -> lifecycle guard releases cleanly.
	f.exec(
		t,
		`UPDATE remote_deployment_claims SET cleanup_overridden_at = ? WHERE deployment_id = ?`,
		nowSkip,
		priorID,
	)

	// Reassign lifecycle to verify active project still blocks DeleteLifecycle.
	setLifecycle(ni(f.lc.ID))
	checkInUse()

	// Completed rollout history does NOT block deleting unused release/project/lifecycle/environment!
	require.NoError(t, f.repo.DeleteRelease(ctx, f.project.ID, f.release.ID))
	require.NoError(t, f.repo.DeleteProject(ctx, f.project.ID))
	require.NoError(t, f.repo.DeleteLifecycle(ctx, f.lc.ID))
	for _, env := range f.envs {
		require.NoError(t, f.repo.DeleteEnvironment(ctx, env.ID))
	}
}

func testRolloutRollbackActivationOrderAndNeverActivated(
	t *testing.T, backend string,
) {
	f := newRolloutDBFixture(t, backend)
	ctx := t.Context()

	// B reserves a production row before C ships. B enters production last.
	relB := f.newRelease(t, "2.0.0-b")
	relC := f.newRelease(t, "3.0.0-c")
	resB := f.create(t, relB.ID, false, repository.TokenInvocation{})
	bProdID := resB.Stages[2].Stage.DeploymentID.Int64

	for i := range f.envs {
		f.ship(t, relC.ID, i)
	}
	cProd, err := f.repo.Queries.GetLatestProjectEnvironmentDeployment(
		ctx,
		db.GetLatestProjectEnvironmentDeploymentParams{
			ProjectID:     f.project.ID,
			EnvironmentID: f.envs[2].ID,
		},
	)
	require.NoError(t, err)
	require.Equal(t, relC.ID, cProd.ReleaseID)
	require.Greater(t, cProd.ID, bProdID)

	for _, stage := range resB.Stages[:2] {
		f.status(t, stage.Stage.DeploymentID.Int64, "succeeded")
		f.advance(t, resB.Rollout.ID)
	}
	f.approve(t, bProdID)
	f.status(t, bProdID, "succeeded")
	f.advance(t, resB.Rollout.ID)

	// B_prod activated AFTER C_prod, so B_prod is latest and rolls back to C!
	previewB, err := f.repo.PreviewRollback(ctx, bProdID)
	require.NoError(t, err)
	require.Equal(t, cProd.ID, previewB.TargetDeploymentID)
	require.Equal(t, relC.ID, previewB.TargetReleaseID)
	availability, err := f.repo.ReleaseAvailability(
		ctx, []db.Project{f.project},
	)
	require.NoError(t, err)
	current := map[int64]int64{}
	for _, env := range availability[f.project.ID].Environments {
		require.NotNil(t, env.CurrentRelease)
		if env.EnvironmentID == f.envs[2].ID {
			require.NotNil(t, env.LastDeployment)
			require.Equal(t, bProdID, env.LastDeployment.DeploymentID)
		}
		current[env.EnvironmentID] = env.CurrentRelease.ID
	}
	require.Equal(t, relC.ID, current[f.envs[0].ID])
	require.Equal(t, relB.ID, current[f.envs[2].ID])
	updates, err := f.repo.Queries.ListProjectCatalog(
		ctx,
		db.ListProjectCatalogParams{
			IsAdmin: 1, GroupFilter: -1, SortOrder: "name", Search: "%",
			UpdatesAvailable: 1, PageLimit: 10,
		},
	)
	require.NoError(t, err)
	require.Len(t, updates, 1)
	require.Equal(t, f.project.ID, updates[0].Project.ID)

	// C_prod is now stale -> PreviewRollback(C_prod) MUST fail with conflict!
	_, err = f.repo.PreviewRollback(ctx, cProd.ID)
	require.ErrorIs(t, err, repository.ErrRollbackConflict)

	// Sequence B: Start Rollout D (pre-creating dormant D_prod) and cancel D
	// while still in dev (never activated in prod) -> D_prod MUST NOT displace
	// B_prod as the latest prod deployment!
	relD := f.newRelease(t, "4.0.0-d")
	resD := f.create(t, relD.ID, false, repository.TokenInvocation{})
	f.cancel(t, resD.Rollout.ID)

	previewBAfterCancel, err := f.repo.PreviewRollback(ctx, bProdID)
	require.NoError(t, err)
	require.Equal(t, cProd.ID, previewBAfterCancel.TargetDeploymentID)
}

func testRolloutRollbackAdmissionOrder(t *testing.T, backend string) {
	f := newRolloutDBFixture(t, backend)
	ctx := t.Context()
	succeed := func(id int64) {
		t.Helper()
		owner, err := f.repo.Queries.GetDeploymentSlot(ctx, id)
		require.NoError(t, err)
		require.Equal(t, id, owner)
		f.status(t, id, "succeeded")
	}
	checkRollback := func(t *testing.T, source, target int64) {
		t.Helper()
		preview, err := f.repo.PreviewRollback(ctx, source)
		require.NoError(t, err)
		require.Equal(t, source, preview.SourceDeploymentID)
		require.Equal(t, target, preview.TargetDeploymentID)
		_, err = f.repo.PreviewRollback(ctx, target)
		require.ErrorIs(t, err, repository.ErrRollbackConflict)
	}

	// A holds staging. B reserves its row before C queues, but joins
	// the queue after C. FIFO uses creation order, so B runs first.
	a := f.deploy(t, f.release.ID, 1, "pending")
	b := f.startRollout(t, repository.TokenInvocation{})
	c := f.newRelease(t, "v2")
	succeed(b.Stages[0].Stage.DeploymentID.Int64)
	succeed(f.deploy(t, c.ID, 0, "pending").ID)
	cStage := f.deploy(t, c.ID, 1, "pending")
	require.Equal(t, "queued", cStage.Status)
	advance := f.advance(t, b.Rollout.ID)
	require.NotNil(t, advance.ActivatedDeployment)
	require.Equal(t, "queued", advance.ActivatedDeployment.Deployment.Status)
	bStage := b.Stages[1].Stage.DeploymentID.Int64
	history, total, err := f.repo.ListRollouts(
		ctx, f.project.ID, 0, 0, repository.TokenInvocation{},
	)
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	require.Len(t, history, 1)
	require.Equal(t, "queued", history[0].Stages[1].DeploymentStatus)
	require.Equal(t, int64(1), history[0].Stages[1].QueuePosition)
	succeed(a.ID)
	succeed(bStage)
	succeed(cStage.ID)
	t.Run("FIFO", func(t *testing.T) { checkRollback(t, cStage.ID, bStage) })

	// B waits for production approval. Approve and finish C first.
	advance = f.advance(t, b.Rollout.ID)
	require.Equal(t, "awaiting_approval", advance.Rollout.State)
	bProd := b.Stages[2].Stage.DeploymentID.Int64
	cProd := f.deploy(t, c.ID, 2, "pending_approval")
	f.approve(t, cProd.ID)
	succeed(cProd.ID)
	f.approve(t, bProd)
	succeed(bProd)
	t.Run("Approval", func(t *testing.T) { checkRollback(t, bProd, cProd.ID) })
}

// Commit the handoff after the first ownership check, while detail is
// loading its stage list from the real database.
type handoffDuringStageRead struct {
	db.DBTX
	handoff func()
}

func (h handoffDuringStageRead) QueryContext(
	ctx context.Context, query string, args ...any,
) (*sql.Rows, error) {
	if strings.HasPrefix(query, "-- name: ListRolloutStageDetails ") {
		h.handoff()
	}
	return h.DBTX.QueryContext(ctx, query, args...)
}

// Pin the initial read before a concurrent advance or redeploy commits.
// The subsequent write transaction sees the new stage states.
func (f rolloutDBFixture) pinStageRead(
	t *testing.T, backend string, id int64, state string,
) *repository.Repository {
	t.Helper()
	if backend != "SQLite" {
		return f.repo
	}
	tx, err := f.repo.DB.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	reader := *f.repo
	reader.Queries = db.New(tx)
	stages, err := reader.Queries.ListReleaseRolloutStages(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, state, stages[1].State)
	return &reader
}

func (f rolloutDBFixture) observeStageLock(
	t *testing.T,
	backend string,
) func() {
	t.Helper()
	if backend != "SQLite" {
		return func() {}
	}
	// SQLite's database-wide writer lock would hide a missing queue lock.
	f.exec(t, `CREATE TABLE observed_locks (id INTEGER);
		CREATE TRIGGER observe_locks AFTER UPDATE OF description ON environments
		BEGIN INSERT INTO observed_locks VALUES (NEW.id); END;`)
	return func() {
		t.Helper()
		var count int
		require.NoError(t, f.repo.DB.QueryRowContext(t.Context(),
			"SELECT COUNT(*) FROM observed_locks WHERE id = ?", f.envs[1].ID,
		).Scan(&count))
		require.Equal(t, 1, count)
	}
}

func testRolloutCancelQueueSlotAndHandoffIsolation(
	t *testing.T, backend string,
) {
	f := newRolloutDBFixture(t, backend)
	ctx := t.Context()

	execInv := f.executeToken(t, f.deployer)
	res := f.startRollout(t, execInv)

	canceller := f.pinStageRead(t, backend, res.Rollout.ID, "waiting")

	// Advance dev -> staging (stage B becomes pending and holds staging slot).
	f.status(t, res.Stages[0].Stage.DeploymentID.Int64, "succeeded")
	adv := f.advance(t, res.Rollout.ID)
	require.NotNil(t, adv.ActivatedDeployment)
	require.Equal(t, "pending", adv.ActivatedDeployment.Deployment.Status)

	// Queue a standalone deployment behind stage B in staging.
	behind := f.deploy(t, f.release.ID, 1, "pending")
	require.Equal(t, "queued", behind.Status)

	checkLock := f.observeStageLock(t, backend)
	cancelRes, err := canceller.CancelReleaseRollout(
		ctx, f.project.ID, res.Rollout.ID, execInv,
	)
	require.NoError(t, err)
	require.Equal(t, "cancelled", cancelRes.Rollout.State)

	checkLock()
	behindAfter := f.deployment(t, behind.ID)
	require.Equal(t, "pending", behindAfter.Status)
	f.status(t, behindAfter.ID, "succeeded")

	// Use a fresh rollout for each interleaving. The cancelled rollout
	// remains in this token's history after each handoff.
	for _, view := range []string{"detail", "list", "operator"} {
		t.Run(view, func(t *testing.T) {
			res2 := f.create(t, f.release.ID, true, execInv)
			_, err := f.repo.PauseReleaseRollout(
				ctx, f.project.ID, res2.Rollout.ID, f.deployer.ID, execInv,
			)
			require.NoError(t, err)
			f.status(t, res2.Stages[0].Stage.DeploymentID.Int64, "succeeded")
			f.advance(t, res2.Rollout.ID)

			// Owned before handoff -> succeeds.
			detailBefore, err := f.repo.GetReleaseRolloutDetailForInvocation(
				ctx, f.project.ID, res2.Rollout.ID, execInv,
			)
			require.NoError(t, err)
			require.Equal(t, f.deployer.Email, detailBefore.ActorEmail)

			reader := *f.repo
			reader.Queries = db.New(
				handoffDuringStageRead{DBTX: f.repo.DB, handoff: func() {
					_, err := f.repo.ResumeReleaseRollout(
						ctx, f.project.ID, res2.Rollout.ID, f.admin.ID,
						repository.TokenInvocation{},
					)
					require.NoError(t, err)
				}},
			)
			switch view {
			case "operator":
				d, err := reader.GetReleaseRolloutDetail(
					ctx, f.project.ID, res2.Rollout.ID,
				)
				require.NoError(t, err)
				require.Equal(t, f.deployer.ID, d.Rollout.ActorUserID.Int64)
				require.Equal(t, f.deployer.Email, d.ActorEmail)
			case "list":
				items, total, err := reader.ListRollouts(
					ctx, f.project.ID, 1, 0, execInv,
				)
				require.NoError(t, err)
				require.Empty(t, items)
				require.Equal(t, int64(1), total)
			default:
				_, err = reader.GetReleaseRolloutDetailForInvocation(
					ctx, f.project.ID, res2.Rollout.ID, execInv,
				)
				require.ErrorIs(t, err, repository.ErrRolloutNotFound)
			}
			_, err = f.repo.GetReleaseRolloutDetailForInvocation(
				ctx, f.project.ID, res2.Rollout.ID, execInv,
			)
			require.ErrorIs(t, err, repository.ErrRolloutNotFound)
			f.cancel(t, res2.Rollout.ID)
		})
	}
}

func TestReleaseRolloutCancelRollsBackOnVerificationFailure(t *testing.T) {
	f := newRolloutDBFixture(t, "SQLite")
	ctx := t.Context()

	// Enable verification on dev so deployment_verifications has a row.
	encTarget, err := f.repo.EncryptValue(ns("true"))
	require.NoError(t, err)
	f.exec(
		t,
		`UPDATE environments SET verification_type = 'bash', verification_target = ?, verification_timeout_seconds = 10 WHERE id = ?`,
		encTarget.String,
		f.envs[0].ID,
	)

	res := f.startRollout(t, repository.TokenInvocation{})
	stage1DepID := res.Stages[0].Stage.DeploymentID.Int64

	// Inject a DB error during FinishDeploymentVerification inside cancellation.
	f.exec(
		t,
		`CREATE TRIGGER fail_rollout_cancel_verif BEFORE UPDATE ON deployment_verifications
		 BEGIN SELECT RAISE(ABORT, 'injected verification update failure'); END;`,
	)

	// CancelReleaseRollout MUST propagate the DB error and roll back completely
	// instead of committing a cancelled deployment status without releasing its slot.
	_, err = f.repo.CancelReleaseRollout(
		ctx, f.project.ID, res.Rollout.ID, repository.TokenInvocation{},
	)
	require.Error(t, err)
	depAfterCancel := f.deployment(t, stage1DepID)
	require.Equal(t, "pending", depAfterCancel.Status)

	// Same rollback guarantee in AdvanceReleaseRollout when cancel_requested=1.
	f.exec(t, `UPDATE release_rollouts SET cancel_requested = 1 WHERE id = ?`,
		res.Rollout.ID)
	_, err = f.repo.AdvanceReleaseRollout(ctx, res.Rollout.ID)
	require.Error(t, err)
	depAfterAdvance := f.deployment(t, stage1DepID)
	require.Equal(t, "pending", depAfterAdvance.Status)
}

func TestReleaseRolloutAdmissionIsAtomic(t *testing.T) {
	f := newRolloutDBFixture(t, "SQLite")
	ctx := t.Context()
	detail := f.startRollout(t, repository.TokenInvocation{})
	id := detail.Rollout.ID
	first := detail.Stages[0].Stage.DeploymentID.Int64
	next := detail.Stages[1].Stage.DeploymentID.Int64
	f.status(t, first, "succeeded")
	// Lose one write at each point in the transition. A retry must see the
	// original stage, with no slot or activation order left behind.
	for _, tc := range []struct{ name, trigger string }{
		{"activate", "UPDATE OF status ON deployments WHEN NEW.status = 'queued'"},
		{"admit", "UPDATE OF status ON deployments WHEN NEW.status = 'pending'"},
		{"finish", "UPDATE ON release_rollout_stages WHEN NEW.state = 'succeeded'"},
		{"link", "UPDATE ON release_rollout_stages WHEN NEW.state = 'active'"},
		{"revision", "UPDATE OF revision ON release_rollouts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.exec(t, "CREATE TRIGGER lose_write BEFORE "+tc.trigger+
				" BEGIN SELECT RAISE(IGNORE); END")
			t.Cleanup(func() {
				_, err := f.repo.DB.ExecContext(ctx, "DROP TRIGGER lose_write")
				require.NoError(t, err)
			})
			_, err := f.repo.AdvanceReleaseRollout(ctx, id)
			require.Error(t, err)
			row := f.detail(t, id)
			require.Equal(t, detail.Rollout.Revision, row.Rollout.Revision)
			require.Equal(t, "active", row.Stages[0].Stage.State)
			require.Equal(t, "waiting", row.Stages[1].Stage.State)
			dep := f.deployment(t, next)
			require.Equal(t, "waiting_rollout", dep.Status)
			require.Negative(t, dep.ActivatedSeq)
			_, err = f.repo.Queries.GetDeploymentSlot(ctx, next)
			require.ErrorIs(t, err, sql.ErrNoRows)
		})
	}
	res := f.advance(t, id)
	require.NotNil(t, res.ActivatedDeployment)
	require.Equal(t, next, res.ActivatedDeployment.Deployment.ID)
	require.Positive(t, res.ActivatedDeployment.Deployment.ActivatedSeq)
}

func TestReleaseRolloutCancelBeforeFirstApproval(t *testing.T) {
	f := newRolloutDBFixture(t, "SQLite")
	ctx := t.Context()
	_, err := f.repo.Queries.UpdateLifecycleStage(
		ctx,
		db.UpdateLifecycleStageParams{
			ID: f.stages[0].ID, EnvironmentID: f.envs[0].ID, SortOrder: 1, RequiresApproval: 1,
		},
	)
	require.NoError(t, err)
	inv := repository.TokenInvocation{}
	row := f.startRollout(t, inv)
	require.Equal(t, "awaiting_approval", row.Rollout.State)
	require.Equal(t, "awaiting_approval", row.Stages[0].Stage.State)
	_, err = f.repo.ResumeReleaseRollout(
		ctx, f.project.ID, row.Rollout.ID, f.admin.ID, inv,
	)
	require.ErrorIs(t, err, repository.ErrRolloutApprovalRequired)
	_, err = f.repo.CancelReleaseRollout(ctx, f.project.ID, row.Rollout.ID, inv)
	require.NoError(t, err)
	for _, stage := range row.Stages {
		id := stage.Stage.DeploymentID.Int64
		dep := f.deployment(t, id)
		require.Equal(t, "cancelled", dep.Status)
		require.Negative(t, dep.ActivatedSeq)
		_, err = f.repo.PreviewRollback(ctx, id)
		require.ErrorIs(t, err, repository.ErrRollbackConflict)
	}
	_, err = f.repo.CancelReleaseRollout(ctx, f.project.ID, row.Rollout.ID, inv)
	require.ErrorIs(t, err, repository.ErrRolloutConflict)
	_, err = f.repo.PauseReleaseRollout(
		ctx, f.project.ID, row.Rollout.ID, f.admin.ID, inv,
	)
	require.ErrorIs(t, err, repository.ErrRolloutConflict)
	_, err = f.repo.ResumeReleaseRollout(
		ctx, f.project.ID, row.Rollout.ID, f.admin.ID, inv,
	)
	require.ErrorIs(t, err, repository.ErrRolloutConflict)
}

func TestReleaseRolloutScopedGrantLostBetweenStages(t *testing.T) {
	f := newRolloutDBFixture(t, "SQLite")
	ctx := t.Context()
	inv := repository.TokenInvocation{
		UserID: f.deployer.ID, TokenID: "scoped-rollout", Scope: repository.TokenScopeScoped,
	}
	require.NoError(t, f.repo.WithTx(ctx, func(q *db.Queries) error {
		_, err := repository.CreateTokenWithScope(
			ctx,
			q,
			db.CreateApiTokenParams{
				ID: inv.TokenID, UserID: inv.UserID, Name: "scoped",
				TokenHash: "scoped-test-hash", TokenPrefix: "scoped-test",
			},
			repository.TokenScope{
				Scope:      inv.Scope,
				Role:       "deployer",
				ProjectIDs: []int64{f.project.ID},
			},
		)
		return err
	}))
	row := f.startRollout(t, inv)
	require.NoError(t, f.repo.Queries.DeleteApiTokenProjects(ctx, inv.TokenID))
	f.status(t, row.Stages[0].Stage.DeploymentID.Int64, "succeeded")
	res := f.advance(t, row.Rollout.ID)
	require.Equal(t, "paused", res.Rollout.State)
	require.Nil(t, res.ActivatedDeployment)
	_, err := f.repo.ResumeReleaseRollout(
		ctx, f.project.ID, row.Rollout.ID, inv.UserID, inv,
	)
	require.ErrorIs(t, err, repository.ErrTokenExecutionDenied)
	same, err := f.repo.PauseReleaseRollout(
		ctx, f.project.ID, row.Rollout.ID, f.admin.ID,
		repository.TokenInvocation{},
	)
	require.NoError(t, err)
	require.Equal(t, res.Rollout.Revision, same.Revision)
}

func TestReleaseRolloutArtifactPinDrift(t *testing.T) {
	f := newRolloutDBFixture(t, "SQLite")
	ctx := t.Context()
	src, err := f.repo.CreatePackageRepository(
		ctx,
		db.CreatePackageRepositoryParams{
			ProjectID: f.project.ID, Name: "packages", UrlTemplate: "https://repo.example/{version}.zip", AuthType: "noauth",
		},
	)
	require.NoError(t, err)
	require.NoError(
		t,
		f.repo.Queries.CreateReleaseArtifact(
			ctx,
			db.CreateReleaseArtifactParams{
				ReleaseID: f.release.ID, RepositoryID: src.ID, Url: "https://repo.example/1.zip",
				Version: "1", Sha256: "original", Size: 12,
			},
		),
	)
	inv := repository.TokenInvocation{}
	original := f.startRollout(t, inv)
	first := original.Stages[0].Stage.DeploymentID.Int64
	f.status(t, first, "succeeded")
	f.advance(t, original.Rollout.ID)
	f.cancel(t, original.Rollout.ID)
	repeated := f.startRollout(t, inv)
	require.Equal(
		t, first, repeated.Stages[0].Stage.SkippedPriorDeploymentID.Int64,
	)
	detail := f.detail(t, repeated.Rollout.ID)
	require.Equal(t, "succeeded", detail.Stages[0].DeploymentStatus)
	f.cancel(t, repeated.Rollout.ID)
	f.exec(
		t,
		"UPDATE release_artifacts SET sha256 = 'changed' WHERE release_id = ?",
		f.release.ID,
	)
	changed := f.startRollout(t, inv)
	require.Equal(t, "active", changed.Stages[0].Stage.State)
	old, err := f.repo.Queries.GetDeploymentArtifact(ctx, first)
	require.NoError(t, err)
	require.Equal(t, "original", old.Sha256)
}

func TestRolloutChecksWindowAtStageActivation(t *testing.T) {
	f := newRolloutDBFixture(t, "SQLite")
	ctx := t.Context()
	detail := f.startRollout(t, repository.TokenInvocation{})
	staging := detail.Stages[1].Stage.DeploymentID.Int64
	day := int(time.Now().AddDate(0, 0, 2).Weekday())
	require.NoError(
		t,
		f.repo.SetDeploymentWindows(ctx, f.envs[1].ID, f.project.ID,
			window.Policy{Mode: window.Custom, Windows: []window.Window{
				{Days: []int{day}, Start: "09:00", End: "17:00"},
			}}),
	)
	f.status(t, detail.Stages[0].Stage.DeploymentID.Int64, "succeeded")
	f.advance(t, detail.Rollout.ID)
	require.Positive(t, f.deployment(t, staging).WindowOpensAt)
	require.NoError(
		t,
		f.repo.SetDeploymentWindows(
			ctx,
			f.envs[1].ID,
			f.project.ID,
			window.Policy{Mode: window.Inherit},
		),
	)
	require.NoError(t, f.repo.ReconcileDeploymentQueues(ctx))
	require.Equal(t, "pending", f.deployment(t, staging).Status)
}
