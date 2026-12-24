package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"testing"

	"durpdeploy/internal/db"
	mssql "github.com/microsoft/go-mssqldb"
	"github.com/stretchr/testify/require"
)

type stageReadDeadlock struct {
	db.DBTX
	fired bool
}

func (d *stageReadDeadlock) QueryContext(
	ctx context.Context, query string, args ...any,
) (*sql.Rows, error) {
	if !d.fired && strings.Contains(query, "-- name: ListLifecycleStages ") {
		d.fired = true
		return nil, mssql.Error{Number: 1205}
	}
	return d.DBTX.QueryContext(ctx, query, args...)
}

func TestAutoDeployStaleCandidateRetriesWhenProjectMovesLifecycle(
	t *testing.T,
) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, backend string) {
		repo := New(OpenRepositoryDatabase(t, backend))
		ctx := t.Context()

		envA, err := repo.Queries.CreateEnvironment(
			ctx, db.CreateEnvironmentParams{Name: "env-a"},
		)
		require.NoError(t, err)
		envB, err := repo.Queries.CreateEnvironment(
			ctx, db.CreateEnvironmentParams{Name: "env-b"},
		)
		require.NoError(t, err)
		lcA, err := repo.Queries.CreateLifecycle(
			ctx, db.CreateLifecycleParams{Name: "lc-a"},
		)
		require.NoError(t, err)
		lcB, err := repo.Queries.CreateLifecycle(
			ctx, db.CreateLifecycleParams{Name: "lc-b"},
		)
		require.NoError(t, err)
		stageA, err := repo.CreateLifecycleStage(
			ctx,
			db.CreateLifecycleStageParams{
				LifecycleID:   lcA.ID,
				EnvironmentID: envA.ID,
				SortOrder:     1,
				AutoDeploy:    1,
			},
		)
		require.NoError(t, err)
		_, err = repo.CreateLifecycleStage(
			ctx,
			db.CreateLifecycleStageParams{
				LifecycleID:   lcB.ID,
				EnvironmentID: envB.ID,
				SortOrder:     1,
				AutoDeploy:    1,
			},
		)
		require.NoError(t, err)

		proj, err := repo.Queries.CreateProject(
			ctx, db.CreateProjectParams{Name: "stale-candidate-proj"},
		)
		require.NoError(t, err)
		require.NoError(t, repo.Queries.SetProjectLifecycle(
			ctx,
			db.SetProjectLifecycleParams{
				LifecycleID: sql.NullInt64{Int64: lcA.ID, Valid: true},
				ID:          proj.ID,
			},
		))

		stepsJSON := `[{"kind":"script","name":"step","script_body":"echo ok","interpreter":"bash","sort_order":1,"execution_target":"agent","agent_execution_mode":"host"}]`
		rel, err := repo.Queries.CreateRelease(
			ctx,
			db.CreateReleaseParams{
				ProjectID: proj.ID,
				Version:   "v1.0.0",
				StepsJson: stepsJSON,
			},
		)
		require.NoError(t, err)

		// Case 1: Move between GetProject and ListLifecycleStages during
		// candidate discovery (project moves A -> B, A is disabled before
		// stage lookup). Discovery must recheck and find B instead of skipping.
		moved := false
		zero := int64(0)
		one := int64(1)
		got, err := repo.autoDeployCandidateWithHook(
			ctx,
			proj.ID,
			func() {
				if moved {
					return
				}
				moved = true
				require.NoError(t, repo.Queries.SetProjectLifecycle(
					ctx,
					db.SetProjectLifecycleParams{
						LifecycleID: sql.NullInt64{
							Int64: lcB.ID, Valid: true,
						},
						ID: proj.ID,
					},
				))
				_, updErr := repo.UpdateLifecycleStage(
					ctx, lcA.ID, stageA.ID,
					LifecycleStageUpdate{AutoDeploy: &zero},
				)
				require.NoError(t, updErr)
			},
		)
		require.NoError(t, err)
		require.NotZero(
			t,
			got.envID,
			"discovery must retry and find moved lifecycle B",
		)
		require.Equal(t, lcB.ID, got.lifecycleID)
		require.Equal(t, envB.ID, got.envID)

		// Restore project on enabled A for Case 2 (move after discovery).
		_, err = repo.UpdateLifecycleStage(
			ctx, lcA.ID, stageA.ID,
			LifecycleStageUpdate{AutoDeploy: &one},
		)
		require.NoError(t, err)
		require.NoError(t, repo.Queries.SetProjectLifecycle(
			ctx,
			db.SetProjectLifecycleParams{
				LifecycleID: sql.NullInt64{Int64: lcA.ID, Valid: true},
				ID:          proj.ID,
			},
		))

		candidate, err := repo.autoDeployCandidate(
			ctx, proj.ID,
		)
		require.NoError(t, err)
		candidateLC, candidateEnv := candidate.lifecycleID, candidate.envID
		require.Equal(t, lcA.ID, candidateLC)
		require.Equal(t, envA.ID, candidateEnv)

		// Project moves to B and A is disabled before admission locks A.
		require.NoError(t, repo.Queries.SetProjectLifecycle(
			ctx,
			db.SetProjectLifecycleParams{
				LifecycleID: sql.NullInt64{Int64: lcB.ID, Valid: true},
				ID:          proj.ID,
			},
		))
		_, err = repo.UpdateLifecycleStage(
			ctx, lcA.ID, stageA.ID,
			LifecycleStageUpdate{AutoDeploy: &zero},
		)
		require.NoError(t, err)

		_, triggered, retry, err := repo.createAutoDeploymentAttempt(
			ctx, proj.ID, rel.ID, candidateLC, candidateEnv, "auto",
		)
		require.NoError(t, err)
		require.False(t, triggered)
		require.True(
			t,
			retry,
			"disabled stale lifecycle must trigger retry when project moved",
		)

		// Same check when lifecycle A's stage 1 is deleted completely.
		require.NoError(
			t, repo.DeleteLifecycleStage(ctx, lcA.ID, stageA.ID),
		)
		_, triggered, retry, err = repo.createAutoDeploymentAttempt(
			ctx, proj.ID, rel.ID, candidateLC, candidateEnv, "auto",
		)
		require.NoError(t, err)
		require.False(t, triggered)
		require.True(
			t,
			retry,
			"emptied stale lifecycle must trigger retry when project moved",
		)

		// Discovery must still find B if deletion deadlocks the stage read.
		fault := &stageReadDeadlock{DBTX: repo.DB}
		repo.Queries = db.New(fault)
		res, triggered, err := repo.CreateAutoDeployment(
			ctx, proj.ID, rel.ID, "auto", TokenInvocation{},
		)
		require.True(t, fault.fired)
		require.NoError(t, err)
		require.True(t, triggered)
		require.Equal(t, envB.ID, res.Deployment.EnvironmentID)
	})
}

