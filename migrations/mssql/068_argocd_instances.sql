-- +goose Up
CREATE TABLE argocd_instance_migration (
    pending INT NOT NULL PRIMARY KEY CHECK (pending = 1)
);
INSERT INTO argocd_instance_migration (pending) VALUES (1);

CREATE TABLE argocd_instances (
    id NVARCHAR(36) NOT NULL PRIMARY KEY,
    name NVARCHAR(255) NOT NULL UNIQUE,
    endpoint NVARCHAR(MAX) NOT NULL,
    ca NVARCHAR(MAX) NOT NULL
);

CREATE TABLE argocd_instance_credentials (
    id NVARCHAR(36) NOT NULL PRIMARY KEY,
    instance_id NVARCHAR(36) NOT NULL REFERENCES argocd_instances(id),
    name NVARCHAR(255) NOT NULL,
    token_ciphertext NVARCHAR(MAX) NOT NULL,
    UNIQUE (instance_id, name)
);

CREATE TABLE argocd_instance_grants (
    id NVARCHAR(36) NOT NULL PRIMARY KEY,
    project_id BIGINT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    environment_id BIGINT NOT NULL REFERENCES environments(id),
    credential_id NVARCHAR(36) NOT NULL REFERENCES argocd_instance_credentials(id),
    identity_json NVARCHAR(MAX) NOT NULL,
    UNIQUE (id, project_id, environment_id)
);
CREATE INDEX argocd_instance_grants_project ON argocd_instance_grants(project_id);
CREATE INDEX argocd_instance_grants_credential ON argocd_instance_grants(credential_id);

CREATE TABLE argocd_instance_bindings (
    project_id BIGINT NOT NULL,
    environment_id BIGINT NOT NULL,
    grant_id NVARCHAR(36) NOT NULL,
    PRIMARY KEY (project_id, environment_id),
    FOREIGN KEY (project_id, environment_id)
        REFERENCES argocd_connections(project_id, environment_id) ON DELETE CASCADE,
    FOREIGN KEY (grant_id, project_id, environment_id)
        REFERENCES argocd_instance_grants(id, project_id, environment_id)
);

-- +goose Down
IF EXISTS (SELECT 1 FROM argocd_instance_bindings)
    THROW 51000, 'Active ArgoCD instance bindings prevent rollback.', 1;

DROP TABLE argocd_instance_bindings;
DROP TABLE argocd_instance_grants;
DROP TABLE argocd_instance_credentials;
DROP TABLE argocd_instances;
DROP TABLE argocd_instance_migration;
