-- +goose Up
-- +goose StatementBegin
ALTER TABLE steps ADD skip_approval_when_no_changes BIGINT NOT NULL CONSTRAINT df_steps_skip_approval_when_no_changes DEFAULT 0 CONSTRAINT ck_steps_skip_approval_when_no_changes CHECK (skip_approval_when_no_changes IN (0, 1));
ALTER TABLE step_templates ADD skip_approval_when_no_changes BIGINT NOT NULL CONSTRAINT df_step_templates_skip_approval_when_no_changes DEFAULT 0 CONSTRAINT ck_step_templates_skip_approval_when_no_changes CHECK (skip_approval_when_no_changes IN (0, 1));
ALTER TABLE step_template_versions ADD skip_approval_when_no_changes BIGINT NOT NULL CONSTRAINT df_step_template_versions_skip_approval_when_no_changes DEFAULT 0 CONSTRAINT ck_step_template_versions_skip_approval_when_no_changes CHECK (skip_approval_when_no_changes IN (0, 1));
ALTER TABLE deployment_steps ADD skip_approval_when_no_changes BIGINT NOT NULL CONSTRAINT df_deployment_steps_skip_approval_when_no_changes DEFAULT 0 CONSTRAINT ck_deployment_steps_skip_approval_when_no_changes CHECK (skip_approval_when_no_changes IN (0, 1));
ALTER TABLE artifact_gates ADD no_change_classification NVARCHAR(64) NOT NULL CONSTRAINT df_artifact_gates_no_change_classification DEFAULT '' CONSTRAINT ck_artifact_gates_no_change_classification CHECK (no_change_classification IN ('', 'no_changes', 'changes', 'indeterminate'));
ALTER TABLE artifact_gates ADD classification_reason NVARCHAR(128) NOT NULL CONSTRAINT df_artifact_gates_classification_reason DEFAULT '';
ALTER TABLE artifact_gates ADD decision_kind NVARCHAR(64) NOT NULL CONSTRAINT df_artifact_gates_decision_kind DEFAULT '' CONSTRAINT ck_artifact_gates_decision_kind CHECK (decision_kind IN ('', 'manual', 'automatic_no_changes'));
ALTER TABLE artifact_gates ADD decision_reason NVARCHAR(128) NOT NULL CONSTRAINT df_artifact_gates_decision_reason DEFAULT '';
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE artifact_gates SET decision_kind = 'manual' WHERE status = 'approved' AND approved_by IS NOT NULL AND decision_kind NOT IN ('manual', 'automatic_no_changes');
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE TABLE artifact_gate_no_changes_rollback_guard (pending BIGINT CHECK (pending = 0));
INSERT INTO artifact_gate_no_changes_rollback_guard
SELECT (SELECT COUNT_BIG(*) FROM steps WHERE skip_approval_when_no_changes != 0)
     + (SELECT COUNT_BIG(*) FROM step_templates WHERE skip_approval_when_no_changes != 0)
     + (SELECT COUNT_BIG(*) FROM step_template_versions WHERE skip_approval_when_no_changes != 0)
     + (SELECT COUNT_BIG(*) FROM deployment_steps WHERE skip_approval_when_no_changes != 0)
     + (SELECT COUNT_BIG(*) FROM artifact_gates WHERE no_change_classification != '' OR classification_reason != '' OR decision_kind = 'automatic_no_changes' OR decision_reason != '');
DROP TABLE artifact_gate_no_changes_rollback_guard;
ALTER TABLE artifact_gates DROP CONSTRAINT df_artifact_gates_decision_reason;
ALTER TABLE artifact_gates DROP COLUMN decision_reason;
ALTER TABLE artifact_gates DROP CONSTRAINT ck_artifact_gates_decision_kind;
ALTER TABLE artifact_gates DROP CONSTRAINT df_artifact_gates_decision_kind;
ALTER TABLE artifact_gates DROP COLUMN decision_kind;
ALTER TABLE artifact_gates DROP CONSTRAINT df_artifact_gates_classification_reason;
ALTER TABLE artifact_gates DROP COLUMN classification_reason;
ALTER TABLE artifact_gates DROP CONSTRAINT ck_artifact_gates_no_change_classification;
ALTER TABLE artifact_gates DROP CONSTRAINT df_artifact_gates_no_change_classification;
ALTER TABLE artifact_gates DROP COLUMN no_change_classification;
ALTER TABLE deployment_steps DROP CONSTRAINT ck_deployment_steps_skip_approval_when_no_changes;
ALTER TABLE deployment_steps DROP CONSTRAINT df_deployment_steps_skip_approval_when_no_changes;
ALTER TABLE deployment_steps DROP COLUMN skip_approval_when_no_changes;
ALTER TABLE step_template_versions DROP CONSTRAINT ck_step_template_versions_skip_approval_when_no_changes;
ALTER TABLE step_template_versions DROP CONSTRAINT df_step_template_versions_skip_approval_when_no_changes;
ALTER TABLE step_template_versions DROP COLUMN skip_approval_when_no_changes;
ALTER TABLE step_templates DROP CONSTRAINT ck_step_templates_skip_approval_when_no_changes;
ALTER TABLE step_templates DROP CONSTRAINT df_step_templates_skip_approval_when_no_changes;
ALTER TABLE step_templates DROP COLUMN skip_approval_when_no_changes;
ALTER TABLE steps DROP CONSTRAINT ck_steps_skip_approval_when_no_changes;
ALTER TABLE steps DROP CONSTRAINT df_steps_skip_approval_when_no_changes;
ALTER TABLE steps DROP COLUMN skip_approval_when_no_changes;
-- +goose StatementEnd
