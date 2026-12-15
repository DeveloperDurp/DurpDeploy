package repository

import (
	"database/sql"
	"encoding/json"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/stepdefinition"

	"github.com/stretchr/testify/require"
)

func TestDeploymentStepSelectionAcrossDatabases(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, name string) {
		engine := newDeploymentCreationEngine(t, name)
		repo, _ := openDeploymentCreationEngine(t, engine)
		ctx := t.Context()

		project, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
			Name: "Step Selection " + name,
		})
		require.NoError(t, err, "create project")
		env, err := repo.Queries.CreateEnvironment(
			ctx,
			db.CreateEnvironmentParams{Name: "staging-" + name},
		)
		require.NoError(t, err, "create environment")

		falseVal := false
		stepsDef := []stepdefinition.Definition{
			{
				Kind:            stepdefinition.Script,
				Name:            "Build",
				ScriptBody:      "echo build",
				Interpreter:     "bash",
				ExecutionTarget: "local",
				ContainerImage:  "harbor.durp.info/dockerhub/library/bash:5.2",
				VariableNames:   []string{},
			},
			{
				Kind:            stepdefinition.Script,
				Name:            "Migrate",
				ScriptBody:      "echo migrate",
				Interpreter:     "bash",
				ExecutionTarget: "local",
				ContainerImage:  "harbor.durp.info/dockerhub/library/bash:5.2",
				VariableNames:   []string{},
			},
			{
				Kind:                    stepdefinition.Script,
				Name:                    "HealthCheck",
				ScriptBody:              "echo health",
				Interpreter:             "bash",
				ExecutionTarget:         "local",
				ContainerImage:          "harbor.durp.info/dockerhub/library/bash:5.2",
				RequiresPreviousStaging: &falseVal,
				VariableNames:           []string{},
			},
		}
		stepsJSONBytes, err := json.Marshal(stepsDef)
		require.NoError(t, err)
		stepsJSON := string(stepsJSONBytes)
		digest := ReleaseStepsSnapshotSHA256(stepsJSON)

		release, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
			ProjectID: project.ID,
			Version:   "v1.0.0",
			StepsJson: stepsJSON,
		})
		require.NoError(t, err, "create release")

		// 1. Omitted selection includes all steps and leaves selection_json empty.
		fullRes, err := repo.CreateDeploymentWithSelection(
			ctx,
			db.CreateDeploymentParams{
				ReleaseID:     release.ID,
				EnvironmentID: env.ID,
				Status:        "pending",
			},
			nil,
		)
		require.NoError(t, err, "create full deployment")
		fullSteps, err := repo.Queries.ListDeploymentSteps(
			ctx,
			fullRes.Deployment.ID,
		)
		require.NoError(t, err)
		require.Len(t, fullSteps, 3)
		for _, step := range fullSteps {
			require.Equal(t, int64(1), step.Included, "step %d", step.StepIndex)
			require.Empty(t, step.SkipReason, "step %d", step.StepIndex)
		}
		fullSrc, err := repo.Queries.GetDeploymentStepSource(
			ctx,
			fullRes.Deployment.ID,
		)
		require.NoError(t, err)
		require.Empty(t, fullSrc.SelectionJson)
		// Mark full deployment succeeded so the environment slot is free.
		require.NoError(t, repo.Queries.UpdateDeploymentStatus(
			ctx,
			db.UpdateDeploymentStatusParams{
				ID:     fullRes.Deployment.ID,
				Status: "succeeded",
			},
		))

		// 2. Reject invalid selections and confirm transactional rollback.
		for _, tc := range []struct {
			label   string
			req     StepSelectionRequest
			wantErr error
		}{
			{
				label:   "empty indices",
				req:     StepSelectionRequest{SnapshotSHA256: digest, StepIndices: []int{}},
				wantErr: ErrInvalidStepSelection,
			},
			{
				label:   "duplicate index",
				req:     StepSelectionRequest{SnapshotSHA256: digest, StepIndices: []int{0, 0}},
				wantErr: ErrInvalidStepSelection,
			},
			{
				label:   "negative index",
				req:     StepSelectionRequest{SnapshotSHA256: digest, StepIndices: []int{-1}},
				wantErr: ErrInvalidStepSelection,
			},
			{
				label:   "out of range index",
				req:     StepSelectionRequest{SnapshotSHA256: digest, StepIndices: []int{3}},
				wantErr: ErrInvalidStepSelection,
			},
			{
				label:   "stale digest",
				req:     StepSelectionRequest{SnapshotSHA256: "0000", StepIndices: []int{0}},
				wantErr: ErrStaleStepSelection,
			},
			{
				label:   "staging dependency violated",
				req:     StepSelectionRequest{SnapshotSHA256: digest, StepIndices: []int{1}},
				wantErr: ErrInvalidStepSelection,
			},
		} {
			_, err := repo.CreateDeploymentWithSelection(
				ctx,
				db.CreateDeploymentParams{
					ReleaseID:     release.ID,
					EnvironmentID: env.ID,
					Status:        "pending",
				},
				&tc.req,
			)
			require.ErrorIs(t, err, tc.wantErr, "%s", tc.label)
		}

		// Confirm rejected creations rolled back without inserting deployments.
		allDeps, err := repo.Queries.ListDeployments(ctx)
		require.NoError(t, err)
		require.Len(
			t,
			allDeps,
			1,
			"rejected selections must not create deployments",
		)

		// 3. Valid partial selection [2, 0] normalizes to [0, 2], skips index 1,
		// and honors cursor/attempt/completion predicates.
		partialRes, err := repo.CreateDeploymentWithSelection(
			ctx,
			db.CreateDeploymentParams{
				ReleaseID:     release.ID,
				EnvironmentID: env.ID,
				Status:        "pending",
			},
			&StepSelectionRequest{
				SnapshotSHA256: digest,
				StepIndices:    []int{2, 0},
			},
		)
		require.NoError(t, err, "create partial deployment")
		partialID := partialRes.Deployment.ID
		partialSteps, err := repo.Queries.ListDeploymentSteps(ctx, partialID)
		require.NoError(t, err)
		assertSelectedDeploymentSteps(t, partialSteps)

		// Cursor must start at 0, reject attempts for excluded step 1, then move
		// directly to 2 after step 0 succeeds, and complete without step 1.
		cursor, err := repo.Queries.GetDeploymentStepCursor(ctx, partialID)
		require.NoError(t, err)
		require.Equal(t, int64(0), cursor.StepIndex)
		now, err := repo.Queries.CurrentUnixTime(ctx)
		require.NoError(t, err)
		// Excluded step 1 must never accept attempts.
		rows, err := repo.Queries.CreateDeploymentStepAttempt(
			ctx,
			db.CreateDeploymentStepAttemptParams{
				DeploymentID: partialID,
				StepIndex:    1,
				Attempt:      1,
				WaitDeadline: now + 60,
				Now:          now,
			},
		)
		require.NoError(t, err)
		require.Zero(t, rows, "excluded step must not accept attempts")
		// Succeed step 0.
		for _, idx := range []int64{0, 2} {
			if idx == 2 {
				cursor, err = repo.Queries.GetDeploymentStepCursor(
					ctx,
					partialID,
				)
				require.NoError(t, err)
				require.Equal(t, int64(2), cursor.StepIndex)
			}
			rows, err = repo.Queries.CreateDeploymentStepAttempt(
				ctx,
				db.CreateDeploymentStepAttemptParams{
					DeploymentID: partialID,
					StepIndex:    idx,
					Attempt:      1,
					WaitDeadline: now + 60,
					Now:          now,
				},
			)
			require.NoError(t, err)
			require.Equal(t, int64(1), rows, "step %d create", idx)
			rows, err = repo.Queries.StartLocalDeploymentStep(
				ctx,
				db.StartLocalDeploymentStepParams{
					DeploymentID: partialID,
					StepIndex:    idx,
					Attempt:      1,
					Now:          sql.NullInt64{Int64: now, Valid: true},
				},
			)
			require.NoError(t, err)
			require.Equal(t, int64(1), rows, "step %d start", idx)
			rows, err = repo.Queries.FinishLocalDeploymentStep(
				ctx,
				db.FinishLocalDeploymentStepParams{
					DeploymentID: partialID,
					StepIndex:    idx,
					Attempt:      1,
					State:        "succeeded",
					Now:          sql.NullInt64{Int64: now + 1, Valid: true},
				},
			)
			require.NoError(t, err)
			require.Equal(t, int64(1), rows, "step %d finish", idx)
		}
		// Cursor is now empty (sql.ErrNoRows) and FinishCompletedDeployment
		// transitions the deployment to succeeded.
		_, err = repo.Queries.GetDeploymentStepCursor(ctx, partialID)
		require.ErrorIs(t, err, sql.ErrNoRows)
		completed, err := repo.Queries.FinishCompletedDeployment(ctx, partialID)
		require.NoError(t, err)
		require.Equal(t, int64(1), completed)

		// 4. Refresh release with different steps; re-run of partialID must
		// retain its original frozen steps and partial selection [0, 2].
		_, err = repo.Queries.UpdateRelease(
			ctx,
			db.UpdateReleaseParams{
				ID:        release.ID,
				ProjectID: project.ID,
				Version:   release.Version,
				StepsJson: `[{"name":"OnlyNew","script_body":"echo new","container_image":"harbor.durp.info/dockerhub/library/bash:5.2"}]`,
			},
		)
		require.NoError(t, err)
		// Old digest is now rejected on a fresh deployment.
		_, err = repo.CreateDeploymentWithSelection(
			ctx,
			db.CreateDeploymentParams{
				ReleaseID:     release.ID,
				EnvironmentID: env.ID,
				Status:        "pending",
			},
			&StepSelectionRequest{
				SnapshotSHA256: digest,
				StepIndices:    []int{0},
			},
		)
		require.ErrorIs(t, err, ErrStaleStepSelection)
		// Re-run preserves frozen steps and selection.
		rerunRes, err := repo.CreateDeploymentFromDeployment(
			ctx,
			db.CreateDeploymentParams{
				ReleaseID:     release.ID,
				EnvironmentID: env.ID,
				Status:        "pending",
			},
			partialID,
		)
		require.NoError(t, err, "rerun partial deployment")
		rerunSteps, err := repo.Queries.ListDeploymentSteps(
			ctx,
			rerunRes.Deployment.ID,
		)
		require.NoError(t, err)
		assertSelectedDeploymentSteps(t, rerunSteps)
		require.NoError(t, repo.Queries.UpdateDeploymentStatus(
			ctx,
			db.UpdateDeploymentStatusParams{
				ID:     rerunRes.Deployment.ID,
				Status: "succeeded",
			},
		))

		// 5. Protected artifact-gate segment validation.
		gatedDef := []stepdefinition.Definition{
			{
				Kind:            stepdefinition.Script,
				Name:            "Prepare",
				ScriptBody:      "echo prep",
				Interpreter:     "bash",
				ExecutionTarget: "local",
				ContainerImage:  "harbor.durp.info/dockerhub/library/bash:5.2",
				VariableNames:   []string{},
			},
			{
				Kind:                    stepdefinition.Script,
				Name:                    "Plan",
				ScriptBody:              "echo plan",
				Interpreter:             "bash",
				ExecutionTarget:         "local",
				ContainerImage:          "harbor.durp.info/dockerhub/library/bash:5.2",
				ApprovalArtifactPath:    "plan.bin",
				ApprovalReviewPath:      "review.json",
				ApprovalReviewFormat:    "summary",
				RequiresPreviousStaging: &falseVal,
				VariableNames:           []string{},
			},
			{
				Kind:                    stepdefinition.Script,
				Name:                    "Apply",
				ScriptBody:              "echo apply",
				Interpreter:             "bash",
				ExecutionTarget:         "local",
				ContainerImage:          "harbor.durp.info/dockerhub/library/bash:5.2",
				RequiresPreviousStaging: &falseVal,
				VariableNames:           []string{},
			},
		}
		gatedJSONBytes, err := json.Marshal(gatedDef)
		require.NoError(t, err)
		gatedJSON := string(gatedJSONBytes)
		gatedDigest := ReleaseStepsSnapshotSHA256(gatedJSON)
		gatedRel, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
			ProjectID: project.ID,
			Version:   "v2.0.0-gated",
			StepsJson: gatedJSON,
		})
		require.NoError(t, err)
		// Partial inside [1..2] must be rejected even with requires_previous_staging=false.
		for _, bad := range [][]int{{0, 1}, {0, 2}, {2}} {
			_, err := repo.CreateDeploymentWithSelection(
				ctx,
				db.CreateDeploymentParams{
					ReleaseID:     gatedRel.ID,
					EnvironmentID: env.ID,
					Status:        "pending",
				},
				&StepSelectionRequest{
					SnapshotSHA256: gatedDigest,
					StepIndices:    bad,
				},
			)
			require.ErrorIs(
				t,
				err,
				ErrInvalidStepSelection,
				"selection %v",
				bad,
			)
			require.ErrorContains(t, err, "protected artifact approval segment")
		}
		// Excluding the entire protected suffix [0] succeeds and creates no gate run.
		preOnly, err := repo.CreateDeploymentWithSelection(
			ctx,
			db.CreateDeploymentParams{
				ReleaseID:     gatedRel.ID,
				EnvironmentID: env.ID,
				Status:        "pending",
			},
			&StepSelectionRequest{
				SnapshotSHA256: gatedDigest,
				StepIndices:    []int{0},
			},
		)
		require.NoError(t, err, "exclude entire protected suffix")
		_, err = repo.Queries.GetArtifactGateRun(ctx, preOnly.Deployment.ID)
		require.ErrorIs(t, err, sql.ErrNoRows)
		require.NoError(t, repo.Queries.UpdateDeploymentStatus(
			ctx,
			db.UpdateDeploymentStatusParams{
				ID:     preOnly.Deployment.ID,
				Status: "succeeded",
			},
		))
		preview, err := repo.PreviewRollback(ctx, preOnly.Deployment.ID)
		require.NoError(t, err)
		require.Equal(t, fullRes.Deployment.ID, preview.TargetDeploymentID)

		// 6. Mandatory Bash environment verification remains included even when
		// the last release step is excluded.
		verEnv, err := repo.Queries.CreateEnvironment(
			ctx,
			db.CreateEnvironmentParams{
				Name:                       "verified-" + name,
				VerificationType:           "bash",
				VerificationTarget:         "enc:placeholder",
				VerificationTimeoutSeconds: 30,
			},
		)
		require.NoError(t, err)
		verRes, err := repo.CreateDeploymentWithSelection(
			ctx,
			db.CreateDeploymentParams{
				ReleaseID:     gatedRel.ID,
				EnvironmentID: verEnv.ID,
				Status:        "pending",
			},
			&StepSelectionRequest{
				SnapshotSHA256: gatedDigest,
				StepIndices:    []int{0},
			},
		)
		require.NoError(t, err, "create verified partial deployment")
		verSteps, err := repo.Queries.ListDeploymentSteps(
			ctx,
			verRes.Deployment.ID,
		)
		require.NoError(t, err)
		// 3 release steps + 1 appended mandatory verification step.
		require.Len(t, verSteps, 4)
		require.Equal(t, int64(1), verSteps[0].Included)
		require.Zero(t, verSteps[1].Included)
		require.Zero(t, verSteps[2].Included)
		require.Equal(t, int64(1), verSteps[3].Included)
		require.Empty(t, verSteps[3].SkipReason)
	})
}

func assertSelectedDeploymentSteps(t *testing.T, steps []db.DeploymentStep) {
	t.Helper()
	require.Len(t, steps, 3)
	require.Equal(t, int64(1), steps[0].Included)
	require.Zero(t, steps[1].Included)
	require.Equal(t, StepSkipReasonOperatorExcluded, steps[1].SkipReason)
	require.Equal(t, int64(1), steps[2].Included)
}
