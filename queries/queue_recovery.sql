-- name: ListDeploymentQueueSlots :many
SELECT deployment_id FROM environment_deployment_slots
ORDER BY environment_id ASC, project_id ASC;

-- name: ListOrphanedRemoteDeployments :many
SELECT d.id FROM deployments d
WHERE d.container_namespace IS NULL
  AND d.status NOT IN ('waiting_rollout', 'queued', 'pending', 'pending_approval', 'running', 'publishing_artifact', 'awaiting_artifact_approval')
  AND NOT EXISTS (SELECT 1 FROM environment_deployment_slots slot WHERE slot.deployment_id = d.id)
  AND (
    EXISTS (
      SELECT 1 FROM remote_step_runs s
      LEFT JOIN agents a ON a.id = s.agent_id
      WHERE s.deployment_id = d.id
        AND COALESCE(a.status, 'missing') IN ('revoked', 'missing')
        AND (s.state IN ('claimed', 'started', 'cancel_requested')
          OR (s.state IN ('lost', 'cancel_unconfirmed') AND s.cleanup_overridden_at IS NULL)
          OR (s.state = 'cleanup_unconfirmed' AND s.cleanup_confirmed_at IS NULL AND s.cleanup_overridden_at IS NULL)
          OR NULLIF(s.log_buffer_ciphertext, '') IS NOT NULL)
    )
    OR EXISTS (
      SELECT 1 FROM remote_deployment_claims c
      LEFT JOIN agents a ON a.id = c.agent_id
      WHERE c.deployment_id = d.id
        AND COALESCE(a.status, 'missing') IN ('revoked', 'missing')
        AND (c.state IN ('claimed', 'started', 'cancel_requested')
          OR (c.state IN ('lost', 'cancel_unconfirmed') AND c.cleanup_overridden_at IS NULL)
          OR (c.state = 'cleanup_unconfirmed' AND c.cleanup_confirmed_at IS NULL AND c.cleanup_overridden_at IS NULL)
          OR NULLIF(c.log_buffer_ciphertext, '') IS NOT NULL)
    )
  )
ORDER BY d.id ASC;

-- name: GetDeploymentQueueContext :one
SELECT p.id AS project_id, p.name AS project_name,
    e.id AS environment_id, e.name AS environment_name
FROM deployments d
JOIN releases r ON r.id = d.release_id
JOIN projects p ON p.id = r.project_id
JOIN environments e ON e.id = d.environment_id
WHERE d.id = sqlc.arg(deployment_id);

-- name: CountDeploymentBufferedRemoteLogs :one
SELECT
  (SELECT COUNT(*) FROM remote_step_runs s WHERE s.deployment_id = sqlc.arg(deployment_id)
    AND NULLIF(s.log_buffer_ciphertext, '') IS NOT NULL)
  + (SELECT COUNT(*) FROM remote_deployment_claims c WHERE c.deployment_id = sqlc.arg(deployment_id)
    AND NULLIF(c.log_buffer_ciphertext, '') IS NOT NULL);

-- name: ListDeploymentRecoveryRuns :many
SELECT s.agent_id, s.state, s.cleanup_confirmed_at, s.cleanup_overridden_at,
    CAST(CASE WHEN NULLIF(s.log_buffer_ciphertext, '') IS NOT NULL THEN 1 ELSE 0 END AS INTEGER) AS has_buffered_logs,
    COALESCE(a.status, 'missing') AS agent_status
FROM remote_step_runs s LEFT JOIN agents a ON a.id = s.agent_id
WHERE s.deployment_id = sqlc.arg(deployment_id)
UNION ALL
SELECT c.agent_id, c.state, c.cleanup_confirmed_at, c.cleanup_overridden_at,
    CAST(CASE WHEN NULLIF(c.log_buffer_ciphertext, '') IS NOT NULL THEN 1 ELSE 0 END AS INTEGER) AS has_buffered_logs,
    COALESCE(a.status, 'missing') AS agent_status
FROM remote_deployment_claims c LEFT JOIN agents a ON a.id = c.agent_id
WHERE c.deployment_id = sqlc.arg(deployment_id)
ORDER BY agent_id ASC, state ASC;

-- name: HasActiveDeploymentArgoSync :one
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM argocd_sync_requests a
    WHERE a.deployment_id = sqlc.arg(deployment_id)
      AND a.state IN ('submitting', 'observing', 'uncertain')
) THEN 1 ELSE 0 END;