func TestDeploymentAdmissionConcurrentWithLifecycleMoveNoDeadlock(
	t *testing.T,
) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, backend string) {
		repo := New(OpenRepositoryDatabase(t, backend))
		ctx := t.Context()

		// Two enabled lifecycles sharing the same stage-1 environment so
		// concurrent manual + auto admissions while the project moves between
		// A and B exercise locked lifecycle verification under LockProject.
		sharedEnv, err := repo.Queries.CreateEnvironment(
			ctx, db.CreateEnvironmentParams{Name: "shared-stage1"},
		)
		require.NoError(t, err)
		lcA, err := repo.Queries.CreateLifecycle(
			ctx, db.CreateLifecycleParams{Name: "move-lc-a"},
		)
		require.NoError(t, err)
		lcB, err := repo.Queries.CreateLifecycle(
			ctx, db.CreateLifecycleParams{Name: "move-lc-b"},
		)
		require.NoError(t, err)
		for _, lcID := range []int64{lcA.ID, lcB.ID} {
			_, err = repo.CreateLifecycleStage(
				ctx,
				db.CreateLifecycleStageParams{
					LifecycleID:   lcID,
					EnvironmentID: sharedEnv.ID,
					SortOrder:     1,
					AutoDeploy:    1,
				},
			)
			require.NoError(t, err)
		}

		proj, err := repo.Queries.CreateProject(
			ctx, db.CreateProjectParams{Name: "move-admission-proj"},
		)
		require.NoError(t, err)
		require.NoError(t, repo.Queries.SetProjectLifecycle(
			ctx,
			db.SetProjectLifecycleParams{
				LifecycleID: sql.NullInt64{Int64: lcA.ID, Valid: true},
				ID:          proj.ID,
			},
		))

		stepsJSON := `[{"kind":"script","name":"step","script_body":"echo ok","interpreter":"bash","sort_order":1,"execution_target":"agent","agent_execution_mode":"host"}]`
		for i := range 10 {
			relAuto, err := repo.Queries.CreateRelease(
				ctx,
				db.CreateReleaseParams{
					ProjectID: proj.ID,
					Version:   fmt.Sprintf("move-auto-%d", i),
					StepsJson: stepsJSON,
				},
			)
			require.NoError(t, err)
			relManual, err := repo.Queries.CreateRelease(
				ctx,
				db.CreateReleaseParams{
					ProjectID: proj.ID,
					Version:   fmt.Sprintf("move-manual-%d", i),
					StepsJson: stepsJSON,
				},
			)
			require.NoError(t, err)

			nextLC := lcB.ID
			if i%2 == 1 {
				nextLC = lcA.ID
			}

			start := make(chan struct{})
			var (
				wg        sync.WaitGroup
				autoRes   DeploymentResult
				triggered bool
				autoErr   error
				manualRes DeploymentResult
				manualErr error
				moveErr   error
			)
			wg.Add(3)
			go func() {
				defer wg.Done()
				<-start
				autoRes, triggered, autoErr = repo.CreateAutoDeployment(
					ctx, proj.ID, relAuto.ID, "auto", TokenInvocation{},
				)
			}()
			go func() {
				defer wg.Done()
				<-start
				manualRes, manualErr = repo.CreateDeployment(
					ctx,
					db.CreateDeploymentParams{
						ReleaseID:     relManual.ID,
						EnvironmentID: sharedEnv.ID,
						Status:        "pending",
					},
				)
			}()
			go func() {
				defer wg.Done()
				<-start
				moveErr = withSQLiteBusyRetry(ctx, func() error {
					return repo.Queries.SetProjectLifecycle(
						ctx,
						db.SetProjectLifecycleParams{
							LifecycleID: sql.NullInt64{
								Int64: nextLC, Valid: true,
							},
							ID: proj.ID,
						},
					)
				})
			}()
			close(start)
			wg.Wait()

			require.NoError(t, moveErr)
			require.NoError(t, manualErr)
			require.NoError(t, autoErr)
			require.True(t, triggered)
			require.NotZero(t, autoRes.Deployment.ID)
			require.NotZero(t, manualRes.Deployment.ID)
		}
	})
}
