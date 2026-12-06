-- +goose Up
ALTER TABLE deployments ADD operation NVARCHAR(32) NOT NULL
    CONSTRAINT DF_deployments_operation DEFAULT 'script'
    CONSTRAINT CK_deployments_operation CHECK (operation IN ('script', 'argocd_sync'));

CREATE TABLE argocd_connections (
    project_id BIGINT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    environment_id BIGINT NOT NULL REFERENCES environments(id),
    config_ciphertext NVARCHAR(MAX) NOT NULL,
    identity_json NVARCHAR(MAX) NOT NULL,
    revision BIGINT NOT NULL,
    updated_at BIGINT NOT NULL
);

CREATE TABLE argocd_sync_requests (
    deployment_id BIGINT PRIMARY KEY REFERENCES deployments(id),
    config_ciphertext NVARCHAR(MAX) NOT NULL,
    config_key NVARCHAR(64) NOT NULL,
    snapshot_json NVARCHAR(MAX) NOT NULL,
    operation_key NVARCHAR(128) NOT NULL UNIQUE,
    actor_id BIGINT NOT NULL,
    state NVARCHAR(32) NOT NULL DEFAULT 'ready'
        CHECK (state IN ('ready', 'submitting', 'observing', 'uncertain', 'finished')),
    phase NVARCHAR(32) NOT NULL DEFAULT '',
    cancel_requested BIGINT NOT NULL DEFAULT 0 CHECK (cancel_requested IN (0, 1)),
    last_checked_at BIGINT NOT NULL DEFAULT 0,
    created_at BIGINT NOT NULL
);

-- +goose Down
IF EXISTS (SELECT 1 FROM argocd_sync_requests)
    THROW 51000, 'Retained ArgoCD sync requests prevent rollback.', 1;
DROP TABLE argocd_sync_requests;
DROP TABLE argocd_connections;
ALTER TABLE deployments DROP CONSTRAINT CK_deployments_operation;
ALTER TABLE deployments DROP CONSTRAINT DF_deployments_operation;
ALTER TABLE deployments DROP COLUMN operation;
