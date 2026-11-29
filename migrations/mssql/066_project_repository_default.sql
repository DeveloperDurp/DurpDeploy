-- +goose Up
ALTER TABLE projects ADD default_repository_url NVARCHAR(2048) NOT NULL CONSTRAINT DF_projects_default_repository_url DEFAULT '';

-- +goose Down
ALTER TABLE projects DROP CONSTRAINT DF_projects_default_repository_url;
ALTER TABLE projects DROP COLUMN default_repository_url;
