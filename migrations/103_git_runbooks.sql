-- +goose Up
ALTER TABLE project_git_steps ADD COLUMN runbooks_checked_sha TEXT NOT NULL DEFAULT '';
ALTER TABLE project_git_steps ADD COLUMN pending_runbooks TEXT NOT NULL DEFAULT '';
ALTER TABLE project_git_steps ADD COLUMN applied_runbooks_sha TEXT NOT NULL DEFAULT '';
ALTER TABLE project_git_steps ADD COLUMN runbooks_error TEXT NOT NULL DEFAULT '';
ALTER TABLE runbooks ADD COLUMN git_managed INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runbook_versions ADD COLUMN repository_url TEXT NOT NULL DEFAULT '';
ALTER TABLE runbook_versions ADD COLUMN commit_sha TEXT NOT NULL DEFAULT '';
ALTER TABLE runbook_schedules ADD COLUMN git_name TEXT NOT NULL DEFAULT '';
ALTER TABLE runbook_schedules ADD COLUMN git_enabled INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runbook_schedules ADD COLUMN git_paused INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runbook_schedules ADD COLUMN git_removed INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE project_git_steps DROP COLUMN runbooks_checked_sha;
ALTER TABLE project_git_steps DROP COLUMN pending_runbooks;
ALTER TABLE project_git_steps DROP COLUMN applied_runbooks_sha;
ALTER TABLE project_git_steps DROP COLUMN runbooks_error;
ALTER TABLE runbooks DROP COLUMN git_managed;
ALTER TABLE runbook_versions DROP COLUMN repository_url;
ALTER TABLE runbook_versions DROP COLUMN commit_sha;
ALTER TABLE runbook_schedules DROP COLUMN git_name;
ALTER TABLE runbook_schedules DROP COLUMN git_enabled;
ALTER TABLE runbook_schedules DROP COLUMN git_paused;
ALTER TABLE runbook_schedules DROP COLUMN git_removed;
