package repository_test

import (
	"database/sql"
	"fmt"
	"sync"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/secret"
	"github.com/stretchr/testify/require"
)

func TestLifecycleStageAutoDeployInvariants(t *testing.T) {
	for _, backend := range []string{"SQLite", "PostgreSQL", "SQLServer"} {
		t.Run(backend, func(t *testing.T) {
			repo, lcID, stages := lifecycleReorderFixture(
				t, backend, 1, 2, 3,
			)
			require.Len(t, stages, 3)
			for _, stage := range stages {
				require.Zero(t, stage.AutoDeploy)
			}

			one := int64(1)
			zero := int64(0)

			// Stage 1 can enable auto_deploy; stage 2 cannot.
			updated, err := repo.UpdateLifecycleStage(
				t.Context(),
				lcID,
				stages[0].ID,
				repository.LifecycleStageUpdate{AutoDeploy: &one},
			)
			require.NoError(t, err)
			require.Equal(t, int64(1), updated.AutoDeploy)
			require.Equal(
				t,
				stages[0].RequiresApproval,
				updated.RequiresApproval,
			)

			_, err = repo.UpdateLifecycleStage(
				t.Context(),
				lcID,
				stages[1].ID,
				repository.LifecycleStageUpdate{AutoDeploy: &one},
			)
			require.ErrorIs(
				t, err, repository.ErrLifecycleAutoDeployStageNotFirst,
			)

			// Wrong lifecycle ID is rejected cleanly.
			otherLC, err := repo.Queries.CreateLifecycle(
				t.Context(),
				db.CreateLifecycleParams{Name: "other-lc"},
			)
			require.NoError(t, err)
			_, err = repo.UpdateLifecycleStage(
				t.Context(),
				otherLC.ID,
				stages[0].ID,
				repository.LifecycleStageUpdate{AutoDeploy: &zero},
			)
			require.ErrorIs(t, err, sql.ErrNoRows)

			// Moving stage 1 down or stage 2 up is blocked while auto_deploy=1.
			err = repo.MoveLifecycleStage(
				t.Context(),
				lcID,
				stages[0].ID,
				false,
			)
			require.ErrorIs(
				t, err, repository.ErrLifecycleAutoDeployStageNotFirst,
			)
			err = repo.MoveLifecycleStage(t.Context(), lcID, stages[1].ID, true)
			require.ErrorIs(
				t, err, repository.ErrLifecycleAutoDeployStageNotFirst,
			)

			// Reordering stage 1 out of index 0 is blocked; moving 2 & 3 works.
			_, err = repo.ReorderLifecycleStages(
				t.Context(),
				lcID,
				[]int64{stages[1].ID, stages[0].ID, stages[2].ID},
			)
			require.ErrorIs(
				t, err, repository.ErrLifecycleAutoDeployStageNotFirst,
			)
			reordered, err := repo.ReorderLifecycleStages(
				t.Context(),
				lcID,
				[]int64{stages[0].ID, stages[2].ID, stages[1].ID},
			)
			require.NoError(t, err)
			require.Equal(t, stages[0].ID, reordered[0].ID)
			require.Equal(t, int64(1), reordered[0].AutoDeploy)
			require.Equal(
				t,
				stages[1].RequiresApproval,
				reordered[2].RequiresApproval,
			)

			// Creating a stage ahead of an auto_deploy stage 1 is blocked.
			env4, err := repo.Queries.CreateEnvironment(
				t.Context(),
				db.CreateEnvironmentParams{Name: "stage-4"},
			)
			require.NoError(t, err)
			_, err = repo.CreateLifecycleStage(
				t.Context(),
				db.CreateLifecycleStageParams{
					LifecycleID:   lcID,
					EnvironmentID: env4.ID,
					SortOrder:     1,
				},
			)
			require.ErrorIs(t, err, repository.ErrLifecycleSortOrderConflict)

			// Creating a stage at position > 1 with auto_deploy=1 is blocked.
			_, err = repo.CreateLifecycleStage(
				t.Context(),
				db.CreateLifecycleStageParams{
					LifecycleID:   lcID,
					EnvironmentID: env4.ID,
					AutoDeploy:    1,
				},
			)
			require.ErrorIs(
				t, err, repository.ErrLifecycleAutoDeployStageNotFirst,
			)

			// Inserting into a FREE slot ahead of an auto_deploy=1 stage 1
			// (at sort_order=5) must fail with ErrLifecycleAutoDeployStageNotFirst
			// without changing approval or auto_deploy flags.
			gapRepo, gapLC, gapStages := lifecycleReorderFixture(
				t, backend, 5, 10,
			)
			_, err = gapRepo.UpdateLifecycleStage(
				t.Context(),
				gapLC,
				gapStages[0].ID,
				repository.LifecycleStageUpdate{
					RequiresApproval: &one,
					AutoDeploy:       &one,
				},
			)
			require.NoError(t, err)
			gapEnv, err := gapRepo.Queries.CreateEnvironment(
				t.Context(),
				db.CreateEnvironmentParams{Name: "gap-front"},
			)
			require.NoError(t, err)
			_, err = gapRepo.CreateLifecycleStage(
				t.Context(),
				db.CreateLifecycleStageParams{
					LifecycleID:   gapLC,
					EnvironmentID: gapEnv.ID,
					SortOrder:     1,
				},
			)
			require.ErrorIs(
				t, err, repository.ErrLifecycleAutoDeployStageNotFirst,
			)
			afterGap, err := gapRepo.Queries.ListLifecycleStages(
				t.Context(), gapLC,
			)
			require.NoError(t, err)
			require.Len(t, afterGap, 2)
			require.Equal(t, int64(1), afterGap[0].AutoDeploy)
			require.Equal(t, int64(1), afterGap[0].RequiresApproval)

			// Disabling auto_deploy allows moving stage 1 down while preserving
			// approval requirements.
			_, err = repo.UpdateLifecycleStage(
				t.Context(),
				lcID,
				stages[0].ID,
				repository.LifecycleStageUpdate{AutoDeploy: &zero},
			)
			require.NoError(t, err)
			require.NoError(
				t,
				repo.MoveLifecycleStage(t.Context(), lcID, stages[0].ID, false),
			)

			// DeleteLifecycleStage rejects stages belonging to another
			// lifecycle and deletes matching stages under the lifecycle lock.
			require.ErrorIs(
				t,
				repo.DeleteLifecycleStage(t.Context(), lcID+999, stages[0].ID),
				sql.ErrNoRows,
			)
			require.NoError(
				t, repo.DeleteLifecycleStage(t.Context(), lcID, stages[2].ID),
			)
			afterDel, err := repo.Queries.ListLifecycleStages(
				t.Context(), lcID,
			)
			require.NoError(t, err)
			require.Len(t, afterDel, 2)

			// Project auto_deploy_disabled persists and preserves on nil update.
			proj, err := repo.Queries.CreateProject(
				t.Context(),
				db.CreateProjectParams{
					Name:               "auto-deploy-parity",
					AutoDeployDisabled: 1,
				},
			)
			require.NoError(t, err)
			require.Equal(t, int64(1), proj.AutoDeployDisabled)

			kept, err := repo.Queries.UpdateProject(
				t.Context(),
				db.UpdateProjectParams{
					ID:   proj.ID,
					Name: "auto-deploy-parity-renamed",
				},
			)
			require.NoError(t, err)
			require.Equal(t, int64(1), kept.AutoDeployDisabled)

			cleared, err := repo.Queries.UpdateProject(
				t.Context(),
				db.UpdateProjectParams{
					ID:                 proj.ID,
					Name:               "auto-deploy-parity-cleared",
					AutoDeployDisabled: sql.NullInt64{Int64: 0, Valid: true},
				},
			)
			require.NoError(t, err)
			require.Zero(t, cleared.AutoDeployDisabled)
		})
	}
}

