-- name: ListDeploymentsByRelease :many
SELECT * FROM deployments WHERE release_id = ? AND kind = 'deployment' ORDER BY created_at DESC;

-- name: GetDeployment :one
SELECT * FROM deployments WHERE id = ?;

-- name: CreateDeployment :one
INSERT INTO deployments (release_id, environment_id, status, started_at, finished_at, forced, note, assigned_agent_id, environment_name_snapshot, ansible_check_mode, activated_seq)
VALUES (sqlc.arg(release_id), sqlc.arg(environment_id), sqlc.arg(status), sqlc.narg(started_at), sqlc.narg(finished_at), sqlc.arg(forced), sqlc.narg(note), sqlc.narg(assigned_agent_id), (SELECT name FROM environments WHERE id = sqlc.arg(environment_id)), sqlc.narg(ansible_check_mode), sqlc.arg(activated_seq)) RETURNING *;

-- name: UpdateDeployment :one
UPDATE deployments SET release_id = ?, environment_id = ?, status = ?, started_at = ?, finished_at = ?, note = ? WHERE id = ? RETURNING *;

-- name: UpdateDeploymentStatus :exec
UPDATE deployments SET status = ?, started_at = ?, finished_at = ? WHERE id = ?;

-- name: ListUnconfirmedActiveContainerCleanups :many
SELECT id FROM deployments
WHERE status IN ('running', 'publishing_artifact')
  AND container_namespace = sqlc.arg(namespace)
  AND NOT EXISTS (
      SELECT 1 FROM container_create_intents i WHERE i.deployment_id = deployments.id
  )
  AND NOT EXISTS (
      SELECT 1 FROM container_stage_claims s WHERE s.deployment_id = deployments.id
  );

-- name: ConfirmContainerCleanup :many
UPDATE deployments SET status = CASE WHEN EXISTS (
    SELECT 1 FROM remote_step_runs s WHERE s.deployment_id = deployments.id
      AND s.state = 'cleanup_unconfirmed'
) THEN status ELSE 'failed' END,
    container_namespace = NULL, finished_at = COALESCE(finished_at, sqlc.arg(now))
WHERE status IN ('running', 'publishing_artifact', 'cleanup_unconfirmed')
  AND container_namespace = sqlc.arg(namespace)
  AND NOT EXISTS (
      SELECT 1 FROM container_create_intents i WHERE i.deployment_id = deployments.id
  )
  AND NOT EXISTS (
      SELECT 1 FROM container_stage_claims s WHERE s.deployment_id = deployments.id
  )
RETURNING *;

-- name: ConfirmRemoteDeploymentLocalCleanup :exec
UPDATE deployments SET container_namespace = NULL WHERE id = ?
AND EXISTS (SELECT 1 FROM remote_step_runs s
    WHERE s.deployment_id = deployments.id AND s.state = 'cleanup_unconfirmed');

-- name: HasUnconfirmedContainerCleanup :one
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM deployments d WHERE d.id = sqlc.arg(deployment_id)
      AND d.status = 'cleanup_unconfirmed'
      AND (d.container_namespace IS NOT NULL OR (
      d.cleanup_confirmed_at IS NULL AND
      d.cleanup_overridden_at IS NULL AND
      NOT EXISTS (SELECT 1 FROM remote_step_runs s
          WHERE s.deployment_id = d.id AND s.state = 'cleanup_unconfirmed')
      AND NOT EXISTS (SELECT 1 FROM remote_deployment_claims c
          WHERE c.deployment_id = d.id AND c.state = 'cleanup_unconfirmed')))
) OR EXISTS (
    SELECT 1 FROM argocd_sync_requests a WHERE a.deployment_id = sqlc.arg(deployment_id)
      AND a.state IN ('submitting', 'observing', 'uncertain')
) OR EXISTS (
    SELECT 1 FROM remote_step_runs s WHERE s.deployment_id = sqlc.arg(deployment_id)
      AND s.state = 'cleanup_unconfirmed' AND s.cleanup_confirmed_at IS NULL AND s.cleanup_overridden_at IS NULL
) OR EXISTS (
    SELECT 1 FROM remote_deployment_claims c WHERE c.deployment_id = sqlc.arg(deployment_id)
      AND c.state = 'cleanup_unconfirmed' AND c.cleanup_confirmed_at IS NULL AND c.cleanup_overridden_at IS NULL
) THEN 1 ELSE 0 END;

-- name: RecordContainerNamespace :execrows
UPDATE deployments SET container_namespace = sqlc.arg(namespace)
WHERE id = sqlc.arg(deployment_id) AND status = 'running'
  AND (container_namespace IS NULL OR container_namespace = sqlc.arg(namespace));

