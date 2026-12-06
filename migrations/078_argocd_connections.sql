-- +goose Up
ALTER TABLE deployments ADD COLUMN operation TEXT NOT NULL DEFAULT 'script'
    CHECK (operation IN ('script', 'argocd_sync'));

CREATE TABLE argocd_connections (
    project_id INTEGER PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    environment_id INTEGER NOT NULL REFERENCES environments(id),
    config_ciphertext TEXT NOT NULL,
    identity_json TEXT NOT NULL,
    revision INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

CREATE TABLE argocd_sync_requests (
    deployment_id INTEGER PRIMARY KEY REFERENCES deployments(id),
    config_ciphertext TEXT NOT NULL,
    config_key TEXT NOT NULL,
    snapshot_json TEXT NOT NULL,
    operation_key TEXT NOT NULL UNIQUE,
    actor_id INTEGER NOT NULL,
    state TEXT NOT NULL DEFAULT 'ready'
        CHECK (state IN ('ready', 'submitting', 'observing', 'uncertain', 'finished')),
    phase TEXT NOT NULL DEFAULT '',
    cancel_requested INTEGER NOT NULL DEFAULT 0 CHECK (cancel_requested IN (0, 1)),
    last_checked_at INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL
);

-- +goose Down
CREATE TABLE argocd_rollback_guard (guard INTEGER CHECK (guard = 0));
INSERT INTO argocd_rollback_guard SELECT 1 FROM argocd_sync_requests LIMIT 1;
DROP TABLE argocd_rollback_guard;
DROP TABLE argocd_sync_requests;
DROP TABLE argocd_connections;
ALTER TABLE deployments DROP COLUMN operation;
