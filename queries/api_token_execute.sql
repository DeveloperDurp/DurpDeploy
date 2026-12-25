-- name: SetApiTokenScopeAndExpiry :execrows
UPDATE api_tokens SET scope = ?, token_role = ?, expires_at = ?
WHERE id = ? AND revoked_at IS NULL;

-- name: GetApiTokenExecutePolicy :one
SELECT token_id, coverage, allow_projects, allow_runbooks
FROM api_token_execute_policies
WHERE token_id = ?;

-- name: SetApiTokenExecutePolicy :exec
INSERT INTO api_token_execute_policies (token_id, coverage, allow_projects, allow_runbooks)
VALUES (?, ?, ?, ?);

-- name: DeleteApiTokenExecutePolicy :exec
DELETE FROM api_token_execute_policies WHERE token_id = ?;

-- name: AddApiTokenRunbookGrant :exec
INSERT INTO api_token_runbook_grants (
    token_id, project_id, environment_id, runbook_id, version_id, version_digest
) VALUES (?, ?, ?, ?, ?, ?);

-- name: DeleteApiTokenRunbookGrants :exec
DELETE FROM api_token_runbook_grants WHERE token_id = ?;

-- name: DeleteApiTokenRunbookGrantsByProject :exec
DELETE FROM api_token_runbook_grants WHERE project_id = ?;

-- name: DeleteApiTokenRunbookGrantsByEnvironment :exec
DELETE FROM api_token_runbook_grants WHERE environment_id = ?;

-- name: ListApiTokenRunbookGrants :many
SELECT token_id, project_id, environment_id, runbook_id, version_id, version_digest
FROM api_token_runbook_grants
WHERE token_id = ?
ORDER BY project_id, environment_id, runbook_id, version_id;

-- name: ListApiTokenRunbookGrantDetails :many
SELECT
    g.token_id, g.project_id, g.environment_id, g.runbook_id, g.version_id, g.version_digest,
    p.name AS project_name,
    e.name AS environment_name,
    rb.name AS runbook_name,
    rv.version AS version_number
FROM api_token_runbook_grants g
JOIN projects p ON p.id = g.project_id
JOIN environments e ON e.id = g.environment_id
JOIN runbooks rb ON rb.id = g.runbook_id
JOIN runbook_versions rv ON rv.id = g.version_id
WHERE g.token_id = ? AND rb.deleted_at IS NULL
ORDER BY p.name, rb.name, e.name, rv.version DESC;

-- name: SetRunbookExecutionInvokingToken :exec
UPDATE runbook_executions SET invoking_token_id = ? WHERE id = ?;

-- name: SetDeploymentInvokingToken :exec
UPDATE deployments SET invoking_token_id = ? WHERE id = ?;

-- name: ListRunbookExecutionsByToken :many
SELECT x.*, d.environment_id, d.status, d.started_at, d.finished_at, d.ansible_check_mode,
    v.runbook_id, v.version, b.project_id, b.name AS runbook_name, b.deleted_at AS runbook_deleted_at,
    e.name AS environment_name
FROM runbook_executions x
JOIN runbook_versions v ON v.id = x.runbook_version_id
JOIN runbooks b ON b.id = v.runbook_id
JOIN deployments d ON d.id = x.deployment_id
JOIN environments e ON e.id = d.environment_id
WHERE b.project_id = ? AND x.invoking_token_id = ?
ORDER BY x.id DESC
LIMIT ? OFFSET ?;

-- name: ListRunbookExecutionsByTokenPinned :many
SELECT x.*, d.environment_id, d.status, d.started_at, d.finished_at, d.ansible_check_mode,
    v.runbook_id, v.version, b.project_id, b.name AS runbook_name, b.deleted_at AS runbook_deleted_at,
    e.name AS environment_name, g.version_digest AS grant_version_digest
FROM runbook_executions x
JOIN runbook_versions v ON v.id = x.runbook_version_id
JOIN runbooks b ON b.id = v.runbook_id
JOIN deployments d ON d.id = x.deployment_id
JOIN environments e ON e.id = d.environment_id
JOIN api_token_runbook_grants g
  ON g.token_id = x.invoking_token_id
 AND g.project_id = b.project_id
 AND g.environment_id = d.environment_id
 AND g.runbook_id = v.runbook_id
 AND g.version_id = x.runbook_version_id
WHERE b.project_id = ? AND x.invoking_token_id = ?
ORDER BY x.id DESC;

-- name: CountRunbookExecutionsByToken :one
SELECT COUNT(*) FROM runbook_executions x
JOIN runbook_versions v ON v.id = x.runbook_version_id
JOIN runbooks b ON b.id = v.runbook_id
WHERE b.project_id = ? AND x.invoking_token_id = ?;

-- name: ListDeploymentsByInvokingTokenFiltered :many
SELECT
    d.id, d.release_id, d.environment_id, d.status,
    d.started_at, d.finished_at, d.created_at, d.forced, d.note,
    d.assigned_agent_id, d.ansible_check_mode, d.operation,
    p.id AS project_id,
    p.name AS project_name,
    r.version AS release_version,
    e.name AS environment_name
