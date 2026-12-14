-- name: GetMetricsSettings :one
SELECT id, enabled, updated_at FROM metrics_settings WHERE id = 1;

-- name: UpdateMetricsSettings :one
UPDATE metrics_settings
SET enabled = ?, updated_at = unixepoch()
WHERE id = 1
RETURNING id, enabled, updated_at;

-- name: CountActiveDeploymentsByStatus :many
SELECT status, COUNT(*) AS count
FROM deployments
WHERE status IN (
    'queued',
    'pending',
    'running',
    'publishing_artifact',
    'pending_approval',
    'awaiting_artifact_approval'
)
GROUP BY status;
