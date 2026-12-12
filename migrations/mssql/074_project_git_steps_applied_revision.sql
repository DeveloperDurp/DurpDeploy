-- +goose Up
ALTER TABLE project_git_steps ADD applied_steps_revision NVARCHAR(64) NOT NULL
    CONSTRAINT df_project_git_steps_applied_revision DEFAULT '';

-- +goose Down
ALTER TABLE project_git_steps DROP CONSTRAINT df_project_git_steps_applied_revision;
ALTER TABLE project_git_steps DROP COLUMN applied_steps_revision;
