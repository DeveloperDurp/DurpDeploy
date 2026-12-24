package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/stepdefinition"
)

const testPinnedContainerImage = "docker.io/library/alpine@sha256:ce64758a109eb420d874a118f87920e625e12d3634e03b4a5573fd9f6e5d3507"

func TestDeploymentStepRetryAcrossDatabases(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, name string) {
		conn := OpenRepositoryDatabase(t, name)
		repo := New(conn)
		box, err := secret.NewBox(testSecretKey(t))
		if err != nil {
			t.Fatalf("secret box: %v", err)
		}
		repo.secrets = box
		ctx := t.Context()

		project, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
			Name: "Step Retry " + name,
		})
		if err != nil {
			t.Fatalf("create project: %v", err)
		}
		env, err := repo.Queries.CreateEnvironment(
			ctx,
			db.CreateEnvironmentParams{Name: "Prod " + name},
		)
		if err != nil {
			t.Fatalf("create env: %v", err)
		}
		actor, err := repo.Queries.CreateUser(ctx, db.CreateUserParams{
			Email:        "deployer-" + name + "@example.com",
			PasswordHash: "hash",
			Name:         "Deployer",
			Role:         "deployer",
		})
		if err != nil {
			t.Fatalf("create actor: %v", err)
		}

		// Seed a project secret variable that will be rotated after failure.
		secretVar, err := repo.CreateVariable(ctx, db.CreateVariableParams{
			ProjectID: project.ID,
			Name:      "API_TOKEN",
			Value: sql.NullString{
				String: "original-secret-v1",
				Valid:  true,
			},
			Secret: 1,
		})
		if err != nil {
			t.Fatalf("create secret variable: %v", err)
		}

		// Create 3 steps: A (step 0), B (step 1, default requires staging),
		// C (step 2, explicitly independent).
		stepsJSON, err := json.Marshal([]stepdefinition.Definition{
			{
				Kind:            "script",
				Name:            "Step A",
				ScriptBody:      "echo A",
				Interpreter:     "bash",
				ExecutionTarget: "local",
				ContainerImage:  testPinnedContainerImage,
				TimeoutSeconds:  60,
				MaxRetries:      1,
				NetworkMode:     "none",
			},
			{
				Kind:            "script",
				Name:            "Step B",
				ScriptBody:      "echo B",
				Interpreter:     "bash",
				ExecutionTarget: "local",
				ContainerImage:  testPinnedContainerImage,
				TimeoutSeconds:  60,
				NetworkMode:     "none",
			},
			{
				Kind:            "script",
				Name:            "Step C",
				ScriptBody:      "echo C",
				Interpreter:     "bash",
				ExecutionTarget: "local",
				ContainerImage:  testPinnedContainerImage,
				TimeoutSeconds:  90,
				MaxRetries:      2,
				NetworkMode:     "none",
				RequiresPreviousStaging: stepdefinition.RequiresPreviousStagingPtr(
					false,
				),
			},
		})
		if err != nil {
			t.Fatalf("marshal steps: %v", err)
		}
		release, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
			ProjectID: project.ID,
			Version:   "1.0.0",
			StepsJson: string(stepsJSON),
		})
		if err != nil {
			t.Fatalf("create release: %v", err)
		}
		varRows, err := repo.PrepareReleaseVariables(ctx, project.ID)
		if err != nil {
			t.Fatalf("prepare release variables: %v", err)
		}
		if err := InsertPreparedReleaseVariables(
			ctx, repo.Queries, release.ID, varRows,
		); err != nil {
			t.Fatalf("insert release variables: %v", err)
		}
		created, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
			ReleaseID:     release.ID,
			EnvironmentID: env.ID,
			Status:        "pending",
		})
		if err != nil {
			t.Fatalf("create source deployment: %v", err)
		}
		sourceID := created.Deployment.ID

		// Simulate A succeeded, B succeeded, C failed, and deployment failed cleanly.
		markStepState(t, repo, sourceID, 0, "Step A", "succeeded")
		markStepState(t, repo, sourceID, 1, "Step B", "succeeded")
		markStepState(t, repo, sourceID, 2, "Step C", "failed")
		finishDeploymentClean(t, repo, sourceID, env.ID, "failed")

		// Rotate the project secret variable after failure.
		if _, err := repo.UpdateVariable(ctx, db.UpdateVariableParams{
			ID:     secretVar.ID,
			Name:   "API_TOKEN",
			Value:  sql.NullString{String: "rotated-secret-v2", Valid: true},
			Secret: 1,
		}); err != nil {
			t.Fatalf("update variable: %v", err)
		}

		// 1. Cleanup barrier refusal: unconfirmed container create intent blocks retry.
		if _, err := conn.ExecContext(
			ctx,
			"INSERT INTO container_create_intents (deployment_id, namespace, object_kind, object_name) VALUES (?, ?, 'container', 'stuck-c')",
			sourceID, "ns-stuck",
		); err != nil {
			t.Fatalf("insert stuck create intent: %v", err)
		}
		retry := DeploymentStepRetryRequest{
			SourceDeploymentID: sourceID,
			StepIndex:          2,
			ActorUserID:        sql.NullInt64{Int64: actor.ID, Valid: true},
		}
		_, err = repo.CreateDeploymentStepRetry(ctx, retry)
		if !errors.Is(err, ErrStepRetryCleanupUnconfirmed) {
			t.Fatalf(
				"stuck intent err = %v, want ErrStepRetryCleanupUnconfirmed",
				err,
			)
		}
		if _, err := conn.ExecContext(
			ctx,
			"DELETE FROM container_create_intents WHERE deployment_id = ?",
			sourceID,
		); err != nil {
			t.Fatalf("clear stuck create intent: %v", err)
		}

		// The race below does not guarantee a failure at the environment lock.
		if name == "SQLite" {
			if _, err := conn.ExecContext(ctx, `CREATE TRIGGER reject_retry_lock
BEFORE UPDATE ON environments
BEGIN SELECT RAISE(ABORT, 'retry lock rejected'); END`); err != nil {
				t.Fatal(err)
			}
			_, err := repo.CreateDeploymentStepRetry(ctx, retry)
			if err == nil ||
				!strings.Contains(err.Error(), "retry lock rejected") {
				t.Fatalf("expected environment lock error, got %v", err)
			}
			if _, err := conn.ExecContext(
				ctx, "DROP TRIGGER reject_retry_lock",
			); err != nil {
				t.Fatal(err)
			}
		}

		// 2. Concurrent duplicate retry race: exactly 1 succeeds, others get ErrStepRetryActiveConflict.
		const racers = 4
		results := make([]DeploymentStepRetryResult, racers)
		errs := make([]error, racers)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range racers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				results[idx], errs[idx] = repo.CreateDeploymentStepRetry(
					ctx,
					retry,
				)
			}(i)
		}
		close(start)
		wg.Wait()

		winners := 0
		conflicts := 0
		var child DeploymentStepRetryResult
		for i := range racers {
			switch {
			case errs[i] == nil:
				winners++
				child = results[i]
			case errors.Is(errs[i], ErrStepRetryActiveConflict):
				conflicts++
			default:
				t.Fatalf("racer %d unexpected error: %v", i, errs[i])
			}
		}
		if winners != 1 || conflicts != racers-1 {
			t.Fatalf("race winners=%d conflicts=%d, want 1 and %d",
				winners, conflicts, racers-1)
		}

		// 3. Verify encrypted variable capture preserved original secret despite rotation.
		childVars, err := repo.ListDeploymentVariables(ctx, child.Deployment.ID)
		if err != nil {
			t.Fatalf("list child variables: %v", err)
		}
		foundOrig := false
		for _, v := range childVars {
			if v.Name == "API_TOKEN" {
				if v.Value.String != "original-secret-v1" {
					t.Fatalf(
						"child API_TOKEN = %q, want original-secret-v1",
						v.Value.String,
					)
				}
				foundOrig = true
			}
		}
		if !foundOrig {
			t.Fatal("child variable snapshot missing API_TOKEN")
		}

		// 4. Verify child step inclusion mask & preserved execution settings.
		childSteps, err := repo.Queries.ListDeploymentSteps(
			ctx,
			child.Deployment.ID,
		)
		if err != nil {
			t.Fatalf("list child steps: %v", err)
		}
		if len(childSteps) != 3 {
			t.Fatalf("child steps len = %d, want 3", len(childSteps))
		}
		if childSteps[0].Included != 0 ||
			childSteps[0].SkipReason != StepSkipOutsideRetry ||
			childSteps[1].Included != 0 ||
			childSteps[1].SkipReason != StepSkipOutsideRetry ||
			childSteps[2].Included != 1 ||
			childSteps[2].SkipReason != "" ||
			childSteps[2].TimeoutSeconds != 90 ||
			childSteps[2].MaxRetries != 2 {
			t.Fatalf("unexpected child step mask/settings: %+v", childSteps)
		}

		// 5. Slot remains held while child has unconfirmed cleanup,
		// then releases once cleanup is confirmed.
		if _, err := conn.ExecContext(
			ctx,
			"UPDATE deployments SET status = ?, container_namespace = ? WHERE id = ?",
			"cleanup_unconfirmed", "ns-child-stuck", child.Deployment.ID,
		); err != nil {
			t.Fatalf("set child stuck cleanup: %v", err)
		}
		markStepState(t, repo, child.Deployment.ID, 2, "Step C", "failed")
		// Retrying source while child's cleanup is unconfirmed must still hit active slot conflict!
		_, err = repo.CreateDeploymentStepRetry(ctx, retry)
		if !errors.Is(err, ErrStepRetryActiveConflict) {
			t.Fatalf(
				"source retry during child unconfirmed cleanup err = %v, want ErrStepRetryActiveConflict",
				err,
			)
		}

		// Confirm cleanup on child -> slot releases automatically, chained retry gets sequence 2.
		if _, err := conn.ExecContext(
			ctx,
			"UPDATE deployments SET container_namespace = NULL, cleanup_confirmed_at = 1700000001 WHERE id = ?",
			child.Deployment.ID,
		); err != nil {
			t.Fatalf("clear child namespace: %v", err)
		}
		finishDeploymentClean(t, repo, child.Deployment.ID, env.ID, "failed")

		child2, err := repo.CreateDeploymentStepRetry(
			ctx,
			DeploymentStepRetryRequest{
				SourceDeploymentID: child.Deployment.ID,
				StepIndex:          2,
				ActorUserID:        sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		)
		if err != nil {
			t.Fatalf("chained retry failed: %v", err)
		}
		if child2.Retry.RootDeploymentID != sourceID ||
			child2.Retry.SourceDeploymentID != child.Deployment.ID ||
			child2.Retry.RetrySequence != 2 {
			t.Fatalf("unexpected chained retry lineage: %+v", child2.Retry)
		}
		finishDeploymentClean(
			t,
			repo,
			child2.Deployment.ID,
			env.ID,
			"succeeded",
		)

		// 6. Verify lineage preserved after completion and partial success does
		// NOT unlock whole-release promotion, deployed-version, or rollback!
		lineage, err := repo.DeploymentStepRetryLineage(ctx, sourceID)
		if err != nil {
			t.Fatalf("lineage: %v", err)
		}
		if len(lineage.Retries) != 2 {
			t.Fatalf("lineage retries = %d, want 2", len(lineage.Retries))
		}
		if _, err := repo.Queries.GetLatestSuccessfulDeploymentForReleaseEnv(
			ctx,
			db.GetLatestSuccessfulDeploymentForReleaseEnvParams{
				ReleaseID: release.ID, EnvironmentID: env.ID,
			},
		); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf(
				"step retry unlocked release promotion: err = %v, want ErrNoRows",
				err,
			)
		}
		if _, err := repo.Queries.GetLatestSuccessfulDeploymentForProjectEnv(
			ctx,
			db.GetLatestSuccessfulDeploymentForProjectEnvParams{
				ProjectID: project.ID, EnvironmentID: env.ID,
			},
		); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf(
				"step retry appeared as deployed version: err = %v, want ErrNoRows",
				err,
			)
		}
		// Different-release rollback + dashboard attention isolation:
		// Create a newer release v2 that fails on env, then run a successful
		// step retry of older v1. The v1 partial retry must NOT become a
		// rollback target for v2 AND must NOT clear v2 from dashboard attention!
		relV2, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
			ProjectID: project.ID,
			Version:   "2.0.0-" + name,
			StepsJson: string(stepsJSON),
		})
		if err != nil {
			t.Fatalf("create v2 release: %v", err)
		}
		depV2, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
			ReleaseID:     relV2.ID,
			EnvironmentID: env.ID,
			Status:        "pending",
		})
		if err != nil {
			t.Fatalf("create v2 deployment: %v", err)
		}
		markStepState(t, repo, depV2.Deployment.ID, 0, "Step A", "failed")
		finishDeploymentClean(t, repo, depV2.Deployment.ID, env.ID, "failed")
		if _, err := repo.Queries.GetRollbackTarget(
			ctx,
			depV2.Deployment.ID,
		); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf(
				"different-release rollback picked step retry child: err = %v, want ErrNoRows",
				err,
			)
		}
		// Now run a NEWER successful single-step retry of v1 after v2 failed.
		// Repeated failed step retries on v1 must neither displace nor clutter
		// dashboard attention alongside the newer failed v2 deployment.
		failedV1AfterV2, err := repo.CreateDeploymentStepRetry(
			ctx,
			DeploymentStepRetryRequest{
				SourceDeploymentID: sourceID,
				StepIndex:          2,
				ActorUserID:        sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		)
		if err != nil {
			t.Fatalf("failed v1 retry after v2 failure: %v", err)
		}
		finishDeploymentClean(
			t,
			repo,
			failedV1AfterV2.Deployment.ID,
			env.ID,
			"failed",
		)
		v1AfterV2, err := repo.CreateDeploymentStepRetry(
			ctx,
			DeploymentStepRetryRequest{
				SourceDeploymentID: sourceID,
				StepIndex:          2,
				ActorUserID:        sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		)
		if err != nil {
			t.Fatalf("v1 retry after v2 failure: %v", err)
		}
		finishDeploymentClean(
			t,
			repo,
			v1AfterV2.Deployment.ID,
			env.ID,
			"succeeded",
		)
		attention, err := repo.Queries.ListDashboardDeployments(
			ctx,
			db.ListDashboardDeploymentsParams{
				IsAdmin:  1,
				UserID:   actor.ID,
				Section:  "attention",
				RowLimit: 20,
			},
		)
		if err != nil {
			t.Fatalf("list dashboard attention: %v", err)
		}
		foundV2Attention := false
		for _, row := range attention {
			if row.ID == depV2.Deployment.ID {
				foundV2Attention = true
			}
			if row.ID == child.Deployment.ID ||
				row.ID == failedV1AfterV2.Deployment.ID {
				t.Fatalf(
					"failed step-retry child #%d must not appear in dashboard attention: %+v",
					row.ID,
					attention,
				)
			}
		}
		if !foundV2Attention {
			t.Fatalf(
				"newer failed v2 deployment #%d was cleared from dashboard attention by v1 step retry #%d: %+v",
				depV2.Deployment.ID,
				v1AfterV2.Deployment.ID,
				attention,
			)
		}
		// Also verify pending_approval child already has excluded skip markers at creation
		// AND still appears in dashboard attention while awaiting approval.
		pendingChild, err := repo.CreateDeploymentStepRetry(
			ctx,
			DeploymentStepRetryRequest{
				SourceDeploymentID: sourceID,
				StepIndex:          2,
				ActorUserID:        sql.NullInt64{Int64: actor.ID, Valid: true},
				RequiresApproval:   true,
			},
		)
		if err != nil {
			t.Fatalf("create pending_approval child: %v", err)
		}
		approvalAttention, err := repo.Queries.ListDashboardDeployments(
			ctx,
			db.ListDashboardDeploymentsParams{
				IsAdmin:  1,
				UserID:   actor.ID,
				Section:  "attention",
				RowLimit: 20,
			},
		)
		if err != nil {
			t.Fatalf("list dashboard attention with approval retry: %v", err)
		}
		foundPendingApproval := false
		for _, row := range approvalAttention {
			if row.ID == pendingChild.Deployment.ID {
				foundPendingApproval = true
				break
			}
		}
		if !foundPendingApproval {
			t.Fatalf(
				"pending_approval step-retry child #%d missing from dashboard attention: %+v",
				pendingChild.Deployment.ID,
				approvalAttention,
			)
		}
		pendingLogs, err := repo.Queries.ListDeploymentLogsByDeployment(
			ctx,
			pendingChild.Deployment.ID,
		)
		if err != nil {
			t.Fatalf("list pending_approval child logs: %v", err)
		}
		pendingExcluded := 0
		for _, l := range pendingLogs {
			if l.StepIndex.Valid &&
				(l.StepIndex.Int64 == 0 || l.StepIndex.Int64 == 1) &&
				!l.StepState.Valid &&
				strings.Contains(l.Line, "outside_retry") {
				pendingExcluded++
			}
		}
		if pendingExcluded != 2 {
			t.Fatalf(
				"pending_approval child excluded markers = %d, want 2: %+v",
				pendingExcluded, pendingLogs,
			)
		}
		finishDeploymentClean(
			t,
			repo,
			pendingChild.Deployment.ID,
			env.ID,
			"rejected",
		)

		panels, err := repo.Queries.ListProjectPanelDeployments(
			ctx,
			db.ListProjectPanelDeploymentsParams{
				ProjectIds:     []int64{project.ID},
				EnvironmentIds: []int64{env.ID},
			},
		)
		if err != nil {
			t.Fatalf("list project panels: %v", err)
		}
		foundRetryPanel := false
		for _, p := range panels {
			if p.Deployment.ID == child2.Deployment.ID {
				foundRetryPanel = true
				if p.IsStepRetry != 1 {
					t.Fatalf(
						"panel row is_step_retry = %d, want 1",
						p.IsStepRetry,
					)
				}
			}
		}
		if !foundRetryPanel {
			t.Fatalf(
				"child retry #%d missing from panel history",
				child2.Deployment.ID,
			)
		}

		// 7. Dependent later step (step 1 has default requires_previous_staging=true) refused.
		markStepState(t, repo, sourceID, 1, "Step B", "failed")
		_, err = repo.CreateDeploymentStepRetry(ctx, DeploymentStepRetryRequest{
			SourceDeploymentID: sourceID,
			StepIndex:          1,
		})
		if !errors.Is(err, ErrStepRetryStagingRequired) {
			t.Fatalf(
				"dependent step 1 err = %v, want ErrStepRetryStagingRequired",
				err,
			)
		}

		// 8. Standalone first step (step 0) allowed even with default
		// requires_previous_staging=true, plus SQL Server-safe Idempotency-Key
		// creation, replay, and conflicting reuse across all backends.
		markStepState(t, repo, sourceID, 0, "Step A", "failed")
		idempKey := "key-step-retry-" + name
		idempReq, err := NewIdempotencyRequest(
			actor.ID,
			project.ID,
			"step_retry",
			idempKey,
			map[string]any{"source": sourceID, "step": 0},
		)
		if err != nil {
			t.Fatalf("new idempotency request: %v", err)
		}
		step0Child, err := repo.CreateDeploymentStepRetry(
			ctx,
			DeploymentStepRetryRequest{
				SourceDeploymentID: sourceID,
				StepIndex:          0,
				ActorUserID:        sql.NullInt64{Int64: actor.ID, Valid: true},
				Idempotency:        idempReq,
			},
		)
		if err != nil {
			t.Fatalf("step 0 keyed retry failed: %v", err)
		}
		replayed, err := repo.LookupIdempotency(ctx, idempReq)
		if err != nil || len(replayed) == 0 {
			t.Fatalf(
				"keyed retry replay = %q, err = %v",
				string(replayed),
				err,
			)
		}
		conflictReq, err := NewIdempotencyRequest(
			actor.ID,
			project.ID,
			"step_retry",
			idempKey,
			map[string]any{"source": sourceID, "step": 2},
		)
		if err != nil {
			t.Fatalf("new conflict idempotency request: %v", err)
		}
		if _, err := repo.LookupIdempotency(ctx, conflictReq); !errors.Is(
			err,
			ErrIdempotencyConflict,
		) {
			t.Fatalf(
				"conflicting idempotency err = %v, want ErrIdempotencyConflict",
				err,
			)
		}

		// Queued cancellation on a step-retry child must write outside_retry
		// (NULL state) for excluded steps and cancelled only for included step.
		// First confirm an overlapping step-2 retry of the same root is rejected.
		if _, err := repo.CreateDeploymentStepRetry(
			ctx,
			DeploymentStepRetryRequest{
				SourceDeploymentID: sourceID,
				StepIndex:          2,
				ActorUserID:        sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		); !errors.Is(err, ErrStepRetryActiveConflict) {
			t.Fatalf(
				"overlapping same-root retry err = %v, want conflict",
				err,
			)
		}
		// Retry a separate failed deployment in the same environment so it
		// queues behind step0Child without overlapping step0Child's root.
		queuedSourceRes, err := repo.CreateDeployment(
			ctx,
			db.CreateDeploymentParams{
				ReleaseID:     release.ID,
				EnvironmentID: env.ID,
				Status:        "pending",
			},
		)
		if err != nil {
			t.Fatalf("create queued source deployment: %v", err)
		}
		markStepState(
			t,
			repo,
			queuedSourceRes.Deployment.ID,
			2,
			"Step C",
			"failed",
		)
		finishDeploymentClean(
			t,
			repo,
			queuedSourceRes.Deployment.ID,
			env.ID,
			"failed",
		)
		queuedChild, err := repo.CreateDeploymentStepRetry(
			ctx,
			DeploymentStepRetryRequest{
				SourceDeploymentID: queuedSourceRes.Deployment.ID,
				StepIndex:          2,
				ActorUserID:        sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		)
		if err != nil {
			t.Fatalf("queued retry creation failed: %v", err)
		}
		if queuedChild.Deployment.Status != "queued" {
			t.Fatalf(
				"second active env deployment status = %q, want queued",
				queuedChild.Deployment.Status,
			)
		}
		if err := repo.CancelQueuedDeployment(
			ctx, queuedChild.Deployment.ID,
		); err != nil {
			t.Fatalf("cancel queued retry: %v", err)
		}
		queuedLogs, err := repo.Queries.ListDeploymentLogsByDeployment(
			ctx, queuedChild.Deployment.ID,
		)
		if err != nil {
			t.Fatalf("list queued child logs: %v", err)
		}
		queuedCounts := map[int64]int{}
		for _, log := range queuedLogs {
			if !log.StepIndex.Valid {
				continue
			}
			idx := log.StepIndex.Int64
			queuedCounts[idx]++
			if idx == 2 {
				if !log.StepState.Valid || log.StepState.String != "cancelled" {
					t.Fatalf(
						"selected queued step log = %+v, want cancelled",
						log,
					)
				}
			} else {
				if log.StepState.Valid {
					t.Fatalf("excluded queued step %d got state %q, want NULL",
						idx, log.StepState.String)
				}
				if !strings.Contains(log.Line, "outside_retry") {
					t.Fatalf("excluded queued step %d line = %q, want outside_retry",
						idx, log.Line)
				}
			}
		}
		if len(queuedCounts) != 3 ||
			queuedCounts[0] != 1 ||
			queuedCounts[1] != 1 ||
			queuedCounts[2] != 1 {
			t.Fatalf(
				"queued retry step log counts = %+v, want exactly 1 each for steps 0, 1, 2",
				queuedCounts,
			)
		}

		finishDeploymentClean(
			t,
			repo,
			step0Child.Deployment.ID,
			env.ID,
			"succeeded",
		)

		// 9. Standalone 1-step local retry populates Selection on GET lineage
		// AND mixed Ansible check-mode deployment allows retrying a failed script step.
		testStandaloneSelectionAndMixedCheckMode(
			t,
			repo,
			project.ID,
			env.ID,
			actor.ID,
			name,
		)

		// 10. Remote two-agent fan-out pinning: QueueRemoteStepRuns only queues pinned target.
		testRemoteTargetPinning(t, repo, project.ID, env.ID, name)

		// 11. Whole-deployment repeats from a single-step retry child are refused,
		// while repeats from the original source deployment still succeed.
		if _, err := repo.CreateDeploymentFromDeployment(
			ctx,
			db.CreateDeploymentParams{
				ReleaseID:     release.ID,
				EnvironmentID: env.ID,
				Status:        "pending",
			},
			child2.Deployment.ID,
		); !errors.Is(err, ErrStepRetryWholeDeploymentRepeat) {
			t.Fatalf(
				"whole-deployment repeat from step retry child err = %v, want ErrStepRetryWholeDeploymentRepeat",
				err,
			)
		}
		origRepeat, err := repo.CreateDeploymentFromDeployment(
			ctx,
			db.CreateDeploymentParams{
				ReleaseID:     release.ID,
				EnvironmentID: env.ID,
				Status:        "pending",
			},
			sourceID,
		)
		if err != nil {
			t.Fatalf(
				"whole-deployment repeat from original source failed: %v",
				err,
			)
		}
		finishDeploymentClean(
			t,
			repo,
			origRepeat.Deployment.ID,
			env.ID,
			"succeeded",
		)

		// 12. Concurrent cancellations of pending_approval step retries in two
		// environments stay scoped to each locked environment (no MSSQL deadlock).
		testConcurrentCrossEnvStepRetryCancellation(
			t,
			repo,
			project.ID,
			release.ID,
			actor.ID,
			name,
		)

		// 13. DeleteRelease succeeds cleanly even with step retries & slots.
		if err := repo.DeleteRelease(ctx, project.ID, release.ID); err != nil {
			t.Fatalf("delete release with step retries: %v", err)
		}
	})
}

func testConcurrentCrossEnvStepRetryCancellation(
	t *testing.T,
	repo *Repository,
	projectID, releaseID, actorID int64,
	suffix string,
) {
	t.Helper()
	ctx := t.Context()
	envA, err := repo.Queries.CreateEnvironment(ctx, db.CreateEnvironmentParams{
		Name: "retry-env-a-" + suffix,
	})
	if err != nil {
		t.Fatalf("create envA: %v", err)
	}
	envB, err := repo.Queries.CreateEnvironment(ctx, db.CreateEnvironmentParams{
		Name: "retry-env-b-" + suffix,
	})
	if err != nil {
		t.Fatalf("create envB: %v", err)
	}
	seedFailedSource := func(envID int64) int64 {
		res, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
			ReleaseID:     releaseID,
			EnvironmentID: envID,
			Status:        "pending",
		})
		if err != nil {
			t.Fatalf("create source in env %d: %v", envID, err)
		}
		markStepState(t, repo, res.Deployment.ID, 0, "Step A", "failed")
		finishDeploymentClean(t, repo, res.Deployment.ID, envID, "failed")
		return res.Deployment.ID
	}
	srcA := seedFailedSource(envA.ID)
	srcB := seedFailedSource(envB.ID)

	for round := range 8 {
		childA, err := repo.CreateDeploymentStepRetry(
			ctx,
			DeploymentStepRetryRequest{
				SourceDeploymentID: srcA,
				StepIndex:          0,
				ActorUserID:        sql.NullInt64{Int64: actorID, Valid: true},
				RequiresApproval:   true,
			},
		)
		if err != nil {
			t.Fatalf("round %d create envA retry: %v", round, err)
		}
		childB, err := repo.CreateDeploymentStepRetry(
			ctx,
			DeploymentStepRetryRequest{
				SourceDeploymentID: srcB,
				StepIndex:          0,
				ActorUserID:        sql.NullInt64{Int64: actorID, Valid: true},
				RequiresApproval:   true,
			},
		)
		if err != nil {
			t.Fatalf("round %d create envB retry: %v", round, err)
		}

		start := make(chan struct{})
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		for _, id := range []int64{childA.Deployment.ID, childB.Deployment.ID} {
			wg.Add(1)
			go func(depID int64) {
				defer wg.Done()
				<-start
				errs <- repo.CancelQueuedDeployment(ctx, depID)
			}(id)
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf(
					"round %d concurrent cross-env retry cancel failed: %v",
					round,
					err,
				)
			}
		}
	}
	_ = projectID
}

