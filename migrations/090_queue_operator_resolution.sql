-- +goose Up
-- Record explicit administrator-attested queue overrides without fabricating cleanup_confirmed_at.
ALTER TABLE deployments ADD COLUMN cleanup_overridden_at INTEGER;
ALTER TABLE remote_deployment_claims ADD COLUMN cleanup_overridden_at INTEGER;
ALTER TABLE remote_step_runs ADD COLUMN cleanup_overridden_at INTEGER;

-- +goose Down
CREATE TABLE queue_operator_resolution_rollback_guard (pending INTEGER CHECK (pending = 0));
INSERT INTO queue_operator_resolution_rollback_guard
SELECT (SELECT COUNT(*) FROM deployments WHERE cleanup_overridden_at IS NOT NULL)
     + (SELECT COUNT(*) FROM remote_deployment_claims WHERE cleanup_overridden_at IS NOT NULL)
     + (SELECT COUNT(*) FROM remote_step_runs WHERE cleanup_overridden_at IS NOT NULL);
DROP TABLE queue_operator_resolution_rollback_guard;
ALTER TABLE remote_step_runs DROP COLUMN cleanup_overridden_at;
ALTER TABLE remote_deployment_claims DROP COLUMN cleanup_overridden_at;
ALTER TABLE deployments DROP COLUMN cleanup_overridden_at;
