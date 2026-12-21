-- name: GetArgoConnection :one
SELECT c.* FROM argocd_connections c WHERE c.project_id = ?
AND NOT EXISTS (
    SELECT 1 FROM argocd_connections peer
    WHERE peer.project_id = c.project_id AND peer.environment_id != c.environment_id
);

-- name: GetArgoConnectionForEnvironment :one
SELECT * FROM argocd_connections WHERE project_id = ? AND environment_id = ?;

-- name: ListArgoConnections :many
SELECT c.* FROM argocd_connections c
JOIN projects p ON p.id = c.project_id
LEFT JOIN lifecycle_stages s ON s.lifecycle_id = p.lifecycle_id AND s.environment_id = c.environment_id
WHERE c.project_id = ?
ORDER BY CASE WHEN s.sort_order IS NULL THEN 1 ELSE 0 END, s.sort_order, c.environment_id;

-- name: ListArgoConnectionEnvironmentIDsByProjects :many
SELECT project_id, environment_id FROM argocd_connections
WHERE project_id IN (sqlc.slice('project_ids'))
ORDER BY project_id, environment_id;

-- name: CreateArgoConnection :exec
INSERT INTO argocd_connections(project_id, environment_id, config_ciphertext, identity_json, revision, updated_at)
VALUES (?, ?, ?, ?, 1, ?);

-- name: UpdateArgoConnection :exec
UPDATE argocd_connections SET config_ciphertext = ?, identity_json = ?,
    revision = revision + 1, updated_at = ? WHERE project_id = ? AND environment_id = ?;

-- name: DeleteArgoConnection :exec
DELETE FROM argocd_connections WHERE project_id = ? AND environment_id = ?;

-- name: InvalidateReadyArgoSyncRequests :exec
UPDATE argocd_sync_requests SET config_key = ''
WHERE state = 'ready' AND deployment_id IN (
    SELECT d.id FROM deployments d JOIN releases r ON r.id = d.release_id
    WHERE r.project_id = ? AND d.environment_id = ?
);

-- name: CreateArgoSyncRequest :exec
INSERT INTO argocd_sync_requests(deployment_id, config_ciphertext, config_key, snapshot_json, operation_key, actor_id, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?);

-- name: GetArgoSyncRequest :one
SELECT * FROM argocd_sync_requests WHERE deployment_id = ?;

-- name: SetArgoDeploymentOperation :exec
UPDATE deployments SET operation = 'argocd_sync' WHERE id = ?;

-- name: SubmitArgoSyncRequest :execrows
UPDATE argocd_sync_requests SET state = 'submitting'
WHERE deployment_id = ? AND state = 'ready' AND cancel_requested = 0
AND EXISTS (SELECT 1 FROM deployments d
    WHERE d.id = argocd_sync_requests.deployment_id AND d.status = 'running');

-- name: UpdateArgoSyncObservation :execrows
UPDATE argocd_sync_requests SET state = ?, phase = ?, last_checked_at = ?
WHERE deployment_id = ? AND state != 'finished'
AND (state = sqlc.arg(expected_state) OR sqlc.arg(expected_state) = '');

-- name: CancelArgoSyncRequest :execrows
UPDATE argocd_sync_requests SET cancel_requested = 1
WHERE deployment_id = ? AND EXISTS (
    SELECT 1 FROM deployments d WHERE d.id = argocd_sync_requests.deployment_id
        AND d.status IN ('pending', 'running', 'queued', 'pending_approval')
);

-- name: HasUnsettledArgoSync :one
SELECT COUNT(*) FROM argocd_sync_requests
WHERE deployment_id = ? AND state IN ('submitting', 'observing', 'uncertain');

-- name: HasProjectUnsettledArgoSync :one
SELECT COUNT(*) FROM argocd_sync_requests a
JOIN deployments d ON d.id = a.deployment_id
JOIN releases r ON r.id = d.release_id
WHERE r.project_id = ? AND a.state IN ('submitting', 'observing', 'uncertain');

-- name: HasTargetUnsettledArgoSync :one
SELECT COUNT(*) FROM argocd_sync_requests a
JOIN deployments d ON d.id = a.deployment_id
JOIN releases r ON r.id = d.release_id
WHERE r.project_id = ? AND d.environment_id = ?
AND a.state IN ('submitting', 'observing', 'uncertain');

-- name: HasProjectArgoSyncHistory :one
SELECT COUNT(*) FROM argocd_sync_requests a
JOIN deployments d ON d.id = a.deployment_id
JOIN releases r ON r.id = d.release_id WHERE r.project_id = ?;

-- name: CountSuccessfulArgoPromotions :one
SELECT COUNT(*) FROM deployments d
LEFT JOIN argocd_package_operations o ON o.deployment_id = d.id
LEFT JOIN argocd_package_bundles b ON b.id = o.bundle_id
WHERE d.release_id = ? AND d.environment_id = ?
AND d.status = 'succeeded' AND d.operation = 'argocd_sync'
AND (CAST(sqlc.arg(require_package) AS INTEGER) = 0 OR (
    b.artifact_key = sqlc.arg(artifact_key) AND b.artifact_sha256 = sqlc.arg(artifact_sha256)
));

-- name: HasReleaseArgoSyncHistory :one
SELECT COUNT(*) FROM argocd_sync_requests a
JOIN deployments d ON d.id = a.deployment_id WHERE d.release_id = ?;

-- name: ListArgoSyncDeployments :many
SELECT d.*, r.version AS release_version, e.name AS environment_name
FROM deployments d JOIN releases r ON r.id = d.release_id
JOIN environments e ON e.id = d.environment_id
WHERE r.project_id = sqlc.arg(project_id) AND d.operation = 'argocd_sync'
AND (d.environment_id = sqlc.arg(environment_id) OR sqlc.arg(environment_id) = 0)
ORDER BY d.id DESC LIMIT 100;

-- name: GetLatestArgoSyncForRelease :one
SELECT d.* FROM deployments d JOIN releases r ON r.id = d.release_id
WHERE r.project_id = ? AND d.release_id = ? AND d.operation = 'argocd_sync'
ORDER BY d.id DESC LIMIT 1;

-- name: ListRecoverableArgoSyncDeployments :many
SELECT d.* FROM deployments d JOIN argocd_sync_requests a ON a.deployment_id = d.id
WHERE d.status = 'running' AND a.state != 'finished' ORDER BY d.id ASC;

-- name: ListArgoConnectionRotationKeys :many
SELECT project_id, environment_id FROM argocd_connections ORDER BY project_id ASC, environment_id ASC;

-- name: UpdateArgoConnectionRotationValue :exec
UPDATE argocd_connections SET config_ciphertext = ? WHERE project_id = ? AND environment_id = ?;

-- name: ListArgoSyncRotationKeys :many
SELECT deployment_id FROM argocd_sync_requests ORDER BY deployment_id ASC;

-- name: GetArgoSyncRotationValue :one
SELECT config_ciphertext FROM argocd_sync_requests WHERE deployment_id = ?;

-- name: UpdateArgoSyncRotationValue :exec
UPDATE argocd_sync_requests SET config_ciphertext = ? WHERE deployment_id = ?;