func TestResolveProjectAutoDeployStatus(t *testing.T) {
	envNames := map[int64]string{10: "Dev", 20: "Prod"}
	lc := sql.NullInt64{Int64: 7, Valid: true}

	noLC := repository.ResolveProjectAutoDeployStatus(
		db.Project{}, nil, envNames, false,
	)
	require.False(t, noLC.Enabled)
	require.Contains(t, noLC.Reason, "no lifecycle")

	emptyLC := repository.ResolveProjectAutoDeployStatus(
		db.Project{LifecycleID: lc}, nil, envNames, false,
	)
	require.False(t, emptyLC.Enabled)
	require.Contains(t, emptyLC.Reason, "no stages")

	stageOff := repository.ResolveProjectAutoDeployStatus(
		db.Project{LifecycleID: lc},
		[]db.LifecycleStage{{EnvironmentID: 10, AutoDeploy: 0}},
		envNames,
		false,
	)
	require.False(t, stageOff.Enabled)
	require.False(t, stageOff.LifecycleEnabled)
	require.Equal(t, "Dev", stageOff.EnvironmentName)

	argo := repository.ResolveProjectAutoDeployStatus(
		db.Project{LifecycleID: lc},
		[]db.LifecycleStage{{EnvironmentID: 10, AutoDeploy: 1}},
		envNames,
		true,
	)
	require.False(t, argo.Enabled)
	require.True(t, argo.LifecycleEnabled)
	require.Contains(t, argo.Reason, "ArgoCD")

	optedOut := repository.ResolveProjectAutoDeployStatus(
		db.Project{LifecycleID: lc, AutoDeployDisabled: 1},
		[]db.LifecycleStage{{EnvironmentID: 10, AutoDeploy: 1}},
		envNames,
		false,
	)
	require.False(t, optedOut.Enabled)
	require.True(t, optedOut.LifecycleEnabled)
	require.True(t, optedOut.ProjectDisabled)

	enabled := repository.ResolveProjectAutoDeployStatus(
		db.Project{LifecycleID: lc, AutoDeployDisabled: 0},
		[]db.LifecycleStage{
			{EnvironmentID: 10, AutoDeploy: 1, RequiresApproval: 1},
			{EnvironmentID: 20, AutoDeploy: 0},
		},
		envNames,
		false,
	)
	require.True(t, enabled.Enabled)
	require.True(t, enabled.LifecycleEnabled)
	require.False(t, enabled.ProjectDisabled)
	require.Equal(t, int64(10), enabled.EnvironmentID)
	require.Equal(t, "Dev", enabled.EnvironmentName)
	require.True(t, enabled.RequiresApproval)
}

