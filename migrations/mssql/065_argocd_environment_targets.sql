-- +goose Up
-- Copy published sources and deployments with their original keys and ciphertext.
-- Environment 0 retains a historically shared source for reads only.
CREATE TABLE argocd_connections_next (
    project_id BIGINT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    environment_id BIGINT NOT NULL REFERENCES environments(id),
    config_ciphertext NVARCHAR(MAX) NOT NULL,
    identity_json NVARCHAR(MAX) NOT NULL,
    revision BIGINT NOT NULL,
    updated_at BIGINT NOT NULL,
    PRIMARY KEY (project_id, environment_id)
);

CREATE TABLE argocd_package_sources_next (
    project_id BIGINT NOT NULL REFERENCES projects(id),
    environment_id BIGINT NOT NULL,
    source_key NVARCHAR(36) NOT NULL UNIQUE,
    source_url NVARCHAR(2048) NOT NULL,
    credential_ciphertext NVARCHAR(MAX) NOT NULL,
    credential_hash NVARCHAR(64) NOT NULL,
    PRIMARY KEY (project_id, environment_id)
);

CREATE TABLE argocd_package_configs_next (
    project_id BIGINT NOT NULL,
    environment_id BIGINT NOT NULL,
    manifest_path NVARCHAR(4000) NOT NULL,
    owner_key NVARCHAR(36) NOT NULL UNIQUE,
    active_bundle_id NVARCHAR(36) NOT NULL DEFAULT '',
    PRIMARY KEY (project_id, environment_id),
    FOREIGN KEY (project_id, environment_id)
        REFERENCES argocd_connections_next(project_id, environment_id) ON DELETE CASCADE
);

