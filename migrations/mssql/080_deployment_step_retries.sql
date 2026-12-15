-- +goose Up
-- +goose StatementBegin
ALTER TABLE deployment_steps DROP CONSTRAINT ck_deployment_steps_skip_reason;
ALTER TABLE deployment_steps ADD CONSTRAINT ck_deployment_steps_skip_reason CHECK (skip_reason IN ('', 'operator_excluded', 'outside_retry'));
ALTER TABLE deployment_steps ADD target_agent_id NVARCHAR(255) NULL;
ALTER TABLE deployment_steps ADD resolved_image NVARCHAR(512) NOT NULL CONSTRAINT df_deployment_steps_resolved_image DEFAULT '';

CREATE TABLE deployment_step_retries (
    child_deployment_id BIGINT PRIMARY KEY REFERENCES deployments(id) ON DELETE NO ACTION,
    source_deployment_id BIGINT NOT NULL REFERENCES deployments(id) ON DELETE NO ACTION,
    root_deployment_id BIGINT NOT NULL REFERENCES deployments(id) ON DELETE NO ACTION,
    original_step_index BIGINT NOT NULL CHECK (original_step_index >= 0),
    original_agent_id NVARCHAR(255) NULL,
    retry_sequence BIGINT NOT NULL CHECK (retry_sequence >= 1),
    actor_user_id BIGINT NULL REFERENCES users(id) ON DELETE SET NULL,
    created_at BIGINT NOT NULL DEFAULT DATEDIFF_BIG(SECOND, '1970-01-01', SYSUTCDATETIME())
);

CREATE INDEX idx_deployment_step_retries_source ON deployment_step_retries(source_deployment_id, original_step_index, created_at);
CREATE INDEX idx_deployment_step_retries_root ON deployment_step_retries(root_deployment_id, original_step_index, retry_sequence);

CREATE TABLE deployment_step_retry_slots (
    environment_id BIGINT NOT NULL REFERENCES environments(id) ON DELETE NO ACTION,
    source_deployment_id BIGINT NOT NULL REFERENCES deployments(id) ON DELETE NO ACTION,
    original_step_index BIGINT NOT NULL CHECK (original_step_index >= 0),
    target_key NVARCHAR(255) NOT NULL DEFAULT '',
    child_deployment_id BIGINT NOT NULL UNIQUE REFERENCES deployments(id) ON DELETE NO ACTION,
    created_at BIGINT NOT NULL DEFAULT DATEDIFF_BIG(SECOND, '1970-01-01', SYSUTCDATETIME()),
    PRIMARY KEY (environment_id, source_deployment_id, original_step_index, target_key),
    UNIQUE (source_deployment_id, original_step_index, target_key)
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE TABLE deployment_step_retries_rollback_guard (pending BIGINT CHECK (pending = 0));
INSERT INTO deployment_step_retries_rollback_guard
SELECT (SELECT COUNT_BIG(*) FROM deployment_step_retries)
     + (SELECT COUNT_BIG(*) FROM deployment_step_retry_slots)
     + (SELECT COUNT_BIG(*) FROM deployment_steps WHERE skip_reason = 'outside_retry' OR target_agent_id IS NOT NULL OR resolved_image != '');
DROP TABLE deployment_step_retries_rollback_guard;
DROP TABLE deployment_step_retry_slots;
DROP INDEX idx_deployment_step_retries_root ON deployment_step_retries;
DROP INDEX idx_deployment_step_retries_source ON deployment_step_retries;
DROP TABLE deployment_step_retries;
ALTER TABLE deployment_steps DROP CONSTRAINT df_deployment_steps_resolved_image;
ALTER TABLE deployment_steps DROP COLUMN resolved_image;
ALTER TABLE deployment_steps DROP COLUMN target_agent_id;
ALTER TABLE deployment_steps DROP CONSTRAINT ck_deployment_steps_skip_reason;
ALTER TABLE deployment_steps ADD CONSTRAINT ck_deployment_steps_skip_reason CHECK (skip_reason IN ('', 'operator_excluded'));
-- +goose StatementEnd