func TestAutoDeployConcurrentPolicyDisableCannotSkipApproval(t *testing.T) {
	for _, backend := range []string{"SQLite", "PostgreSQL", "SQLServer"} {
		t.Run(backend, func(t *testing.T) {
			repo, lcID, stages := lifecycleReorderFixture(t, backend, 1)
			ctx := t.Context()
			stage := stages[0]

			proj, err := repo.Queries.CreateProject(
				ctx, db.CreateProjectParams{Name: "race-proj"},
			)
			require.NoError(t, err)
			require.NoError(t, repo.Queries.SetProjectLifecycle(
				ctx,
				db.SetProjectLifecycleParams{
					LifecycleID: sql.NullInt64{Int64: lcID, Valid: true},
					ID:          proj.ID,
				},
			))

			one := int64(1)
			zero := int64(0)
			stepsJSON := `[{"kind":"script","name":"step","script_body":"echo ok","interpreter":"bash","sort_order":1,"execution_target":"agent","agent_execution_mode":"host"}]`

			// Repeat racing CreateAutoDeployment against an admin disabling
			// both auto_deploy and requires_approval in a single
			// UpdateLifecycleStage. Either the deployment runs under the old
			// policy (pending_approval) or is not triggered at all; it must
			// NEVER be admitted as runnable "pending".
			for i := range 10 {
				_, err := repo.UpdateLifecycleStage(
					ctx, lcID, stage.ID,
					repository.LifecycleStageUpdate{
						RequiresApproval: &one,
						AutoDeploy:       &one,
					},
				)
				require.NoError(t, err)

				rel, err := repo.Queries.CreateRelease(
					ctx,
					db.CreateReleaseParams{
						ProjectID: proj.ID,
						Version:   fmt.Sprintf("v1.0.%d", i),
						StepsJson: stepsJSON,
					},
				)
				require.NoError(t, err)

				start := make(chan struct{})
				var (
					wg        sync.WaitGroup
					depRes    repository.DeploymentResult
					triggered bool
					depErr    error
					updErr    error
				)
				wg.Add(2)
				go func() {
					defer wg.Done()
					<-start
					depRes, triggered, depErr = repo.CreateAutoDeployment(
						ctx,
						proj.ID,
						rel.ID,
						"Auto-deployed on release creation",
						repository.TokenInvocation{},
					)
				}()
				go func() {
					defer wg.Done()
					<-start
					_, updErr = repo.UpdateLifecycleStage(
						ctx, lcID, stage.ID,
						repository.LifecycleStageUpdate{
							RequiresApproval: &zero,
							AutoDeploy:       &zero,
						},
					)
				}()
				close(start)
				wg.Wait()

				require.NoError(t, updErr)
				require.NoError(t, depErr)
				if triggered {
					require.Equal(
						t,
						"pending_approval",
						depRes.Deployment.Status,
						"concurrent policy disable must never admit an unapproved deployment",
					)
				}
			}
		})
	}
}

