-- +goose Up
CREATE TABLE project_git_steps (
    project_id INTEGER NOT NULL PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    generation TEXT NOT NULL,
    source_json TEXT NOT NULL,
    next_check_at INTEGER NOT NULL,
    checked_at INTEGER NOT NULL DEFAULT 0,
    pending_sha TEXT NOT NULL DEFAULT '',
    pending_steps TEXT NOT NULL DEFAULT '',
    applied_sha TEXT NOT NULL DEFAULT '',
    last_error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_project_git_steps_due ON project_git_steps(next_check_at, project_id);

-- +goose Down
DROP TABLE project_git_steps;
