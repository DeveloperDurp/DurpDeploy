package repository_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
)

type completionRecord struct {
	status   string
	duration time.Duration
}

func TestDeploymentMetricsObserverRemoteAndArtifactTransitions(t *testing.T) {
	conn, err := migrate.Run(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	repo := repository.New(conn)

	var (
		mu        sync.Mutex
		starts    int
		completed []completionRecord
	)
	repo.SetDeploymentMetricsObserver(
		func(_, _ string) {
			mu.Lock()
			starts++
			mu.Unlock()
		},
		func(_, _, status string, d time.Duration) {
			mu.Lock()
			completed = append(completed, completionRecord{
				status:   status,
				duration: d,
			})
			mu.Unlock()
		},
	)

	ctx := context.Background()
	proj, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "metrics-obs-proj",
	})
	if err != nil {
		t.Fatal(err)
	}
	env, err := repo.Queries.CreateEnvironment(ctx, db.CreateEnvironmentParams{
		Name: "metrics-obs-env",
	})
	if err != nil {
		t.Fatal(err)
	}
	rel, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: proj.ID,
		Version:   "v1",
		StepsJson: "[]",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify cleanup_unconfirmed is excluded from active deployment counts.
	if _, err := repo.Queries.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID:     rel.ID,
		EnvironmentID: env.ID,
		Status:        "cleanup_unconfirmed",
	}); err != nil {
		t.Fatal(err)
	}
	active, err := repo.Queries.CountActiveDeploymentsByStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range active {
		if row.Status == "cleanup_unconfirmed" {
			t.Fatal("cleanup_unconfirmed must not be counted as active")
		}
	}

	seedLogSource := func(depID int64) {
		t.Helper()
		if _, err := repo.DB.ExecContext(
			ctx,
			`INSERT INTO deployment_step_sources (deployment_id, steps_json)
			 VALUES (?, '[]')`,
			depID,
		); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Queued cancellation before start records completion without duration.
	depQueued, err := repo.Queries.CreateDeployment(
		ctx,
		db.CreateDeploymentParams{
			ReleaseID:     rel.ID,
			EnvironmentID: env.ID,
			Status:        "queued",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	seedLogSource(depQueued.ID)
	if err := repo.CancelQueuedDeployment(ctx, depQueued.ID); err != nil {
		t.Fatalf("CancelQueuedDeployment: %v", err)
	}

	// 2. Artifact gate rejection and expiry fire observer once each.
	depRej, err := repo.Queries.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID:     rel.ID,
		EnvironmentID: env.ID,
		Status:        "awaiting_artifact_approval",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.RejectArtifact(ctx, depRej.ID, "rejected"); err != nil {
		t.Fatalf("RejectArtifact: %v", err)
	}

	depExp, err := repo.Queries.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID:     rel.ID,
		EnvironmentID: env.ID,
		Status:        "awaiting_artifact_approval",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		`INSERT INTO artifact_gate_runs (deployment_id, next_step, claimed)
		 VALUES (?, 1, 0)`,
		depExp.ID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		`INSERT INTO artifact_gates (
			deployment_id, step_index, revision, status, artifact_path,
			artifact_sha256, bundle_sha256, bundle_size, review,
			created_at, expires_at
		) VALUES (?, 0, 1, 'awaiting', 'plan.out', 'abc', 'def', 10, '{}', 1, 1)`,
		depExp.ID,
	); err != nil {
		t.Fatal(err)
	}
	if err := repo.MaintainArtifactGates(ctx); err != nil {
		t.Fatalf("MaintainArtifactGates: %v", err)
	}

	// 3. Remote start + idempotent retry records exactly 1 start; cancel ack
	// records 1 completion. Use dedicated environments so earlier unresolved
	// cleanup_unconfirmed rows do not block the environment queue.
	envCancel, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "metrics-obs-cancel"},
	)
	if err != nil {
		t.Fatal(err)
	}
	envLost, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "metrics-obs-lost"},
	)
	if err != nil {
		t.Fatal(err)
	}
	envRevoke, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "metrics-obs-revoke"},
	)
	if err != nil {
		t.Fatal(err)
	}
	agentID := "agent-metrics-obs"
	if _, err := repo.Queries.CreateAgent(ctx, db.CreateAgentParams{
		ID:       agentID,
		Name:     "obs-agent",
		Endpoint: "https://obs.example.test:23187",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		`UPDATE agents
		 SET status = 'active',
		     certificate_pem = 'cert',
		     certificate_fingerprint =
		       'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
		     encrypted_identity = 'id-obs'
		 WHERE id = ?`,
		agentID,
	); err != nil {
		t.Fatal(err)
	}
	pairCodeHash := sha256.Sum256([]byte("pair-code-obs"))
	if _, err := repo.DB.ExecContext(
		ctx,
		`INSERT INTO agent_pairings (
			agent_id, pairing_code_hash, agent_public_identity, agent_pin,
			server_public_identity, server_pin, encrypted_identity,
			state, paired_at, expires_at
		) VALUES (
			?, ?, 'pub-obs',
			'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
			'srv-pub-obs',
			'cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc',
			'enc-id-obs',
			'paired', 1, 9999999999
		)`,
		agentID,
		pairCodeHash[:],
	); err != nil {
		t.Fatal(err)
	}
	tokenHash := sha256.Sum256([]byte("claim-token-1"))
	depCancel, err := repo.Queries.CreateDeployment(
		ctx,
		db.CreateDeploymentParams{
			ReleaseID:       rel.ID,
			EnvironmentID:   envCancel.ID,
			Status:          "pending",
			AssignedAgentID: sql.NullString{String: agentID, Valid: true},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	seedLogSource(depCancel.ID)
	if _, err := repo.DB.ExecContext(
		ctx,
		`INSERT INTO remote_deployment_claims (
			deployment_id, agent_id, state, claim_token_hash, ciphertext,
			claim_expires_at, last_heartbeat_at, created_at, updated_at
		) VALUES (?, ?, 'claimed', ?, 'cipher', 9999999999, 9999999999, 1, 1)`,
		depCancel.ID,
		agentID,
		tokenHash[:],
	); err != nil {
		t.Fatal(err)
	}
	identity1 := repository.RemoteLifecycleClaim{
		DeploymentID:   depCancel.ID,
		AgentID:        agentID,
		ClaimTokenHash: tokenHash[:],
	}
	if err := repo.StartRemoteDeployment(ctx, identity1); err != nil {
		t.Fatalf("StartRemoteDeployment initial: %v", err)
	}
	if err := repo.StartRemoteDeployment(ctx, identity1); err != nil {
		t.Fatalf("StartRemoteDeployment retry: %v", err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		`UPDATE remote_deployment_claims
		 SET state = 'cancel_requested', cancel_requested_at = 1
		 WHERE deployment_id = ?`,
		depCancel.ID,
	); err != nil {
		t.Fatal(err)
	}
	if _, res, err := repo.FinishRemoteDeploymentWithLogs(
		ctx,
		identity1,
		"cancelled",
		nil,
	); err != nil || !res.Changed {
		t.Fatalf(
			"FinishRemoteDeploymentWithLogs(cancelled): res=%+v err=%v",
			res,
			err,
		)
	}

	// 4. Lost remote deployment failed by MaintainRemoteLifecycle followed by
	// late cleanup_unconfirmed preserves result.Changed without double-counting.
	tokenHash2 := sha256.Sum256([]byte("claim-token-2"))
	depLost, err := repo.Queries.CreateDeployment(
		ctx,
		db.CreateDeploymentParams{
			ReleaseID:       rel.ID,
			EnvironmentID:   envLost.ID,
			Status:          "pending",
			AssignedAgentID: sql.NullString{String: agentID, Valid: true},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	seedLogSource(depLost.ID)
	if _, err := repo.DB.ExecContext(
		ctx,
		`INSERT INTO remote_deployment_claims (
			deployment_id, agent_id, state, claim_token_hash, ciphertext,
			claim_expires_at, last_heartbeat_at, created_at, updated_at
		) VALUES (?, ?, 'claimed', ?, 'cipher', 9999999999, 9999999999, 1, 1)`,
		depLost.ID,
		agentID,
		tokenHash2[:],
	); err != nil {
		t.Fatal(err)
	}
	identity2 := repository.RemoteLifecycleClaim{
		DeploymentID:   depLost.ID,
		AgentID:        agentID,
		ClaimTokenHash: tokenHash2[:],
	}
	if err := repo.StartRemoteDeployment(ctx, identity2); err != nil {
		t.Fatalf("StartRemoteDeployment depLost: %v", err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		`UPDATE remote_deployment_claims
		 SET last_heartbeat_at = 1 WHERE deployment_id = ?`,
		depLost.ID,
	); err != nil {
		t.Fatal(err)
	}
	if err := repo.MaintainRemoteLifecycle(ctx); err != nil {
		t.Fatalf("MaintainRemoteLifecycle: %v", err)
	}
	_, lateRes, err := repo.FinishRemoteDeploymentWithLogs(
		ctx,
		identity2,
		"cleanup_unconfirmed",
		nil,
	)
	if err != nil || !lateRes.Changed {
		t.Fatalf(
			"late cleanup_unconfirmed: res=%+v err=%v",
			lateRes,
			err,
		)
	}

	// 5. RevokeAgent terminates an active remote claim and records 1 failure.
	tokenHash3 := sha256.Sum256([]byte("claim-token-3"))
	depRevoke, err := repo.Queries.CreateDeployment(
		ctx,
		db.CreateDeploymentParams{
			ReleaseID:       rel.ID,
			EnvironmentID:   envRevoke.ID,
			Status:          "pending",
			AssignedAgentID: sql.NullString{String: agentID, Valid: true},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		`INSERT INTO remote_deployment_claims (
			deployment_id, agent_id, state, claim_token_hash, ciphertext,
			claim_expires_at, last_heartbeat_at, created_at, updated_at
		) VALUES (?, ?, 'claimed', ?, 'cipher', 9999999999, 9999999999, 1, 1)`,
		depRevoke.ID,
		agentID,
		tokenHash3[:],
	); err != nil {
		t.Fatal(err)
	}
	if changed, err := repo.RevokeAgent(ctx, agentID); err != nil || !changed {
		t.Fatalf("RevokeAgent: changed=%v err=%v", changed, err)
	}

	// 6. AgentHealthSnapshot uses persisted baselines (not server start).
	now, agents, baselines, err := repo.AgentHealthSnapshot(ctx)
	if err != nil {
		t.Fatalf("AgentHealthSnapshot: %v", err)
	}
	if len(agents) != 1 || now <= 0 {
		t.Fatalf("unexpected snapshot: now=%d agents=%d", now, len(agents))
	}
	if baselines[agentID] <= 0 {
		t.Fatalf(
			"expected persisted baseline > 0, got %d",
			baselines[agentID],
		)
	}

	mu.Lock()
	defer mu.Unlock()
	if starts != 2 {
		t.Fatalf("expected 2 starts (depCancel + depLost), got %d", starts)
	}
	wantStatuses := []string{
		"cancelled",
		"rejected",
		"expired",
		"cancelled",
		"failed",
		"failed",
	}
	if len(completed) != len(wantStatuses) {
		t.Fatalf(
			"completed = %+v, want %d items (%v)",
			completed,
			len(wantStatuses),
			wantStatuses,
		)
	}
	for i, want := range wantStatuses {
		if completed[i].status != want {
			t.Fatalf(
				"completed[%d] = %+v, want status %q",
				i,
				completed[i],
				want,
			)
		}
	}
	// Pre-start queued cancel and unstarted revoked claim must skip duration
	// (duration < 0).
	if completed[0].duration >= 0 {
		t.Fatalf(
			"queued cancel duration = %v, want < 0 (unstarted)",
			completed[0].duration,
		)
	}
	if completed[5].duration >= 0 {
		t.Fatalf(
			"unstarted revoke duration = %v, want < 0 (unstarted)",
			completed[5].duration,
		)
	}
}

func TestDeploymentMetricsObserverContainerCleanupAndArgoCancel(t *testing.T) {
	conn, err := migrate.Run(
		filepath.Join(t.TempDir(), "observer-cleanup-argo.db"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	repo := repository.New(conn)

	var (
		mu        sync.Mutex
		completed []completionRecord
	)
	repo.SetDeploymentMetricsObserver(
		nil,
		func(_, _, status string, d time.Duration) {
			mu.Lock()
			completed = append(completed, completionRecord{
				status:   status,
				duration: d,
			})
			mu.Unlock()
		},
	)

	ctx := context.Background()
	proj, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "metrics-cleanup-argo-proj",
	})
	if err != nil {
		t.Fatal(err)
	}
	env1, err := repo.Queries.CreateEnvironment(ctx, db.CreateEnvironmentParams{
		Name: "metrics-cleanup-env1",
	})
	if err != nil {
		t.Fatal(err)
	}
	env2, err := repo.Queries.CreateEnvironment(ctx, db.CreateEnvironmentParams{
		Name: "metrics-cleanup-env2",
	})
	if err != nil {
		t.Fatal(err)
	}
	envArgo, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "metrics-argo-env"},
	)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: proj.ID,
		Version:   "v1",
		StepsJson: "[]",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. ConfirmContainerCleanup emits 1 completion for the active running row
	// and 0 completions for the previously terminal cleanup_unconfirmed row.
	const ns = "durpdeploy-test-ns"
	depActive, err := repo.Queries.CreateDeployment(
		ctx,
		db.CreateDeploymentParams{
			ReleaseID:     rel.ID,
			EnvironmentID: env1.ID,
			Status:        "running",
			StartedAt:     sql.NullInt64{Int64: 100, Valid: true},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	depPrevTerminal, err := repo.Queries.CreateDeployment(
		ctx,
		db.CreateDeploymentParams{
			ReleaseID:     rel.ID,
			EnvironmentID: env2.ID,
			Status:        "cleanup_unconfirmed",
			StartedAt:     sql.NullInt64{Int64: 100, Valid: true},
			FinishedAt:    sql.NullInt64{Int64: 150, Valid: true},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, depID := range []int64{depActive.ID, depPrevTerminal.ID} {
		if _, err := repo.DB.ExecContext(
			ctx,
			`UPDATE deployments SET container_namespace = ? WHERE id = ?`,
			ns,
			depID,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.DB.ExecContext(
			ctx,
			`INSERT INTO deployment_step_sources (deployment_id, steps_json)
			 VALUES (?, '[]')`,
			depID,
		); err != nil {
			t.Fatal(err)
		}
	}
	recovered, err := repo.ConfirmContainerCleanup(ctx, ns, 200)
	if err != nil {
		t.Fatalf("ConfirmContainerCleanup: %v", err)
	}
	if len(recovered) != 2 {
		t.Fatalf("recovered = %d, want 2", len(recovered))
	}

	// 2. RequestArgoCancellation cancelling package setup emits 1 cancelled.
	pkgRepo, err := repo.Queries.CreatePackageRepository(
		ctx,
		db.CreatePackageRepositoryParams{
			ProjectID:   proj.ID,
			Name:        "charts",
			UrlTemplate: "https://charts.example.test/{version}.tgz",
			AuthType:    "noauth",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.CreateArgoPackageSource(
		ctx,
		db.CreateArgoPackageSourceParams{
			ProjectID:            proj.ID,
			EnvironmentID:        envArgo.ID,
			SourceKey:            "src-key-1",
			SourceUrl:            "https://charts.example.test",
			CredentialCiphertext: "cipher",
			CredentialHash:       "hash",
		},
	); err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.CreateArgoPackageBundle(
		ctx,
		db.CreateArgoPackageBundleParams{
			ID:                   "bundle-1",
			ProjectID:            proj.ID,
			ReleaseID:            rel.ID,
			ConnectionRevision:   1,
			EnvironmentID:        envArgo.ID,
			EnvironmentName:      envArgo.Name,
			ConfigKey:            "cfg-1",
			SettingsKey:          "set-1",
			OwnerKey:             "owner-1",
			SourceKey:            "src-key-1",
			ArtifactRepositoryID: pkgRepo.ID,
			ArtifactKey:          "art-1",
			ArtifactUrl:          "https://charts.example.test/1.tgz",
			ArtifactVersion:      "1.0.0",
			ArtifactSha256:       "aaa",
			ArtifactSize:         10,
			ChartName:            "demo",
			ChartVersion:         "1.0.0",
			ChartSha256:          "bbb",
			ChartCiphertext:      "ccc",
			InventoryJson:        "{}",
			BeforeJson:           "{}",
			DefinitionJson:       "{}",
			Fingerprint:          "fp-1",
		},
	); err != nil {
		t.Fatal(err)
	}
	depArgo, err := repo.Queries.CreateDeployment(
		ctx,
		db.CreateDeploymentParams{
			ReleaseID:     rel.ID,
			EnvironmentID: envArgo.ID,
			Status:        "running",
			StartedAt:     sql.NullInt64{Int64: 100, Valid: true},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		`UPDATE deployments SET operation = 'argocd_sync' WHERE id = ?`,
		depArgo.ID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		`INSERT INTO deployment_step_sources (deployment_id, steps_json)
		 VALUES (?, '[]')`,
		depArgo.ID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		`INSERT INTO argocd_sync_requests (
			deployment_id, config_ciphertext, config_key, snapshot_json,
			operation_key, actor_id, state, phase, cancel_requested,
			last_checked_at, created_at
		) VALUES (?, 'c', 'k', '{}', 'op-key-1', 1, 'ready', '', 0, 0, 100)`,
		depArgo.ID,
	); err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.CreateArgoPackageOperation(
		ctx,
		db.CreateArgoPackageOperationParams{
			DeploymentID: depArgo.ID,
			BundleID:     "bundle-1",
		},
	); err != nil {
		t.Fatal(err)
	}
	handled, err := repo.RequestArgoCancellation(ctx, depArgo.ID)
	if err != nil || !handled {
		t.Fatalf("RequestArgoCancellation: handled=%v err=%v", handled, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(completed) != 2 ||
		completed[0].status != "failed" ||
		completed[1].status != "cancelled" {
		t.Fatalf(
			"completed = %+v, want [failed (active cleanup), cancelled (argo)]",
			completed,
		)
	}
}
