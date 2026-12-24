-- +goose Up
-- +goose StatementBegin
CREATE TABLE release_rollouts (
    id BIGINT IDENTITY(1,1) PRIMARY KEY,
    project_id BIGINT NOT NULL REFERENCES projects(id) ON DELETE NO ACTION,
    release_id BIGINT NOT NULL REFERENCES releases(id) ON DELETE NO ACTION,
    lifecycle_id BIGINT NULL REFERENCES lifecycles(id) ON DELETE SET NULL,
    lifecycle_name_snapshot NVARCHAR(255) NOT NULL,
    operation NVARCHAR(32) NOT NULL CONSTRAINT DF_release_rollouts_operation DEFAULT 'script'
        CONSTRAINT CK_release_rollouts_operation CHECK (operation IN ('script', 'argocd_sync')),
    initiated_by_user_id BIGINT NULL,
    initiated_by_email NVARCHAR(255) NOT NULL CONSTRAINT DF_release_rollouts_initiated_email DEFAULT '',
    actor_user_id BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    invoking_token_id NVARCHAR(255) NULL,
    state NVARCHAR(32) NOT NULL CONSTRAINT CK_release_rollouts_state
        CHECK (state IN ('running', 'awaiting_approval', 'paused', 'succeeded', 'failed', 'cancelled')),
    pause_requested BIGINT NOT NULL CONSTRAINT DF_release_rollouts_pause_requested DEFAULT 0
        CONSTRAINT CK_release_rollouts_pause_requested CHECK (pause_requested IN (0, 1)),
    cancel_requested BIGINT NOT NULL CONSTRAINT DF_release_rollouts_cancel_requested DEFAULT 0
        CONSTRAINT CK_release_rollouts_cancel_requested CHECK (cancel_requested IN (0, 1)),
    pause_reason NVARCHAR(MAX) NULL,
    failure_reason NVARCHAR(MAX) NULL,
    note NVARCHAR(MAX) NOT NULL CONSTRAINT DF_release_rollouts_note DEFAULT '',
    argo_artifact_key NVARCHAR(512) NOT NULL CONSTRAINT DF_release_rollouts_argo_key DEFAULT '',
    argo_artifact_sha256 NVARCHAR(128) NOT NULL CONSTRAINT DF_release_rollouts_argo_sha DEFAULT '',
    revision BIGINT NOT NULL CONSTRAINT DF_release_rollouts_revision DEFAULT 1,
    started_at BIGINT NULL,
    finished_at BIGINT NULL,
    created_at BIGINT NOT NULL DEFAULT DATEDIFF_BIG(SECOND, '1970-01-01', SYSUTCDATETIME()),
    updated_at BIGINT NOT NULL DEFAULT DATEDIFF_BIG(SECOND, '1970-01-01', SYSUTCDATETIME())
);

CREATE INDEX idx_release_rollouts_project_created ON release_rollouts(project_id, created_at DESC, id DESC);
CREATE INDEX idx_release_rollouts_release ON release_rollouts(release_id);
CREATE INDEX idx_release_rollouts_state ON release_rollouts(state);
CREATE INDEX idx_release_rollouts_lifecycle ON release_rollouts(lifecycle_id);
CREATE INDEX idx_release_rollouts_invoking_token ON release_rollouts(invoking_token_id);

CREATE TABLE release_rollout_stages (
    id BIGINT IDENTITY(1,1) PRIMARY KEY,
    rollout_id BIGINT NOT NULL REFERENCES release_rollouts(id) ON DELETE CASCADE,
    position BIGINT NOT NULL CONSTRAINT CK_release_rollout_stages_position CHECK (position >= 0),
    environment_id BIGINT NULL REFERENCES environments(id) ON DELETE SET NULL,
    environment_name_snapshot NVARCHAR(255) NOT NULL,
    requires_approval BIGINT NOT NULL CONSTRAINT DF_release_rollout_stages_approval DEFAULT 0
        CONSTRAINT CK_release_rollout_stages_approval CHECK (requires_approval IN (0, 1)),
    argo_source_mode NVARCHAR(32) NOT NULL CONSTRAINT DF_release_rollout_stages_argo_mode DEFAULT ''
        CONSTRAINT CK_release_rollout_stages_argo_mode CHECK (argo_source_mode IN ('', 'package', 'existing_source')),
    frozen_inputs_digest NVARCHAR(128) NOT NULL CONSTRAINT DF_release_rollout_stages_inputs DEFAULT '',
    state NVARCHAR(32) NOT NULL CONSTRAINT CK_release_rollout_stages_state
        CHECK (state IN ('skipped', 'waiting', 'awaiting_approval', 'active', 'succeeded', 'failed', 'cancelled')),
    deployment_id BIGINT NULL REFERENCES deployments(id) ON DELETE NO ACTION,
    skipped_prior_deployment_id BIGINT NULL REFERENCES deployments(id) ON DELETE NO ACTION,
    activated_at BIGINT NULL,
    finished_at BIGINT NULL,
    CONSTRAINT UQ_release_rollout_stages_position UNIQUE (rollout_id, position)
);

CREATE UNIQUE INDEX idx_release_rollout_stages_deployment
    ON release_rollout_stages(deployment_id)
    WHERE deployment_id IS NOT NULL;
CREATE INDEX idx_release_rollout_stages_env ON release_rollout_stages(environment_id);
CREATE INDEX idx_release_rollout_stages_skipped_dep ON release_rollout_stages(skipped_prior_deployment_id);

ALTER TABLE argocd_package_bundles ADD render_inputs_digest NVARCHAR(128) NOT NULL CONSTRAINT DF_argocd_package_bundles_render_inputs DEFAULT '';
ALTER TABLE deployments ADD activated_seq BIGINT NOT NULL CONSTRAINT DF_deployments_activated_seq DEFAULT 0;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE TABLE release_rollouts_rollback_guard (pending BIGINT CHECK (pending = 0));
INSERT INTO release_rollouts_rollback_guard
SELECT (SELECT COUNT_BIG(*) FROM release_rollouts)
     + (SELECT COUNT_BIG(*) FROM release_rollout_stages)
     + (SELECT COUNT_BIG(*) FROM deployments WHERE status = 'waiting_rollout');
DROP TABLE release_rollouts_rollback_guard;

DROP INDEX idx_release_rollout_stages_skipped_dep ON release_rollout_stages;
DROP INDEX idx_release_rollout_stages_env ON release_rollout_stages;
DROP INDEX idx_release_rollout_stages_deployment ON release_rollout_stages;
DROP TABLE release_rollout_stages;
DROP INDEX idx_release_rollouts_invoking_token ON release_rollouts;
DROP INDEX idx_release_rollouts_lifecycle ON release_rollouts;
DROP INDEX idx_release_rollouts_state ON release_rollouts;
DROP INDEX idx_release_rollouts_release ON release_rollouts;
DROP INDEX idx_release_rollouts_project_created ON release_rollouts;
DROP TABLE release_rollouts;
ALTER TABLE argocd_package_bundles DROP CONSTRAINT DF_argocd_package_bundles_render_inputs;
ALTER TABLE argocd_package_bundles DROP COLUMN render_inputs_digest;
ALTER TABLE deployments DROP CONSTRAINT DF_deployments_activated_seq;
ALTER TABLE deployments DROP COLUMN activated_seq;
-- +goose StatementEnd