CREATE TABLE argocd_package_bundles_next (
    id NVARCHAR(36) PRIMARY KEY,
    project_id BIGINT NOT NULL REFERENCES projects(id),
    release_id BIGINT NOT NULL REFERENCES releases(id),
    connection_revision BIGINT NOT NULL,
    environment_id BIGINT NOT NULL,
    environment_name NVARCHAR(MAX) NOT NULL,
    config_key NVARCHAR(64) NOT NULL,
    settings_key NVARCHAR(64) NOT NULL,
    owner_key NVARCHAR(36) NOT NULL,
    source_key NVARCHAR(36) NOT NULL REFERENCES argocd_package_sources_next(source_key),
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

CREATE TABLE argocd_package_operations_next (
    deployment_id BIGINT PRIMARY KEY REFERENCES argocd_sync_requests(deployment_id),
    bundle_id NVARCHAR(36) NOT NULL REFERENCES argocd_package_bundles_next(id),
    write_uid NVARCHAR(128) NOT NULL DEFAULT '',
    phase NVARCHAR(32) NOT NULL DEFAULT 'ready'
        CHECK(phase IN ('ready', 'repository_ready', 'repository_writing', 'application_ready',
            'application_writing', 'configured', 'sync_writing', 'observing', 'cancelled', 'stopped'))
);

INSERT INTO argocd_connections_next
    (project_id, environment_id, config_ciphertext, identity_json, revision, updated_at)
SELECT project_id, environment_id, config_ciphertext, identity_json, revision, updated_at
FROM argocd_connections;
INSERT INTO argocd_package_sources_next
SELECT s.project_id, COALESCE(
        CASE
            WHEN h.first_environment IS NULL THEN c.environment_id
            WHEN h.first_environment = h.last_environment
                AND (c.environment_id IS NULL OR c.environment_id = h.first_environment)
                THEN h.first_environment
        END, 0),
    s.source_key, s.source_url, s.credential_ciphertext, s.credential_hash
FROM argocd_package_sources s
LEFT JOIN argocd_package_configs p ON p.project_id = s.project_id
LEFT JOIN argocd_connections c ON c.project_id = p.project_id
LEFT JOIN (
    SELECT source_key, MIN(environment_id) AS first_environment, MAX(environment_id) AS last_environment
    FROM argocd_package_bundles GROUP BY source_key
) h ON h.source_key = s.source_key;
INSERT INTO argocd_package_configs_next
SELECT p.project_id, c.environment_id, p.manifest_path, p.owner_key, p.active_bundle_id
FROM argocd_package_configs p JOIN argocd_connections c ON c.project_id = p.project_id;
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
DROP TABLE argocd_package_configs;
DROP TABLE argocd_package_sources;
DROP TABLE argocd_connections;

EXEC sp_rename 'argocd_connections_next', 'argocd_connections';
EXEC sp_rename 'argocd_package_sources_next', 'argocd_package_sources';
EXEC sp_rename 'argocd_package_configs_next', 'argocd_package_configs';
EXEC sp_rename 'argocd_package_bundles_next', 'argocd_package_bundles';
EXEC sp_rename 'argocd_package_operations_next', 'argocd_package_operations';
CREATE INDEX argocd_package_bundle_source ON argocd_package_bundles(source_key, published, chart_version);

-- +goose Down
IF EXISTS (SELECT project_id FROM argocd_connections GROUP BY project_id HAVING COUNT(*) > 1)
    OR EXISTS (SELECT project_id FROM argocd_package_sources GROUP BY project_id HAVING COUNT(*) > 1)
    THROW 51000, 'Multiple ArgoCD environment targets prevent rollback.', 1;

CREATE TABLE argocd_connections_next (
    project_id BIGINT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    environment_id BIGINT NOT NULL REFERENCES environments(id),
    config_ciphertext NVARCHAR(MAX) NOT NULL,
    identity_json NVARCHAR(MAX) NOT NULL,
    revision BIGINT NOT NULL,
    updated_at BIGINT NOT NULL
);

CREATE TABLE argocd_package_sources_next (
    project_id BIGINT PRIMARY KEY REFERENCES projects(id),
    source_key NVARCHAR(36) NOT NULL UNIQUE,
    source_url NVARCHAR(2048) NOT NULL,
    credential_ciphertext NVARCHAR(MAX) NOT NULL,
    credential_hash NVARCHAR(64) NOT NULL
);

CREATE TABLE argocd_package_configs_next (
    project_id BIGINT PRIMARY KEY REFERENCES argocd_connections_next(project_id) ON DELETE CASCADE,
    manifest_path NVARCHAR(4000) NOT NULL,
    owner_key NVARCHAR(36) NOT NULL UNIQUE,
    active_bundle_id NVARCHAR(36) NOT NULL DEFAULT ''
);

CREATE TABLE argocd_package_bundles_next (
    id NVARCHAR(36) PRIMARY KEY,
    project_id BIGINT NOT NULL REFERENCES projects(id),
    release_id BIGINT NOT NULL REFERENCES releases(id),
    connection_revision BIGINT NOT NULL,
    environment_id BIGINT NOT NULL,
    environment_name NVARCHAR(MAX) NOT NULL,
    config_key NVARCHAR(64) NOT NULL,
    settings_key NVARCHAR(64) NOT NULL,
    owner_key NVARCHAR(36) NOT NULL,
    source_key NVARCHAR(36) NOT NULL REFERENCES argocd_package_sources_next(source_key),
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

CREATE TABLE argocd_package_operations_next (
    deployment_id BIGINT PRIMARY KEY REFERENCES argocd_sync_requests(deployment_id),
    bundle_id NVARCHAR(36) NOT NULL REFERENCES argocd_package_bundles_next(id),
    write_uid NVARCHAR(128) NOT NULL DEFAULT '',
    phase NVARCHAR(32) NOT NULL DEFAULT 'ready'
        CHECK(phase IN ('ready', 'repository_ready', 'repository_writing', 'application_ready',
            'application_writing', 'configured', 'sync_writing', 'observing', 'cancelled', 'stopped'))
);

INSERT INTO argocd_connections_next
    (project_id, environment_id, config_ciphertext, identity_json, revision, updated_at)
SELECT project_id, environment_id, config_ciphertext, identity_json, revision, updated_at
FROM argocd_connections;
INSERT INTO argocd_package_sources_next
SELECT project_id, source_key, source_url, credential_ciphertext, credential_hash FROM argocd_package_sources;
INSERT INTO argocd_package_configs_next
SELECT project_id, manifest_path, owner_key, active_bundle_id FROM argocd_package_configs;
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
DROP TABLE argocd_package_configs;
DROP TABLE argocd_package_sources;
DROP TABLE argocd_connections;

EXEC sp_rename 'argocd_connections_next', 'argocd_connections';
EXEC sp_rename 'argocd_package_sources_next', 'argocd_package_sources';
EXEC sp_rename 'argocd_package_configs_next', 'argocd_package_configs';
EXEC sp_rename 'argocd_package_bundles_next', 'argocd_package_bundles';
EXEC sp_rename 'argocd_package_operations_next', 'argocd_package_operations';
CREATE INDEX argocd_package_bundle_source ON argocd_package_bundles(source_key, published, chart_version);
