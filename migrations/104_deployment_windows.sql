-- +goose Up
CREATE TABLE deployment_windows (
    environment_id INTEGER NOT NULL REFERENCES environments(id) ON DELETE CASCADE,
    project_id INTEGER REFERENCES projects(id) ON DELETE CASCADE,
    policy TEXT NOT NULL,
    UNIQUE(environment_id, project_id)
);
CREATE UNIQUE INDEX idx_environment_window_default
    ON deployment_windows(environment_id) WHERE project_id IS NULL;
ALTER TABLE deployments ADD COLUMN window_opens_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE deployments ADD COLUMN window_override INTEGER NOT NULL DEFAULT 0;

-- +goose Down
CREATE TABLE deployment_window_guard (pending INTEGER CHECK (pending = 0));
INSERT INTO deployment_window_guard SELECT COUNT(*) FROM deployments
WHERE status = 'queued' AND window_opens_at > 0;
DROP TABLE deployment_window_guard;
ALTER TABLE deployments DROP COLUMN window_override;
ALTER TABLE deployments DROP COLUMN window_opens_at;
DROP TABLE deployment_windows;
