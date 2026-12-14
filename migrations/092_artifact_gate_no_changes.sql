-- +goose Up
-- +goose StatementBegin
ALTER TABLE steps ADD COLUMN skip_approval_when_no_changes INTEGER NOT NULL DEFAULT 0 CHECK (skip_approval_when_no_changes IN (0, 1));
ALTER TABLE step_templates ADD COLUMN skip_approval_when_no_changes INTEGER NOT NULL DEFAULT 0 CHECK (skip_approval_when_no_changes IN (0, 1));
ALTER TABLE step_template_versions ADD COLUMN skip_approval_when_no_changes INTEGER NOT NULL DEFAULT 0 CHECK (skip_approval_when_no_changes IN (0, 1));
ALTER TABLE deployment_steps ADD COLUMN skip_approval_when_no_changes INTEGER NOT NULL DEFAULT 0 CHECK (skip_approval_when_no_changes IN (0, 1));
ALTER TABLE artifact_gates ADD COLUMN no_change_classification TEXT NOT NULL DEFAULT '' CHECK (no_change_classification IN ('', 'no_changes', 'changes', 'indeterminate'));
ALTER TABLE artifact_gates ADD COLUMN classification_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE artifact_gates ADD COLUMN decision_kind TEXT NOT NULL DEFAULT '' CHECK (decision_kind IN ('', 'manual', 'automatic_no_changes'));
ALTER TABLE artifact_gates ADD COLUMN decision_reason TEXT NOT NULL DEFAULT '';
UPDATE artifact_gates SET decision_kind = 'manual' WHERE status = 'approved' AND approved_by IS NOT NULL AND decision_kind NOT IN ('manual', 'automatic_no_changes');
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE TABLE artifact_gate_no_changes_rollback_guard (pending INTEGER CHECK (pending = 0));
INSERT INTO artifact_gate_no_changes_rollback_guard
SELECT (SELECT COUNT(*) FROM steps WHERE skip_approval_when_no_changes != 0)
     + (SELECT COUNT(*) FROM step_templates WHERE skip_approval_when_no_changes != 0)
     + (SELECT COUNT(*) FROM step_template_versions WHERE skip_approval_when_no_changes != 0)
     + (SELECT COUNT(*) FROM deployment_steps WHERE skip_approval_when_no_changes != 0)
     + (SELECT COUNT(*) FROM artifact_gates WHERE no_change_classification != '' OR classification_reason != '' OR decision_kind = 'automatic_no_changes' OR decision_reason != '');
DROP TABLE artifact_gate_no_changes_rollback_guard;
ALTER TABLE artifact_gates DROP COLUMN decision_reason;
ALTER TABLE artifact_gates DROP COLUMN decision_kind;
ALTER TABLE artifact_gates DROP COLUMN classification_reason;
ALTER TABLE artifact_gates DROP COLUMN no_change_classification;
ALTER TABLE deployment_steps DROP COLUMN skip_approval_when_no_changes;
ALTER TABLE step_template_versions DROP COLUMN skip_approval_when_no_changes;
ALTER TABLE step_templates DROP COLUMN skip_approval_when_no_changes;
ALTER TABLE steps DROP COLUMN skip_approval_when_no_changes;
-- +goose StatementEnd
