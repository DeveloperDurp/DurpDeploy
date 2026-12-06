-- +goose Up
CREATE TABLE argocd_package_sources (
    project_id BIGINT PRIMARY KEY REFERENCES projects(id),
    source_key NVARCHAR(36) NOT NULL UNIQUE,
    source_url NVARCHAR(2048) NOT NULL,
    credential_ciphertext NVARCHAR(MAX) NOT NULL,
    credential_hash NVARCHAR(64) NOT NULL
);
CREATE TABLE argocd_package_configs (
    project_id BIGINT PRIMARY KEY REFERENCES argocd_connections(project_id) ON DELETE CASCADE,
    manifest_path NVARCHAR(4000) NOT NULL,
    owner_key NVARCHAR(36) NOT NULL UNIQUE,
    active_bundle_id NVARCHAR(36) NOT NULL DEFAULT ''
);
CREATE TABLE argocd_package_bundles (
    id NVARCHAR(36) PRIMARY KEY,
    project_id BIGINT NOT NULL REFERENCES projects(id),
    release_id BIGINT NOT NULL REFERENCES releases(id),
    connection_revision BIGINT NOT NULL,
    environment_id BIGINT NOT NULL,
    environment_name NVARCHAR(MAX) NOT NULL,
    config_key NVARCHAR(64) NOT NULL,
    settings_key NVARCHAR(64) NOT NULL,
    owner_key NVARCHAR(36) NOT NULL,
    source_key NVARCHAR(36) NOT NULL REFERENCES argocd_package_sources(source_key),
    artifact_repository_id BIGINT NOT NULL REFERENCES package_repositories(id),
    artifact_key NVARCHAR(36) NOT NULL,
    artifact_url NVARCHAR(2048) NOT NULL,
    artifact_version NVARCHAR(1024) NOT NULL,
    artifact_sha256 NVARCHAR(64) NOT NULL,
    artifact_size BIGINT NOT NULL,
    chart_name NVARCHAR(53) NOT NULL,
    chart_version NVARCHAR(128) NOT NULL,
    chart_sha256 NVARCHAR(64) NOT NULL,
    chart_ciphertext NVARCHAR(MAX) NOT NULL,
    inventory_json NVARCHAR(MAX) NOT NULL,
    before_json NVARCHAR(MAX) NOT NULL,
    definition_json NVARCHAR(MAX) NOT NULL,
    fingerprint NVARCHAR(64) NOT NULL,
    published BIGINT NOT NULL DEFAULT 0 CHECK(published IN (0, 1)),
    created_at BIGINT NOT NULL
);
CREATE INDEX argocd_package_bundle_source ON argocd_package_bundles(source_key, published, chart_version);
CREATE TABLE argocd_package_operations (
    deployment_id BIGINT PRIMARY KEY REFERENCES argocd_sync_requests(deployment_id),
    bundle_id NVARCHAR(36) NOT NULL REFERENCES argocd_package_bundles(id),
    write_uid NVARCHAR(128) NOT NULL DEFAULT '',
    phase NVARCHAR(32) NOT NULL DEFAULT 'ready'
        CHECK(phase IN ('ready', 'repository_ready', 'repository_writing', 'application_ready',
            'application_writing', 'configured', 'sync_writing', 'observing', 'cancelled', 'stopped'))
);

-- +goose Down
IF EXISTS (SELECT 1 FROM argocd_package_bundles WHERE published = 1) OR EXISTS (SELECT 1 FROM argocd_package_operations)
    THROW 51000, 'Published ArgoCD package sources must be retained', 1;
DROP TABLE argocd_package_operations;
DROP TABLE argocd_package_bundles;
DROP TABLE argocd_package_configs;
DROP TABLE argocd_package_sources;
