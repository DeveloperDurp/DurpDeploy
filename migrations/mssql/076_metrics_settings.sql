-- +goose Up
-- metrics_settings is a singleton table (always id=1) controlling runtime
-- Prometheus metrics exposition. updated_at=0 means no admin has explicitly
-- saved a preference yet.
CREATE TABLE metrics_settings (
    id BIGINT NOT NULL PRIMARY KEY CHECK (id = 1),
    enabled BIGINT NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    updated_at BIGINT NOT NULL DEFAULT 0
);

INSERT INTO metrics_settings (id, enabled, updated_at) VALUES (1, 0, 0);

-- +goose Down
DROP TABLE IF EXISTS metrics_settings;