FROM deployments d
JOIN releases r ON d.release_id = r.id
JOIN projects p ON r.project_id = p.id
JOIN environments e ON d.environment_id = e.id
WHERE d.kind = 'deployment'
  AND d.invoking_token_id = sqlc.arg(invoking_token_id)
  AND (CAST(sqlc.narg(f_query) AS TEXT) IS NULL OR
    (LOWER(p.name) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!') OR
    (LOWER(e.name) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!') OR
    (LOWER(r.version) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!'))
  AND (CAST(sqlc.arg(scoped_only) AS INTEGER) = 0 OR EXISTS (
      SELECT 1 FROM api_token_projects tp
      WHERE tp.project_id = p.id AND tp.token_id = sqlc.arg(invoking_token_id)))
  AND (CAST(sqlc.arg(is_admin) AS INTEGER) = 1 OR EXISTS (
      SELECT 1 FROM effective_project_members pm
      WHERE pm.project_id = p.id AND pm.user_id = sqlc.arg(user_id)
        AND pm.role IN ('deployer', 'maintainer', 'admin')))
  AND (CAST(sqlc.narg(f_project_id) AS INTEGER) IS NULL OR p.id = CAST(sqlc.narg(f_project_id) AS INTEGER))
  AND (CAST(sqlc.narg(f_env_id)     AS INTEGER) IS NULL OR d.environment_id = CAST(sqlc.narg(f_env_id) AS INTEGER))
  AND (CAST(sqlc.narg(f_status)     AS TEXT)    IS NULL OR d.status = CAST(sqlc.narg(f_status) AS TEXT))
  AND (CAST(sqlc.narg(f_from_unix)  AS INTEGER) IS NULL OR d.created_at >= CAST(sqlc.narg(f_from_unix) AS INTEGER))
  AND (CAST(sqlc.narg(f_to_unix)    AS INTEGER) IS NULL OR d.created_at <= CAST(sqlc.narg(f_to_unix) AS INTEGER))
ORDER BY d.created_at DESC, d.id DESC
LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: CountDeploymentsByInvokingTokenFiltered :one
SELECT COUNT(*)
FROM deployments d
JOIN releases r ON d.release_id = r.id
JOIN projects p ON r.project_id = p.id
JOIN environments e ON d.environment_id = e.id
WHERE d.kind = 'deployment'
  AND d.invoking_token_id = sqlc.arg(invoking_token_id)
  AND (CAST(sqlc.narg(f_query) AS TEXT) IS NULL OR
    (LOWER(p.name) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!') OR
    (LOWER(e.name) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!') OR
    (LOWER(r.version) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!'))
  AND (CAST(sqlc.arg(scoped_only) AS INTEGER) = 0 OR p.id IN (
      SELECT tp.project_id FROM api_token_projects tp
      WHERE tp.token_id = sqlc.arg(invoking_token_id)))
  AND (CAST(sqlc.arg(is_admin) AS INTEGER) = 1 OR p.id IN (
      SELECT pm.project_id FROM effective_project_members pm
      WHERE pm.user_id = sqlc.arg(user_id)
        AND pm.role IN ('deployer', 'maintainer', 'admin')))
  AND (CAST(sqlc.narg(f_project_id) AS INTEGER) IS NULL OR p.id = CAST(sqlc.narg(f_project_id) AS INTEGER))
  AND (CAST(sqlc.narg(f_env_id)     AS INTEGER) IS NULL OR d.environment_id = CAST(sqlc.narg(f_env_id) AS INTEGER))
  AND (CAST(sqlc.narg(f_status)     AS TEXT)    IS NULL OR d.status = CAST(sqlc.narg(f_status) AS TEXT))
  AND (CAST(sqlc.narg(f_from_unix)  AS INTEGER) IS NULL OR d.created_at >= CAST(sqlc.narg(f_from_unix) AS INTEGER))
  AND (CAST(sqlc.narg(f_to_unix)    AS INTEGER) IS NULL OR d.created_at <= CAST(sqlc.narg(f_to_unix) AS INTEGER));

-- name: ListSafeReleasesByProjectPaginated :many
SELECT id, project_id, version, created_at
FROM releases
WHERE project_id = ? AND kind = 'deployment'
ORDER BY created_at DESC, id DESC
LIMIT ? OFFSET ?;

-- name: ListSafeRunbooksByProjectPaginated :many
SELECT id, project_id, name, description, created_at
FROM runbooks
WHERE project_id = ? AND deleted_at IS NULL
ORDER BY name ASC, id ASC
LIMIT ? OFFSET ?;

-- name: CountRunbooksByProject :one
SELECT COUNT(*) FROM runbooks
WHERE project_id = ? AND deleted_at IS NULL;

-- name: ListSafeRunbookVersionsByProject :many
SELECT rv.id, rv.runbook_id, rv.version, rv.created_at
FROM runbook_versions rv
JOIN runbooks rb ON rb.id = rv.runbook_id
WHERE rb.project_id = ? AND rb.deleted_at IS NULL
ORDER BY rv.runbook_id ASC, rv.version DESC;

-- name: ListAllRunbookVersionsForTokenPicker :many
SELECT
    rb.project_id,
    p.name AS project_name,
    rb.id AS runbook_id,
    rb.name AS runbook_name,
    rv.id AS version_id,
    rv.version AS version_number
FROM runbook_versions rv
JOIN runbooks rb ON rb.id = rv.runbook_id
JOIN projects p ON p.id = rb.project_id
WHERE rb.deleted_at IS NULL
  AND (CAST(sqlc.arg(is_admin) AS INTEGER) = 1 OR EXISTS (
      SELECT 1 FROM effective_project_members pm
      WHERE pm.project_id = p.id AND pm.user_id = sqlc.arg(user_id)
        AND pm.role IN ('maintainer', 'admin')))
ORDER BY p.name ASC, rb.name ASC, rv.version DESC;
