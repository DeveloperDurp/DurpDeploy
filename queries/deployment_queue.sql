-- name: LockDeploymentEnvironment :execrows
-- An unindexed column takes the row lock without rewriting the name index.
UPDATE environments SET description = description -- NOSONAR: serialize queue transactions
WHERE id = ?;

-- name: GetDeploymentSlot :one
SELECT s.deployment_id FROM environment_deployment_slots s
JOIN deployments d ON d.environment_id=s.environment_id
JOIN releases r ON r.id=d.release_id AND r.project_id=s.project_id
WHERE d.id = ?;

-- name: CreateEnvironmentDeploymentSlot :exec
INSERT INTO environment_deployment_slots (environment_id, project_id, deployment_id)
SELECT sqlc.arg(environment_id), r.project_id, d.id FROM deployments d
JOIN releases r ON r.id=d.release_id WHERE d.id=sqlc.arg(deployment_id);

-- name: DeleteDeploymentSlot :exec
DELETE FROM environment_deployment_slots WHERE deployment_id = ?;

-- name: ListEnvironmentQueueProjects :many
SELECT CAST(MIN(q.deployment_id) AS INTEGER) AS deployment_id
FROM (
    SELECT active.id AS deployment_id, r.project_id
    FROM deployments active
    JOIN releases r ON r.id = active.release_id
    WHERE active.environment_id = sqlc.arg(environment_id)
      AND active.status IN ('queued','pending','running','publishing_artifact','awaiting_artifact_approval','cleanup_unconfirmed')
    UNION ALL
    SELECT slot.deployment_id, slot.project_id
    FROM environment_deployment_slots slot
    WHERE slot.environment_id = sqlc.arg(environment_id)
) q
GROUP BY q.project_id ORDER BY q.project_id;

-- name: ListDeploymentQueueEnvironments :many
SELECT environment_id FROM deployments WHERE status IN ('queued', 'pending', 'running', 'publishing_artifact', 'awaiting_artifact_approval', 'cleanup_unconfirmed')
UNION SELECT environment_id FROM environment_deployment_slots
UNION SELECT environment_id FROM deployment_step_retry_slots
ORDER BY environment_id ASC;

-- name: CancelWaitingQueuedRemoteClaim :exec
UPDATE remote_deployment_claims SET state = 'cancelled', finished_at = unixepoch(), updated_at = unixepoch()
WHERE deployment_id = ? AND state = 'waiting';

-- name: ListDeploymentQueueBlockers :many
SELECT d.id FROM deployments d JOIN releases r ON r.id=d.release_id
JOIN deployments scope ON scope.environment_id=d.environment_id
JOIN releases scope_release ON scope_release.id=scope.release_id AND scope_release.project_id=r.project_id
WHERE scope.id = ? AND (
    EXISTS (SELECT 1 FROM argocd_sync_requests a WHERE a.deployment_id = d.id
        AND a.state IN ('submitting', 'observing', 'uncertain'))
    OR
    d.status IN ('pending', 'running', 'publishing_artifact', 'awaiting_artifact_approval')
    OR (d.status = 'cleanup_unconfirmed'
        AND (d.container_namespace IS NOT NULL OR (
        d.cleanup_confirmed_at IS NULL AND
        d.cleanup_overridden_at IS NULL AND
        NOT EXISTS (SELECT 1 FROM remote_deployment_claims c
            WHERE c.deployment_id = d.id AND c.state = 'cleanup_unconfirmed')
        AND NOT EXISTS (SELECT 1 FROM remote_step_runs s
            WHERE s.deployment_id = d.id AND s.state = 'cleanup_unconfirmed'))))
    OR d.id IN (
        SELECT deployment_id FROM remote_deployment_claims
        WHERE state IN ('claimed', 'started', 'cancel_requested')
           OR (state IN ('lost', 'cancel_unconfirmed') AND cleanup_overridden_at IS NULL)
           OR (state = 'cleanup_unconfirmed' AND cleanup_confirmed_at IS NULL AND cleanup_overridden_at IS NULL)
        UNION ALL
        SELECT deployment_id FROM remote_step_runs
        WHERE state IN ('claimed', 'started', 'cancel_requested')
           OR (state IN ('lost', 'cancel_unconfirmed') AND cleanup_overridden_at IS NULL)
           OR (state = 'cleanup_unconfirmed' AND cleanup_confirmed_at IS NULL AND cleanup_overridden_at IS NULL)
    )
)
ORDER BY d.created_at, d.id;

