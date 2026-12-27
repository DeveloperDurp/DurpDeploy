-- +goose Up
ALTER TABLE project_git_steps ADD runbooks_checked_sha NVARCHAR(MAX) NOT NULL CONSTRAINT df_project_git_steps_runbooks_checked_sha DEFAULT '';
ALTER TABLE project_git_steps ADD pending_runbooks NVARCHAR(MAX) NOT NULL CONSTRAINT df_project_git_steps_pending_runbooks DEFAULT '';
ALTER TABLE project_git_steps ADD applied_runbooks_sha NVARCHAR(MAX) NOT NULL CONSTRAINT df_project_git_steps_applied_runbooks_sha DEFAULT '';
ALTER TABLE project_git_steps ADD runbooks_error NVARCHAR(MAX) NOT NULL CONSTRAINT df_project_git_steps_runbooks_error DEFAULT '';
ALTER TABLE runbooks ADD git_managed BIGINT NOT NULL CONSTRAINT df_runbooks_git_managed DEFAULT 0;
ALTER TABLE runbook_versions ADD repository_url NVARCHAR(MAX) NOT NULL CONSTRAINT df_runbook_versions_repository_url DEFAULT '';
ALTER TABLE runbook_versions ADD commit_sha NVARCHAR(MAX) NOT NULL CONSTRAINT df_runbook_versions_commit_sha DEFAULT '';
ALTER TABLE runbook_schedules ADD git_name NVARCHAR(MAX) NOT NULL CONSTRAINT df_runbook_schedules_git_name DEFAULT '';
ALTER TABLE runbook_schedules ADD git_enabled BIGINT NOT NULL CONSTRAINT df_runbook_schedules_git_enabled DEFAULT 0;
ALTER TABLE runbook_schedules ADD git_paused BIGINT NOT NULL CONSTRAINT df_runbook_schedules_git_paused DEFAULT 0;
ALTER TABLE runbook_schedules ADD git_removed BIGINT NOT NULL CONSTRAINT df_runbook_schedules_git_removed DEFAULT 0;

-- +goose Down
ALTER TABLE project_git_steps DROP CONSTRAINT df_project_git_steps_runbooks_checked_sha;
ALTER TABLE project_git_steps DROP COLUMN runbooks_checked_sha;
ALTER TABLE project_git_steps DROP CONSTRAINT df_project_git_steps_pending_runbooks;
ALTER TABLE project_git_steps DROP COLUMN pending_runbooks;
ALTER TABLE project_git_steps DROP CONSTRAINT df_project_git_steps_applied_runbooks_sha;
ALTER TABLE project_git_steps DROP COLUMN applied_runbooks_sha;
ALTER TABLE project_git_steps DROP CONSTRAINT df_project_git_steps_runbooks_error;
ALTER TABLE project_git_steps DROP COLUMN runbooks_error;
ALTER TABLE runbooks DROP CONSTRAINT df_runbooks_git_managed;
ALTER TABLE runbooks DROP COLUMN git_managed;
ALTER TABLE runbook_versions DROP CONSTRAINT df_runbook_versions_repository_url;
ALTER TABLE runbook_versions DROP COLUMN repository_url;
ALTER TABLE runbook_versions DROP CONSTRAINT df_runbook_versions_commit_sha;
ALTER TABLE runbook_versions DROP COLUMN commit_sha;
ALTER TABLE runbook_schedules DROP CONSTRAINT df_runbook_schedules_git_name;
ALTER TABLE runbook_schedules DROP COLUMN git_name;
ALTER TABLE runbook_schedules DROP CONSTRAINT df_runbook_schedules_git_enabled;
ALTER TABLE runbook_schedules DROP COLUMN git_enabled;
ALTER TABLE runbook_schedules DROP CONSTRAINT df_runbook_schedules_git_paused;
ALTER TABLE runbook_schedules DROP COLUMN git_paused;
ALTER TABLE runbook_schedules DROP CONSTRAINT df_runbook_schedules_git_removed;
ALTER TABLE runbook_schedules DROP COLUMN git_removed;
