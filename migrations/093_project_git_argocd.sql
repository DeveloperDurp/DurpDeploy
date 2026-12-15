-- +goose Up
ALTER TABLE project_git_steps ADD COLUMN pending_argocd_snapshot TEXT NOT NULL DEFAULT '';
ALTER TABLE project_git_steps ADD COLUMN applied_source_json TEXT NOT NULL DEFAULT '';
ALTER TABLE project_git_steps ADD COLUMN applied_argocd_revision TEXT NOT NULL DEFAULT '';
ALTER TABLE project_git_steps ADD COLUMN applied_argocd_source_json TEXT NOT NULL DEFAULT '';
ALTER TABLE project_git_steps ADD COLUMN applied_argocd_snapshot TEXT NOT NULL DEFAULT '';
UPDATE project_git_steps
SET pending_sha = '', pending_steps = '', next_check_at = 0
WHERE length(pending_sha) > 0 OR length(applied_sha) > 0;

CREATE TABLE release_argocd_git_snapshots (
    release_id INTEGER NOT NULL PRIMARY KEY REFERENCES releases(id) ON DELETE CASCADE,
    project_id INTEGER NOT NULL REFERENCES projects(id),
    repository_url TEXT NOT NULL,
    branch TEXT NOT NULL,
    folder TEXT NOT NULL,
    commit_sha TEXT NOT NULL,
    workload_path TEXT NOT NULL,
    manifest_paths_json TEXT NOT NULL DEFAULT '{}',
    snapshot_revision TEXT NOT NULL DEFAULT '',
    inferred_provenance INTEGER NOT NULL DEFAULT 0,
    archive_sha256 TEXT NOT NULL,
    archive_size INTEGER NOT NULL,
    archive_ciphertext TEXT NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX idx_release_argocd_git_snapshots_project
    ON release_argocd_git_snapshots(project_id, release_id);

-- Allow argocd_package_bundles to reference either a ZIP package repository
-- or a frozen Git ArgoCD release snapshot (artifact_repository_id IS NULL).
CREATE TABLE argocd_package_bundles_next (
    id TEXT PRIMARY KEY,
    project_id INTEGER NOT NULL REFERENCES projects(id),
    release_id INTEGER NOT NULL REFERENCES releases(id),
    connection_revision INTEGER NOT NULL,
    environment_id INTEGER NOT NULL,
    environment_name TEXT NOT NULL,
    config_key TEXT NOT NULL,
    settings_key TEXT NOT NULL,
    owner_key TEXT NOT NULL,
    source_key TEXT NOT NULL REFERENCES argocd_package_sources(source_key),
    artifact_repository_id INTEGER REFERENCES package_repositories(id),
    artifact_key TEXT NOT NULL,
    artifact_url TEXT NOT NULL,
    artifact_version TEXT NOT NULL,
    artifact_sha256 TEXT NOT NULL,
    artifact_size INTEGER NOT NULL,
    git_commit_sha TEXT NOT NULL DEFAULT '',
    chart_name TEXT NOT NULL,
    chart_version TEXT NOT NULL,
    chart_sha256 TEXT NOT NULL,
    chart_ciphertext TEXT NOT NULL,
    inventory_json TEXT NOT NULL,
    before_json TEXT NOT NULL,
    definition_json TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    published INTEGER NOT NULL DEFAULT 0 CHECK(published IN (0, 1)),
    created_at INTEGER NOT NULL
);

CREATE TABLE argocd_package_operations_next (
    deployment_id INTEGER PRIMARY KEY REFERENCES argocd_sync_requests(deployment_id),
    bundle_id TEXT NOT NULL REFERENCES argocd_package_bundles_next(id),
    write_uid TEXT NOT NULL DEFAULT '',
    phase TEXT NOT NULL DEFAULT 'ready'
        CHECK(phase IN ('ready', 'project_ready', 'project_writing', 'repository_ready', 'repository_writing',
            'application_ready', 'application_writing', 'configured', 'sync_writing',
            'observing', 'cancelled', 'stopped'))
);

INSERT INTO argocd_package_bundles_next (
    id, project_id, release_id, connection_revision, environment_id, environment_name,
    config_key, settings_key, owner_key, source_key, artifact_repository_id, artifact_key,
    artifact_url, artifact_version, artifact_sha256, artifact_size, git_commit_sha,
    chart_name, chart_version, chart_sha256, chart_ciphertext, inventory_json, before_json,
    definition_json, fingerprint, published, created_at
)
SELECT id, project_id, release_id, connection_revision, environment_id, environment_name,
    config_key, settings_key, owner_key, source_key, artifact_repository_id, artifact_key,
    artifact_url, artifact_version, artifact_sha256, artifact_size, '',
    chart_name, chart_version, chart_sha256, chart_ciphertext, inventory_json, before_json,
    definition_json, fingerprint, published, created_at
FROM argocd_package_bundles;

INSERT INTO argocd_package_operations_next (deployment_id, bundle_id, write_uid, phase)
SELECT deployment_id, bundle_id, write_uid, phase FROM argocd_package_operations;

DROP TABLE argocd_package_operations;
DROP TABLE argocd_package_bundles;

ALTER TABLE argocd_package_bundles_next RENAME TO argocd_package_bundles;
ALTER TABLE argocd_package_operations_next RENAME TO argocd_package_operations;
CREATE INDEX argocd_package_bundle_source
    ON argocd_package_bundles(source_key, published, chart_version);
ALTER TABLE argocd_package_configs
    ADD COLUMN legacy_manifest_path TEXT NOT NULL DEFAULT '';

-- +goose Down
CREATE TABLE argocd_git_rollback_guard (guard INTEGER CHECK (guard = 0));
INSERT INTO argocd_git_rollback_guard
SELECT 1 FROM argocd_package_bundles WHERE artifact_repository_id IS NULL LIMIT 1;
INSERT INTO argocd_git_rollback_guard
SELECT 1 FROM release_argocd_git_snapshots LIMIT 1;
DROP TABLE argocd_git_rollback_guard;
UPDATE argocd_package_configs
SET manifest_path = legacy_manifest_path
WHERE length(legacy_manifest_path) > 0;
ALTER TABLE argocd_package_configs DROP COLUMN legacy_manifest_path;

CREATE TABLE argocd_package_bundles_next (
    id TEXT PRIMARY KEY,
    project_id INTEGER NOT NULL REFERENCES projects(id),
    release_id INTEGER NOT NULL REFERENCES releases(id),
    connection_revision INTEGER NOT NULL,
    environment_id INTEGER NOT NULL,
    environment_name TEXT NOT NULL,
    config_key TEXT NOT NULL,
    settings_key TEXT NOT NULL,
    owner_key TEXT NOT NULL,
    source_key TEXT NOT NULL REFERENCES argocd_package_sources(source_key),
    artifact_repository_id INTEGER NOT NULL REFERENCES package_repositories(id),
    artifact_key TEXT NOT NULL,
    artifact_url TEXT NOT NULL,
    artifact_version TEXT NOT NULL,
    artifact_sha256 TEXT NOT NULL,
    artifact_size INTEGER NOT NULL,
    chart_name TEXT NOT NULL,
    chart_version TEXT NOT NULL,
    chart_sha256 TEXT NOT NULL,
    chart_ciphertext TEXT NOT NULL,
    inventory_json TEXT NOT NULL,
    before_json TEXT NOT NULL,
    definition_json TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    published INTEGER NOT NULL DEFAULT 0 CHECK(published IN (0, 1)),
    created_at INTEGER NOT NULL
);

CREATE TABLE argocd_package_operations_next (
    deployment_id INTEGER PRIMARY KEY REFERENCES argocd_sync_requests(deployment_id),
    bundle_id TEXT NOT NULL REFERENCES argocd_package_bundles_next(id),
    write_uid TEXT NOT NULL DEFAULT '',
    phase TEXT NOT NULL DEFAULT 'ready'
        CHECK(phase IN ('ready', 'project_ready', 'project_writing', 'repository_ready', 'repository_writing',
            'application_ready', 'application_writing', 'configured', 'sync_writing',
            'observing', 'cancelled', 'stopped'))
);

INSERT INTO argocd_package_bundles_next (
    id, project_id, release_id, connection_revision, environment_id, environment_name,
    config_key, settings_key, owner_key, source_key, artifact_repository_id, artifact_key,
    artifact_url, artifact_version, artifact_sha256, artifact_size, chart_name, chart_version,
    chart_sha256, chart_ciphertext, inventory_json, before_json, definition_json, fingerprint,
    published, created_at
)
SELECT id, project_id, release_id, connection_revision, environment_id, environment_name,
    config_key, settings_key, owner_key, source_key, artifact_repository_id, artifact_key,
    artifact_url, artifact_version, artifact_sha256, artifact_size, chart_name, chart_version,
    chart_sha256, chart_ciphertext, inventory_json, before_json, definition_json, fingerprint,
    published, created_at
FROM argocd_package_bundles;

INSERT INTO argocd_package_operations_next (deployment_id, bundle_id, write_uid, phase)
SELECT deployment_id, bundle_id, write_uid, phase FROM argocd_package_operations;

DROP TABLE argocd_package_operations;
DROP TABLE argocd_package_bundles;

ALTER TABLE argocd_package_bundles_next RENAME TO argocd_package_bundles;
ALTER TABLE argocd_package_operations_next RENAME TO argocd_package_operations;
CREATE INDEX argocd_package_bundle_source
    ON argocd_package_bundles(source_key, published, chart_version);

DROP TABLE release_argocd_git_snapshots;
UPDATE project_git_steps
SET pending_sha = '', pending_steps = '', next_check_at = 0
WHERE (length(pending_steps) = 0 OR length(pending_argocd_snapshot) > 0)
  AND length(pending_sha) > 0;
UPDATE project_git_steps
SET applied_sha = '', next_check_at = 0
WHERE (length(applied_steps_revision) = 0
       OR length(applied_argocd_snapshot) > 0
       OR length(applied_argocd_source_json) > 0)
  AND length(applied_sha) > 0;
ALTER TABLE project_git_steps DROP COLUMN applied_argocd_snapshot;
ALTER TABLE project_git_steps DROP COLUMN applied_argocd_source_json;
ALTER TABLE project_git_steps DROP COLUMN applied_argocd_revision;
ALTER TABLE project_git_steps DROP COLUMN applied_source_json;
ALTER TABLE project_git_steps DROP COLUMN pending_argocd_snapshot;
