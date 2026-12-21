-- +goose Up
-- +goose StatementBegin
ALTER TABLE users ADD theme NVARCHAR(32) NOT NULL CONSTRAINT df_users_theme DEFAULT 'mocha' CONSTRAINT ck_users_theme CHECK (theme IN ('mocha', 'light'));
ALTER TABLE users ADD ui_density NVARCHAR(32) NOT NULL CONSTRAINT df_users_ui_density DEFAULT 'relaxed' CONSTRAINT ck_users_ui_density CHECK (ui_density IN ('relaxed', 'compact'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE users DROP CONSTRAINT ck_users_ui_density;
ALTER TABLE users DROP CONSTRAINT df_users_ui_density;
ALTER TABLE users DROP COLUMN ui_density;
ALTER TABLE users DROP CONSTRAINT ck_users_theme;
ALTER TABLE users DROP CONSTRAINT df_users_theme;
ALTER TABLE users DROP COLUMN theme;
-- +goose StatementEnd
