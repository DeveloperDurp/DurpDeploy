-- name: GetArgoPackageSource :one
SELECT s.* FROM argocd_package_sources s WHERE s.project_id = ?
AND NOT EXISTS (
    SELECT 1 FROM argocd_package_sources peer
    WHERE peer.project_id = s.project_id AND peer.environment_id != s.environment_id
);

-- name: GetArgoPackageSourceForEnvironment :one
SELECT * FROM argocd_package_sources WHERE project_id = ? AND environment_id = ?;

-- name: GetArgoPackageSourceByKey :one
SELECT * FROM argocd_package_sources WHERE source_key = ?;

-- name: CreateArgoPackageSource :exec
INSERT INTO argocd_package_sources(project_id, environment_id, source_key, source_url, credential_ciphertext, credential_hash)
VALUES (?, ?, ?, ?, ?, ?);

-- name: GetArgoPackageConfig :one
SELECT * FROM argocd_package_configs WHERE project_id = ? AND environment_id = ?;

-- name: CountArgoPackageTargets :one
SELECT COUNT(*) FROM argocd_package_configs WHERE project_id = ?;

-- name: CreateArgoPackageConfig :exec
INSERT INTO argocd_package_configs(project_id, environment_id, manifest_path, legacy_manifest_path, owner_key, active_bundle_id)
VALUES (?, ?, ?, ?, ?, ?);

-- name: SetActiveArgoPackageBundle :exec
UPDATE argocd_package_configs SET active_bundle_id = ? WHERE project_id = ? AND environment_id = ? AND owner_key = ?;

-- name: DeleteArgoPackageConfig :exec
DELETE FROM argocd_package_configs WHERE project_id = ? AND environment_id = ?;

-- name: CreateArgoPackageBundle :exec
INSERT INTO argocd_package_bundles(id, project_id, release_id, connection_revision, environment_id, environment_name, config_key,
    settings_key, owner_key, source_key, artifact_repository_id, artifact_key, artifact_url,
    artifact_version, artifact_sha256, artifact_size, git_commit_sha, chart_name, chart_version, chart_sha256,
    chart_ciphertext, inventory_json, before_json, definition_json, fingerprint, render_inputs_digest, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: GetArgoPackageBundle :one
SELECT * FROM argocd_package_bundles WHERE id = ?;

-- name: GetArgoAppProjectCreation :one
SELECT b.definition_json, r.config_ciphertext, r.snapshot_json FROM argocd_package_bundles b
JOIN argocd_package_operations o ON o.bundle_id = b.id
JOIN argocd_sync_requests r ON r.deployment_id = o.deployment_id
WHERE b.project_id = ? AND b.owner_key = ? AND r.operation_key = ?;

-- name: ListUnsettledArgoPackageDefinitions :many
SELECT b.definition_json FROM argocd_package_bundles b
JOIN argocd_package_operations o ON o.bundle_id = b.id
JOIN argocd_sync_requests r ON r.deployment_id = o.deployment_id
JOIN deployments d ON d.id = r.deployment_id
WHERE b.project_id = ? AND r.state <> 'finished'
AND d.status IN ('queued', 'pending', 'pending_approval', 'running');

-- name: GetCancelledArgoPackageCreate :one
SELECT b.definition_json, b.config_key, s.credential_hash FROM argocd_package_bundles b
JOIN argocd_package_operations o ON o.bundle_id = b.id
JOIN argocd_sync_requests r ON r.deployment_id = o.deployment_id
JOIN argocd_package_sources s ON s.source_key = b.source_key
WHERE r.operation_key = ? AND b.project_id = ? AND b.environment_id = ?
AND b.published = 1 AND r.cancel_requested = 1 AND r.state = 'finished'
AND r.phase = 'Application creation cancelled'
AND o.phase = 'cancelled' AND o.write_uid = sqlc.arg(create_intent);

-- name: ListPublishedArgoPackageBundles :many
SELECT chart_name, chart_version, chart_sha256 FROM argocd_package_bundles WHERE source_key = ? AND published = 1
GROUP BY chart_name, chart_version, chart_sha256 ORDER BY chart_version LIMIT 1001;

-- name: GetPublishedArgoPackageChart :one
SELECT * FROM argocd_package_bundles WHERE source_key = ? AND chart_name = ? AND chart_version = ? AND published = 1 LIMIT 1;

-- name: PublishArgoPackageBundle :execrows
UPDATE argocd_package_bundles SET published = 1 WHERE id = ?;

-- name: CreateArgoPackageOperation :exec
INSERT INTO argocd_package_operations(deployment_id, bundle_id) VALUES (?, ?);

-- name: GetArgoPackageOperation :one
SELECT * FROM argocd_package_operations WHERE deployment_id = ?;

-- name: SetArgoPackageWriteUID :exec
UPDATE argocd_package_operations SET write_uid = ? WHERE deployment_id = ? AND phase = 'application_ready';

-- name: ClaimArgoAppProjectUpdatePhase :execrows
UPDATE argocd_package_operations SET phase = 'application_writing', write_uid = ?
WHERE deployment_id = ? AND phase = 'project_ready';

-- name: AdvanceArgoPackageOperation :execrows
UPDATE argocd_package_operations SET phase = sqlc.arg(next_phase)
WHERE deployment_id = sqlc.arg(deployment_id) AND phase = sqlc.arg(expected_phase);

-- name: UpdateArgoSyncSnapshot :execrows
UPDATE argocd_sync_requests SET snapshot_json = ? WHERE deployment_id = ? AND state IN ('submitting', 'uncertain');

-- name: BindArgoPackageUID :exec
UPDATE argocd_connections SET identity_json = ? WHERE project_id = ? AND environment_id = ?;

-- name: ListArgoPackageSourceRotationKeys :many
SELECT source_key FROM argocd_package_sources ORDER BY source_key ASC;

-- name: UpdateArgoPackageSourceCiphertext :exec
UPDATE argocd_package_sources SET credential_ciphertext = ? WHERE source_key = ?;

-- name: ListArgoPackageBundleRotationKeys :many
SELECT id FROM argocd_package_bundles ORDER BY id ASC;

-- name: UpdateArgoPackageBundleCiphertext :exec
UPDATE argocd_package_bundles SET chart_ciphertext = ? WHERE id = ?;

-- name: DeleteUnusedArgoPackageBundles :exec
DELETE FROM argocd_package_bundles WHERE release_id = ? AND published = 0
AND NOT EXISTS (SELECT 1 FROM argocd_package_operations o WHERE o.bundle_id = argocd_package_bundles.id);

-- name: HasPublishedArgoPackageSource :one
SELECT COUNT(*) FROM argocd_package_bundles WHERE project_id = ? AND published = 1;

-- name: DeleteUnpublishedArgoPackageProjectBundles :exec
DELETE FROM argocd_package_bundles WHERE argocd_package_bundles.project_id = ? AND published = 0
AND NOT EXISTS (SELECT 1 FROM argocd_package_operations o WHERE o.bundle_id = argocd_package_bundles.id);

-- name: DeleteUnusedArgoPackageSource :exec
DELETE FROM argocd_package_sources WHERE argocd_package_sources.project_id = ?
AND NOT EXISTS (SELECT 1 FROM argocd_package_bundles b WHERE b.source_key = argocd_package_sources.source_key);