func testStandaloneSelectionAndMixedCheckMode(
	t *testing.T,
	repo *Repository,
	projectID, envID, actorID int64,
	suffix string,
) {
	t.Helper()
	ctx := t.Context()
	// 1-step standalone local retry must populate Selection on lineage read.
	oneStepJSON, err := json.Marshal([]stepdefinition.Definition{{
		Kind:            "script",
		Name:            "Only step",
		ScriptBody:      "echo only",
		Interpreter:     "bash",
		ExecutionTarget: "local",
		ContainerImage:  testPinnedContainerImage,
		NetworkMode:     "none",
	}})
	if err != nil {
		t.Fatal(err)
	}
	oneRel, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: projectID,
		Version:   "1-step-" + suffix,
		StepsJson: string(oneStepJSON),
	})
	if err != nil {
		t.Fatal(err)
	}
	oneDep, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID:     oneRel.ID,
		EnvironmentID: envID,
		Status:        "pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	markStepState(t, repo, oneDep.Deployment.ID, 0, "Only step", "failed")
	finishDeploymentClean(t, repo, oneDep.Deployment.ID, envID, "failed")
	oneRetry, err := repo.CreateDeploymentStepRetry(
		ctx,
		DeploymentStepRetryRequest{
			SourceDeploymentID: oneDep.Deployment.ID,
			StepIndex:          0,
			ActorUserID:        sql.NullInt64{Int64: actorID, Valid: true},
		},
	)
	if err != nil {
		t.Fatalf("1-step local retry failed: %v", err)
	}
	if len(oneRetry.Selection) != 1 || !oneRetry.Selection[0].Included {
		t.Fatalf(
			"1-step retry selection = %+v, want 1 included",
			oneRetry.Selection,
		)
	}
	finishDeploymentClean(t, repo, oneRetry.Deployment.ID, envID, "succeeded")

	// Mixed Ansible check-mode deployment: retrying failed script step 0 must succeed.
	ansibleCfg := &stepdefinition.Ansible{
		Connection: "local",
		Playbook:   "- hosts: localhost\n  tasks: []\n",
		Inventory:  "all:\n  hosts:\n    localhost: {}\n",
	}
	mixedJSON, err := json.Marshal([]stepdefinition.Definition{
		{
			Kind:            "script",
			Name:            "Preflight script",
			ScriptBody:      "echo preflight",
			Interpreter:     "bash",
			ExecutionTarget: "local",
			ContainerImage:  testPinnedContainerImage,
			NetworkMode:     "none",
		},
		{
			Kind:            stepdefinition.AnsibleKind,
			Name:            "Configure host",
			ExecutionTarget: "local",
			ContainerImage:  testPinnedContainerImage,
			NetworkMode:     "none",
			Ansible:         ansibleCfg,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	mixedRel, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: projectID,
		Version:   "mixed-check-" + suffix,
		StepsJson: string(mixedJSON),
	})
	if err != nil {
		t.Fatal(err)
	}
	mixedDep, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID:        mixedRel.ID,
		EnvironmentID:    envID,
		Status:           "pending",
		AnsibleCheckMode: sql.NullInt64{Int64: 1, Valid: true},
	})
	if err != nil {
		t.Fatalf("create mixed check-mode deployment: %v", err)
	}
	markStepState(
		t,
		repo,
		mixedDep.Deployment.ID,
		0,
		"Preflight script",
		"failed",
	)
	finishDeploymentClean(t, repo, mixedDep.Deployment.ID, envID, "failed")
	mixedRetry, err := repo.CreateDeploymentStepRetry(
		ctx,
		DeploymentStepRetryRequest{
			SourceDeploymentID: mixedDep.Deployment.ID,
			StepIndex:          0,
			ActorUserID:        sql.NullInt64{Int64: actorID, Valid: true},
		},
	)
	if err != nil {
		t.Fatalf("mixed check-mode script retry failed: %v", err)
	}
	finishDeploymentClean(t, repo, mixedRetry.Deployment.ID, envID, "succeeded")
}

