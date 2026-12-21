-- +goose Up
-- +goose StatementBegin
ALTER TABLE users ADD COLUMN theme TEXT NOT NULL DEFAULT 'mocha' CHECK (theme IN ('mocha', 'light'));
ALTER TABLE users ADD COLUMN ui_density TEXT NOT NULL DEFAULT 'relaxed' CHECK (ui_density IN ('relaxed', 'compact'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE users DROP COLUMN ui_density;
ALTER TABLE users DROP COLUMN theme;
-- +goose StatementEnd