-- name: MarkUnreconciledLocalDeployments :many
UPDATE deployments SET status = 'cleanup_unconfirmed',
    finished_at = COALESCE(finished_at, sqlc.arg(now))
WHERE status IN ('running', 'publishing_artifact') AND assigned_agent_id IS NULL
  AND container_namespace IS NOT NULL
  AND (EXISTS (SELECT 1 FROM deployment_steps s
      WHERE s.deployment_id = deployments.id AND s.included = 1 AND s.execution_target = 'local')
    OR EXISTS (SELECT 1 FROM deployment_verifications v
      WHERE v.deployment_id = deployments.id AND v.type = 'bash'))
  AND NOT EXISTS (SELECT 1 FROM remote_step_runs r
      WHERE r.deployment_id = deployments.id
        AND r.state IN ('claimed', 'started', 'cancel_requested'))
RETURNING *;

-- name: ListDeployments :many
SELECT id, release_id, environment_id, status, started_at, finished_at, created_at, forced, note, assigned_agent_id, kind, container_namespace, cleanup_confirmed_at, environment_name_snapshot, ansible_check_mode, operation, cleanup_overridden_at FROM deployments WHERE kind = 'deployment' ORDER BY created_at DESC;

-- name: ListDeploymentsWithRefs :many
SELECT
    d.id, d.release_id, d.environment_id, d.status,
    d.started_at, d.finished_at, d.created_at, d.forced, d.note,
    d.assigned_agent_id, d.ansible_check_mode, d.operation,
    p.name AS project_name,
    r.version AS release_version,
    e.name AS environment_name
FROM deployments d
JOIN releases r ON d.release_id = r.id
JOIN projects p ON r.project_id = p.id
JOIN environments e ON d.environment_id = e.id
WHERE d.kind = 'deployment'
ORDER BY d.created_at DESC;

-- name: ListRecentDeployments :many
SELECT * FROM deployments WHERE kind = 'deployment' ORDER BY created_at DESC LIMIT ?;

-- name: DeleteDeployment :exec
DELETE FROM deployments WHERE id = ?;

-- name: GetLatestDeploymentForReleaseEnv :one
SELECT * FROM deployments WHERE release_id = ? AND environment_id = ? AND status != 'waiting_rollout'
  AND (activated_seq >= 0 OR status IN ('queued', 'pending_approval'))
ORDER BY (CASE WHEN activated_seq > 0 THEN activated_seq ELSE id END) DESC, id DESC LIMIT 1;

-- name: GetLatestSuccessfulDeploymentForReleaseEnv :one
-- Legacy ansible_json is the canonical JSON written by the snapshot decoder.
-- Check the frozen step column only when no execution-wide override exists.
SELECT d.* FROM deployments d WHERE release_id = ? AND environment_id = ? AND status = 'succeeded' AND COALESCE(ansible_check_mode, 0) = 0
  AND NOT EXISTS (SELECT 1 FROM deployment_steps s WHERE d.ansible_check_mode IS NULL AND s.deployment_id = d.id AND s.included = 1 AND s.kind = 'ansible' AND s.ansible_json LIKE '%"check":true%')
  AND NOT EXISTS (SELECT 1 FROM deployment_step_retries sr WHERE sr.child_deployment_id = d.id)
ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: IsAnsibleCheckDeployment :one
SELECT CAST(CASE WHEN d.ansible_check_mode = 1 OR (d.ansible_check_mode IS NULL AND EXISTS (
    SELECT 1 FROM deployment_steps s WHERE s.deployment_id = d.id
      AND s.included = 1 AND s.kind = 'ansible' AND s.ansible_json LIKE '%"check":true%'
)) THEN 1 ELSE 0 END AS INTEGER) AS is_check
FROM deployments d WHERE d.id = ?;

-- name: GetLatestSuccessfulDeploymentForProjectEnv :one
SELECT d.* FROM deployments d JOIN releases r ON r.id = d.release_id
WHERE r.project_id = ? AND d.environment_id = ?
  AND d.status = 'succeeded' AND d.kind = 'deployment' AND COALESCE(d.ansible_check_mode, 0) = 0
  AND NOT EXISTS (SELECT 1 FROM deployment_steps s WHERE d.ansible_check_mode IS NULL AND s.deployment_id = d.id AND s.included = 1 AND s.kind = 'ansible' AND s.ansible_json LIKE '%"check":true%')
  AND NOT EXISTS (SELECT 1 FROM deployment_step_retries sr WHERE sr.child_deployment_id = d.id)
