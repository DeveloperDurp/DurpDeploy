-- name: ListProjectExecutionHistory :many
WITH matches AS (
SELECT d.id AS deployment_id, d.kind, CAST(COALESCE(x.id, d.id) AS BIGINT) AS id,
    CAST(COALESCE(b.name, p.name) AS TEXT) AS name,
    CAST(COALESCE(CAST(v.version AS TEXT), r.version) AS TEXT) AS version,
    d.environment_id, e.name AS environment_name, d.status,
    CAST(COALESCE(x.created_at, d.created_at) AS BIGINT) AS created_at,
    d.operation, d.ansible_check_mode, d.note,
    CAST(ROW_NUMBER() OVER (ORDER BY COALESCE(x.created_at, d.created_at) DESC, d.id DESC) AS BIGINT) AS row_num,
    CAST(COUNT(*) OVER () AS BIGINT) AS total,
    CAST(MAX(d.id) OVER () AS BIGINT) AS snapshot_id
FROM deployments d
JOIN releases r ON r.id = d.release_id
JOIN projects p ON p.id = r.project_id
JOIN environments e ON e.id = d.environment_id
LEFT JOIN runbook_executions x ON x.deployment_id = d.id AND d.kind = 'runbook'
LEFT JOIN runbook_versions v ON v.id = x.runbook_version_id
LEFT JOIN runbooks b ON b.id = v.runbook_id AND b.project_id = p.id
WHERE p.id = sqlc.arg(project_id)
  AND (d.kind = 'deployment' OR b.id IS NOT NULL)
  AND (CAST(sqlc.arg(kind) AS TEXT) = '' OR d.kind = sqlc.arg(kind))
  AND (CAST(sqlc.arg(snapshot_id) AS BIGINT) = 0 OR d.id <= sqlc.arg(snapshot_id))
  AND (CAST(sqlc.arg(public_id) AS BIGINT) = 0 OR COALESCE(x.id, d.id) = sqlc.arg(public_id))
  AND (CAST(sqlc.narg(f_query) AS TEXT) IS NULL
    OR (LOWER(p.name) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!')
    OR (LOWER(e.name) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!')
    OR (LOWER(b.name) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!')
    OR (d.kind = 'deployment' AND (LOWER(r.version) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!'))
    OR (LOWER(d.note) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!'))
  AND (CAST(sqlc.narg(env_id) AS BIGINT) IS NULL OR d.environment_id = sqlc.narg(env_id))
  AND (CAST(sqlc.narg(status) AS TEXT) IS NULL OR d.status = sqlc.narg(status))
  AND (CAST(sqlc.narg(from_unix) AS BIGINT) IS NULL OR COALESCE(x.created_at, d.created_at) >= sqlc.narg(from_unix))
  AND (CAST(sqlc.narg(to_unix) AS BIGINT) IS NULL OR COALESCE(x.created_at, d.created_at) <= sqlc.narg(to_unix))
)
SELECT * FROM matches
WHERE CAST(sqlc.arg(before_id) AS BIGINT) = 0
   OR created_at < CAST(sqlc.arg(before_time) AS BIGINT)
   OR (created_at = sqlc.arg(before_time) AND deployment_id < sqlc.arg(before_id))
ORDER BY created_at DESC, deployment_id DESC
LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: ListProjectExecutionEnvironments :many
SELECT e.* FROM environments e
WHERE EXISTS (SELECT 1 FROM deployments d
    JOIN releases r ON r.id = d.release_id
    WHERE d.environment_id = e.id AND r.project_id = ?)
ORDER BY e.created_at DESC;