func testRemoteTargetPinning(
	t *testing.T,
	repo *Repository,
	projectID, envID int64,
	suffix string,
) {
	t.Helper()
	ctx := t.Context()
	for _, agentID := range []string{"agent-a-" + suffix, "agent-b-" + suffix} {
		seedEligibleTestAgent(t, repo, agentID, envID, "web")
	}
	stepsJSON, err := json.Marshal([]stepdefinition.Definition{
		{
			Kind:               "script",
			Name:               "Remote fan-out",
			ScriptBody:         "echo remote",
			Interpreter:        "bash",
			ExecutionTarget:    "agent",
			AgentExecutionMode: "host",
			AgentSelectors:     []string{"web"},
			TimeoutSeconds:     60,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	release, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: projectID,
		Version:   "2.0.0",
		StepsJson: string(stepsJSON),
	})
	if err != nil {
		t.Fatal(err)
	}
	dep, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID:     release.ID,
		EnvironmentID: envID,
		Status:        "pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	sourceID := dep.Deployment.ID
	if _, err := repo.StartLocalDeployment(ctx, sourceID); err != nil {
		t.Fatal(err)
	}
	queued, err := repo.QueueRemoteStepRuns(ctx, sourceID, 0)
	if err != nil || queued != 2 {
		t.Fatalf("source fan-out queued=%d err=%v, want 2", queued, err)
	}
	// agent-a succeeded, agent-b failed.
	if _, err := repo.DB.ExecContext(
		ctx,
		"UPDATE remote_step_runs SET state = 'succeeded' WHERE deployment_id = ? AND agent_id = ?",
		sourceID, "agent-a-"+suffix,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		"UPDATE remote_step_runs SET state = 'failed' WHERE deployment_id = ? AND agent_id = ?",
		sourceID, "agent-b-"+suffix,
	); err != nil {
		t.Fatal(err)
	}
	finishDeploymentClean(t, repo, sourceID, envID, "failed")

	// Missing agent_id -> invalid selection (422).
	if _, err := repo.CreateDeploymentStepRetry(ctx, DeploymentStepRetryRequest{
		SourceDeploymentID: sourceID, StepIndex: 0,
	}); !errors.Is(err, ErrStepRetryInvalidSelection) {
		t.Fatalf(
			"missing remote agent err = %v, want ErrStepRetryInvalidSelection",
			err,
		)
	}
	// Succeeded agent -> step not failed (409).
	if _, err := repo.CreateDeploymentStepRetry(ctx, DeploymentStepRetryRequest{
		SourceDeploymentID: sourceID, StepIndex: 0, AgentID: "agent-a-" + suffix,
	}); !errors.Is(err, ErrStepRetryStepNotFailed) {
		t.Fatalf(
			"succeeded remote agent err = %v, want ErrStepRetryStepNotFailed",
			err,
		)
	}
	// Failed agent -> creates pinned child.
	retry, err := repo.CreateDeploymentStepRetry(
		ctx,
		DeploymentStepRetryRequest{
			SourceDeploymentID: sourceID, StepIndex: 0, AgentID: "agent-b-" + suffix,
		},
	)
	if err != nil {
		t.Fatalf("remote step retry: %v", err)
	}
	if _, err := repo.StartLocalDeployment(ctx, retry.Deployment.ID); err != nil {
		t.Fatal(err)
	}
	childQueued, err := repo.QueueRemoteStepRuns(ctx, retry.Deployment.ID, 0)
	if err != nil || childQueued != 1 {
		t.Fatalf("retry child queued=%d err=%v, want 1", childQueued, err)
	}
	runs, err := repo.Queries.ListRemoteStepRuns(
		ctx,
		db.ListRemoteStepRunsParams{
			DeploymentID: retry.Deployment.ID, StepIndex: 0,
		},
	)
	if err != nil || len(runs) != 1 || runs[0].AgentID != "agent-b-"+suffix {
		t.Fatalf("retry child remote runs = %+v, want only agent-b", runs)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		"UPDATE remote_step_runs SET state = 'succeeded' WHERE deployment_id = ?",
		retry.Deployment.ID,
	); err != nil {
		t.Fatal(err)
	}
	finishDeploymentClean(t, repo, retry.Deployment.ID, envID, "succeeded")
}

func seedEligibleTestAgent(
	t *testing.T,
	repo *Repository,
	agentID string,
	envID int64,
	label string,
) {
	t.Helper()
	ctx := t.Context()
	certPin := sha256.Sum256([]byte("cert-pin-" + agentID))
	agentPin := sha256.Sum256([]byte("agent-pin-" + agentID))
	serverPin := sha256.Sum256([]byte("server-pin-" + agentID))
	if _, err := repo.DB.ExecContext(
		ctx,
		`INSERT INTO agents
		 (id, name, endpoint, status, certificate_pem, certificate_fingerprint, encrypted_identity)
		 VALUES (?, ?, ?, 'active', 'certificate', ?, 'cipher')`,
		agentID, agentID, fmt.Sprintf("https://%s.example:23187", agentID),
		hex.EncodeToString(certPin[:]),
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		`INSERT INTO agent_pairings
		 (agent_id, pairing_code_hash, agent_public_identity, agent_pin,
		  server_public_identity, server_pin, encrypted_identity, state, expires_at, paired_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, 'paired', 4102444800, 100)`,
		agentID, agentPin[:], "pub-"+agentID, hex.EncodeToString(agentPin[:]),
		"srv-"+agentID, hex.EncodeToString(serverPin[:]), "cipher",
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Queries.AddAgentEnvironmentLabel(
		ctx, db.AddAgentEnvironmentLabelParams{AgentID: agentID, EnvironmentID: envID},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Queries.AddAgentLabel(
		ctx, db.AddAgentLabelParams{AgentID: agentID, Label: label},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		"INSERT INTO agent_interpreters (agent_id, interpreter) VALUES (?, 'bash')",
		agentID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		"INSERT INTO agent_execution_modes (agent_id, execution_mode) VALUES (?, 'host')",
		agentID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		"INSERT INTO agent_staging_capabilities (agent_id) VALUES (?)",
		agentID,
	); err != nil {
		t.Fatal(err)
	}
}

func markStepState(
	t *testing.T,
	repo *Repository,
	deploymentID, stepIndex int64,
	stepName, state string,
) {
	t.Helper()
	if _, err := repo.Queries.CreateStepDeploymentLog(
		t.Context(),
		db.CreateStepDeploymentLogParams{
			DeploymentID: deploymentID,
			StepName:     sql.NullString{String: stepName, Valid: true},
			Line:         "Step " + state + ".",
			StepIndex:    sql.NullInt64{Int64: stepIndex, Valid: true},
			StepState:    sql.NullString{String: state, Valid: true},
		},
	); err != nil {
		t.Fatalf("mark step state: %v", err)
	}
}

func finishDeploymentClean(
	t *testing.T,
	repo *Repository,
	deploymentID, envID int64,
	status string,
) {
	t.Helper()
	err := repo.WithDeploymentTx(
		t.Context(),
		deploymentID,
		func(ctx context.Context, q *db.Queries) error {
			return q.UpdateDeploymentStatus(
				ctx,
				db.UpdateDeploymentStatusParams{
					ID:         deploymentID,
					Status:     status,
					FinishedAt: sql.NullInt64{Int64: 1700000000, Valid: true},
				},
			)
		},
	)
	if err != nil {
		t.Fatalf("finish deployment %d (%s): %v", deploymentID, status, err)
	}
	_ = envID
}

func TestDeploymentStepRetryContinuesFollowingScheduledSteps(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, name string) {
		conn := OpenRepositoryDatabase(t, name)
		repo := New(conn)
		box, err := secret.NewBox(testSecretKey(t))
		if err != nil {
			t.Fatal(err)
		}
		repo.secrets = box
		ctx := t.Context()

		project, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
			Name: "Retry Continue Project " + name,
		})
		if err != nil {
			t.Fatal(err)
		}
		env, err := repo.Queries.CreateEnvironment(
			ctx,
			db.CreateEnvironmentParams{
				Name: "prod " + name,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		actor, err := repo.Queries.CreateUser(ctx, db.CreateUserParams{
			Email:        "retry-cont@example.com",
			Name:         "Retry Cont",
			PasswordHash: "hash",
			Role:         "deployer",
		})
		if err != nil {
			t.Fatal(err)
		}

		noPrev := false
		stepsJSON, err := json.Marshal([]stepdefinition.Definition{
			{
				Kind:            "script",
				Name:            "Step 0",
				ScriptBody:      "echo 0",
				Interpreter:     "bash",
				ExecutionTarget: "local",
				ContainerImage:  testPinnedContainerImage,
				NetworkMode:     "none",
			},
			{
				Kind:                    "script",
				Name:                    "Step 1",
				ScriptBody:              "echo 1",
				Interpreter:             "bash",
				ExecutionTarget:         "local",
				ContainerImage:          testPinnedContainerImage,
				NetworkMode:             "none",
				RequiresPreviousStaging: &noPrev,
			},
			{
				Kind:            "script",
				Name:            "Step 2 excluded",
				ScriptBody:      "echo 2",
				Interpreter:     "bash",
				ExecutionTarget: "local",
				ContainerImage:  testPinnedContainerImage,
				NetworkMode:     "none",
			},
			{
				Kind:                    "script",
				Name:                    "Step 3 remote",
				ScriptBody:              "echo 3",
				Interpreter:             "bash",
				ExecutionTarget:         "agent",
				AgentExecutionMode:      "host",
				AgentSelectors:          []string{"tier=web"},
				RequiresPreviousStaging: &noPrev,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		rel, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
			ProjectID: project.ID,
			Version:   "1.0.0",
			StepsJson: string(stepsJSON),
		})
		if err != nil {
			t.Fatal(err)
		}
		src, err := repo.CreateDeploymentWithSelection(
			ctx,
			db.CreateDeploymentParams{
				ReleaseID:     rel.ID,
				EnvironmentID: env.ID,
				Status:        "pending",
			},
			&StepSelectionRequest{
				SnapshotSHA256: ReleaseStepsSnapshotSHA256(string(stepsJSON)),
				StepIndices:    []int{0, 1, 3},
			},
		)
		if err != nil {
			t.Fatalf("create selected deployment: %v", err)
		}
		markStepState(t, repo, src.Deployment.ID, 0, "Step 0", "succeeded")
		markStepState(t, repo, src.Deployment.ID, 1, "Step 1", "failed")
		finishDeploymentClean(t, repo, src.Deployment.ID, env.ID, "failed")

		child, err := repo.CreateDeploymentStepRetry(
			ctx,
			DeploymentStepRetryRequest{
				SourceDeploymentID: src.Deployment.ID,
				StepIndex:          1,
				ActorUserID:        sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		)
		if err != nil {
			t.Fatalf("create continuation retry: %v", err)
		}
		if len(child.Selection) != 4 {
			t.Fatalf("selection len = %d, want 4", len(child.Selection))
		}
		if child.Selection[0].Included ||
			child.Selection[0].SkipReason != StepSkipOutsideRetry ||
			!child.Selection[1].Included ||
			child.Selection[2].Included ||
			child.Selection[2].SkipReason != StepSkipReasonOperatorExcluded ||
			!child.Selection[3].Included ||
			child.Selection[3].SkipReason != "" {
			t.Fatalf("unexpected continuation selection: %+v", child.Selection)
		}
		selectors, err := repo.Queries.ListDeploymentStepSelectors(
			ctx,
			db.ListDeploymentStepSelectorsParams{
				DeploymentID: child.Deployment.ID,
				StepIndex:    3,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if len(selectors) != 1 || selectors[0] != "tier=web" {
			t.Fatalf(
				"following remote selectors = %v, want [tier=web]",
				selectors,
			)
		}
		logs, err := repo.Queries.ListDeploymentLogsByDeployment(
			ctx,
			child.Deployment.ID,
		)
		if err != nil {
			t.Fatal(err)
		}
		foundExcluded := false
		for _, entry := range logs {
			if entry.StepIndex.Valid && entry.StepIndex.Int64 == 2 &&
				strings.Contains(entry.Line, StepSkipReasonOperatorExcluded) {
				foundExcluded = true
			}
		}
		if !foundExcluded {
			t.Fatalf("missing operator_excluded skip log marker: %+v", logs)
		}

		// Mutable container image on a following included step must be rejected.
		mutableJSON, err := json.Marshal([]stepdefinition.Definition{
			{
				Kind:            "script",
				Name:            "Step 0 pinned",
				ScriptBody:      "echo 0",
				Interpreter:     "bash",
				ExecutionTarget: "local",
				ContainerImage:  testPinnedContainerImage,
				NetworkMode:     "none",
			},
			{
				Kind:            "script",
				Name:            "Step 1 floating",
				ScriptBody:      "echo 1",
				Interpreter:     "bash",
				ExecutionTarget: "local",
				ContainerImage:  "docker.io/library/alpine:latest",
				NetworkMode:     "none",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		relMut, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
			ProjectID: project.ID,
			Version:   "2.0.0",
			StepsJson: string(mutableJSON),
		})
		if err != nil {
			t.Fatal(err)
		}
		srcMut, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
			ReleaseID:     relMut.ID,
			EnvironmentID: env.ID,
			Status:        "pending",
		})
		if err != nil {
			t.Fatal(err)
		}
		markStepState(
			t,
			repo,
			srcMut.Deployment.ID,
			0,
			"Step 0 pinned",
			"failed",
		)
		finishDeploymentClean(t, repo, srcMut.Deployment.ID, env.ID, "failed")
		_, err = repo.CreateDeploymentStepRetry(ctx, DeploymentStepRetryRequest{
			SourceDeploymentID: srcMut.Deployment.ID,
			StepIndex:          0,
			ActorUserID:        sql.NullInt64{Int64: actor.ID, Valid: true},
		})
		if !errors.Is(err, ErrStepRetryMutableImage) {
			t.Fatalf(
				"mutable following step err = %v, want ErrStepRetryMutableImage",
				err,
			)
		}

		// Dependent step failing in a retry child keeps its archive through
		// PurgeTerminalStaging and stays pinned by root slot during expiry.
		noPrevBool := false
		yesPrevBool := true
		chainJSON, err := json.Marshal([]stepdefinition.Definition{
			{
				Kind: "script", Name: "S0", ScriptBody: "echo 0",
				Interpreter: "bash", ExecutionTarget: "local",
				ContainerImage: testPinnedContainerImage, NetworkMode: "none",
				RequiresPreviousStaging: &noPrevBool,
			},
			{
				Kind: "script", Name: "S1", ScriptBody: "echo 1",
				Interpreter: "bash", ExecutionTarget: "local",
				ContainerImage: testPinnedContainerImage, NetworkMode: "none",
				RequiresPreviousStaging: &noPrevBool,
			},
			{
				Kind: "script", Name: "S2", ScriptBody: "echo 2",
				Interpreter: "bash", ExecutionTarget: "local",
				ContainerImage: testPinnedContainerImage, NetworkMode: "none",
				RequiresPreviousStaging: &yesPrevBool,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		relChain, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
			ProjectID: project.ID, Version: "3.0.0",
			StepsJson: string(chainJSON),
		})
		if err != nil {
			t.Fatal(err)
		}
		srcChain, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
			ReleaseID: relChain.ID, EnvironmentID: env.ID, Status: "pending",
		})
		if err != nil {
			t.Fatal(err)
		}
		markStepState(t, repo, srcChain.Deployment.ID, 0, "S0", "failed")
		finishDeploymentClean(t, repo, srcChain.Deployment.ID, env.ID, "failed")
		child1, err := repo.CreateDeploymentStepRetry(
			ctx, DeploymentStepRetryRequest{
				SourceDeploymentID: srcChain.Deployment.ID, StepIndex: 0,
				ActorUserID: sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.Queries.CreateStagingSnapshot(
			ctx, db.CreateStagingSnapshotParams{
				DeploymentID: child1.Deployment.ID, StepIndex: 1,
				Producer: "", Sha256: "abc", Size: 2048,
			},
		); err != nil {
			t.Fatal(err)
		}
		markStepState(t, repo, child1.Deployment.ID, 0, "S0", "succeeded")
		markStepState(t, repo, child1.Deployment.ID, 1, "S1", "failed")
		finishDeploymentClean(t, repo, child1.Deployment.ID, env.ID, "failed")
		now, err := repo.Queries.CurrentUnixTime(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(
			ctx,
			"UPDATE deployments SET finished_at = ? WHERE id = ?",
			now, child1.Deployment.ID,
		); err != nil {
			t.Fatal(err)
		}
		if err := repo.Queries.PurgeTerminalStaging(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.Queries.GetStagingSnapshot(
			ctx, db.GetStagingSnapshotParams{
				DeploymentID: child1.Deployment.ID, StepIndex: 1,
			},
		); err != nil {
			t.Fatalf("child1 independent boundary staging purged: %v", err)
		}
		// Create and finish an unrelated sibling retry of step 0 under the
		// same root BEFORE starting child2 so slots never overlap.
		sibling, err := repo.CreateDeploymentStepRetry(
			ctx, DeploymentStepRetryRequest{
				SourceDeploymentID: srcChain.Deployment.ID, StepIndex: 0,
				ActorUserID: sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.Queries.CreateStagingSnapshot(
			ctx, db.CreateStagingSnapshotParams{
				DeploymentID: sibling.Deployment.ID, StepIndex: 1,
				Producer: "", Sha256: "sib", Size: 2048,
			},
		); err != nil {
			t.Fatal(err)
		}
		markStepState(t, repo, sibling.Deployment.ID, 0, "S0", "succeeded")
		markStepState(t, repo, sibling.Deployment.ID, 1, "S1", "failed")
		finishDeploymentClean(t, repo, sibling.Deployment.ID, env.ID, "failed")
		child2, err := repo.CreateDeploymentStepRetry(
			ctx, DeploymentStepRetryRequest{
				SourceDeploymentID: child1.Deployment.ID, StepIndex: 1,
				ActorUserID: sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		)
		if err != nil {
			t.Fatalf("retry child1 dependent step 1: %v", err)
		}
		// Add an unused restored copy on child2 (original_step_index == 1) and
		// confirm PurgeTerminalStaging drops it immediately.
		if err := repo.Queries.CreateStagingSnapshot(
			ctx, db.CreateStagingSnapshotParams{
				DeploymentID: child2.Deployment.ID, StepIndex: 1,
				Producer: "", Sha256: "dup", Size: 2048,
			},
		); err != nil {
			t.Fatal(err)
		}
		markStepState(t, repo, child2.Deployment.ID, 1, "S1", "failed")
		finishDeploymentClean(t, repo, child2.Deployment.ID, env.ID, "failed")
		if err := repo.Queries.PurgeTerminalStaging(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.Queries.GetStagingSnapshot(
			ctx, db.GetStagingSnapshotParams{
				DeploymentID: child2.Deployment.ID, StepIndex: 1,
			},
		); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf(
				"child2 duplicate staging survived terminal purge: %v",
				err,
			)
		}
		// Chain child3 -> child2 -> child1; child3 holds active slot (root, 1).
		// Age child1 and sibling after child3 is admitted: only child1 may
		// stay pinned during expiry; sibling must be deleted.
		child3, err := repo.CreateDeploymentStepRetry(
			ctx, DeploymentStepRetryRequest{
				SourceDeploymentID: child2.Deployment.ID, StepIndex: 1,
				ActorUserID: sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		)
		if err != nil {
			t.Fatalf("retry child2 dependent step 1: %v", err)
		}
		if _, err := conn.ExecContext(
			ctx,
			"UPDATE deployments SET finished_at = 1 WHERE id IN (?, ?)",
			child1.Deployment.ID, sibling.Deployment.ID,
		); err != nil {
			t.Fatal(err)
		}
		if err := repo.PurgeExpiredRetryStaging(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.Queries.GetStagingSnapshot(
			ctx, db.GetStagingSnapshotParams{
				DeploymentID: child1.Deployment.ID, StepIndex: 1,
			},
		); err != nil {
			t.Fatalf("child1 staging expired while child3 slot active: %v", err)
		}
		if _, err := repo.Queries.GetStagingSnapshot(
			ctx, db.GetStagingSnapshotParams{
				DeploymentID: sibling.Deployment.ID, StepIndex: 1,
			},
		); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("unrelated sibling staging pinned by child3 slot: %v", err)
		}
		finishDeploymentClean(t, repo, child3.Deployment.ID, env.ID, "failed")
		if err := repo.Queries.ReleaseCompletedStepRetrySlots(
			ctx, env.ID,
		); err != nil {
			t.Fatal(err)
		}
		if err := repo.PurgeExpiredRetryStaging(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.Queries.GetStagingSnapshot(
			ctx, db.GetStagingSnapshotParams{
				DeploymentID: child1.Deployment.ID, StepIndex: 1,
			},
		); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf(
				"child1 staging survived expiry after slot release: %v",
				err,
			)
		}

		// Captured artifact_gate_images ID allows retrying before a tagged gate.
		gateJSON, err := json.Marshal([]stepdefinition.Definition{
			{
				Kind: "script", Name: "Prep", ScriptBody: "echo p",
				Interpreter: "bash", ExecutionTarget: "local",
				ContainerImage: testPinnedContainerImage, NetworkMode: "none",
				RequiresPreviousStaging: &noPrevBool,
			},
			{
				Kind: "script", Name: "Gate", ScriptBody: "echo g",
				Interpreter: "bash", ExecutionTarget: "local",
				ContainerImage:          "docker.io/library/alpine:latest",
				NetworkMode:             "none",
				ApprovalArtifactPath:    "plan.bin",
				ApprovalReviewPath:      "review.json",
				ApprovalReviewFormat:    "terraform",
				RequiresPreviousStaging: &noPrevBool,
			},
			{
				Kind: "script", Name: "Apply", ScriptBody: "echo a",
				Interpreter: "bash", ExecutionTarget: "local",
				ContainerImage: testPinnedContainerImage, NetworkMode: "none",
				RequiresPreviousStaging: &noPrevBool,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		relGate, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
			ProjectID: project.ID, Version: "4.0.0",
			StepsJson: string(gateJSON),
		})
		if err != nil {
			t.Fatal(err)
		}
		srcGate, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
			ReleaseID: relGate.ID, EnvironmentID: env.ID, Status: "pending",
		})
		if err != nil {
			t.Fatal(err)
		}
		capturedID := "sha256:ce64758a109eb420d874a118f87920e625e12d3634e03b4a5573fd9f6e5d3507"
		markStepState(t, repo, srcGate.Deployment.ID, 0, "Prep", "failed")
		finishDeploymentClean(t, repo, srcGate.Deployment.ID, env.ID, "failed")
		// Without captured gate image, tagged gate must be rejected.
		if _, err := repo.CreateDeploymentStepRetry(
			ctx, DeploymentStepRetryRequest{
				SourceDeploymentID: srcGate.Deployment.ID, StepIndex: 0,
				ActorUserID: sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		); !errors.Is(err, ErrStepRetryMutableImage) {
			t.Fatalf("uncaptured tagged gate err = %v, want mutable", err)
		}
		if err := repo.Queries.CreateArtifactGateImage(
			ctx, db.CreateArtifactGateImageParams{
				DeploymentID: srcGate.Deployment.ID, StepIndex: 1,
				ImageID: capturedID,
			},
		); err != nil {
			t.Fatal(err)
		}
		gateRetry, err := repo.CreateDeploymentStepRetry(
			ctx, DeploymentStepRetryRequest{
				SourceDeploymentID: srcGate.Deployment.ID, StepIndex: 0,
				ActorUserID: sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		)
		if err != nil {
			t.Fatalf("captured gate image retry failed: %v", err)
		}
		gateSteps, err := repo.Queries.ListDeploymentSteps(
			ctx, gateRetry.Deployment.ID,
		)
		if err != nil {
			t.Fatal(err)
		}
		if gateSteps[1].ContainerImage != capturedID ||
			gateSteps[1].ResolvedImage != capturedID {
			t.Fatalf("captured gate image not preserved: %+v", gateSteps[1])
		}

		// Bare 64-hex Podman gate image IDs are also accepted.
		bareID := "ce64758a109eb420d874a118f87920e625e12d3634e03b4a5573fd9f6e5d3507"
		srcPodman, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
			ReleaseID: relGate.ID, EnvironmentID: env.ID, Status: "pending",
		})
		if err != nil {
			t.Fatal(err)
		}
		markStepState(t, repo, srcPodman.Deployment.ID, 0, "Prep", "failed")
		finishDeploymentClean(
			t,
			repo,
			srcPodman.Deployment.ID,
			env.ID,
			"failed",
		)
		if err := repo.Queries.CreateArtifactGateImage(
			ctx, db.CreateArtifactGateImageParams{
				DeploymentID: srcPodman.Deployment.ID, StepIndex: 1,
				ImageID: bareID,
			},
		); err != nil {
			t.Fatal(err)
		}
		podmanRetry, err := repo.CreateDeploymentStepRetry(
			ctx, DeploymentStepRetryRequest{
				SourceDeploymentID: srcPodman.Deployment.ID, StepIndex: 0,
				ActorUserID: sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		)
		if err != nil {
			t.Fatalf("bare hex64 Podman gate image retry failed: %v", err)
		}
		podmanSteps, err := repo.Queries.ListDeploymentSteps(
			ctx, podmanRetry.Deployment.ID,
		)
		if err != nil {
			t.Fatal(err)
		}
		if podmanSteps[1].ContainerImage != bareID ||
			podmanSteps[1].ResolvedImage != bareID {
			t.Fatalf("bare gate image not preserved: %+v", podmanSteps[1])
		}

		// Independent failed remote step must NOT retain staging even when a
		// later step requires previous staging.
		remJSON, err := json.Marshal([]stepdefinition.Definition{
			{
				Kind: "script", Name: "S0", ScriptBody: "echo 0",
				Interpreter: "bash", ExecutionTarget: "local",
				ContainerImage: testPinnedContainerImage, NetworkMode: "none",
				RequiresPreviousStaging: &noPrevBool,
			},
			{
				Kind: "script", Name: "R1", ScriptBody: "echo r",
				Interpreter: "bash", ExecutionTarget: "agent",
				AgentExecutionMode:      "host",
				RequiresPreviousStaging: &noPrevBool,
			},
			{
				Kind: "script", Name: "S2", ScriptBody: "echo 2",
				Interpreter: "bash", ExecutionTarget: "local",
				ContainerImage: testPinnedContainerImage, NetworkMode: "none",
				RequiresPreviousStaging: &yesPrevBool,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		relRem, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
			ProjectID: project.ID, Version: "5.0.0", StepsJson: string(remJSON),
		})
		if err != nil {
			t.Fatal(err)
		}
		srcRem, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
			ReleaseID: relRem.ID, EnvironmentID: env.ID, Status: "pending",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.Queries.CreateStagingSnapshot(
			ctx, db.CreateStagingSnapshotParams{
				DeploymentID: srcRem.Deployment.ID, StepIndex: 1,
				Producer: "", Sha256: "rem", Size: 2048,
			},
		); err != nil {
			t.Fatal(err)
		}
		seedEligibleTestAgent(t, repo, "agent-a", env.ID, "tier=web")
		if _, err := conn.ExecContext(
			ctx,
			"INSERT INTO remote_step_runs (deployment_id, step_index, agent_id, state) VALUES (?, 1, 'agent-a', 'failed')",
			srcRem.Deployment.ID,
		); err != nil {
			t.Fatal(err)
		}
		finishDeploymentClean(t, repo, srcRem.Deployment.ID, env.ID, "failed")
		if err := repo.Queries.PurgeTerminalStaging(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.Queries.GetStagingSnapshot(
			ctx, db.GetStagingSnapshotParams{
				DeploymentID: srcRem.Deployment.ID, StepIndex: 1,
			},
		); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("independent remote step retained staging: %v", err)
		}

		// Overlapping local suffix retries for the same root must conflict in
		// either order, while disjoint single-agent retries remain allowed.
		ovJSON, err := json.Marshal([]stepdefinition.Definition{
			{
				Kind: "script", Name: "O0", ScriptBody: "echo 0",
				Interpreter: "bash", ExecutionTarget: "local",
				ContainerImage: testPinnedContainerImage, NetworkMode: "none",
				RequiresPreviousStaging: &noPrevBool,
			},
			{
				Kind: "script", Name: "O1", ScriptBody: "echo 1",
				Interpreter: "bash", ExecutionTarget: "local",
				ContainerImage: testPinnedContainerImage, NetworkMode: "none",
				RequiresPreviousStaging: &noPrevBool,
			},
			{
				Kind: "script", Name: "O2", ScriptBody: "echo 2",
				Interpreter: "bash", ExecutionTarget: "local",
				ContainerImage: testPinnedContainerImage, NetworkMode: "none",
				RequiresPreviousStaging: &noPrevBool,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		relOv, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
			ProjectID: project.ID, Version: "6.0.0", StepsJson: string(ovJSON),
		})
		if err != nil {
			t.Fatal(err)
		}
		rootOv, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
			ReleaseID: relOv.ID, EnvironmentID: env.ID, Status: "pending",
		})
		if err != nil {
			t.Fatal(err)
		}
		markStepState(t, repo, rootOv.Deployment.ID, 0, "O0", "failed")
		finishDeploymentClean(t, repo, rootOv.Deployment.ID, env.ID, "failed")
		childOv, err := repo.CreateDeploymentStepRetry(
			ctx, DeploymentStepRetryRequest{
				SourceDeploymentID: rootOv.Deployment.ID, StepIndex: 0,
				ActorUserID: sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		// Create childA failed cleanly at step 1, then start childB retrying
		// root at step 0 (active). Retrying childA at step 1 must conflict.
		markStepState(t, repo, childOv.Deployment.ID, 0, "O0", "succeeded")
		markStepState(t, repo, childOv.Deployment.ID, 1, "O1", "failed")
		finishDeploymentClean(t, repo, childOv.Deployment.ID, env.ID, "failed")
		childB, err := repo.CreateDeploymentStepRetry(
			ctx, DeploymentStepRetryRequest{
				SourceDeploymentID: rootOv.Deployment.ID, StepIndex: 0,
				ActorUserID: sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := repo.CreateDeploymentStepRetry(
			ctx, DeploymentStepRetryRequest{
				SourceDeploymentID: childOv.Deployment.ID, StepIndex: 1,
				ActorUserID: sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		); !errors.Is(err, ErrStepRetryActiveConflict) {
			t.Fatalf(
				"child step-1 retry while root step-0 active err = %v, want conflict",
				err,
			)
		}
		// Reverse order: finish childB, start step-1 retry, then reject step-0.
		finishDeploymentClean(t, repo, childB.Deployment.ID, env.ID, "failed")
		childOv2, err := repo.CreateDeploymentStepRetry(
			ctx, DeploymentStepRetryRequest{
				SourceDeploymentID: childOv.Deployment.ID, StepIndex: 1,
				ActorUserID: sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		)
		if err != nil {
			t.Fatalf("child step-1 retry after slot release: %v", err)
		}
		if _, err := repo.CreateDeploymentStepRetry(
			ctx, DeploymentStepRetryRequest{
				SourceDeploymentID: rootOv.Deployment.ID, StepIndex: 0,
				ActorUserID: sql.NullInt64{Int64: actor.ID, Valid: true},
			},
		); !errors.Is(err, ErrStepRetryActiveConflict) {
			t.Fatalf(
				"root step-0 retry while child step-1 active err = %v, want conflict",
				err,
			)
		}
		finishDeploymentClean(t, repo, childOv2.Deployment.ID, env.ID, "failed")
		if !hasOverlappingRetrySlot(
			[]db.DeploymentStepRetrySlot{
				{OriginalStepIndex: 1, TargetKey: "agent-a"},
			}, 0, "",
		) || !hasOverlappingRetrySlot(
			[]db.DeploymentStepRetrySlot{
				{OriginalStepIndex: 0, TargetKey: ""},
			}, 1, "agent-a",
		) || hasOverlappingRetrySlot(
			[]db.DeploymentStepRetrySlot{
				{OriginalStepIndex: 0, TargetKey: "agent-a"},
			}, 1, "",
		) || hasOverlappingRetrySlot(
			[]db.DeploymentStepRetrySlot{
				{OriginalStepIndex: 1, TargetKey: ""},
			}, 0, "agent-a",
		) || hasOverlappingRetrySlot(
			[]db.DeploymentStepRetrySlot{
				{OriginalStepIndex: 1, TargetKey: "agent-a"},
			}, 1, "agent-b",
		) {
			t.Fatal(
				"hasOverlappingRetrySlot returned unexpected overlap matrix",
			)
		}
	})
}

func testSecretKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	return key
}
