-- +goose Up
ALTER TABLE projects ADD COLUMN default_repository_url TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE projects DROP COLUMN default_repository_url;
