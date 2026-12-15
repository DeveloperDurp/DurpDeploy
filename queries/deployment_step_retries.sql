-- name: CreateDeploymentStepRetry :one
INSERT INTO deployment_step_retries (
    child_deployment_id, source_deployment_id, root_deployment_id,
    original_step_index, original_agent_id, retry_sequence, actor_user_id, created_at
)
VALUES (
    sqlc.arg(child_deployment_id), sqlc.arg(source_deployment_id), sqlc.arg(root_deployment_id),
    sqlc.arg(original_step_index), CAST(sqlc.narg(original_agent_id) AS TEXT), sqlc.arg(retry_sequence),
    CAST(sqlc.narg(actor_user_id) AS INTEGER), sqlc.arg(created_at)
) RETURNING *;

-- name: GetDeploymentStepRetryByChild :one
SELECT r.child_deployment_id, r.source_deployment_id, r.root_deployment_id,
    r.original_step_index, r.original_agent_id, r.retry_sequence,
    r.actor_user_id, r.created_at, d.status AS child_status,
    COALESCE(u.name, '') AS actor_name
FROM deployment_step_retries r
JOIN deployments d ON d.id = r.child_deployment_id
LEFT JOIN users u ON u.id = r.actor_user_id
WHERE r.child_deployment_id = ?;

-- name: ListDeploymentStepRetriesByRoot :many
SELECT r.child_deployment_id, r.source_deployment_id, r.root_deployment_id,
    r.original_step_index, r.original_agent_id, r.retry_sequence,
    r.actor_user_id, r.created_at, d.status AS child_status,
    COALESCE(u.name, '') AS actor_name
FROM deployment_step_retries r
JOIN deployments d ON d.id = r.child_deployment_id
LEFT JOIN users u ON u.id = r.actor_user_id
WHERE r.root_deployment_id = ?
ORDER BY r.original_step_index ASC, r.retry_sequence ASC, r.created_at ASC, r.child_deployment_id ASC;

-- name: GetMaxDeploymentStepRetrySequence :one
SELECT CAST(COALESCE(MAX(retry_sequence), 0) AS BIGINT)
FROM deployment_step_retries
WHERE root_deployment_id = sqlc.arg(root_deployment_id)
  AND original_step_index = sqlc.arg(original_step_index)
  AND COALESCE(original_agent_id, '') = CAST(sqlc.arg(target_key) AS TEXT);

-- name: CreateDeploymentStepRetrySlot :exec
INSERT INTO deployment_step_retry_slots (
    source_deployment_id, original_step_index, target_key, environment_id, child_deployment_id, created_at
)
VALUES (?, ?, ?, ?, ?, ?);

-- name: GetDeploymentStepRetrySlot :one
SELECT * FROM deployment_step_retry_slots
WHERE environment_id = ? AND source_deployment_id = ? AND original_step_index = ? AND target_key = ?;

-- name: ListDeploymentStepRetrySlotsBySource :many
SELECT * FROM deployment_step_retry_slots
WHERE source_deployment_id = ?
ORDER BY original_step_index ASC, target_key ASC;

-- name: ReleaseCompletedStepRetrySlots :exec
DELETE FROM deployment_step_retry_slots
WHERE deployment_step_retry_slots.environment_id = sqlc.arg(environment_id)
  AND EXISTS (
    SELECT 1 FROM deployments d
    WHERE d.id = deployment_step_retry_slots.child_deployment_id
      AND d.environment_id = sqlc.arg(environment_id)
      AND d.status IN ('succeeded', 'failed', 'cancelled', 'rejected', 'expired', 'cleanup_unconfirmed')
      AND NOT EXISTS (SELECT 1 FROM container_create_intents i WHERE i.deployment_id = d.id)
      AND NOT EXISTS (SELECT 1 FROM container_stage_claims s WHERE s.deployment_id = d.id)
      AND NOT (
          d.status = 'cleanup_unconfirmed'
          AND (
              d.container_namespace IS NOT NULL
              OR (
                  d.cleanup_confirmed_at IS NULL
                  AND d.cleanup_overridden_at IS NULL
                  AND NOT EXISTS (SELECT 1 FROM remote_step_runs r WHERE r.deployment_id = d.id AND r.state = 'cleanup_unconfirmed')
                  AND NOT EXISTS (SELECT 1 FROM remote_deployment_claims c WHERE c.deployment_id = d.id AND c.state = 'cleanup_unconfirmed')
              )
          )
      )
      AND NOT EXISTS (
          SELECT 1 FROM remote_step_runs r
          WHERE r.deployment_id = d.id
            AND (
                r.state IN ('waiting', 'claimed', 'started', 'cancel_requested')
                OR (r.state IN ('lost', 'cancel_unconfirmed') AND r.cleanup_overridden_at IS NULL)
                OR (r.state = 'cleanup_unconfirmed' AND r.cleanup_confirmed_at IS NULL AND r.cleanup_overridden_at IS NULL)
                OR r.log_buffer_ciphertext IS NOT NULL
            )
      )
      AND NOT EXISTS (
          SELECT 1 FROM remote_deployment_claims c
          WHERE c.deployment_id = d.id
            AND (
                c.state IN ('waiting', 'claimed', 'started', 'cancel_requested')
                OR (c.state IN ('lost', 'cancel_unconfirmed') AND c.cleanup_overridden_at IS NULL)
                OR (c.state = 'cleanup_unconfirmed' AND c.cleanup_confirmed_at IS NULL AND c.cleanup_overridden_at IS NULL)
            )
      )
);