ORDER BY (CASE WHEN d.activated_seq > 0 THEN d.activated_seq ELSE d.id END) DESC, d.id DESC LIMIT 1;

-- name: ListRecentDeploymentsForProjectEnv :many
SELECT d.* FROM deployments d JOIN releases r ON r.id = d.release_id
WHERE r.project_id = ? AND d.environment_id = ? AND d.kind = 'deployment'
  AND d.status != 'waiting_rollout'
ORDER BY (CASE WHEN d.activated_seq > 0 THEN d.activated_seq ELSE d.id END) DESC, d.id DESC LIMIT ?;

-- name: CountDeploymentsToday :one
SELECT COUNT(*) FROM deployments WHERE kind = 'deployment' AND created_at >= strftime('%s','now','start of day');

-- name: ListActiveDeploymentsWithRefs :many
SELECT
    d.id, d.release_id, d.environment_id, d.status,
    d.started_at, d.finished_at, d.created_at, d.forced, d.note,
    d.assigned_agent_id, d.ansible_check_mode, d.operation,
    p.name AS project_name,
    r.version AS release_version,
    e.name AS environment_name
FROM deployments d
JOIN releases r ON d.release_id = r.id
JOIN projects p ON r.project_id = p.id
JOIN environments e ON d.environment_id = e.id
WHERE d.kind = 'deployment' AND d.status IN ('queued', 'pending', 'running', 'publishing_artifact', 'pending_approval', 'awaiting_artifact_approval')
ORDER BY d.created_at DESC;

-- name: ListPendingDeployments :many
-- Used by startup recovery to re-launch runners for deployments that
-- were created but never picked up (e.g. process restart between
-- handler-launched goroutine and first runner step).
SELECT
    d.id, d.release_id, d.environment_id, d.status,
    d.started_at, d.finished_at, d.created_at, d.forced, d.note,
    d.assigned_agent_id, d.ansible_check_mode, d.operation,
    p.name AS project_name,
    r.version AS release_version,
    e.name AS environment_name
FROM deployments d
JOIN releases r ON d.release_id = r.id
JOIN projects p ON r.project_id = p.id
JOIN environments e ON d.environment_id = e.id
WHERE d.status = 'pending'
ORDER BY d.created_at ASC;

-- name: CancelOrphanedRemoteStepRuns :execrows
UPDATE remote_step_runs SET
    state = CASE WHEN state = 'waiting' OR (state = 'claimed' AND prestart_input = 0)
        THEN 'cancelled'
        ELSE 'cancel_requested' END,
    recovery_cancelled = 1,
    cancel_requested_at = CASE WHEN state = 'cancel_requested'
        THEN cancel_requested_at ELSE sqlc.arg(now) END,
    finished_at = CASE WHEN state = 'waiting' OR (state = 'claimed' AND prestart_input = 0)
        THEN sqlc.arg(now)
        ELSE finished_at END,
    updated_at = sqlc.arg(now)
WHERE state IN ('waiting', 'claimed', 'started', 'cancel_requested')
  AND deployment_id IN (
      SELECT id FROM deployments
      WHERE status = 'running' AND assigned_agent_id IS NULL
  );

-- name: FailOrphanedDeployments :many
UPDATE deployments SET status = 'failed', finished_at = sqlc.arg(now)
WHERE status IN ('running', 'publishing_artifact') AND assigned_agent_id IS NULL
  AND NOT EXISTS (SELECT 1 FROM argocd_sync_requests a
      WHERE a.deployment_id = deployments.id AND a.state != 'finished')
  AND NOT EXISTS (
      SELECT 1 FROM remote_step_runs r
      WHERE r.deployment_id = deployments.id
        AND r.state = 'cancel_requested'
  ) RETURNING *;

-- name: UpdateDeploymentRecoveryNote :exec
UPDATE deployments SET note = ? WHERE id = ?;

-- name: ListRunningDeploymentsWithTerminalRemoteStepRuns :many
SELECT kind, operation, started_at,
    CASE WHEN EXISTS (
        SELECT 1 FROM remote_step_runs r WHERE r.deployment_id = deployments.id
          AND r.state = 'cleanup_unconfirmed') THEN 'cleanup_unconfirmed' ELSE 'failed' END AS next_status
