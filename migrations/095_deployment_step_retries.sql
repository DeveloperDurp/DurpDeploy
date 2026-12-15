-- +goose Up
-- +goose StatementBegin
ALTER TABLE deployment_steps RENAME COLUMN skip_reason TO previous_skip_reason;
ALTER TABLE deployment_steps ADD COLUMN skip_reason TEXT NOT NULL DEFAULT '' CHECK (skip_reason IN ('', 'operator_excluded', 'outside_retry'));
UPDATE deployment_steps SET skip_reason = previous_skip_reason
WHERE NULLIF(previous_skip_reason, '') IS NOT NULL;
ALTER TABLE deployment_steps DROP COLUMN previous_skip_reason;
ALTER TABLE deployment_steps ADD COLUMN target_agent_id TEXT;
ALTER TABLE deployment_steps ADD COLUMN resolved_image TEXT NOT NULL DEFAULT '';

CREATE TABLE deployment_step_retries (
    child_deployment_id INTEGER PRIMARY KEY REFERENCES deployments(id),
    source_deployment_id INTEGER NOT NULL REFERENCES deployments(id),
    root_deployment_id INTEGER NOT NULL REFERENCES deployments(id),
    original_step_index INTEGER NOT NULL CHECK (original_step_index >= 0),
    original_agent_id TEXT,
    retry_sequence INTEGER NOT NULL CHECK (retry_sequence >= 1),
    actor_user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE INDEX idx_deployment_step_retries_source ON deployment_step_retries(source_deployment_id, original_step_index, created_at);
CREATE INDEX idx_deployment_step_retries_root ON deployment_step_retries(root_deployment_id, original_step_index, retry_sequence);

CREATE TABLE deployment_step_retry_slots (
    environment_id INTEGER NOT NULL REFERENCES environments(id),
    source_deployment_id INTEGER NOT NULL REFERENCES deployments(id),
    original_step_index INTEGER NOT NULL CHECK (original_step_index >= 0),
    target_key TEXT NOT NULL DEFAULT '',
    child_deployment_id INTEGER NOT NULL UNIQUE REFERENCES deployments(id),
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    PRIMARY KEY (environment_id, source_deployment_id, original_step_index, target_key),
    UNIQUE (source_deployment_id, original_step_index, target_key)
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE TABLE deployment_step_retries_rollback_guard (pending INTEGER CHECK (pending = 0));
INSERT INTO deployment_step_retries_rollback_guard
SELECT (SELECT COUNT(*) FROM deployment_step_retries)
     + (SELECT COUNT(*) FROM deployment_step_retry_slots)
     + (SELECT COUNT(*) FROM deployment_steps WHERE skip_reason = 'outside_retry' OR target_agent_id IS NOT NULL OR resolved_image != '');
DROP TABLE deployment_step_retries_rollback_guard;
DROP TABLE deployment_step_retry_slots;
DROP INDEX idx_deployment_step_retries_root;
DROP INDEX idx_deployment_step_retries_source;
DROP TABLE deployment_step_retries;
ALTER TABLE deployment_steps DROP COLUMN resolved_image;
ALTER TABLE deployment_steps DROP COLUMN target_agent_id;
ALTER TABLE deployment_steps RENAME COLUMN skip_reason TO previous_skip_reason;
ALTER TABLE deployment_steps ADD COLUMN skip_reason TEXT NOT NULL DEFAULT '' CHECK (skip_reason IN ('', 'operator_excluded'));
UPDATE deployment_steps SET skip_reason = previous_skip_reason
WHERE NULLIF(previous_skip_reason, '') IS NOT NULL;
ALTER TABLE deployment_steps DROP COLUMN previous_skip_reason;
-- +goose StatementEnd
