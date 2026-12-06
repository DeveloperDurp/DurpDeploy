-- +goose Up
-- Copy published sources and deployments with their original keys and ciphertext.
-- Environment 0 retains a historically shared source for reads only.
CREATE TABLE argocd_connections_next (
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    environment_id INTEGER NOT NULL REFERENCES environments(id),
    config_ciphertext TEXT NOT NULL,
    identity_json TEXT NOT NULL,
    revision INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (project_id, environment_id)
);

CREATE TABLE argocd_package_sources_next (
    project_id INTEGER NOT NULL REFERENCES projects(id),
    environment_id INTEGER NOT NULL,
    source_key TEXT NOT NULL UNIQUE,
    source_url TEXT NOT NULL,
    credential_ciphertext TEXT NOT NULL,
    credential_hash TEXT NOT NULL,
    PRIMARY KEY (project_id, environment_id)
);

CREATE TABLE argocd_package_configs_next (
    project_id INTEGER NOT NULL,
    environment_id INTEGER NOT NULL,
    manifest_path TEXT NOT NULL,
    owner_key TEXT NOT NULL UNIQUE,
    active_bundle_id TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (project_id, environment_id),
    FOREIGN KEY (project_id, environment_id)
        REFERENCES argocd_connections_next(project_id, environment_id) ON DELETE CASCADE
);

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
    source_key TEXT NOT NULL REFERENCES argocd_package_sources_next(source_key),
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

ALTER TABLE argocd_connections_next RENAME TO argocd_connections;
ALTER TABLE argocd_package_sources_next RENAME TO argocd_package_sources;
ALTER TABLE argocd_package_configs_next RENAME TO argocd_package_configs;
ALTER TABLE argocd_package_bundles_next RENAME TO argocd_package_bundles;
ALTER TABLE argocd_package_operations_next RENAME TO argocd_package_operations;
CREATE INDEX argocd_package_bundle_source ON argocd_package_bundles(source_key, published, chart_version);

-- +goose Down
CREATE TABLE argocd_target_rollback_guard (guard INTEGER CHECK (guard = 0));
INSERT INTO argocd_target_rollback_guard
SELECT 1 FROM argocd_connections GROUP BY project_id HAVING COUNT(*) > 1 LIMIT 1;
INSERT INTO argocd_target_rollback_guard
SELECT 1 FROM argocd_package_sources GROUP BY project_id HAVING COUNT(*) > 1 LIMIT 1;
DROP TABLE argocd_target_rollback_guard;

CREATE TABLE argocd_connections_next (
    project_id INTEGER PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    environment_id INTEGER NOT NULL REFERENCES environments(id),
    config_ciphertext TEXT NOT NULL,
    identity_json TEXT NOT NULL,
    revision INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE argocd_package_sources_next (
    project_id INTEGER PRIMARY KEY REFERENCES projects(id),
    source_key TEXT NOT NULL UNIQUE,
    source_url TEXT NOT NULL,
    credential_ciphertext TEXT NOT NULL,
    credential_hash TEXT NOT NULL
);

CREATE TABLE argocd_package_configs_next (
    project_id INTEGER PRIMARY KEY REFERENCES argocd_connections_next(project_id) ON DELETE CASCADE,
    manifest_path TEXT NOT NULL,
    owner_key TEXT NOT NULL UNIQUE,
    active_bundle_id TEXT NOT NULL DEFAULT ''
);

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
    source_key TEXT NOT NULL REFERENCES argocd_package_sources_next(source_key),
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

ALTER TABLE argocd_connections_next RENAME TO argocd_connections;
ALTER TABLE argocd_package_sources_next RENAME TO argocd_package_sources;
ALTER TABLE argocd_package_configs_next RENAME TO argocd_package_configs;
ALTER TABLE argocd_package_bundles_next RENAME TO argocd_package_bundles;
ALTER TABLE argocd_package_operations_next RENAME TO argocd_package_operations;
CREATE INDEX argocd_package_bundle_source ON argocd_package_bundles(source_key, published, chart_version);
