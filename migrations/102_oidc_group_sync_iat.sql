-- +goose Up
ALTER TABLE oidc_identities ADD COLUMN last_group_sync_iat INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE oidc_identities DROP COLUMN last_group_sync_iat;
