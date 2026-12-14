-- +goose Up
-- metrics_settings is a singleton table (always id=1) controlling runtime
-- Prometheus metrics exposition. updated_at=0 means no admin has explicitly
-- saved a preference yet.
CREATE TABLE IF NOT EXISTS metrics_settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    enabled INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    updated_at INTEGER NOT NULL DEFAULT 0
);

INSERT INTO metrics_settings (id, enabled, updated_at) VALUES (1, 0, 0);

-- +goose Down
DROP TABLE IF EXISTS metrics_settings;
