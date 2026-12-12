package repository

import (
	"bytes"
	"context"
	"database/sql"
	"strings"
	"sync"
	"testing"

	"durpdeploy/internal/db"
	"github.com/stretchr/testify/require"
)

func seedStartedRemoteClaim(
	t *testing.T,
	repo *Repository,
	deploymentID int64,
	agentID string,
) {
	t.Helper()
	_, err := repo.DB.ExecContext(
		t.Context(),
		"UPDATE deployments SET status='running', assigned_agent_id=? WHERE id=?",
		agentID,
		deploymentID,
	)
	require.NoError(t, err)
	_, err = repo.DB.ExecContext(
		t.Context(),
		`INSERT INTO remote_deployment_claims(deployment_id,agent_id,state,claim_token_hash,ciphertext,
claim_expires_at,last_heartbeat_at,started_at)
VALUES(?,?,'started',?,'fixture',9999999999,1,1)`,
		deploymentID,
		agentID,
		bytes.Repeat([]byte{byte(deploymentID)}, 32),
	)
	require.NoError(t, err)
}

func TestQueueRecoveryResolveOrphanedAcrossDatabases(t *testing.T) {
	forEachDeploymentCreationEngine(t, func(t *testing.T, name string) {
		repo, second := openDeploymentCreationEngine(
			t,
			newDeploymentCreationEngine(t, name),
		)
		owner, next := queueRecoveryFixture(t, repo)
		seedStartedRemoteClaim(t, repo, owner, "race-agent")
		_, err := repo.DB.ExecContext(
			t.Context(),
			"UPDATE agents SET status='active', certificate_pem='pem', certificate_fingerprint='0000000000000000000000000000000000000000000000000000000000000001', encrypted_identity='id' WHERE id='race-agent'",
		)
		require.NoError(t, err)

		// Active deployment / active agent must fail closed.
		_, err = repo.ResolveOrphanedDeploymentQueue(
			t.Context(),
			owner,
			"attempt before revoke",
			db.CreateAuditLogParams{},
		)
		require.ErrorIs(t, err, ErrQueueResolveActiveDeployment)

		// Revoke mid-run: leaves failed deployment + lost claim + pinned slot.
		revoked, err := repo.RevokeAgent(t.Context(), "race-agent")
		require.NoError(t, err)
		require.True(t, revoked)

		// Verify all standard recovery paths remain blocked before override.
		_, err = repo.ReconcileDeploymentQueue(
			t.Context(),
			owner,
			db.CreateAuditLogParams{},
		)
		require.ErrorIs(t, err, ErrQueueRecoveryBlocked)
		deleteErr := repo.DeleteAgent(t.Context(), "race-agent")
		require.ErrorIs(t, deleteErr, ErrAgentDeletionBlocked)
		require.ErrorContains(
			t,
			deleteErr,
			"Queue Maintenance (/admin/maintenance)",
		)
		resetRows, err := repo.Queries.ResetRevokedAgentForPairing(
			t.Context(),
			db.ResetRevokedAgentForPairingParams{
				Endpoint: "https://replacement.invalid",
				ID:       "race-agent",
			},
		)
		require.NoError(t, err)
		require.Zero(t, resetRows)

		slots, err := repo.DeploymentQueueDiagnostics(t.Context())
		require.NoError(t, err)
		require.Len(t, slots, 1)
		require.True(t, slots[0].CanResolveOrphaned)
		require.False(t, slots[0].CanReconcile)
		require.False(t, slots[0].CleanupConfirmed)

		// Concurrent resolution commits exactly once and promotes queued work.
		start := make(chan struct{})
		var wg sync.WaitGroup
		results := make(chan QueueResolutionResult, 2)
		failures := make(chan error, 2)
		for _, conn := range []*Repository{repo, second} {
			wg.Go(func() {
				<-start
				res, err := conn.ResolveOrphanedDeploymentQueue(
					t.Context(),
					owner,
					"Host destroyed; verified stopped",
					db.CreateAuditLogParams{},
				)
				results <- res
				failures <- err
			})
		}
		close(start)
		wg.Wait()
		close(results)
		close(failures)
		changedCount := 0
		for res := range results {
			if res.Changed {
				changedCount++
				require.True(t, res.SlotReleased)
				require.EqualValues(t, 1, res.OverriddenRuns)
				require.Equal(t, []string{"race-agent"}, res.OverriddenAgentIDs)
			}
		}
		for err := range failures {
			require.NoError(t, err)
		}
		require.Equal(t, 1, changedCount)

		// Verify next deployment promoted, outcome preserved, cleanup_confirmed_at stays NULL.
		promoted, err := repo.Queries.GetDeployment(t.Context(), next)
		require.NoError(t, err)
		require.Equal(t, "pending", promoted.Status)

		finished, err := repo.Queries.GetDeployment(t.Context(), owner)
		require.NoError(t, err)
		require.Equal(t, "failed", finished.Status)
		require.False(t, finished.CleanupConfirmedAt.Valid)
		require.True(t, finished.CleanupOverriddenAt.Valid)

		var auditCount int
		require.NoError(t, repo.DB.QueryRowContext(
			t.Context(),
			"SELECT COUNT(*) FROM audit_log WHERE action='resolve_queue_slot'",
		).Scan(&auditCount))
		require.Equal(t, 1, auditCount)

		// Revoked agent can now be deleted without fabricating cleanup_confirmed_at.
		require.NoError(t, repo.DeleteAgent(t.Context(), "race-agent"))
		afterDelete, err := repo.Queries.GetDeployment(t.Context(), owner)
		require.NoError(t, err)
		require.False(t, afterDelete.CleanupConfirmedAt.Valid)
		require.True(t, afterDelete.CleanupOverriddenAt.Valid)
	})
}