func TestAutoDeployConcurrentWithManualDeployNoDeadlock(t *testing.T) {
	for _, backend := range []string{"SQLite", "PostgreSQL", "SQLServer"} {
		t.Run(backend, func(t *testing.T) {
			repo, lcID, stages := lifecycleReorderFixture(t, backend, 1)
			ctx := t.Context()
			stage := stages[0]
			one := int64(1)
			_, err := repo.UpdateLifecycleStage(
				ctx, lcID, stage.ID,
				repository.LifecycleStageUpdate{AutoDeploy: &one},
			)
			require.NoError(t, err)

			proj, err := repo.Queries.CreateProject(
				ctx, db.CreateProjectParams{Name: "deadlock-proj"},
			)
			require.NoError(t, err)
			require.NoError(t, repo.Queries.SetProjectLifecycle(
				ctx,
				db.SetProjectLifecycleParams{
					LifecycleID: sql.NullInt64{Int64: lcID, Valid: true},
					ID:          proj.ID,
				},
			))

			stepsJSON := `[{"kind":"script","name":"step","script_body":"echo ok","interpreter":"bash","sort_order":1,"execution_target":"agent","agent_execution_mode":"host"}]`

			// Race CreateAutoDeployment against manual CreateDeployment for the
			// same project + stage-1 environment across all 3 backends to
			// prove the shared environment -> project -> lifecycle -> release
			// lock order never deadlocks.
			for i := range 10 {
				relAuto, err := repo.Queries.CreateRelease(
					ctx,
					db.CreateReleaseParams{
						ProjectID: proj.ID,
						Version:   fmt.Sprintf("auto-%d", i),
						StepsJson: stepsJSON,
					},
				)
				require.NoError(t, err)
				relManual, err := repo.Queries.CreateRelease(
					ctx,
					db.CreateReleaseParams{
						ProjectID: proj.ID,
						Version:   fmt.Sprintf("manual-%d", i),
						StepsJson: stepsJSON,
					},
				)
				require.NoError(t, err)

				start := make(chan struct{})
				var (
					wg        sync.WaitGroup
					autoRes   repository.DeploymentResult
					triggered bool
					autoErr   error
					manualRes repository.DeploymentResult
					manualErr error
				)
				wg.Add(2)
				go func() {
					defer wg.Done()
					<-start
					autoRes, triggered, autoErr = repo.CreateAutoDeployment(
						ctx,
						proj.ID,
						relAuto.ID,
						"auto",
						repository.TokenInvocation{},
					)
				}()
				go func() {
					defer wg.Done()
					<-start
					manualRes, manualErr = repo.CreateDeployment(
						ctx,
						db.CreateDeploymentParams{
							ReleaseID:     relManual.ID,
							EnvironmentID: stage.EnvironmentID,
							Status:        "pending",
						},
					)
				}()
				close(start)
				wg.Wait()

				require.NoError(t, autoErr)
				require.NoError(t, manualErr)
				require.True(t, triggered)
				require.NotZero(t, autoRes.Deployment.ID)
				require.NotZero(t, manualRes.Deployment.ID)
			}
		})
	}
}