-- name: OverrideOrphanedRemoteStepRuns :execrows
UPDATE remote_step_runs SET
    state = CASE
        WHEN state IN ('waiting', 'claimed') THEN 'failed'
        WHEN state IN ('started', 'cancel_requested') THEN 'lost'
        ELSE state END,
    finished_at = CASE
        WHEN state IN ('waiting', 'claimed', 'started', 'cancel_requested')
        THEN COALESCE(finished_at, sqlc.arg(now))
        ELSE finished_at END,
    cancel_requested_at = CASE
        WHEN state IN ('waiting', 'claimed', 'started', 'cancel_requested')
        THEN NULL
        ELSE cancel_requested_at END,
    cleanup_overridden_at = CASE
        WHEN state IN ('waiting', 'claimed', 'started', 'cancel_requested', 'lost', 'cancel_unconfirmed')
          OR (state = 'cleanup_unconfirmed' AND cleanup_confirmed_at IS NULL)
        THEN COALESCE(cleanup_overridden_at, sqlc.arg(now))
        ELSE cleanup_overridden_at END,
    log_buffer_ciphertext = NULL,
    updated_at = sqlc.arg(now)
WHERE deployment_id = sqlc.arg(deployment_id)
  AND NOT EXISTS (
      SELECT 1 FROM agents a
      WHERE a.id = remote_step_runs.agent_id AND a.status <> 'revoked'
  )
  AND (state IN ('claimed', 'started', 'cancel_requested')
    OR (state IN ('lost', 'cancel_unconfirmed') AND cleanup_overridden_at IS NULL)
    OR (state = 'cleanup_unconfirmed' AND cleanup_confirmed_at IS NULL AND cleanup_overridden_at IS NULL)
    OR NULLIF(log_buffer_ciphertext, '') IS NOT NULL);

-- name: OverrideOrphanedRemoteDeploymentClaims :execrows
UPDATE remote_deployment_claims SET
    state = CASE
        WHEN state IN ('waiting', 'claimed') AND started_at IS NULL THEN 'failed'
        WHEN state IN ('started', 'cancel_requested') AND started_at IS NOT NULL THEN 'lost'
        ELSE state END,
    reason = CASE
        WHEN state IN ('waiting', 'claimed') AND started_at IS NULL THEN 'remote_agent_revoked_before_start'
        WHEN state IN ('started', 'cancel_requested') AND started_at IS NOT NULL THEN COALESCE(reason, 'remote_agent_revoked_after_start')
        ELSE reason END,
    finished_at = CASE
        WHEN state IN ('waiting', 'claimed', 'started', 'cancel_requested')
        THEN COALESCE(finished_at, sqlc.arg(now))
        ELSE finished_at END,
    cancel_requested_at = CASE
        WHEN state IN ('waiting', 'claimed', 'started', 'cancel_requested')
        THEN NULL
        ELSE cancel_requested_at END,
    cleanup_overridden_at = CASE
        WHEN state IN ('waiting', 'claimed', 'started', 'cancel_requested', 'lost', 'cancel_unconfirmed')
          OR (state = 'cleanup_unconfirmed' AND cleanup_confirmed_at IS NULL)
        THEN COALESCE(cleanup_overridden_at, sqlc.arg(now))
        ELSE cleanup_overridden_at END,
    log_buffer_ciphertext = NULL,
    updated_at = sqlc.arg(now)
WHERE deployment_id = sqlc.arg(deployment_id)
  AND NOT EXISTS (
      SELECT 1 FROM agents a
      WHERE a.id = remote_deployment_claims.agent_id AND a.status <> 'revoked'
  )
  AND (state IN ('claimed', 'started', 'cancel_requested')
    OR (state IN ('lost', 'cancel_unconfirmed') AND cleanup_overridden_at IS NULL)
    OR (state = 'cleanup_unconfirmed' AND cleanup_confirmed_at IS NULL AND cleanup_overridden_at IS NULL)
    OR NULLIF(log_buffer_ciphertext, '') IS NOT NULL);

-- name: MarkDeploymentCleanupOverridden :exec
UPDATE deployments SET cleanup_overridden_at = COALESCE(cleanup_overridden_at, sqlc.arg(now))
WHERE id = sqlc.arg(deployment_id)
  AND container_namespace IS NULL;
