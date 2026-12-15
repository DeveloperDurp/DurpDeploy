-- name: ListStepTemplates :many
SELECT id, name, script_body, created_at, execution_target, interpreter, container_image, variable_names, network_mode, approval_artifact_path, approval_review_path, approval_review_format, agent_execution_mode, kind, ansible_json, skip_approval_when_no_changes, requires_previous_staging FROM step_templates ORDER BY name ASC;

-- name: ListStepTemplatesPaginated :many
SELECT * FROM step_templates ORDER BY name ASC
LIMIT ? OFFSET ?;

-- name: CountStepTemplates :one
SELECT COUNT(*) FROM step_templates;

-- name: GetStepTemplate :one
SELECT * FROM step_templates WHERE id = ?;

-- name: CreateStepTemplate :one
INSERT INTO step_templates (name, script_body, interpreter, agent_execution_mode, container_image, variable_names, network_mode, approval_artifact_path, approval_review_path, approval_review_format, skip_approval_when_no_changes, requires_previous_staging, kind, ansible_json)
VALUES (?, ?, COALESCE(NULLIF(CAST(sqlc.arg(interpreter) AS TEXT), ''), 'bash'), COALESCE(NULLIF(CAST(sqlc.arg(agent_execution_mode) AS TEXT), ''), 'host'), sqlc.arg(container_image), sqlc.arg(variable_names), sqlc.arg(network_mode), sqlc.arg(approval_artifact_path), sqlc.arg(approval_review_path), sqlc.arg(approval_review_format), sqlc.arg(skip_approval_when_no_changes), COALESCE(CAST(sqlc.narg(requires_previous_staging) AS INTEGER), 1), COALESCE(NULLIF(CAST(sqlc.arg(kind) AS TEXT), ''), 'script'), sqlc.arg(ansible_json))
RETURNING *;

-- name: UpdateStepTemplate :one
UPDATE step_templates SET name = ?, script_body = ?,
interpreter = COALESCE(NULLIF(CAST(sqlc.arg(interpreter) AS TEXT), ''), 'bash'),
agent_execution_mode = COALESCE(NULLIF(CAST(sqlc.arg(agent_execution_mode) AS TEXT), ''), 'host'),
container_image = sqlc.arg(container_image), variable_names = sqlc.arg(variable_names), network_mode = sqlc.arg(network_mode), approval_artifact_path = sqlc.arg(approval_artifact_path), approval_review_path = sqlc.arg(approval_review_path), approval_review_format = sqlc.arg(approval_review_format), skip_approval_when_no_changes = sqlc.arg(skip_approval_when_no_changes), requires_previous_staging = COALESCE(CAST(sqlc.narg(requires_previous_staging) AS INTEGER), 1), kind = COALESCE(NULLIF(CAST(sqlc.arg(kind) AS TEXT), ''), 'script'), ansible_json = sqlc.arg(ansible_json)
WHERE id = sqlc.arg(id) RETURNING *;

-- name: DeleteStepTemplate :exec
DELETE FROM step_templates WHERE id = ?;

-- name: CreateStepTemplateVersion :one
INSERT INTO step_template_versions (template_id, version_number, name, script_body, interpreter, agent_execution_mode, container_image, variable_names, network_mode, approval_artifact_path, approval_review_path, approval_review_format, skip_approval_when_no_changes, requires_previous_staging, kind, ansible_json)
VALUES (?, ?, ?, ?, COALESCE(NULLIF(CAST(sqlc.arg(interpreter) AS TEXT), ''), 'bash'), COALESCE(NULLIF(CAST(sqlc.arg(agent_execution_mode) AS TEXT), ''), 'host'), sqlc.arg(container_image), sqlc.arg(variable_names), sqlc.arg(network_mode), sqlc.arg(approval_artifact_path), sqlc.arg(approval_review_path), sqlc.arg(approval_review_format), sqlc.arg(skip_approval_when_no_changes), COALESCE(CAST(sqlc.narg(requires_previous_staging) AS INTEGER), 1), COALESCE(NULLIF(CAST(sqlc.arg(kind) AS TEXT), ''), 'script'), sqlc.arg(ansible_json))
RETURNING *;

-- name: ListStepTemplateVersions :many
SELECT * FROM step_template_versions WHERE template_id = ? ORDER BY version_number DESC;

-- name: GetLatestStepTemplateVersionNumber :one
SELECT CAST(COALESCE(MAX(version_number), 0) AS BIGINT)
FROM step_template_versions WHERE template_id = ?;

-- name: GetStepTemplateVersion :one
SELECT * FROM step_template_versions WHERE id = ?;
