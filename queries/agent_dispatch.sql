-- name: LockClaimAgent :execrows
UPDATE agents SET updated_at = updated_at WHERE id = ? AND status = 'active'
AND EXISTS (SELECT 1 FROM agent_pairings p
    WHERE p.agent_id = agents.id AND p.state = 'paired');

-- name: CurrentUnixTime :one
SELECT CAST(unixepoch() AS BIGINT) AS now;

-- name: CreateRemoteDeploymentClaim :execrows
INSERT INTO remote_deployment_claims (deployment_id, agent_id)
SELECT d.id, d.assigned_agent_id FROM deployments d
WHERE d.id = sqlc.arg(deployment_id) AND d.assigned_agent_id IS NOT NULL
  AND d.status IN ('pending', 'pending_approval')
  AND NOT EXISTS (SELECT 1 FROM remote_deployment_claims c
      WHERE c.deployment_id = d.id);

-- name: GetRemoteDeploymentClaim :one
SELECT * FROM remote_deployment_claims WHERE deployment_id = ?;

-- name: LockRemoteLifecycleClaim :execrows
UPDATE remote_deployment_claims SET updated_at = updated_at -- NOSONAR: intentional write lock
WHERE deployment_id = sqlc.arg(deployment_id)
  AND agent_id = sqlc.arg(agent_id)
  AND claim_token_hash = sqlc.arg(claim_token_hash);

-- name: LockRemoteMaintenanceClaim :execrows
UPDATE remote_deployment_claims SET updated_at = updated_at -- NOSONAR: intentional write lock
WHERE deployment_id = sqlc.arg(deployment_id)
  AND agent_id = sqlc.arg(agent_id);

-- name: ListRemoteLifecycleClaims :many
SELECT deployment_id, agent_id, state FROM remote_deployment_claims
WHERE state IN ('claimed', 'started', 'cancel_requested')
ORDER BY agent_id ASC, deployment_id ASC;

-- name: ListWaitingRemoteDeploymentClaims :many
SELECT c.deployment_id FROM remote_deployment_claims c
JOIN deployments d ON d.id = c.deployment_id
WHERE c.agent_id = sqlc.arg(agent_id) AND c.state = 'waiting'
  AND d.assigned_agent_id = c.agent_id AND d.status = 'pending'
  AND EXISTS (SELECT 1 FROM environment_deployment_slots slot WHERE slot.deployment_id = d.id)
  AND NOT EXISTS (SELECT 1 FROM deployment_steps s
      WHERE s.deployment_id = d.id AND s.included = 1 AND NOT EXISTS (
          SELECT 1 FROM agent_step_capabilities capability
          WHERE capability.agent_id = c.agent_id
            AND capability.interpreter = s.interpreter
            AND capability.execution_mode = s.agent_execution_mode))
  AND NOT EXISTS (SELECT 1 FROM remote_step_runs busy WHERE busy.agent_id = c.agent_id
      AND ((busy.state = 'cleanup_unconfirmed' AND busy.cleanup_confirmed_at IS NULL AND busy.cleanup_overridden_at IS NULL)
        OR (busy.state = 'cancel_requested' AND busy.started_at IS NULL
          AND busy.prestart_input = 1)))
  AND NOT EXISTS (SELECT 1 FROM remote_deployment_claims busy WHERE busy.agent_id = c.agent_id
      AND busy.state = 'cleanup_unconfirmed' AND busy.cleanup_confirmed_at IS NULL AND busy.cleanup_overridden_at IS NULL)
ORDER BY c.created_at ASC, c.deployment_id ASC;

-- name: FailUnsupportedWaitingRemoteDeploymentClaims :exec
UPDATE remote_deployment_claims SET state = 'failed',
    reason = 'remote_execution_capability_unavailable',
    finished_at = sqlc.arg(now), updated_at = sqlc.arg(now)
