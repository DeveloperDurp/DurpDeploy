-- +goose Up
-- +goose StatementBegin
ALTER TABLE lifecycle_stages ADD COLUMN auto_deploy INTEGER NOT NULL DEFAULT 0 CHECK (auto_deploy IN (0, 1));
ALTER TABLE projects ADD COLUMN auto_deploy_disabled INTEGER NOT NULL DEFAULT 0 CHECK (auto_deploy_disabled IN (0, 1));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE projects DROP COLUMN auto_deploy_disabled;
ALTER TABLE lifecycle_stages DROP COLUMN auto_deploy;
-- +goose StatementEnd
