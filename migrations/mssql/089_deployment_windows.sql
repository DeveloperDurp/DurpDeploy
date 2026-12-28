-- +goose Up
CREATE TABLE deployment_windows (
    environment_id BIGINT NOT NULL REFERENCES environments(id) ON DELETE CASCADE,
    project_id BIGINT NULL REFERENCES projects(id) ON DELETE CASCADE,
    policy NVARCHAR(MAX) NOT NULL,
    UNIQUE(environment_id, project_id)
);
CREATE UNIQUE INDEX idx_environment_window_default
    ON deployment_windows(environment_id) WHERE project_id IS NULL;
ALTER TABLE deployments ADD window_opens_at BIGINT NOT NULL CONSTRAINT df_window_opens_at DEFAULT 0;
ALTER TABLE deployments ADD window_override BIGINT NOT NULL CONSTRAINT df_window_override DEFAULT 0;

-- +goose Down
CREATE TABLE deployment_window_guard (pending BIGINT CHECK (pending = 0));
INSERT INTO deployment_window_guard SELECT COUNT_BIG(*) FROM deployments
WHERE status = 'queued' AND window_opens_at > 0;
DROP TABLE deployment_window_guard;
ALTER TABLE deployments DROP CONSTRAINT df_window_override, df_window_opens_at;
ALTER TABLE deployments DROP COLUMN window_override;
ALTER TABLE deployments DROP COLUMN window_opens_at;
DROP TABLE deployment_windows;
