-- +goose Up
CREATE TABLE container_stage_claims (
    deployment_id BIGINT NOT NULL REFERENCES deployments(id),
    namespace NVARCHAR(255) NOT NULL,
    volume_name NVARCHAR(128) NOT NULL,
    PRIMARY KEY (deployment_id, namespace, volume_name)
);

-- +goose Down
CREATE TABLE container_stage_rollback_guard (pending BIGINT CHECK (pending = 0));
INSERT INTO container_stage_rollback_guard SELECT COUNT_BIG(*) FROM container_stage_claims;
DROP TABLE container_stage_rollback_guard;
DROP TABLE container_stage_claims;
