-- +goose Up
CREATE TABLE argocd_instance_migration (
    pending INTEGER NOT NULL PRIMARY KEY CHECK (pending = 1)
);
INSERT INTO argocd_instance_migration (pending) VALUES (1);

CREATE TABLE argocd_instances (
    id TEXT NOT NULL PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    endpoint TEXT NOT NULL,
    ca TEXT NOT NULL
);

CREATE TABLE argocd_instance_credentials (
    id TEXT NOT NULL PRIMARY KEY,
    instance_id TEXT NOT NULL REFERENCES argocd_instances(id),
    name TEXT NOT NULL,
    token_ciphertext TEXT NOT NULL,
    UNIQUE (instance_id, name)
);

CREATE TABLE argocd_instance_grants (
    id TEXT NOT NULL PRIMARY KEY,
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    environment_id INTEGER NOT NULL REFERENCES environments(id),
    credential_id TEXT NOT NULL REFERENCES argocd_instance_credentials(id),
    identity_json TEXT NOT NULL,
    UNIQUE (id, project_id, environment_id)
);
CREATE INDEX argocd_instance_grants_project ON argocd_instance_grants(project_id);
CREATE INDEX argocd_instance_grants_credential ON argocd_instance_grants(credential_id);

CREATE TABLE argocd_instance_bindings (
    project_id INTEGER NOT NULL,
    environment_id INTEGER NOT NULL,
    grant_id TEXT NOT NULL,
    PRIMARY KEY (project_id, environment_id),
    FOREIGN KEY (project_id, environment_id)
        REFERENCES argocd_connections(project_id, environment_id) ON DELETE CASCADE,
    FOREIGN KEY (grant_id, project_id, environment_id)
        REFERENCES argocd_instance_grants(id, project_id, environment_id)
);

-- +goose Down
CREATE TABLE argocd_instance_rollback_guard (guard INTEGER CHECK (guard = 0));
INSERT INTO argocd_instance_rollback_guard
SELECT 1 FROM argocd_instance_bindings LIMIT 1;
DROP TABLE argocd_instance_rollback_guard;

DROP TABLE argocd_instance_bindings;
DROP TABLE argocd_instance_grants;
DROP TABLE argocd_instance_credentials;
DROP TABLE argocd_instances;
DROP TABLE argocd_instance_migration;
