-- +goose Up
CREATE TABLE project_git_steps (
    project_id BIGINT NOT NULL PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    generation NVARCHAR(64) NOT NULL,
    source_json NVARCHAR(MAX) NOT NULL,
    next_check_at BIGINT NOT NULL,
    checked_at BIGINT NOT NULL DEFAULT 0,
    pending_sha NVARCHAR(64) NOT NULL DEFAULT '',
    pending_steps NVARCHAR(MAX) NOT NULL DEFAULT '',
    applied_sha NVARCHAR(64) NOT NULL DEFAULT '',
    last_error NVARCHAR(MAX) NOT NULL DEFAULT ''
);
CREATE INDEX idx_project_git_steps_due ON project_git_steps(next_check_at, project_id);

-- +goose Down
DROP TABLE project_git_steps;
