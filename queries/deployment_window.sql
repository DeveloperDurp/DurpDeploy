-- name: ListDeploymentWindowOverrides :many
SELECT environment_id, policy FROM deployment_windows WHERE project_id = ?;

-- name: GetDeploymentWindowPolicy :one
SELECT policy FROM deployment_windows
WHERE environment_id = ? AND COALESCE(project_id, 0) = sqlc.arg(scope_id);

-- name: DeleteDeploymentWindowPolicy :exec
DELETE FROM deployment_windows
WHERE environment_id = ? AND COALESCE(project_id, 0) = sqlc.arg(scope_id);

-- name: InsertDeploymentWindowPolicy :exec
INSERT INTO deployment_windows (environment_id, project_id, policy) VALUES (?, ?, ?);

-- name: ListWindowCandidates :many
SELECT d.id, d.window_opens_at, d.status, custom.project_id
FROM deployments d
JOIN releases r ON r.id=d.release_id
LEFT JOIN deployment_windows custom ON custom.environment_id=d.environment_id AND custom.project_id=r.project_id
LEFT JOIN deployment_windows base ON base.environment_id=d.environment_id AND base.project_id IS NULL
WHERE d.environment_id = ? AND r.kind = 'deployment' AND d.kind = 'deployment' AND d.operation = 'script'
    AND d.started_at IS NULL AND d.status IN ('queued', 'pending') AND d.window_override = 0
    AND (custom.project_id IS NOT NULL OR base.environment_id IS NOT NULL OR d.window_opens_at > 0);

-- name: SetWindowHold :execrows
UPDATE deployments SET window_opens_at = ?, status = 'queued', activated_seq = -1
WHERE id = ? AND status IN ('queued', 'pending') AND window_override = 0;

-- name: ReturnWindowClaim :exec
UPDATE remote_deployment_claims SET state = 'waiting',
    claim_token_hash = NULL, ciphertext = NULL, claim_expires_at = NULL,
    last_heartbeat_at = NULL, updated_at = unixepoch()
WHERE deployment_id = ? AND state = 'claimed' AND started_at IS NULL;

-- name: OverrideDeploymentWindow :execrows
UPDATE deployments SET window_opens_at = 0, window_override = 1
WHERE id = ? AND status = 'queued' AND window_opens_at > 0;
