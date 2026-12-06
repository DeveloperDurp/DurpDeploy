-- +goose Up
-- Version 081 was used by a local Helm settings prototype.
ALTER TABLE variables ADD COLUMN helm_path TEXT NOT NULL DEFAULT '';
ALTER TABLE release_variables ADD COLUMN helm_path TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE release_variables DROP COLUMN helm_path;
ALTER TABLE variables DROP COLUMN helm_path;