WHERE remote_deployment_claims.agent_id = sqlc.arg(agent_id)
  AND remote_deployment_claims.state = 'waiting'
  AND EXISTS (SELECT 1 FROM deployment_steps s
      WHERE s.deployment_id = remote_deployment_claims.deployment_id
        AND s.included = 1
        AND NOT EXISTS (SELECT 1 FROM agent_step_capabilities capability
            WHERE capability.agent_id = remote_deployment_claims.agent_id
              AND capability.interpreter = s.interpreter
              AND capability.execution_mode = s.agent_execution_mode));

-- name: FailUnsupportedRemoteDeploymentStatus :many
UPDATE deployments SET status = 'failed', window_opens_at = 0, finished_at = sqlc.arg(now)
WHERE status IN ('queued', 'pending', 'pending_approval')
  AND EXISTS (SELECT 1 FROM remote_deployment_claims c
      WHERE c.deployment_id = deployments.id AND c.agent_id = sqlc.arg(agent_id)
        AND c.state = 'failed')
RETURNING kind, operation, started_at;

-- name: FailWaitingRemotePayload :exec
UPDATE remote_deployment_claims SET state = 'failed',
    reason = sqlc.arg(reason), finished_at = sqlc.arg(now),
    updated_at = sqlc.arg(now)
WHERE deployment_id = sqlc.arg(deployment_id) AND agent_id = sqlc.arg(agent_id)
  AND state = 'waiting';

-- name: LockWaitingRemoteDeploymentClaim :execrows
UPDATE remote_deployment_claims SET updated_at = updated_at -- NOSONAR: intentional write lock
WHERE deployment_id = sqlc.arg(deployment_id)
  AND agent_id = sqlc.arg(agent_id)
  AND state = 'waiting'
  AND claim_token_hash IS NULL
  AND ciphertext IS NULL;

-- name: LockPendingRemoteDeployment :execrows
UPDATE deployments SET status = status -- NOSONAR: intentional write lock
WHERE id = sqlc.arg(deployment_id)
  AND assigned_agent_id = sqlc.arg(agent_id)
  AND status = 'pending';

-- name: ClaimRemoteDeployment :execrows
UPDATE remote_deployment_claims SET state = 'claimed',
    claim_token_hash = sqlc.arg(claim_token_hash),
    ciphertext = sqlc.arg(ciphertext),
    claim_expires_at = CAST(sqlc.arg(claim_expires_at) AS BIGINT),
    last_heartbeat_at = CAST(sqlc.arg(now) AS BIGINT),
    updated_at = CAST(sqlc.arg(now) AS BIGINT)
WHERE remote_deployment_claims.deployment_id = sqlc.arg(deployment_id)
  AND remote_deployment_claims.agent_id = sqlc.arg(agent_id)
  AND remote_deployment_claims.state = 'waiting'
  AND remote_deployment_claims.claim_token_hash IS NULL
  AND remote_deployment_claims.started_at IS NULL
  AND CAST(sqlc.arg(claim_expires_at) AS BIGINT) >
      CAST(sqlc.arg(now) AS BIGINT)
  AND EXISTS (SELECT 1 FROM deployments d
      WHERE d.id = remote_deployment_claims.deployment_id
        AND d.assigned_agent_id = remote_deployment_claims.agent_id
        AND d.status = 'pending'
        AND EXISTS (SELECT 1 FROM environment_deployment_slots slot WHERE slot.deployment_id = d.id))
  AND EXISTS (SELECT 1 FROM agents a
      WHERE a.id = remote_deployment_claims.agent_id AND a.status = 'active' AND a.draining = 0
        AND EXISTS (SELECT 1 FROM agent_pairings p
            WHERE p.agent_id = a.id AND p.state = 'paired'))
  AND NOT EXISTS (SELECT 1 FROM remote_deployment_claims busy
      WHERE busy.agent_id = remote_deployment_claims.agent_id
        AND busy.deployment_id <> remote_deployment_claims.deployment_id
        AND busy.state IN ('claimed', 'started', 'cancel_requested'))
  AND NOT EXISTS (SELECT 1 FROM deployment_steps s
      WHERE s.deployment_id = remote_deployment_claims.deployment_id
        AND s.included = 1
        AND NOT EXISTS (SELECT 1 FROM agent_step_capabilities capability
            WHERE capability.agent_id = remote_deployment_claims.agent_id
              AND capability.interpreter = s.interpreter
              AND capability.execution_mode = s.agent_execution_mode))
  AND NOT EXISTS (SELECT 1 FROM remote_step_runs busy
      WHERE busy.agent_id = remote_deployment_claims.agent_id
        AND ((busy.state = 'cleanup_unconfirmed' AND busy.cleanup_confirmed_at IS NULL AND busy.cleanup_overridden_at IS NULL)
          OR (busy.state = 'cancel_requested' AND busy.started_at IS NULL
            AND busy.prestart_input = 1)))
  AND NOT EXISTS (SELECT 1 FROM remote_deployment_claims busy
      WHERE busy.agent_id = remote_deployment_claims.agent_id
        AND busy.state = 'cleanup_unconfirmed' AND busy.cleanup_confirmed_at IS NULL AND busy.cleanup_overridden_at IS NULL);