FROM deployments
WHERE status = 'running' AND assigned_agent_id IS NULL
  AND (EXISTS (
      SELECT 1 FROM remote_step_runs recovery
      WHERE recovery.deployment_id = deployments.id
        AND recovery.recovery_cancelled = 1
  ) OR NOT EXISTS (
      SELECT 1 FROM remote_step_runs r
      WHERE r.deployment_id = deployments.id
        AND ((r.state = 'failed' AND r.expired_claims > 1)
          OR (r.state = 'cleanup_unconfirmed' AND r.started_at IS NULL
            AND r.prestart_input = 1))
  ))
  AND EXISTS (
      SELECT 1 FROM remote_step_runs r
      WHERE r.deployment_id = deployments.id
        AND (r.state IN ('failed', 'lost', 'cancel_unconfirmed', 'cleanup_unconfirmed')
          OR (r.state = 'cancelled' AND r.recovery_cancelled = 1))
  )
  AND NOT EXISTS (
      SELECT 1 FROM remote_step_runs r
      WHERE r.deployment_id = deployments.id
        AND r.state IN ('waiting', 'claimed', 'started', 'cancel_requested')
  );

-- name: FailDeploymentsWithTerminalRemoteStepRuns :execrows
UPDATE deployments SET status = CASE WHEN EXISTS (
    SELECT 1 FROM remote_step_runs r WHERE r.deployment_id = deployments.id
      AND r.state = 'cleanup_unconfirmed') THEN 'cleanup_unconfirmed' ELSE 'failed' END,
    finished_at = sqlc.arg(now)
WHERE (status = 'running' OR (status = 'failed' AND EXISTS (
    SELECT 1 FROM remote_step_runs r WHERE r.deployment_id = deployments.id
      AND r.state = 'cleanup_unconfirmed'))) AND assigned_agent_id IS NULL
  -- Let the runner clean up its staging before publishing this failure.
  AND (status <> 'running' OR EXISTS (
      SELECT 1 FROM remote_step_runs recovery
      WHERE recovery.deployment_id = deployments.id
        AND recovery.recovery_cancelled = 1
  ) OR NOT EXISTS (
      SELECT 1 FROM remote_step_runs r
      WHERE r.deployment_id = deployments.id
        AND ((r.state = 'failed' AND r.expired_claims > 1)
          OR (r.state = 'cleanup_unconfirmed' AND r.started_at IS NULL
            AND r.prestart_input = 1))
  ))
  AND EXISTS (
      SELECT 1 FROM remote_step_runs r
      WHERE r.deployment_id = deployments.id
        AND (r.state IN ('failed', 'lost', 'cancel_unconfirmed', 'cleanup_unconfirmed')
          OR (r.state = 'cancelled' AND r.recovery_cancelled = 1))
  )
  AND NOT EXISTS (
      SELECT 1 FROM remote_step_runs r
      WHERE r.deployment_id = deployments.id
        AND r.state IN ('waiting', 'claimed', 'started', 'cancel_requested')
  );

-- name: ListLatestDeploymentPerReleaseEnv :many
SELECT id, release_id, environment_id, status, started_at, finished_at,
       created_at, forced, note, assigned_agent_id, ansible_check_mode, project_name,
       release_version, environment_name
FROM (
    SELECT d.id, d.release_id, d.environment_id, d.status, d.started_at,
           d.finished_at, d.created_at, d.forced, d.note,
           d.assigned_agent_id, d.ansible_check_mode,
           p.name AS project_name, r.version AS release_version, e.name AS environment_name,
           ROW_NUMBER() OVER (PARTITION BY d.release_id, d.environment_id ORDER BY d.created_at DESC) AS rn
    FROM deployments d
    JOIN releases r ON d.release_id = r.id
    JOIN projects p ON r.project_id = p.id
    JOIN environments e ON d.environment_id = e.id
    WHERE d.kind = 'deployment' AND d.status != 'waiting_rollout' AND COALESCE(d.ansible_check_mode, 0) = 0
      AND NOT EXISTS (SELECT 1 FROM deployment_steps s WHERE d.ansible_check_mode IS NULL AND s.deployment_id = d.id AND s.included = 1 AND s.kind = 'ansible' AND s.ansible_json LIKE '%"check":true%')
) WHERE rn = 1 ORDER BY created_at DESC;

-- name: ListDeploymentsWithRefsFiltered :many
SELECT
    d.id, d.release_id, d.environment_id, d.status,
    d.started_at, d.finished_at, d.created_at, d.forced, d.note,
    d.assigned_agent_id, d.ansible_check_mode, d.operation, d.window_opens_at, d.window_override,
    p.name AS project_name,
    r.version AS release_version,
    e.name AS environment_name