func TestQueueRecoveryResolveGuardsAndStepRuns(t *testing.T) {
	t.Run(
		"step runs fanout requires all blocking agents revoked",
		func(t *testing.T) {
			repo, _ := openDeploymentCreationEngine(
				t,
				newDeploymentCreationEngine(t, "SQLite"),
			)
			_, err := repo.Queries.CreateAgent(
				t.Context(),
				db.CreateAgentParams{
					ID: "agent-b", Name: "Agent B", Endpoint: "https://b.invalid",
				},
			)
			require.NoError(t, err)
			_, err = repo.DB.ExecContext(
				t.Context(),
				"UPDATE agents SET status='active', certificate_pem='pem', certificate_fingerprint='0000000000000000000000000000000000000000000000000000000000000001', encrypted_identity='id' WHERE id='race-agent'",
			)
			require.NoError(t, err)
			_, err = repo.DB.ExecContext(
				t.Context(),
				"UPDATE agents SET status='active', certificate_pem='pem', certificate_fingerprint='0000000000000000000000000000000000000000000000000000000000000002', encrypted_identity='id' WHERE id='agent-b'",
			)
			require.NoError(t, err)
			owner, next := queueRecoveryFixture(t, repo)
			_, err = repo.DB.ExecContext(
				t.Context(),
				`INSERT INTO deployment_steps(deployment_id,step_index,name,script_body) VALUES(?,0,'fanout','true')`,
				owner,
			)
			require.NoError(t, err)
			_, err = repo.DB.ExecContext(
				t.Context(),
				`INSERT INTO remote_step_runs(deployment_id,step_index,agent_id,state,log_buffer_ciphertext,started_at,finished_at)
VALUES(?,0,'race-agent','cleanup_unconfirmed','buffered-a',1,2),
      (?,0,'agent-b','lost','buffered-b',1,2)`,
				owner,
				owner,
			)
			require.NoError(t, err)
			require.NoError(t, repo.Queries.UpdateDeploymentStatus(
				t.Context(),
				db.UpdateDeploymentStatusParams{
					ID:     owner,
					Status: "cleanup_unconfirmed",
				},
			))
			_, err = repo.RevokeAgent(t.Context(), "race-agent")
			require.NoError(t, err)

			// agent-b is still active -> refuse.
			_, err = repo.ResolveOrphanedDeploymentQueue(
				t.Context(),
				owner,
				"partial revoke",
				db.CreateAuditLogParams{},
			)
			require.ErrorIs(t, err, ErrQueueResolveActiveAgent)

			// Revoke agent-b -> both runs resolve, retry-pair unblocks, queue advances.
			_, err = repo.RevokeAgent(t.Context(), "agent-b")
			require.NoError(t, err)
			res, err := repo.ResolveOrphanedDeploymentQueue(
				t.Context(),
				owner,
				"both hosts terminated",
				db.CreateAuditLogParams{},
			)
			require.NoError(t, err)
			require.True(t, res.Changed)
			require.True(t, res.SlotReleased)
			require.EqualValues(t, 2, res.OverriddenRuns)
			require.Equal(
				t,
				[]string{"agent-b", "race-agent"},
				res.OverriddenAgentIDs,
			)

			promoted, err := repo.Queries.GetDeployment(t.Context(), next)
			require.NoError(t, err)
			require.Equal(t, "pending", promoted.Status)

			resetRows, err := repo.Queries.ResetRevokedAgentForPairing(
				t.Context(),
				db.ResetRevokedAgentForPairingParams{
					Endpoint: "https://new-b.invalid",
					ID:       "agent-b",
				},
			)
			require.NoError(t, err)
			require.EqualValues(t, 1, resetRows)
		},
	)

	t.Run(
		"rejects local barrier, local-only failed, and invalid reasons",
		func(t *testing.T) {
			repo, _ := openDeploymentCreationEngine(
				t,
				newDeploymentCreationEngine(t, "SQLite"),
			)
			owner, _ := queueRecoveryFixture(t, repo)
			require.NoError(t, repo.Queries.UpdateDeploymentStatus(
				t.Context(),
				db.UpdateDeploymentStatusParams{ID: owner, Status: "failed"},
			))
			for _, bad := range []string{"", "   ", "bad\nline", strings.Repeat("x", MaxQueueResolveReasonLen+1)} {
				_, err := repo.ResolveOrphanedDeploymentQueue(
					t.Context(),
					owner,
					bad,
					db.CreateAuditLogParams{},
				)
				require.ErrorIs(t, err, ErrQueueResolveInvalidReason)
			}
			// Local-only deployment with no remote runs -> refused.
			_, err := repo.ResolveOrphanedDeploymentQueue(
				t.Context(),
				owner,
				"no remote runs",
				db.CreateAuditLogParams{},
			)
			require.ErrorIs(t, err, ErrQueueResolveNotOrphaned)

			// Local container_namespace barrier -> refused.
			_, err = repo.DB.ExecContext(
				t.Context(),
				"UPDATE deployments SET status='cleanup_unconfirmed',container_namespace='local:1' WHERE id=?",
				owner,
			)
			require.NoError(t, err)
			_, err = repo.ResolveOrphanedDeploymentQueue(
				t.Context(),
				owner,
				"local ns",
				db.CreateAuditLogParams{},
			)
			require.ErrorIs(t, err, ErrQueueResolveLocalBarrier)
		},
	)

	t.Run(
		"audit failure rolls back override and slot release",
		func(t *testing.T) {
			repo, _ := openDeploymentCreationEngine(
				t,
				newDeploymentCreationEngine(t, "SQLite"),
			)
			owner, next := queueRecoveryFixture(t, repo)
			seedStartedRemoteClaim(t, repo, owner, "race-agent")
			_, err := repo.DB.ExecContext(
				t.Context(),
				"UPDATE agents SET status='active', certificate_pem='pem', certificate_fingerprint='0000000000000000000000000000000000000000000000000000000000000001', encrypted_identity='id' WHERE id='race-agent'",
			)
			require.NoError(t, err)
			_, err = repo.RevokeAgent(t.Context(), "race-agent")
			require.NoError(t, err)

			_, err = repo.DB.ExecContext(
				t.Context(),
				`CREATE TRIGGER reject_resolve_audit BEFORE INSERT ON audit_log
WHEN NEW.action='resolve_queue_slot' BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`,
			)
			require.NoError(t, err)
			_, err = repo.ResolveOrphanedDeploymentQueue(
				t.Context(),
				owner,
				"should roll back",
				db.CreateAuditLogParams{},
			)
			require.Error(t, err)

			active, err := repo.Queries.GetDeploymentSlot(t.Context(), next)
			require.NoError(t, err)
			require.Equal(t, owner, active)
			d, err := repo.Queries.GetDeployment(context.Background(), owner)
			require.NoError(t, err)
			require.False(t, d.CleanupOverriddenAt.Valid)
			nextDep, err := repo.Queries.GetDeployment(
				context.Background(),
				next,
			)
			require.NoError(t, err)
			require.Equal(t, "queued", nextDep.Status)
		},
	)

	t.Run(
		"orphaned non-slot deployment unblocks retry-pair and deletion",
		func(t *testing.T) {
			repo, _ := openDeploymentCreationEngine(
				t,
				newDeploymentCreationEngine(t, "SQLite"),
			)
			owner, _ := queueRecoveryFixture(t, repo)
			seedStartedRemoteClaim(t, repo, owner, "race-agent")
			_, err := repo.DB.ExecContext(
				t.Context(),
				"UPDATE agents SET status='active', certificate_pem='pem', certificate_fingerprint='0000000000000000000000000000000000000000000000000000000000000001', encrypted_identity='id' WHERE id='race-agent'",
			)
			require.NoError(t, err)
			_, err = repo.RevokeAgent(t.Context(), "race-agent")
			require.NoError(t, err)
			// Simulate non-slot orphaned deployment (e.g. slot already cleared).
			require.NoError(
				t,
				repo.Queries.DeleteDeploymentSlot(t.Context(), owner),
			)

			orphaned, err := repo.OrphanedRemoteDeployments(t.Context())
			require.NoError(t, err)
			require.Len(t, orphaned, 1)
			require.Equal(t, owner, orphaned[0].DeploymentID)
			require.True(t, orphaned[0].CanResolveOrphaned)

			res, err := repo.ResolveOrphanedDeploymentQueue(
				t.Context(),
				owner,
				"non-slot orphan resolved",
				db.CreateAuditLogParams{},
			)
			require.NoError(t, err)
			require.True(t, res.Changed)
			require.False(t, res.SlotReleased)
			require.EqualValues(t, 1, res.OverriddenRuns)

			// Retry is idempotent.
			retry, err := repo.ResolveOrphanedDeploymentQueue(
				t.Context(),
				owner,
				"retry",
				db.CreateAuditLogParams{},
			)
			require.NoError(t, err)
			require.False(t, retry.Changed)

			// Agent deletion now succeeds.
			require.NoError(t, repo.DeleteAgent(t.Context(), "race-agent"))
		},
	)

	t.Run("unknown deployment returns ErrNoRows", func(t *testing.T) {
		repo, _ := openDeploymentCreationEngine(
			t,
			newDeploymentCreationEngine(t, "SQLite"),
		)
		_, err := repo.ResolveOrphanedDeploymentQueue(
			t.Context(),
			99999,
			"missing",
			db.CreateAuditLogParams{},
		)
		require.ErrorIs(t, err, sql.ErrNoRows)
	})

	t.Run(
		"rejects active ArgoCD sync and invalid audit JSON",
		func(t *testing.T) {
			repo, _ := openDeploymentCreationEngine(
				t,
				newDeploymentCreationEngine(t, "SQLite"),
			)
			owner, _ := queueRecoveryFixture(t, repo)
			seedStartedRemoteClaim(t, repo, owner, "race-agent")
			_, err := repo.DB.ExecContext(
				t.Context(),
				"UPDATE agents SET status='active', certificate_pem='pem', certificate_fingerprint='0000000000000000000000000000000000000000000000000000000000000001', encrypted_identity='id' WHERE id='race-agent'",
			)
			require.NoError(t, err)
			_, err = repo.RevokeAgent(t.Context(), "race-agent")
			require.NoError(t, err)
			_, err = repo.DB.ExecContext(
				t.Context(),
				`INSERT INTO argocd_sync_requests
(deployment_id,config_ciphertext,config_key,snapshot_json,operation_key,actor_id,state,created_at)
VALUES(?,'ct','k','{}','op-1',1,'observing',1)`,
				owner,
			)
			require.NoError(t, err)

			diag, err := repo.DeploymentQueueDiagnostics(t.Context())
			require.NoError(t, err)
			require.Len(t, diag, 1)
			require.False(t, diag[0].CanResolveOrphaned)

			_, err = repo.ResolveOrphanedDeploymentQueue(
				t.Context(),
				owner,
				"argo active",
				db.CreateAuditLogParams{},
			)
			require.ErrorIs(t, err, ErrQueueResolveArgoBarrier)

			// Finish ArgoCD sync, then verify invalid audit Details JSON fails.
			_, err = repo.DB.ExecContext(
				t.Context(),
				"UPDATE argocd_sync_requests SET state='finished' WHERE deployment_id=?",
				owner,
			)
			require.NoError(t, err)
			_, err = repo.ResolveOrphanedDeploymentQueue(
				t.Context(),
				owner,
				"bad audit json",
				db.CreateAuditLogParams{
					Details: sql.NullString{String: "{invalid", Valid: true},
				},
			)
			require.Error(t, err)
		},
	)

	t.Run(
		"releases stale overridden slot and handles empty next queue",
		func(t *testing.T) {
			repo, _ := openDeploymentCreationEngine(
				t,
				newDeploymentCreationEngine(t, "SQLite"),
			)
			owner, next := queueRecoveryFixture(t, repo)
			seedStartedRemoteClaim(t, repo, owner, "race-agent")
			_, err := repo.DB.ExecContext(
				t.Context(),
				"UPDATE agents SET status='active', certificate_pem='pem', certificate_fingerprint='0000000000000000000000000000000000000000000000000000000000000001', encrypted_identity='id' WHERE id='race-agent'",
			)
			require.NoError(t, err)
			_, err = repo.RevokeAgent(t.Context(), "race-agent")
			require.NoError(t, err)

			// Seed a completed run and duplicate agent run to cover
			// runNeedsResolution default branch and agent deduplication.
			_, err = repo.DB.ExecContext(
				t.Context(),
				`INSERT INTO deployment_steps(deployment_id,step_index,name,script_body)
VALUES(?,0,'done','true'),(?,1,'orphan','true')`,
				owner,
				owner,
			)
			require.NoError(t, err)
			_, err = repo.DB.ExecContext(
				t.Context(),
				`INSERT INTO remote_step_runs
(deployment_id,step_index,agent_id,state,started_at,finished_at)
VALUES
(?,0,'race-agent','succeeded',1,2),
(?,1,'race-agent','lost',1,2)`,
				owner,
				owner,
			)
			require.NoError(t, err)

			// Make next also a blocker so resolving owner cannot yet release
			// the slot, leaving owner overridden while still owning the slot.
			_, err = repo.Queries.CreateAgent(t.Context(), db.CreateAgentParams{
				ID:       "blocker-agent",
				Name:     "Blocker Agent",
				Endpoint: "https://blocker.invalid",
			})
			require.NoError(t, err)
			_, err = repo.DB.ExecContext(
				t.Context(),
				"UPDATE deployments SET status='cleanup_unconfirmed' WHERE id=?",
				next,
			)
			require.NoError(t, err)
			seedStartedRemoteClaim(t, repo, next, "blocker-agent")
			_, err = repo.DB.ExecContext(
				t.Context(),
				"UPDATE agents SET status='active', certificate_pem='pem', certificate_fingerprint='0000000000000000000000000000000000000000000000000000000000000002', encrypted_identity='id' WHERE id='blocker-agent'",
			)
			require.NoError(t, err)
			_, err = repo.RevokeAgent(t.Context(), "blocker-agent")
			require.NoError(t, err)

			res, err := repo.ResolveOrphanedDeploymentQueue(
				t.Context(),
				owner,
				"first override while sibling blocks",
				db.CreateAuditLogParams{
					Details: sql.NullString{
						String: `{"source":"test"}`,
						Valid:  true,
					},
				},
			)
			require.NoError(t, err)
			require.True(t, res.Changed)
			require.False(t, res.SlotReleased)
			require.Equal(t, []string{"race-agent"}, res.OverriddenAgentIDs)

			// Diagnostics now reports CleanupOverridden=true on the slot.
			diag, err := repo.DeploymentQueueDiagnostics(t.Context())
			require.NoError(t, err)
			require.Len(t, diag, 1)
			require.True(t, diag[0].CleanupOverridden)

			// Re-resolving owner while next still blocks returns not-orphaned.
			_, err = repo.ResolveOrphanedDeploymentQueue(
				t.Context(),
				owner,
				"still blocked by sibling",
				db.CreateAuditLogParams{},
			)
			require.ErrorIs(t, err, ErrQueueResolveNotOrphaned)

			// Confirm next's cleanup directly so owner has no blockers, then
			// resolve owner again to exercise resolveStaleOverriddenSlotTx and
			// releasing a slot with no queued successor.
			_, err = repo.DB.ExecContext(
				t.Context(),
				"UPDATE remote_deployment_claims SET state='failed',cleanup_confirmed_at=10 WHERE deployment_id=?",
				next,
			)
			require.NoError(t, err)
			_, err = repo.DB.ExecContext(
				t.Context(),
				"UPDATE deployments SET status='failed',cleanup_confirmed_at=10 WHERE id=?",
				next,
			)
			require.NoError(t, err)

			staleRes, err := repo.ResolveOrphanedDeploymentQueue(
				t.Context(),
				owner,
				"release stale overridden slot",
				db.CreateAuditLogParams{},
			)
			require.NoError(t, err)
			require.True(t, staleRes.Changed)
			require.True(t, staleRes.SlotReleased)

			_, err = repo.Queries.GetDeploymentSlot(t.Context(), owner)
			require.ErrorIs(t, err, sql.ErrNoRows)
		},
	)

	t.Run(
		"resolving non-owner advances slot owned by another cleared deployment",
		func(t *testing.T) {
			repo, _ := openDeploymentCreationEngine(
				t,
				newDeploymentCreationEngine(t, "SQLite"),
			)
			owner, next := queueRecoveryFixture(t, repo)
			// Owner is already failed with cleanup_confirmed_at, but next holds
			// a revoked-agent blocker keeping owner's slot stuck.
			_, err := repo.DB.ExecContext(
				t.Context(),
				"UPDATE deployments SET status='failed',cleanup_confirmed_at=10 WHERE id=?",
				owner,
			)
			require.NoError(t, err)
			_, err = repo.DB.ExecContext(
				t.Context(),
				"UPDATE deployments SET status='cleanup_unconfirmed' WHERE id=?",
				next,
			)
			require.NoError(t, err)
			seedStartedRemoteClaim(t, repo, next, "race-agent")
			_, err = repo.DB.ExecContext(
				t.Context(),
				"UPDATE agents SET status='active', certificate_pem='pem', certificate_fingerprint='0000000000000000000000000000000000000000000000000000000000000003', encrypted_identity='id' WHERE id='race-agent'",
			)
			require.NoError(t, err)
			_, err = repo.RevokeAgent(t.Context(), "race-agent")
			require.NoError(t, err)

			// First check non-owner resolve when slot owner is NOT cleared:
			// remove owner's cleanup_confirmed_at temporarily.
			_, err = repo.DB.ExecContext(
				t.Context(),
				"UPDATE deployments SET cleanup_confirmed_at=NULL WHERE id=?",
				owner,
			)
			require.NoError(t, err)
			// Add a step run with revoked agent to test owner!=id
			// with canAdvance=false.
			_, err = repo.DB.ExecContext(
				t.Context(),
				`INSERT INTO deployment_steps(deployment_id,step_index,name,script_body)
VALUES(?,0,'s1','true'),(?,1,'s2','true')`,
				next,
				next,
			)
			require.NoError(t, err)
			_, err = repo.DB.ExecContext(
				t.Context(),
				`INSERT INTO remote_step_runs
(deployment_id,step_index,agent_id,state,started_at,finished_at)
VALUES(?,0,'race-agent','lost',1,2)`,
				next,
			)
			require.NoError(t, err)
			resNoAdv, err := repo.ResolveOrphanedDeploymentQueue(
				t.Context(),
				next,
				"resolve non-owner while owner unconfirmed",
				db.CreateAuditLogParams{},
			)
			require.NoError(t, err)
			require.True(t, resNoAdv.Changed)
			require.False(t, resNoAdv.SlotReleased)

			// Now confirm owner's cleanup and seed another orphaned run on next
			// so resolving next advances owner's cleared slot (owner != id,
			// canAdvance = true -> slot becomes empty).
			_, err = repo.DB.ExecContext(
				t.Context(),
				"UPDATE deployments SET cleanup_confirmed_at=10 WHERE id=?",
				owner,
			)
			require.NoError(t, err)
			_, err = repo.DB.ExecContext(
				t.Context(),
				`INSERT INTO remote_step_runs
(deployment_id,step_index,agent_id,state,started_at,finished_at)
VALUES(?,1,'race-agent','lost',1,2)`,
				next,
			)
			require.NoError(t, err)
			resAdv, err := repo.ResolveOrphanedDeploymentQueue(
				t.Context(),
				next,
				"resolve non-owner and release owner slot",
				db.CreateAuditLogParams{},
			)
			require.NoError(t, err)
			require.True(t, resAdv.Changed)
			require.True(t, resAdv.SlotReleased)
			_, err = repo.Queries.GetDeploymentSlot(t.Context(), owner)
			require.ErrorIs(t, err, sql.ErrNoRows)
		},
	)
}
