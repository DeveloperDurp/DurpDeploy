-- +goose Up
ALTER TABLE deployments ADD cleanup_overridden_at BIGINT NULL;
ALTER TABLE remote_deployment_claims ADD cleanup_overridden_at BIGINT NULL;
ALTER TABLE remote_step_runs ADD cleanup_overridden_at BIGINT NULL;

-- +goose Down
CREATE TABLE queue_operator_resolution_rollback_guard (pending BIGINT CHECK (pending = 0));
INSERT INTO queue_operator_resolution_rollback_guard
SELECT (SELECT COUNT_BIG(*) FROM deployments WHERE cleanup_overridden_at IS NOT NULL)
     + (SELECT COUNT_BIG(*) FROM remote_deployment_claims WHERE cleanup_overridden_at IS NOT NULL)
     + (SELECT COUNT_BIG(*) FROM remote_step_runs WHERE cleanup_overridden_at IS NOT NULL);
DROP TABLE queue_operator_resolution_rollback_guard;
ALTER TABLE remote_step_runs DROP COLUMN cleanup_overridden_at;
ALTER TABLE remote_deployment_claims DROP COLUMN cleanup_overridden_at;
ALTER TABLE deployments DROP COLUMN cleanup_overridden_at;