-- name: ExpireRemoteClaim :execrows
UPDATE remote_deployment_claims SET
    state = CASE WHEN expired_claims = 0 THEN 'waiting' ELSE 'cancelled' END, -- NOSONAR: schema state literals are shared across portable SQL statements.
    reason = CASE WHEN expired_claims = 0 THEN NULL ELSE 'remote_agent_did_not_start' END,
    finished_at = CASE WHEN expired_claims = 0 THEN NULL ELSE sqlc.arg(now) END,
    cancel_requested_at = CASE WHEN expired_claims = 0 THEN NULL ELSE sqlc.arg(now) END,
    expired_claims = expired_claims + 1,
    claim_token_hash = NULL, ciphertext = NULL, claim_expires_at = NULL,
    last_heartbeat_at = NULL, updated_at = sqlc.arg(now)
WHERE deployment_id = sqlc.arg(deployment_id)
  AND agent_id = sqlc.arg(agent_id)
  AND state = 'claimed' AND started_at IS NULL
  AND claim_expires_at <= sqlc.arg(now);

-- name: FailUnstartedRemoteDeploymentStatus :execrows
UPDATE deployments SET status = 'failed', finished_at = sqlc.arg(now)
WHERE id = sqlc.arg(deployment_id)
  AND assigned_agent_id = sqlc.arg(agent_id) AND status = 'pending';

-- name: StartRemoteDeployment :execrows
UPDATE remote_deployment_claims SET state = 'started',
    started_at = sqlc.arg(now), updated_at = sqlc.arg(now)
WHERE remote_deployment_claims.deployment_id = sqlc.arg(deployment_id)
  AND remote_deployment_claims.agent_id = sqlc.arg(agent_id)
  AND remote_deployment_claims.claim_token_hash = sqlc.arg(claim_token_hash)
  AND remote_deployment_claims.state = 'claimed'
  AND remote_deployment_claims.started_at IS NULL
  AND remote_deployment_claims.claim_expires_at > sqlc.arg(now)
  AND EXISTS (SELECT 1 FROM deployments d
      WHERE d.id = remote_deployment_claims.deployment_id
        AND d.assigned_agent_id = remote_deployment_claims.agent_id
        AND d.status = 'pending')
  AND EXISTS (SELECT 1 FROM agents a
      WHERE a.id = remote_deployment_claims.agent_id AND a.status = 'active'
        AND EXISTS (SELECT 1 FROM agent_pairings p
            WHERE p.agent_id = a.id AND p.state = 'paired'));