func TestAutoDeployConcurrentWithLifecycleDeleteNoDeadlock(t *testing.T) {
	for _, backend := range []string{"SQLite", "PostgreSQL", "SQLServer"} {
		t.Run(backend, func(t *testing.T) {
			repo, _, _ := lifecycleReorderFixture(t, backend, 1)
			ctx := t.Context()
			one := int64(1)
			stepsJSON := `[{"kind":"script","name":"step","script_body":"echo ok","interpreter":"bash","sort_order":1,"execution_target":"agent","agent_execution_mode":"host"}]`

			proj, err := repo.Queries.CreateProject(
				ctx, db.CreateProjectParams{Name: "lc-delete-race-proj"},
			)
			require.NoError(t, err)

			// Race CreateAutoDeployment against DeleteLifecycle across all 3
			// backends. Both start with the lifecycle lock so PostgreSQL's
			// ON DELETE SET NULL on projects cannot invert lock order.
			for i := range 10 {
				env, err := repo.Queries.CreateEnvironment(
					ctx,
					db.CreateEnvironmentParams{
						Name: fmt.Sprintf("del-env-%d", i),
					},
				)
				require.NoError(t, err)
				lc, err := repo.Queries.CreateLifecycle(
					ctx,
					db.CreateLifecycleParams{
						Name: fmt.Sprintf("del-lc-%d", i),
					},
				)
				require.NoError(t, err)
				_, err = repo.CreateLifecycleStage(
					ctx,
					db.CreateLifecycleStageParams{
						LifecycleID:   lc.ID,
						EnvironmentID: env.ID,
						SortOrder:     1,
						AutoDeploy:    one,
					},
				)
				require.NoError(t, err)
				require.NoError(t, repo.Queries.SetProjectLifecycle(
					ctx,
					db.SetProjectLifecycleParams{
						LifecycleID: sql.NullInt64{Int64: lc.ID, Valid: true},
						ID:          proj.ID,
					},
				))
				rel, err := repo.Queries.CreateRelease(
					ctx,
					db.CreateReleaseParams{
						ProjectID: proj.ID,
						Version:   fmt.Sprintf("del-%d", i),
						StepsJson: stepsJSON,
					},
				)
				require.NoError(t, err)

				start := make(chan struct{})
				var (
					wg        sync.WaitGroup
					autoRes   repository.DeploymentResult
					triggered bool
					autoErr   error
					delErr    error
				)
				wg.Add(2)
				go func() {
					defer wg.Done()
					<-start
					autoRes, triggered, autoErr = repo.CreateAutoDeployment(
						ctx,
						proj.ID,
						rel.ID,
						"auto",
						repository.TokenInvocation{},
					)
				}()
				go func() {
					defer wg.Done()
					<-start
					delErr = repo.Queries.DeleteLifecycle(ctx, lc.ID)
				}()
				close(start)
				wg.Wait()

				require.NoError(t, delErr)
				require.NoError(t, autoErr)
				if triggered {
					require.NotZero(t, autoRes.Deployment.ID)
				}
			}
		})
	}
}

