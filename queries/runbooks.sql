-- name: CreateRunbook :one
INSERT INTO runbooks (project_id, name, description) VALUES (?, ?, ?) RETURNING *;

-- name: GetRunbook :one
SELECT * FROM runbooks WHERE id = ? AND project_id = ? AND deleted_at IS NULL;

-- name: GetHistoricalRunbook :one
SELECT * FROM runbooks WHERE id = ? AND project_id = ?;

-- name: GetRunbookByID :one
SELECT * FROM runbooks WHERE id = ? AND deleted_at IS NULL;

-- name: ListRunbooks :many
SELECT * FROM runbooks WHERE project_id = ? AND deleted_at IS NULL ORDER BY name, id;

-- name: MarkRunbookDeleted :exec
UPDATE runbooks SET deleted_at = unixepoch() WHERE id = ? AND project_id = ?;

-- name: DisableRunbookSchedules :exec
UPDATE runbook_schedules SET enabled = 0 WHERE runbook_id = ?;

-- name: CreateRunbookVersion :one
INSERT INTO runbook_versions (runbook_id, version, release_id)
VALUES (?, ?, ?) RETURNING *;

-- name: GetRunbookVersion :one
SELECT * FROM runbook_versions WHERE id = ? AND runbook_id = ?;

-- name: GetLatestRunbookVersion :one
SELECT * FROM runbook_versions WHERE runbook_id = ?
ORDER BY version DESC LIMIT 1;

-- name: ListRunbookVersions :many
SELECT * FROM runbook_versions WHERE runbook_id = ? ORDER BY version DESC;

-- name: SetRunbookReleaseKind :exec
UPDATE releases SET kind = 'runbook' WHERE id = ?;

-- name: SetRunbookDeploymentKind :exec
UPDATE deployments SET kind = 'runbook' WHERE id = ?;

-- name: CreateRunbookExecution :one
INSERT INTO runbook_executions
    (runbook_version_id, deployment_id, actor_user_id, schedule_id)
VALUES (?, ?, ?, ?) RETURNING *;

-- name: GetRunbookExecution :one
SELECT x.*, d.environment_id, d.status, d.started_at, d.finished_at, d.ansible_check_mode,
    v.runbook_id, v.version, b.project_id, b.name AS runbook_name, b.deleted_at AS runbook_deleted_at,
    e.name AS environment_name
FROM runbook_executions x
JOIN runbook_versions v ON v.id = x.runbook_version_id
JOIN runbooks b ON b.id = v.runbook_id
JOIN deployments d ON d.id = x.deployment_id
JOIN environments e ON e.id = d.environment_id
WHERE x.id = ? AND b.project_id = ?;

-- name: ListRunbookExecutions :many
SELECT x.*, d.environment_id, d.status, d.started_at, d.finished_at, d.ansible_check_mode,
    v.runbook_id, v.version, b.project_id, b.name AS runbook_name, b.deleted_at AS runbook_deleted_at,
    e.name AS environment_name
FROM runbook_executions x
JOIN runbook_versions v ON v.id = x.runbook_version_id
JOIN runbooks b ON b.id = v.runbook_id
JOIN deployments d ON d.id = x.deployment_id
JOIN environments e ON e.id = d.environment_id
WHERE b.project_id = ? ORDER BY x.id DESC
LIMIT ? OFFSET ?;

-- name: CountRunbookExecutions :one
SELECT COUNT(*) FROM runbook_executions x
JOIN runbook_versions v ON v.id = x.runbook_version_id
JOIN runbooks b ON b.id = v.runbook_id
WHERE b.project_id = ?;

-- name: GetRunbookExecutionByDeployment :one
SELECT x.*, v.runbook_id, b.project_id
FROM runbook_executions x
JOIN runbook_versions v ON v.id = x.runbook_version_id
JOIN runbooks b ON b.id = v.runbook_id
WHERE x.deployment_id = ?;

-- name: CreateRunbookSchedule :one
INSERT INTO runbook_schedules
    (runbook_id, version_id, environment_id, cron, next_run_at)
VALUES (?, ?, ?, ?, ?) RETURNING *;

-- name: GetRunbookSchedule :one
SELECT * FROM runbook_schedules WHERE id = ? AND runbook_id = ?;

-- name: ListRunbookSchedules :many
SELECT * FROM runbook_schedules WHERE runbook_id = ? ORDER BY id DESC;

-- name: ListDueRunbookSchedules :many
SELECT * FROM runbook_schedules WHERE enabled = 1 AND next_run_at <= ?
AND EXISTS (SELECT 1 FROM runbooks b WHERE b.id = runbook_id AND b.deleted_at IS NULL)
ORDER BY next_run_at ASC, id ASC;

-- name: AdvanceRunbookSchedule :execrows
UPDATE runbook_schedules SET next_run_at = ?, last_fired_at = ?
WHERE id = ? AND enabled = 1 AND next_run_at <= ?;

-- name: SkipRunbookSchedule :execrows
UPDATE runbook_schedules SET next_run_at = ?
WHERE id = ? AND enabled = 1 AND next_run_at <= ?;