-- name: StartRemoteDeploymentStatus :execrows
UPDATE deployments SET status = 'running', started_at = sqlc.arg(now)
WHERE id = sqlc.arg(deployment_id)
  AND assigned_agent_id = sqlc.arg(agent_id)
  AND status = 'pending' AND started_at IS NULL;

-- name: HeartbeatRemoteDeployment :execrows
UPDATE remote_deployment_claims SET last_heartbeat_at = sqlc.arg(now),
    updated_at = sqlc.arg(now)
WHERE remote_deployment_claims.deployment_id = sqlc.arg(deployment_id)
  AND remote_deployment_claims.agent_id = sqlc.arg(agent_id)
  AND remote_deployment_claims.claim_token_hash = sqlc.arg(claim_token_hash)
  AND remote_deployment_claims.state IN ('started', 'cancel_requested')
  AND remote_deployment_claims.last_heartbeat_at <= sqlc.arg(now)
  AND EXISTS (SELECT 1 FROM agents a
      WHERE a.id = remote_deployment_claims.agent_id AND a.status = 'active'
        AND EXISTS (SELECT 1 FROM agent_pairings p
            WHERE p.agent_id = a.id AND p.state = 'paired'));

-- name: FinishRemoteDeployment :execrows
UPDATE remote_deployment_claims SET state = sqlc.arg(state),
    reason = sqlc.narg(reason), finished_at = sqlc.arg(now),
    cancel_requested_at = NULL,
    updated_at = sqlc.arg(now)
WHERE remote_deployment_claims.deployment_id = sqlc.arg(deployment_id)
  AND remote_deployment_claims.agent_id = sqlc.arg(agent_id)
  AND remote_deployment_claims.claim_token_hash = sqlc.arg(claim_token_hash)
  AND (remote_deployment_claims.state IN ('started', 'lost', 'cancel_unconfirmed') OR
      (remote_deployment_claims.state = 'cancel_requested' AND sqlc.arg(state) = 'cleanup_unconfirmed'))
  AND remote_deployment_claims.started_at IS NOT NULL
  AND (sqlc.arg(state) = 'succeeded' OR sqlc.arg(state) = 'failed'
      OR sqlc.arg(state) = 'cleanup_unconfirmed')
  AND EXISTS (SELECT 1 FROM deployments d
      WHERE d.id = remote_deployment_claims.deployment_id
        AND d.assigned_agent_id = remote_deployment_claims.agent_id
        AND d.status IN ('running', 'failed'))
  AND EXISTS (SELECT 1 FROM agents a
      WHERE a.id = remote_deployment_claims.agent_id AND a.status = 'active'
        AND EXISTS (SELECT 1 FROM agent_pairings p
            WHERE p.agent_id = a.id AND p.state = 'paired'));

-- name: FinishRemoteDeploymentStatus :execrows
UPDATE deployments SET status = sqlc.arg(state), finished_at = sqlc.arg(now)
WHERE id = sqlc.arg(deployment_id)
  AND assigned_agent_id = sqlc.arg(agent_id)
  AND (status = 'running' OR (status = 'failed' AND sqlc.arg(state) = 'cleanup_unconfirmed'));

-- name: LockRemoteDeploymentClaim :execrows
UPDATE remote_deployment_claims SET updated_at = updated_at -- NOSONAR: intentional write lock
WHERE remote_deployment_claims.deployment_id = sqlc.arg(deployment_id)
  AND remote_deployment_claims.agent_id = sqlc.arg(agent_id)
  AND remote_deployment_claims.claim_token_hash = sqlc.arg(claim_token_hash)
  AND remote_deployment_claims.state IN ('started', 'cancel_requested')
  AND EXISTS (SELECT 1 FROM agents a
      WHERE a.id = remote_deployment_claims.agent_id AND a.status = 'active'
        AND EXISTS (SELECT 1 FROM agent_pairings p
            WHERE p.agent_id = a.id AND p.state = 'paired'));