func TestAutoDeployConcurrentWithLifecycleScopedCredentialNoDeadlock(
	t *testing.T,
) {
	for _, backend := range []string{"SQLite", "PostgreSQL", "SQLServer"} {
		t.Run(backend, func(t *testing.T) {
			repo, lcID, stages := lifecycleReorderFixture(t, backend, 1)
			ctx := t.Context()
			box, err := secret.NewBox(make([]byte, 32))
			require.NoError(t, err)
			repo.SetSecretBox(box)

			stage := stages[0]
			one := int64(1)
			_, err = repo.UpdateLifecycleStage(
				ctx, lcID, stage.ID,
				repository.LifecycleStageUpdate{AutoDeploy: &one},
			)
			require.NoError(t, err)

			proj, err := repo.Queries.CreateProject(
				ctx, db.CreateProjectParams{Name: "cred-race-proj"},
			)
			require.NoError(t, err)
			require.NoError(t, repo.Queries.SetProjectLifecycle(
				ctx,
				db.SetProjectLifecycleParams{
					LifecycleID: sql.NullInt64{Int64: lcID, Valid: true},
					ID:          proj.ID,
				},
			))

			stepsJSON := `[{"kind":"script","name":"step","script_body":"echo ok","interpreter":"bash","sort_order":1,"execution_target":"agent","agent_execution_mode":"host"}]`
			envID := stage.EnvironmentID

			// Race CreateAutoDeployment against environment-scoped lifecycle
			// credential creation across all 3 backends. Both lock the
			// lifecycle before touching the environment, avoiding SQL Server
			// READ COMMITTED deadlocks.
			for i := range 10 {
				rel, err := repo.Queries.CreateRelease(
					ctx,
					db.CreateReleaseParams{
						ProjectID: proj.ID,
						Version:   fmt.Sprintf("cred-%d", i),
						StepsJson: stepsJSON,
					},
				)
				require.NoError(t, err)

				start := make(chan struct{})
				var (
					wg        sync.WaitGroup
					autoRes   repository.DeploymentResult
					triggered bool
					autoErr   error
					credErr   error
				)
				wg.Add(2)
				go func() {
					defer wg.Done()
					<-start
					autoRes, triggered, autoErr = repo.CreateAutoDeployment(
						ctx,
						proj.ID,
						rel.ID,
						"auto",
						repository.TokenInvocation{},
					)
				}()
				go func() {
					defer wg.Done()
					<-start
					_, credErr = repo.CreateCredential(
						ctx,
						lcID,
						true,
						repository.CredentialCreateInput{
							Name:          fmt.Sprintf("LC_CRED_%d", i),
							Value:         "secret-value",
							EnvironmentID: &envID,
						},
					)
				}()
				close(start)
				wg.Wait()

				require.NoError(t, credErr)
				require.NoError(t, autoErr)
				require.True(t, triggered)
				require.NotZero(t, autoRes.Deployment.ID)
			}
		})
	}
}

