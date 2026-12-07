-- +goose Up
CREATE TABLE container_create_intents (
    deployment_id INTEGER PRIMARY KEY REFERENCES deployments(id),
    namespace TEXT NOT NULL,
    object_kind TEXT NOT NULL,
    object_name TEXT NOT NULL
);

-- +goose Down
CREATE TABLE container_create_rollback_guard (pending INTEGER CHECK (pending = 0));
INSERT INTO container_create_rollback_guard SELECT COUNT(*) FROM container_create_intents;
DROP TABLE container_create_rollback_guard;
DROP TABLE container_create_intents;
