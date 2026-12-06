-- +goose Up
CREATE TABLE argocd_package_sources (
    project_id INTEGER PRIMARY KEY REFERENCES projects(id),
    source_key TEXT NOT NULL UNIQUE,
    source_url TEXT NOT NULL,
    credential_ciphertext TEXT NOT NULL,
    credential_hash TEXT NOT NULL
);
CREATE TABLE argocd_package_configs (
    project_id INTEGER PRIMARY KEY REFERENCES argocd_connections(project_id) ON DELETE CASCADE,
    manifest_path TEXT NOT NULL,
    owner_key TEXT NOT NULL UNIQUE,
    active_bundle_id TEXT NOT NULL DEFAULT ''
);
CREATE TABLE argocd_package_bundles (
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
CREATE INDEX argocd_package_bundle_source ON argocd_package_bundles(source_key, published, chart_version);
CREATE TABLE argocd_package_operations (
    deployment_id INTEGER PRIMARY KEY REFERENCES argocd_sync_requests(deployment_id),
    bundle_id TEXT NOT NULL REFERENCES argocd_package_bundles(id),
    write_uid TEXT NOT NULL DEFAULT '',
    phase TEXT NOT NULL DEFAULT 'ready'
        CHECK(phase IN ('ready', 'repository_ready', 'repository_writing', 'application_ready',
            'application_writing', 'configured', 'sync_writing', 'observing', 'cancelled', 'stopped'))
);

-- +goose Down
CREATE TABLE argocd_package_rollback_guard (guard INTEGER CHECK(guard = 0));
INSERT INTO argocd_package_rollback_guard SELECT 1 FROM argocd_package_bundles WHERE published = 1 LIMIT 1;
INSERT INTO argocd_package_rollback_guard SELECT 1 FROM argocd_package_operations LIMIT 1;
DROP TABLE argocd_package_rollback_guard;
DROP TABLE argocd_package_operations;
DROP TABLE argocd_package_bundles;
DROP TABLE argocd_package_configs;
DROP TABLE argocd_package_sources;
