-- name: ListLifecycles :many
SELECT id, name, description, created_at FROM lifecycles ORDER BY name ASC;

-- name: ListLifecyclesWithStageCounts :many
SELECT lifecycles.*, (
    SELECT COUNT(*) FROM lifecycle_stages
    WHERE lifecycle_id = lifecycles.id
) AS stage_count
FROM lifecycles ORDER BY name ASC;

-- name: ListLifecyclesPaginated :many
SELECT * FROM lifecycles ORDER BY name
LIMIT ? OFFSET ?;

-- name: CountLifecycles :one
SELECT COUNT(*) FROM lifecycles;

-- name: GetLifecycle :one
SELECT * FROM lifecycles WHERE id = ?;

-- name: LockLifecycle :execrows
UPDATE lifecycles SET name = name WHERE id = ?; -- NOSONAR: intentional write lock

-- name: CreateLifecycle :one
INSERT INTO lifecycles (name, description) VALUES (?, ?) RETURNING *;

-- name: UpdateLifecycle :one
UPDATE lifecycles SET name = ?, description = ? WHERE id = ? RETURNING *;

-- name: DeleteLifecycle :exec
DELETE FROM lifecycles WHERE id = ?;

-- name: ListLifecycleStages :many
SELECT * FROM lifecycle_stages WHERE lifecycle_id = ? ORDER BY sort_order;

-- name: GetLifecycleStage :one
SELECT * FROM lifecycle_stages WHERE id = ?;

-- name: CreateLifecycleStage :one
INSERT INTO lifecycle_stages (lifecycle_id, environment_id, sort_order, requires_approval, auto_deploy) VALUES (?, ?, ?, ?, ?) RETURNING *;

-- name: UpdateLifecycleStage :one
UPDATE lifecycle_stages SET environment_id = ?, sort_order = ?, requires_approval = ?, auto_deploy = ? WHERE id = ? RETURNING *;

-- name: UpdateLifecycleStageOrder :execrows
UPDATE lifecycle_stages SET sort_order = ? WHERE id = ? AND lifecycle_id = ?;

-- name: DeleteLifecycleStage :exec
DELETE FROM lifecycle_stages WHERE id = ?;

-- name: DeleteLifecycleStagesByLifecycle :exec
DELETE FROM lifecycle_stages WHERE lifecycle_id = ?;

-- name: ListLifecycleStageEnvironmentIDs :many
SELECT environment_id FROM lifecycle_stages WHERE lifecycle_id = ? ORDER BY sort_order ASC, id ASC;

-- name: CountLifecycleProjects :one
SELECT COUNT(*) FROM projects WHERE lifecycle_id = ?;
