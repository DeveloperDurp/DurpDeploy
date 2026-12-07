-- +goose Up
CREATE TABLE container_create_intents (
    deployment_id BIGINT PRIMARY KEY REFERENCES deployments(id),
    namespace NVARCHAR(255) NOT NULL,
    object_kind NVARCHAR(16) NOT NULL,
    object_name NVARCHAR(128) NOT NULL
);

-- +goose Down
CREATE TABLE container_create_rollback_guard (pending BIGINT CHECK (pending = 0));
INSERT INTO container_create_rollback_guard SELECT COUNT_BIG(*) FROM container_create_intents;
DROP TABLE container_create_rollback_guard;
DROP TABLE container_create_intents;
