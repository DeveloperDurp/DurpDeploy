-- +goose Up
-- +goose StatementBegin
CREATE TABLE release_rollouts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES projects(id),
    release_id INTEGER NOT NULL REFERENCES releases(id),
    lifecycle_id INTEGER REFERENCES lifecycles(id) ON DELETE SET NULL,
    lifecycle_name_snapshot TEXT NOT NULL,
    operation TEXT NOT NULL DEFAULT 'script' CHECK (operation IN ('script', 'argocd_sync')),
    initiated_by_user_id INTEGER,
    initiated_by_email TEXT NOT NULL DEFAULT '',
    actor_user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
    invoking_token_id TEXT,
    state TEXT NOT NULL CHECK (state IN ('running', 'awaiting_approval', 'paused', 'succeeded', 'failed', 'cancelled')),
    pause_requested INTEGER NOT NULL DEFAULT 0 CHECK (pause_requested IN (0, 1)),
    cancel_requested INTEGER NOT NULL DEFAULT 0 CHECK (cancel_requested IN (0, 1)),
    pause_reason TEXT,
    failure_reason TEXT,
    note TEXT NOT NULL DEFAULT '',
    argo_artifact_key TEXT NOT NULL DEFAULT '',
    argo_artifact_sha256 TEXT NOT NULL DEFAULT '',
    revision INTEGER NOT NULL DEFAULT 1,
    started_at INTEGER,
    finished_at INTEGER,
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE INDEX idx_release_rollouts_project_created ON release_rollouts(project_id, created_at DESC, id DESC);
CREATE INDEX idx_release_rollouts_release ON release_rollouts(release_id);
CREATE INDEX idx_release_rollouts_state ON release_rollouts(state);
CREATE INDEX idx_release_rollouts_lifecycle ON release_rollouts(lifecycle_id);
CREATE INDEX idx_release_rollouts_invoking_token ON release_rollouts(invoking_token_id);

CREATE TABLE release_rollout_stages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    rollout_id INTEGER NOT NULL REFERENCES release_rollouts(id) ON DELETE CASCADE,
    position INTEGER NOT NULL CHECK (position >= 0),
    environment_id INTEGER REFERENCES environments(id) ON DELETE SET NULL,
    environment_name_snapshot TEXT NOT NULL,
    requires_approval INTEGER NOT NULL DEFAULT 0 CHECK (requires_approval IN (0, 1)),
    argo_source_mode TEXT NOT NULL DEFAULT '' CHECK (argo_source_mode IN ('', 'package', 'existing_source')),
    frozen_inputs_digest TEXT NOT NULL DEFAULT '',
    state TEXT NOT NULL CHECK (state IN ('skipped', 'waiting', 'awaiting_approval', 'active', 'succeeded', 'failed', 'cancelled')),
    deployment_id INTEGER REFERENCES deployments(id),
    skipped_prior_deployment_id INTEGER REFERENCES deployments(id),
    activated_at INTEGER,
    finished_at INTEGER,
    UNIQUE (rollout_id, position)
);

CREATE UNIQUE INDEX idx_release_rollout_stages_deployment
    ON release_rollout_stages(deployment_id)
    WHERE deployment_id IS NOT NULL;
CREATE INDEX idx_release_rollout_stages_env ON release_rollout_stages(environment_id);
CREATE INDEX idx_release_rollout_stages_skipped_dep ON release_rollout_stages(skipped_prior_deployment_id);

ALTER TABLE argocd_package_bundles ADD COLUMN render_inputs_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE deployments ADD COLUMN activated_seq INTEGER NOT NULL DEFAULT 0;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE TABLE release_rollouts_rollback_guard (pending INTEGER CHECK (pending = 0));
INSERT INTO release_rollouts_rollback_guard
SELECT (SELECT COUNT(*) FROM release_rollouts)
     + (SELECT COUNT(*) FROM release_rollout_stages)
     + (SELECT COUNT(*) FROM deployments WHERE status = 'waiting_rollout');
DROP TABLE release_rollouts_rollback_guard;

DROP INDEX idx_release_rollout_stages_skipped_dep;
DROP INDEX idx_release_rollout_stages_env;
DROP INDEX idx_release_rollout_stages_deployment;
DROP TABLE release_rollout_stages;
DROP INDEX idx_release_rollouts_invoking_token;
DROP INDEX idx_release_rollouts_lifecycle;
DROP INDEX idx_release_rollouts_state;
DROP INDEX idx_release_rollouts_release;
DROP INDEX idx_release_rollouts_project_created;
DROP TABLE release_rollouts;
ALTER TABLE argocd_package_bundles DROP COLUMN render_inputs_digest;
ALTER TABLE deployments DROP COLUMN activated_seq;
-- +goose StatementEnd
