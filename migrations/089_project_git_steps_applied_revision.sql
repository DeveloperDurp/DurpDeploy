-- +goose Up
ALTER TABLE project_git_steps ADD COLUMN applied_steps_revision TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE project_git_steps DROP COLUMN applied_steps_revision;
