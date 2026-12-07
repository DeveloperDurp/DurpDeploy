-- +goose Up
CREATE TABLE container_stage_claims (
    deployment_id INTEGER NOT NULL REFERENCES deployments(id),
    namespace TEXT NOT NULL,
    volume_name TEXT NOT NULL,
    PRIMARY KEY (deployment_id, namespace, volume_name)
);

-- +goose Down
CREATE TABLE container_stage_rollback_guard (pending INTEGER CHECK (pending = 0));
INSERT INTO container_stage_rollback_guard SELECT COUNT(*) FROM container_stage_claims;
DROP TABLE container_stage_rollback_guard;
DROP TABLE container_stage_claims;
