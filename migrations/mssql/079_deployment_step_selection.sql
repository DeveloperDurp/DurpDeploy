-- +goose Up
-- +goose StatementBegin
ALTER TABLE steps ADD requires_previous_staging BIGINT NOT NULL CONSTRAINT df_steps_requires_previous_staging DEFAULT 1 CONSTRAINT ck_steps_requires_previous_staging CHECK (requires_previous_staging IN (0, 1));
ALTER TABLE step_templates ADD requires_previous_staging BIGINT NOT NULL CONSTRAINT df_step_templates_requires_previous_staging DEFAULT 1 CONSTRAINT ck_step_templates_requires_previous_staging CHECK (requires_previous_staging IN (0, 1));
ALTER TABLE step_template_versions ADD requires_previous_staging BIGINT NOT NULL CONSTRAINT df_step_template_versions_requires_previous_staging DEFAULT 1 CONSTRAINT ck_step_template_versions_requires_previous_staging CHECK (requires_previous_staging IN (0, 1));
ALTER TABLE deployment_steps ADD requires_previous_staging BIGINT NOT NULL CONSTRAINT df_deployment_steps_requires_previous_staging DEFAULT 1 CONSTRAINT ck_deployment_steps_requires_previous_staging CHECK (requires_previous_staging IN (0, 1));
ALTER TABLE deployment_steps ADD included BIGINT NOT NULL CONSTRAINT df_deployment_steps_included DEFAULT 1 CONSTRAINT ck_deployment_steps_included CHECK (included IN (0, 1));
ALTER TABLE deployment_steps ADD skip_reason NVARCHAR(64) NOT NULL CONSTRAINT df_deployment_steps_skip_reason DEFAULT '' CONSTRAINT ck_deployment_steps_skip_reason CHECK (skip_reason IN ('', 'operator_excluded'));
ALTER TABLE deployment_step_sources ADD selection_json NVARCHAR(MAX) NOT NULL CONSTRAINT df_deployment_step_sources_selection_json DEFAULT '';
-- +goose StatementEnd
DROP VIEW eligible_remote_step_agents;
-- +goose StatementBegin
EXEC('CREATE VIEW eligible_remote_step_agents AS
SELECT s.deployment_id, s.step_index, a.id AS agent_id
FROM deployment_steps s JOIN deployments d ON d.id = s.deployment_id
JOIN agents a ON a.status = ''active'' AND a.revoked_at IS NULL
JOIN agent_pairings p ON p.agent_id = a.id AND p.state = ''paired''
JOIN agent_environment_labels e ON e.agent_id = a.id AND e.environment_id = d.environment_id
JOIN agent_step_capabilities c ON c.agent_id = a.id
    AND c.interpreter = s.interpreter AND c.execution_mode = s.agent_execution_mode
WHERE s.included = 1 AND s.execution_target = ''agent'' AND NOT EXISTS (
    SELECT 1 FROM deployment_step_selectors wanted
    WHERE wanted.deployment_id = s.deployment_id AND wanted.step_index = s.step_index
      AND NOT EXISTS (SELECT 1 FROM agent_labels owned
          WHERE owned.agent_id = a.id AND lower(owned.label) = lower(wanted.label))
) AND (NOT EXISTS (SELECT 1 FROM deployment_staging_snapshots stage
    WHERE stage.deployment_id = s.deployment_id AND stage.step_index = s.step_index AND stage.producer = '''')
    OR EXISTS (SELECT 1 FROM agent_staging_capabilities stage WHERE stage.agent_id = a.id))
AND (NOT EXISTS (SELECT 1 FROM deployment_artifacts package WHERE package.deployment_id = s.deployment_id)
    OR EXISTS (SELECT 1 FROM agent_artifact_capabilities package WHERE package.agent_id = a.id))');
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE TABLE deployment_step_selection_rollback_guard (pending BIGINT CHECK (pending = 0));
INSERT INTO deployment_step_selection_rollback_guard
SELECT (SELECT COUNT_BIG(*) FROM steps WHERE requires_previous_staging != 1)
     + (SELECT COUNT_BIG(*) FROM step_templates WHERE requires_previous_staging != 1)
     + (SELECT COUNT_BIG(*) FROM step_template_versions WHERE requires_previous_staging != 1)
     + (SELECT COUNT_BIG(*) FROM deployment_steps WHERE requires_previous_staging != 1 OR included != 1 OR skip_reason != '')
     + (SELECT COUNT_BIG(*) FROM deployment_step_sources WHERE selection_json != '');
DROP TABLE deployment_step_selection_rollback_guard;
-- +goose StatementEnd
DROP VIEW eligible_remote_step_agents;
-- +goose StatementBegin
EXEC('CREATE VIEW eligible_remote_step_agents AS
SELECT s.deployment_id, s.step_index, a.id AS agent_id
FROM deployment_steps s JOIN deployments d ON d.id = s.deployment_id
JOIN agents a ON a.status = ''active'' AND a.revoked_at IS NULL
JOIN agent_pairings p ON p.agent_id = a.id AND p.state = ''paired''
JOIN agent_environment_labels e ON e.agent_id = a.id AND e.environment_id = d.environment_id
JOIN agent_step_capabilities c ON c.agent_id = a.id
    AND c.interpreter = s.interpreter AND c.execution_mode = s.agent_execution_mode
WHERE s.execution_target = ''agent'' AND NOT EXISTS (
    SELECT 1 FROM deployment_step_selectors wanted
    WHERE wanted.deployment_id = s.deployment_id AND wanted.step_index = s.step_index
      AND NOT EXISTS (SELECT 1 FROM agent_labels owned
          WHERE owned.agent_id = a.id AND lower(owned.label) = lower(wanted.label))
) AND (NOT EXISTS (SELECT 1 FROM deployment_staging_snapshots stage
    WHERE stage.deployment_id = s.deployment_id AND stage.step_index = s.step_index AND stage.producer = '''')
    OR EXISTS (SELECT 1 FROM agent_staging_capabilities stage WHERE stage.agent_id = a.id))
AND (NOT EXISTS (SELECT 1 FROM deployment_artifacts package WHERE package.deployment_id = s.deployment_id)
    OR EXISTS (SELECT 1 FROM agent_artifact_capabilities package WHERE package.agent_id = a.id))');
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE deployment_step_sources DROP CONSTRAINT df_deployment_step_sources_selection_json;
ALTER TABLE deployment_step_sources DROP COLUMN selection_json;
ALTER TABLE deployment_steps DROP CONSTRAINT ck_deployment_steps_skip_reason;
ALTER TABLE deployment_steps DROP CONSTRAINT df_deployment_steps_skip_reason;
ALTER TABLE deployment_steps DROP COLUMN skip_reason;
ALTER TABLE deployment_steps DROP CONSTRAINT ck_deployment_steps_included;
ALTER TABLE deployment_steps DROP CONSTRAINT df_deployment_steps_included;
ALTER TABLE deployment_steps DROP COLUMN included;
ALTER TABLE deployment_steps DROP CONSTRAINT ck_deployment_steps_requires_previous_staging;
ALTER TABLE deployment_steps DROP CONSTRAINT df_deployment_steps_requires_previous_staging;
ALTER TABLE deployment_steps DROP COLUMN requires_previous_staging;
ALTER TABLE step_template_versions DROP CONSTRAINT ck_step_template_versions_requires_previous_staging;
ALTER TABLE step_template_versions DROP CONSTRAINT df_step_template_versions_requires_previous_staging;
ALTER TABLE step_template_versions DROP COLUMN requires_previous_staging;
ALTER TABLE step_templates DROP CONSTRAINT ck_step_templates_requires_previous_staging;
ALTER TABLE step_templates DROP CONSTRAINT df_step_templates_requires_previous_staging;
ALTER TABLE step_templates DROP COLUMN requires_previous_staging;
ALTER TABLE steps DROP CONSTRAINT ck_steps_requires_previous_staging;
ALTER TABLE steps DROP CONSTRAINT df_steps_requires_previous_staging;
ALTER TABLE steps DROP COLUMN requires_previous_staging;
-- +goose StatementEnd
