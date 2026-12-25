-- +goose Up
ALTER TABLE oidc_identities ADD last_group_sync_iat BIGINT NOT NULL CONSTRAINT df_oidc_identities_last_group_sync_iat DEFAULT 0;

-- +goose Down
ALTER TABLE oidc_identities DROP CONSTRAINT df_oidc_identities_last_group_sync_iat;
ALTER TABLE oidc_identities DROP COLUMN last_group_sync_iat;