func TestAutoDeployConcurrentWithRerunAndScheduledOccurrenceNoDeadlock(
	t *testing.T,
) {
	for _, backend := range []string{"SQLite", "PostgreSQL", "SQLServer"} {
		t.Run(backend, func(t *testing.T) {
			repo, lcID, stages := lifecycleReorderFixture(t, backend, 1)
			ctx := t.Context()
			stage := stages[0]
			one := int64(1)
			_, err := repo.UpdateLifecycleStage(
				ctx, lcID, stage.ID,
				repository.LifecycleStageUpdate{AutoDeploy: &one},
			)
			require.NoError(t, err)

			proj, err := repo.Queries.CreateProject(
				ctx, db.CreateProjectParams{Name: "sched-rerun-race-proj"},
			)
			require.NoError(t, err)
			require.NoError(t, repo.Queries.SetProjectLifecycle(
				ctx,
				db.SetProjectLifecycleParams{
					LifecycleID: sql.NullInt64{Int64: lcID, Valid: true},
					ID:          proj.ID,
				},
			))

			stepsJSON := `[{"kind":"script","name":"step","script_body":"echo ok","interpreter":"bash","sort_order":1,"execution_target":"agent","agent_execution_mode":"host"}]`
			srcRel, err := repo.Queries.CreateRelease(
				ctx,
				db.CreateReleaseParams{
					ProjectID: proj.ID,
					Version:   "src-v1",
					StepsJson: stepsJSON,
				},
			)
			require.NoError(t, err)
			srcDep, err := repo.CreateDeployment(
				ctx,
				db.CreateDeploymentParams{
					ReleaseID:     srcRel.ID,
					EnvironmentID: stage.EnvironmentID,
					Status:        "pending",
				},
			)
			require.NoError(t, err)

			sched, err := repo.CreateScheduledDeployment(
				ctx,
				db.CreateScheduledDeploymentParams{
					ProjectID:     proj.ID,
					ReleaseID:     srcRel.ID,
					EnvironmentID: stage.EnvironmentID,
					Cron:          "0 * * * *",
					Enabled:       1,
					NextRunAt:     1000,
				},
			)
			require.NoError(t, err)

			// Race CreateAutoDeployment against both re-runs
			// (CreateDeploymentFromDeployment) and scheduled occurrences
			// (CreateScheduledOccurrence) across all 3 backends so SQL Server
			// locking READ COMMITTED never deadlocks on lifecycle vs env locks.
			for i := range 10 {
				relAuto, err := repo.Queries.CreateRelease(
					ctx,
					db.CreateReleaseParams{
						ProjectID: proj.ID,
						Version:   fmt.Sprintf("auto-sr-%d", i),
						StepsJson: stepsJSON,
					},
				)
				require.NoError(t, err)

				// 1. Race auto-deploy vs re-run.
				start := make(chan struct{})
				var (
					wg        sync.WaitGroup
					autoRes   repository.DeploymentResult
					triggered bool
					autoErr   error
					rerunRes  repository.DeploymentResult
					rerunErr  error
				)
				wg.Add(2)
				go func() {
					defer wg.Done()
					<-start
					autoRes, triggered, autoErr = repo.CreateAutoDeployment(
						ctx,
						proj.ID,
						relAuto.ID,
						"auto",
						repository.TokenInvocation{},
					)
				}()
				go func() {
					defer wg.Done()
					<-start
					rerunRes, rerunErr = repo.CreateDeploymentFromDeployment(
						ctx,
						db.CreateDeploymentParams{
							ReleaseID:     srcRel.ID,
							EnvironmentID: stage.EnvironmentID,
							Status:        "pending",
						},
						srcDep.Deployment.ID,
					)
				}()
				close(start)
				wg.Wait()

				require.NoError(t, autoErr)
				require.NoError(t, rerunErr)
				require.True(t, triggered)
				require.NotZero(t, autoRes.Deployment.ID)
				require.NotZero(t, rerunRes.Deployment.ID)

				// 2. Race auto-deploy vs scheduled occurrence.
				relAuto2, err := repo.Queries.CreateRelease(
					ctx,
					db.CreateReleaseParams{
						ProjectID: proj.ID,
						Version:   fmt.Sprintf("auto-sc-%d", i),
						StepsJson: stepsJSON,
					},
				)
				require.NoError(t, err)
				curSched, err := repo.Queries.GetScheduledDeployment(
					ctx, sched.ID,
				)
				require.NoError(t, err)

				start2 := make(chan struct{})
				var (
					autoRes2 repository.DeploymentResult
					trig2    bool
					autoErr2 error
					schedRes repository.DeploymentResult
					schedErr error
				)
				wg.Add(2)
				go func() {
					defer wg.Done()
					<-start2
					autoRes2, trig2, autoErr2 = repo.CreateAutoDeployment(
						ctx,
						proj.ID,
						relAuto2.ID,
						"auto",
						repository.TokenInvocation{},
					)
				}()
				go func() {
					defer wg.Done()
					<-start2
					schedRes, schedErr = repo.CreateScheduledOccurrence(
						ctx,
						db.CreateDeploymentParams{
							ReleaseID:     srcRel.ID,
							EnvironmentID: stage.EnvironmentID,
							Status:        "pending",
						},
						repository.ScheduledOccurrence{
							Schedule: curSched,
							FiredAt:  int64(2000 + i),
							NextRunAt: int64(
								3000 + i,
							),
						},
					)
				}()
				close(start2)
				wg.Wait()

				require.NoError(t, autoErr2)
				require.NoError(t, schedErr)
				require.True(t, trig2)
				require.NotZero(t, autoRes2.Deployment.ID)
				require.NotZero(t, schedRes.Deployment.ID)
			}
		})
	}
}