-- name: RequestRemoteDeploymentCancellation :execrows
UPDATE remote_deployment_claims SET
    state = CASE WHEN started_at IS NULL THEN 'cancelled'
        ELSE 'cancel_requested' END,
    finished_at = CASE WHEN started_at IS NULL
        THEN CAST(sqlc.arg(now) AS BIGINT) ELSE NULL END,
    cancel_requested_at = CAST(sqlc.arg(now) AS BIGINT),
    updated_at = CAST(sqlc.arg(now) AS BIGINT)
WHERE deployment_id = sqlc.arg(deployment_id)
  AND state IN ('waiting', 'claimed', 'started');

-- name: CancelRemoteDeploymentStatus :execrows
UPDATE deployments SET status = 'cancelled', finished_at = sqlc.arg(now)
WHERE id = sqlc.arg(deployment_id)
  AND assigned_agent_id = sqlc.arg(agent_id)
  AND status IN ('queued', 'pending', 'pending_approval', 'running');

-- name: AcknowledgeRemoteDeploymentCancellation :execrows
UPDATE remote_deployment_claims SET state = 'cancelled',
    finished_at = sqlc.arg(now), updated_at = sqlc.arg(now)
WHERE deployment_id = sqlc.arg(deployment_id)
  AND agent_id = sqlc.arg(agent_id)
  AND claim_token_hash = sqlc.arg(claim_token_hash)
  AND state IN ('cancel_requested', 'cancel_unconfirmed');

-- name: ExpireRemoteCancellation :execrows
UPDATE remote_deployment_claims SET state = 'cancel_unconfirmed',
    reason = 'remote_cancel_unconfirmed', finished_at = sqlc.arg(now),
    updated_at = sqlc.arg(now), log_buffer_ciphertext = NULL
WHERE state = 'cancel_requested'
  AND cancel_requested_at <= sqlc.arg(stale_before);

-- name: ExpireRemoteCancellationClaim :execrows
UPDATE remote_deployment_claims SET state = 'cancel_unconfirmed',
    reason = 'remote_cancel_unconfirmed', finished_at = sqlc.arg(now),
    updated_at = sqlc.arg(now), log_buffer_ciphertext = NULL
WHERE deployment_id = sqlc.arg(deployment_id)
  AND agent_id = sqlc.arg(agent_id)
  AND state = 'cancel_requested'
  AND cancel_requested_at <= sqlc.arg(stale_before);

-- name: LoseStaleRemoteClaims :execrows
UPDATE remote_deployment_claims SET state = 'lost',
    reason = 'remote_agent_lost', finished_at = sqlc.arg(now),
    updated_at = sqlc.arg(now), log_buffer_ciphertext = NULL
WHERE state = 'started'
  AND last_heartbeat_at <= sqlc.arg(stale_before);

-- name: LoseStaleRemoteClaim :execrows
UPDATE remote_deployment_claims SET state = 'lost',
    reason = 'remote_agent_lost', finished_at = sqlc.arg(now),
    updated_at = sqlc.arg(now), log_buffer_ciphertext = NULL
WHERE deployment_id = sqlc.arg(deployment_id)
  AND agent_id = sqlc.arg(agent_id)
  AND state = 'started'
  AND last_heartbeat_at <= sqlc.arg(stale_before);

-- name: FailRemoteDeploymentStatus :execrows
UPDATE deployments SET status = 'failed', finished_at = sqlc.arg(now)
WHERE id = sqlc.arg(deployment_id)
  AND assigned_agent_id = sqlc.arg(agent_id)
  AND status = 'running';

-- name: ConfirmRemoteDeploymentCleanup :exec
UPDATE remote_deployment_claims SET cleanup_confirmed_at = sqlc.arg(now)
WHERE agent_id = sqlc.arg(agent_id) AND state = 'cleanup_unconfirmed'
  AND cleanup_confirmed_at IS NULL;
