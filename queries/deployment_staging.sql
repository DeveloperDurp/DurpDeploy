-- name: AddAgentStagingCapability :exec
INSERT INTO agent_staging_capabilities (agent_id) VALUES (?);

-- name: ClearAgentStagingCapability :exec
DELETE FROM agent_staging_capabilities WHERE agent_id = ?;

-- name: HasStagingInput :one
SELECT COUNT(*) FROM deployment_staging_snapshots
WHERE deployment_id = ? AND step_index = ? AND producer = '';

-- name: GetStagingSnapshot :one
SELECT * FROM deployment_staging_snapshots
WHERE deployment_id = ? AND step_index = ? AND producer = ?;

-- name: ListStagingSnapshots :many
SELECT * FROM deployment_staging_snapshots
WHERE deployment_id = ? ORDER BY step_index, producer;

-- name: ListActiveStagingSnapshots :many
SELECT s.* FROM deployment_staging_snapshots s JOIN deployments d ON d.id = s.deployment_id
WHERE s.deployment_id = ? AND d.status IN (
  'queued', 'pending', 'pending_approval', 'running', 'publishing_artifact', 'awaiting_artifact_approval'
)
ORDER BY s.step_index, s.producer;

-- name: CreateStagingSnapshot :exec
INSERT INTO deployment_staging_snapshots (deployment_id, step_index, producer, sha256, size)
VALUES (?, ?, ?, ?, ?);

-- name: CreateStagingChunk :exec
INSERT INTO deployment_staging_chunks (deployment_id, step_index, producer, chunk_index, ciphertext)
VALUES (?, ?, ?, ?, ?);

-- name: GetStagingChunk :one
SELECT ciphertext FROM deployment_staging_chunks
WHERE deployment_id = ? AND step_index = ? AND producer = ? AND chunk_index = ?;

-- name: DeleteStepStaging :exec
DELETE FROM deployment_staging_snapshots WHERE deployment_id = ? AND step_index = ?;

-- name: PurgeTerminalStaging :exec
DELETE FROM deployment_staging_snapshots WHERE EXISTS (
    SELECT 1 FROM deployments d WHERE d.id = deployment_staging_snapshots.deployment_id AND d.status NOT IN (
      'queued', 'pending', 'pending_approval', 'running', 'publishing_artifact', 'awaiting_artifact_approval'
    )
    AND NOT (
      d.status = 'failed' AND d.kind = 'deployment' AND d.finished_at IS NOT NULL
      AND NULLIF(deployment_staging_snapshots.producer, '') IS NULL
      AND deployment_staging_snapshots.step_index > 0
      AND NOT EXISTS (SELECT 1 FROM deployment_step_retries r WHERE r.child_deployment_id = d.id)
      AND EXISTS (
        SELECT 1 FROM deployment_steps s
        WHERE s.deployment_id = d.id AND s.step_index = deployment_staging_snapshots.step_index
          AND s.requires_previous_staging = 1 AND s.included = 1
          AND (
            (s.execution_target = 'agent' AND EXISTS (
              SELECT 1 FROM remote_step_runs r
              WHERE r.deployment_id = s.deployment_id AND r.step_index = s.step_index AND r.state = 'failed'
            )) OR (s.execution_target = 'local' AND EXISTS (
              SELECT 1 FROM deployment_logs l WHERE l.deployment_id = s.deployment_id
                AND l.step_index = s.step_index AND l.is_step_metadata = 1 AND l.step_state = 'failed'
                AND NOT EXISTS (
                  SELECT 1 FROM deployment_logs newer WHERE newer.deployment_id = l.deployment_id
                    AND newer.step_index = l.step_index AND newer.id > l.id
                    AND newer.is_step_metadata = 1 AND newer.step_state IS NOT NULL
                )
            ))
          )
      )
      AND NOT EXISTS (
        SELECT 1 FROM deployment_steps s
        WHERE s.deployment_id = d.id AND s.step_index <= deployment_staging_snapshots.step_index
          AND NULLIF(s.approval_artifact_path, '') IS NOT NULL
      )
    )
);

-- name: GetRetainedRetryStagingSize :one
SELECT s.size FROM deployment_staging_snapshots s
JOIN deployments d ON d.id = s.deployment_id
WHERE s.deployment_id = sqlc.arg(deployment_id) AND s.step_index = sqlc.arg(step_index)
  AND s.producer = '' AND d.status = 'failed' AND d.finished_at > CAST(sqlc.arg(finished_after) AS BIGINT);

-- name: ListExpiredRetryStagingDeployments :many
SELECT DISTINCT s.deployment_id FROM deployment_staging_snapshots s
JOIN deployments d ON d.id = s.deployment_id
WHERE d.status = 'failed' AND d.finished_at <= CAST(sqlc.arg(finished_before) AS BIGINT)
  AND NOT EXISTS (
    SELECT 1 FROM deployment_step_retry_slots r
    WHERE r.source_deployment_id = s.deployment_id AND r.original_step_index = s.step_index
  ) ORDER BY s.deployment_id;

-- name: DeleteExpiredRetryStaging :exec
DELETE FROM deployment_staging_snapshots
WHERE deployment_id = sqlc.arg(deployment_id) AND EXISTS (
  SELECT 1 FROM deployments d WHERE d.id = deployment_staging_snapshots.deployment_id
    AND d.status = 'failed' AND d.finished_at <= CAST(sqlc.arg(finished_before) AS BIGINT)
) AND NOT EXISTS (
  SELECT 1 FROM deployment_step_retry_slots r
  WHERE r.source_deployment_id = deployment_staging_snapshots.deployment_id
    AND r.original_step_index = deployment_staging_snapshots.step_index
);