-- name: DeleteDeploymentStepRetrySlotsByDeployment :exec
DELETE FROM deployment_step_retry_slots
WHERE source_deployment_id = ? OR child_deployment_id = ?;

-- name: DeleteDeploymentStepRetriesByDeployment :exec
DELETE FROM deployment_step_retries
WHERE source_deployment_id = ? OR root_deployment_id = ? OR child_deployment_id = ?;

-- name: HasStepRetrySourceCleanupBarrier :one
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM deployments d
    WHERE d.id = sqlc.arg(deployment_id)
      AND d.status = 'cleanup_unconfirmed'
      AND (
          d.container_namespace IS NOT NULL
          OR (
              d.cleanup_confirmed_at IS NULL
              AND d.cleanup_overridden_at IS NULL
              AND NOT EXISTS (SELECT 1 FROM remote_step_runs s WHERE s.deployment_id = d.id AND s.state = 'cleanup_unconfirmed')
              AND NOT EXISTS (SELECT 1 FROM remote_deployment_claims c WHERE c.deployment_id = d.id AND c.state = 'cleanup_unconfirmed')
          )
      )
) OR EXISTS (
    SELECT 1 FROM container_create_intents i WHERE i.deployment_id = sqlc.arg(deployment_id)
) OR EXISTS (
    SELECT 1 FROM container_stage_claims s WHERE s.deployment_id = sqlc.arg(deployment_id)
) OR EXISTS (
    SELECT 1 FROM argocd_sync_requests a
    WHERE a.deployment_id = sqlc.arg(deployment_id)
      AND a.state IN ('submitting', 'observing', 'uncertain')
) OR EXISTS (
    SELECT 1 FROM remote_step_runs r
    WHERE r.deployment_id = sqlc.arg(deployment_id)
      AND (
          r.state IN ('waiting', 'claimed', 'started', 'cancel_requested')
          OR (r.state IN ('lost', 'cancel_unconfirmed') AND r.cleanup_overridden_at IS NULL)
          OR (r.state = 'cleanup_unconfirmed' AND r.cleanup_confirmed_at IS NULL AND r.cleanup_overridden_at IS NULL)
          OR r.log_buffer_ciphertext IS NOT NULL
      )
) OR EXISTS (
    SELECT 1 FROM remote_deployment_claims c
    WHERE c.deployment_id = sqlc.arg(deployment_id)
      AND (
          c.state IN ('waiting', 'claimed', 'started', 'cancel_requested')
          OR (c.state IN ('lost', 'cancel_unconfirmed') AND c.cleanup_overridden_at IS NULL)
          OR (c.state = 'cleanup_unconfirmed' AND c.cleanup_confirmed_at IS NULL AND c.cleanup_overridden_at IS NULL)
      )
) THEN 1 ELSE 0 END;

-- name: GetLatestDeploymentStepLogState :one
SELECT id, step_state FROM deployment_logs
WHERE deployment_id = sqlc.arg(deployment_id)
  AND step_index = sqlc.arg(step_index)
  AND step_state IS NOT NULL
ORDER BY id DESC LIMIT 1;

-- name: GetRemoteStepRun :one
SELECT * FROM remote_step_runs
WHERE deployment_id = ? AND step_index = ? AND agent_id = ?;

-- name: ListRemoteStepRunsByDeployment :many
SELECT r.deployment_id, r.step_index, r.agent_id, r.state,
    COALESCE(a.name, r.agent_id) AS agent_name
FROM remote_step_runs r
LEFT JOIN agents a ON a.id = r.agent_id
WHERE r.deployment_id = ?
ORDER BY r.step_index ASC, r.agent_id ASC;

-- name: GetDeploymentStep :one
SELECT * FROM deployment_steps
WHERE deployment_id = ? AND step_index = ?;
