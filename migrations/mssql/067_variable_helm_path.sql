-- +goose Up
-- Version 066 was used by a local Helm settings prototype.
ALTER TABLE variables ADD helm_path NVARCHAR(255) NOT NULL
    CONSTRAINT df_variables_helm_path DEFAULT '';
ALTER TABLE release_variables ADD helm_path NVARCHAR(255) NOT NULL
    CONSTRAINT df_release_variables_helm_path DEFAULT '';

-- +goose Down
ALTER TABLE release_variables DROP CONSTRAINT df_release_variables_helm_path;
ALTER TABLE release_variables DROP COLUMN helm_path;
ALTER TABLE variables DROP CONSTRAINT df_variables_helm_path;
ALTER TABLE variables DROP COLUMN helm_path;