FROM deployments d
JOIN releases r ON d.release_id = r.id
JOIN projects p ON r.project_id = p.id
JOIN environments e ON d.environment_id = e.id
WHERE d.kind = 'deployment'
  AND (CAST(sqlc.narg(f_query) AS TEXT) IS NULL OR
    (LOWER(p.name) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!') OR
    (LOWER(e.name) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!') OR
    (LOWER(r.version) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!') OR
    (LOWER(COALESCE(d.note, '')) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!'))
  AND (CAST(sqlc.arg(token_id) AS TEXT) = '' OR EXISTS (
      SELECT 1 FROM api_token_projects tp
      WHERE tp.project_id = p.id AND tp.token_id = sqlc.arg(token_id)))
  AND (CAST(sqlc.arg(is_admin) AS INTEGER) = 1 OR EXISTS (SELECT 1 FROM effective_project_members pm WHERE pm.project_id = p.id AND pm.user_id = sqlc.arg(user_id)))
  AND (CAST(sqlc.narg(f_project_id) AS INTEGER) IS NULL OR d.release_id IN (SELECT id FROM releases WHERE project_id = CAST(sqlc.narg(f_project_id) AS INTEGER)))
  AND (CAST(sqlc.narg(f_env_id)     AS INTEGER) IS NULL OR d.environment_id = CAST(sqlc.narg(f_env_id) AS INTEGER))
  AND (CAST(sqlc.narg(f_status)     AS TEXT)    IS NULL OR d.status = CAST(sqlc.narg(f_status) AS TEXT))
  AND (CAST(sqlc.narg(f_from_unix)  AS INTEGER) IS NULL OR d.created_at >= CAST(sqlc.narg(f_from_unix) AS INTEGER))
  AND (CAST(sqlc.narg(f_to_unix)    AS INTEGER) IS NULL OR d.created_at <= CAST(sqlc.narg(f_to_unix) AS INTEGER))
ORDER BY d.created_at DESC, d.id DESC
LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: CountDeploymentsWithRefsFiltered :one
SELECT COUNT(*)
FROM deployments d
JOIN releases r ON d.release_id = r.id
JOIN projects p ON r.project_id = p.id
JOIN environments e ON d.environment_id = e.id
WHERE d.kind = 'deployment'
  AND (CAST(sqlc.narg(f_query) AS TEXT) IS NULL OR
    (LOWER(p.name) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!') OR
    (LOWER(e.name) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!') OR
    (LOWER(r.version) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!') OR
    (LOWER(COALESCE(d.note, '')) LIKE LOWER(sqlc.narg(f_query)) ESCAPE '!'))
  AND (CAST(sqlc.arg(token_id) AS TEXT) = '' OR p.id IN (
      SELECT tp.project_id FROM api_token_projects tp
      WHERE tp.token_id = sqlc.arg(token_id)))
  AND (CAST(sqlc.arg(is_admin) AS INTEGER) = 1 OR p.id IN (
      SELECT pm.project_id FROM effective_project_members pm
      WHERE pm.user_id = sqlc.arg(user_id)))
  AND (CAST(sqlc.narg(f_project_id) AS INTEGER) IS NULL OR d.release_id IN (SELECT id FROM releases WHERE project_id = CAST(sqlc.narg(f_project_id) AS INTEGER)))
  AND (CAST(sqlc.narg(f_env_id)     AS INTEGER) IS NULL OR d.environment_id = CAST(sqlc.narg(f_env_id) AS INTEGER))
  AND (CAST(sqlc.narg(f_status)     AS TEXT)    IS NULL OR d.status = CAST(sqlc.narg(f_status) AS TEXT))
  AND (CAST(sqlc.narg(f_from_unix)  AS INTEGER) IS NULL OR d.created_at >= CAST(sqlc.narg(f_from_unix) AS INTEGER))
  AND (CAST(sqlc.narg(f_to_unix)    AS INTEGER) IS NULL OR d.created_at <= CAST(sqlc.narg(f_to_unix) AS INTEGER));

-- name: DeploymentActivity :many
SELECT CAST(d.created_at / 86400 AS INTEGER) AS day,
       d.status, COUNT(*) AS count
FROM deployments d
JOIN releases r ON r.id = d.release_id
WHERE d.kind = 'deployment'
  AND d.created_at >= sqlc.arg(from_unix)
  AND d.created_at < sqlc.arg(to_unix)
  AND (CAST(sqlc.arg(token_id) AS TEXT) = '' OR r.project_id IN (
      SELECT tp.project_id FROM api_token_projects tp
      WHERE tp.token_id = sqlc.arg(token_id)))
  AND (CAST(sqlc.arg(is_admin) AS INTEGER) = 1 OR r.project_id IN (
      SELECT pm.project_id FROM effective_project_members pm
      WHERE pm.user_id = sqlc.arg(user_id)
  ))
GROUP BY CAST(d.created_at / 86400 AS INTEGER), d.status
ORDER BY day ASC, d.status ASC;
