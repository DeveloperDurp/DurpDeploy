-- +goose Up
-- +goose StatementBegin
ALTER TABLE lifecycle_stages ADD auto_deploy BIGINT NOT NULL CONSTRAINT df_lifecycle_stages_auto_deploy DEFAULT 0 CONSTRAINT ck_lifecycle_stages_auto_deploy CHECK (auto_deploy IN (0, 1));
ALTER TABLE projects ADD auto_deploy_disabled BIGINT NOT NULL CONSTRAINT df_projects_auto_deploy_disabled DEFAULT 0 CONSTRAINT ck_projects_auto_deploy_disabled CHECK (auto_deploy_disabled IN (0, 1));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE projects DROP CONSTRAINT ck_projects_auto_deploy_disabled;
ALTER TABLE projects DROP CONSTRAINT df_projects_auto_deploy_disabled;
ALTER TABLE projects DROP COLUMN auto_deploy_disabled;
ALTER TABLE lifecycle_stages DROP CONSTRAINT ck_lifecycle_stages_auto_deploy;
ALTER TABLE lifecycle_stages DROP CONSTRAINT df_lifecycle_stages_auto_deploy;
ALTER TABLE lifecycle_stages DROP COLUMN auto_deploy;
-- +goose StatementEnd