-- name: GetNextQueuedDeployment :one
SELECT d.id FROM deployments d JOIN releases r ON r.id=d.release_id
JOIN deployments scope ON scope.environment_id=d.environment_id
JOIN releases scope_release ON scope_release.id=scope.release_id AND scope_release.project_id=r.project_id
WHERE scope.id = ? AND d.status = 'queued' AND d.window_opens_at = 0
ORDER BY d.created_at, d.id LIMIT 1;

-- name: MaxEnvironmentActivationSeq :one
-- Legacy rows have sequence zero and use their deployment ID.
SELECT CAST(COALESCE(MAX(CASE WHEN activated_seq > 0 THEN activated_seq ELSE id END), 0) AS BIGINT)
FROM deployments
WHERE environment_id = ? AND kind = 'deployment' AND activated_seq >= 0;

-- name: AdmitQueuedDeployment :execrows
UPDATE deployments SET status = 'pending', activated_seq = sqlc.arg(activated_seq)
WHERE id = sqlc.arg(id) AND status = 'queued';

-- name: StartQueuedLocalDeployment :execrows
UPDATE deployments SET status = 'running', started_at = COALESCE(started_at, unixepoch())
WHERE id = ? AND status = 'pending' AND assigned_agent_id IS NULL
AND EXISTS (SELECT 1 FROM environment_deployment_slots s
    WHERE s.deployment_id = deployments.id AND s.environment_id = deployments.environment_id);

-- name: CancelQueuedDeployment :execrows
UPDATE deployments SET status = 'cancelled', window_opens_at = 0, finished_at = unixepoch()
WHERE id = ? AND status IN ('queued', 'pending_approval', 'pending')
AND NOT EXISTS (SELECT 1 FROM remote_deployment_claims c WHERE c.deployment_id = deployments.id
    AND c.state NOT IN ('waiting', 'cancelled'));

-- name: GetDeploymentQueueState :one
SELECT d.status, d.window_opens_at, d.window_override,
    (SELECT COUNT(*) FROM deployments ahead
     WHERE d.status = 'queued' AND ahead.environment_id = d.environment_id
       AND ahead.status = 'queued' AND (ahead.window_opens_at = 0 OR d.window_opens_at > 0)
       AND EXISTS (SELECT 1 FROM releases ahead_release JOIN releases own_release
           ON own_release.project_id=ahead_release.project_id
           WHERE ahead_release.id=ahead.release_id AND own_release.id=d.release_id)
       AND (ahead.created_at < d.created_at OR (ahead.created_at = d.created_at AND ahead.id <= d.id))) AS queue_position,
    active.id AS active_deployment_id, active.kind, r.project_id,
    x.id AS runbook_execution_id
FROM deployments d
JOIN releases own_release ON own_release.id=d.release_id
LEFT JOIN environment_deployment_slots s ON s.environment_id = d.environment_id AND s.project_id=own_release.project_id
LEFT JOIN deployments active ON active.id = s.deployment_id
    AND (CAST(sqlc.arg(is_admin) AS INTEGER) = 1 OR EXISTS (
        SELECT 1 FROM releases visible JOIN effective_project_members m ON m.project_id = visible.project_id
        WHERE visible.id = active.release_id AND m.user_id = sqlc.arg(user_id)))
LEFT JOIN releases r ON r.id = active.release_id
LEFT JOIN runbook_executions x ON x.deployment_id = active.id
WHERE d.id = sqlc.arg(deployment_id);