-- name: HasActiveRunbookScheduleExecution :one
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM runbook_executions x
    JOIN deployments d ON d.id = x.deployment_id
    WHERE x.schedule_id = ?
      AND (d.status IN ('queued', 'pending', 'running', 'pending_approval')
        OR (d.status = 'cleanup_unconfirmed'
            AND d.cleanup_confirmed_at IS NULL
            AND d.cleanup_overridden_at IS NULL)
        OR EXISTS (SELECT 1 FROM remote_deployment_claims c
                   WHERE c.deployment_id = d.id
                     AND c.state IN ('lost', 'cancel_unconfirmed')
                     AND c.cleanup_overridden_at IS NULL)
        OR EXISTS (SELECT 1 FROM remote_step_runs s
                   WHERE s.deployment_id = d.id
                      AND s.state IN ('lost', 'cancel_unconfirmed')
                      AND s.cleanup_overridden_at IS NULL))
) THEN 1 ELSE 0 END;

-- name: HasUnconfirmedRunbookRemoteOutcome :one
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM remote_deployment_claims
    WHERE remote_deployment_claims.deployment_id = sqlc.arg(source_deployment_id)
      AND remote_deployment_claims.state IN ('lost', 'cancel_unconfirmed')
      AND remote_deployment_claims.cleanup_overridden_at IS NULL
) OR EXISTS (
    SELECT 1 FROM remote_step_runs
    WHERE remote_step_runs.deployment_id = sqlc.arg(source_deployment_id)
      AND remote_step_runs.state IN ('lost', 'cancel_unconfirmed')
      AND remote_step_runs.cleanup_overridden_at IS NULL
) THEN 1 ELSE 0 END;

-- name: DisableRunbookSchedule :exec
UPDATE runbook_schedules SET enabled = 0 WHERE id = ?;

-- name: DisableScheduledRunbookIfEnabled :execrows
UPDATE runbook_schedules SET enabled = 0
WHERE id = ? AND enabled = 1 AND next_run_at = ?;

-- name: DisableRunbookScheduleWithReason :execrows
UPDATE runbook_schedules SET enabled = 0, last_error = ?
WHERE id = ? AND enabled = 1 AND next_run_at = ?;

-- name: DeleteProjectRunbookExecutions :exec
DELETE FROM runbook_executions WHERE runbook_version_id IN (
    SELECT v.id FROM runbook_versions v
    JOIN runbooks b ON b.id = v.runbook_id WHERE b.project_id = ?
);

-- name: DeleteRunbookRemoteStepLogSequences :exec
DELETE FROM remote_step_log_sequences WHERE deployment_id = ?;

-- name: DeleteRunbookRemoteStepRuns :exec
DELETE FROM remote_step_runs WHERE deployment_id = ?;

-- name: DeleteRunbookLogScopes :exec
DELETE FROM deployment_log_scopes WHERE deployment_id = ?;

-- name: DeleteRunbookDispatches :exec
DELETE FROM deployment_dispatches WHERE deployment_id = ?;

-- name: DeleteRunbookStepAttempts :exec
DELETE FROM deployment_step_attempts WHERE deployment_id = ?;

-- name: DeleteRunbookStepSelectors :exec
DELETE FROM deployment_step_selectors WHERE deployment_id = ?;

-- name: DeleteRunbookSteps :exec
DELETE FROM deployment_steps WHERE deployment_id = ?;

-- name: DeleteRunbookStepSource :exec
DELETE FROM deployment_step_sources WHERE deployment_id = ?;

-- name: DeleteRunbookRemoteClaim :exec
DELETE FROM remote_deployment_claims WHERE deployment_id = ?;

-- name: DeleteProjectRunbookSchedules :exec
DELETE FROM runbook_schedules WHERE runbook_id IN (
    SELECT id FROM runbooks WHERE project_id = ?
);

-- name: DeleteProjectRunbookVersions :exec
DELETE FROM runbook_versions WHERE runbook_id IN (
    SELECT id FROM runbooks WHERE project_id = ?
);

-- name: DeleteProjectRunbookReleases :exec
DELETE FROM releases WHERE project_id = ? AND kind = 'runbook';

-- name: ManageGitRunbook :exec
UPDATE runbooks SET git_managed = 1, description = ?
WHERE id = ? AND project_id = ? AND deleted_at IS NULL;

-- name: SetRunbookVersionSource :exec
UPDATE runbook_versions SET repository_url = ?, commit_sha = ? WHERE id = ?;

-- name: SetGitRunbookSchedule :exec
UPDATE runbook_schedules
SET git_name = ?, git_enabled = ?, git_paused = ?, git_removed = ?,
    enabled = ?, environment_id = ?, version_id = ?, cron = ?, next_run_at = ?,
    last_error = ''
WHERE id = ? AND runbook_id = ?;

-- name: FindRunbookVersion :one
SELECT * FROM runbook_versions WHERE runbook_id = ? AND version = ?;

-- name: RunbookNameReserved :one
SELECT COUNT(*) FROM runbooks WHERE project_id = ? AND name = ?;
