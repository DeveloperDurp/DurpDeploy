-- name: CreateReleaseRollout :one
INSERT INTO release_rollouts (
    project_id, release_id, lifecycle_id, lifecycle_name_snapshot,
    operation, initiated_by_user_id, initiated_by_email,
    actor_user_id, invoking_token_id, state, note, manual_promotion,
    argo_artifact_key, argo_artifact_sha256, started_at, created_at, updated_at
)
VALUES (
    sqlc.arg(project_id), sqlc.arg(release_id), sqlc.narg(lifecycle_id), sqlc.arg(lifecycle_name_snapshot),
    sqlc.arg(operation), sqlc.narg(initiated_by_user_id), sqlc.arg(initiated_by_email),
    sqlc.narg(actor_user_id), sqlc.narg(invoking_token_id), sqlc.arg(state), sqlc.arg(note), sqlc.arg(manual_promotion),
    sqlc.arg(argo_artifact_key), sqlc.arg(argo_artifact_sha256), sqlc.narg(started_at), unixepoch(), unixepoch()
)
RETURNING *;

-- name: CreateReleaseRolloutStage :one
INSERT INTO release_rollout_stages (
    rollout_id, position, environment_id, environment_name_snapshot,
    requires_approval, argo_source_mode, frozen_inputs_digest, state,
    deployment_id, skipped_prior_deployment_id, activated_at, finished_at
)
VALUES (
    sqlc.arg(rollout_id), sqlc.arg(position), sqlc.narg(environment_id), sqlc.arg(environment_name_snapshot),
    sqlc.arg(requires_approval), sqlc.arg(argo_source_mode), sqlc.arg(frozen_inputs_digest), sqlc.arg(state),
    sqlc.narg(deployment_id), sqlc.narg(skipped_prior_deployment_id), sqlc.narg(activated_at), sqlc.narg(finished_at)
)
RETURNING *;

-- name: GetReleaseRollout :one
SELECT * FROM release_rollouts WHERE id = ?;

-- name: GetActiveReleasePromotion :one
SELECT r.id AS rollout_id, r.revision,
       COALESCE(s.environment_id, 0) AS environment_id,
       COALESCE(s.environment_name_snapshot, '') AS environment_name
FROM release_rollouts r
LEFT JOIN release_rollout_stages s ON s.rollout_id = r.id AND s.state = 'waiting'
    AND r.state = 'paused' AND r.manual_promotion = 1 AND r.cancel_requested = 0
WHERE r.release_id = ? AND r.state IN ('running', 'awaiting_approval', 'paused')
ORDER BY r.id DESC, s.position ASC LIMIT 1;

-- name: ListProjectPromotionReleases :many
SELECT rel.id, rel.version FROM releases rel
WHERE rel.project_id = ? AND rel.kind = 'deployment'
ORDER BY rel.created_at DESC, rel.id DESC;

-- name: GetReleaseRolloutForProject :one
SELECT sqlc.embed(r), p.name AS project_name, rel.version AS release_version,
       COALESCE(u.email, r.initiated_by_email) AS actor_email
FROM release_rollouts r
JOIN projects p ON p.id = r.project_id
JOIN releases rel ON rel.id = r.release_id
LEFT JOIN users u ON u.id = r.actor_user_id
WHERE r.id = ? AND r.project_id = ?;

-- name: LockReleaseRollout :one
UPDATE release_rollouts SET updated_at = updated_at WHERE id = ? RETURNING *; -- NOSONAR: intentional write lock

-- name: ListReleaseRolloutsByProject :many
SELECT r.id, r.release_id, r.lifecycle_name_snapshot, r.state, r.manual_promotion,
       r.created_at, rel.version AS release_version,
       COALESCE(s.environment_name_snapshot, '') AS current_environment
FROM release_rollouts r
JOIN releases rel ON rel.id = r.release_id
LEFT JOIN release_rollout_stages s ON s.rollout_id = r.id AND s.position = (
    SELECT MIN(st.position) FROM release_rollout_stages st
    WHERE r.state <> 'succeeded' AND st.rollout_id = r.id
      AND st.state NOT IN ('succeeded', 'skipped')
)
WHERE r.project_id = sqlc.arg(project_id)
ORDER BY r.created_at DESC, r.id DESC
LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: ListRolloutHeaders :many
SELECT sqlc.embed(r), p.name AS project_name, rel.version AS release_version,
       COALESCE(u.email, r.initiated_by_email) AS actor_email
FROM release_rollouts r
JOIN projects p ON p.id = r.project_id
JOIN releases rel ON rel.id = r.release_id
LEFT JOIN users u ON u.id = r.actor_user_id
WHERE r.project_id = sqlc.arg(project_id)
  AND (CAST(sqlc.arg(scoped) AS INTEGER) = 0 OR r.invoking_token_id = sqlc.narg(invoking_token_id))
ORDER BY r.created_at DESC, r.id DESC
LIMIT sqlc.arg(page_limit) OFFSET sqlc.arg(page_offset);

-- name: GetDeploymentRolloutID :one
SELECT r.id FROM release_rollout_stages s
JOIN release_rollouts r ON r.id = s.rollout_id
WHERE s.deployment_id = ? AND r.project_id = ?;

-- name: LatestActiveProjectRollout :one
SELECT r.id, r.state, rel.version FROM release_rollouts r
JOIN releases rel ON rel.id = r.release_id
WHERE r.project_id = ? AND r.state IN ('running', 'awaiting_approval', 'paused')
ORDER BY r.id DESC LIMIT 1;

-- name: CountReleaseRolloutsByProject :one
SELECT COUNT(*) FROM release_rollouts
WHERE project_id = sqlc.arg(project_id)
  AND (CAST(sqlc.arg(scoped) AS INTEGER) = 0 OR invoking_token_id = sqlc.narg(invoking_token_id));

-- name: ListReadyReleaseRollouts :many
-- A pending cancellation always needs a retry. Otherwise skip only stages
-- whose deployment and approval states already agree. Recheck under lock.
SELECT r.id, r.cancel_requested FROM release_rollouts r
WHERE r.state IN ('running', 'awaiting_approval', 'paused')
  AND (r.cancel_requested = 1 OR (r.state <> 'paused' AND NOT EXISTS (
      SELECT 1 FROM release_rollout_stages s
      JOIN deployments d ON d.id = s.deployment_id
      WHERE s.rollout_id = r.id AND (
          (r.state = 'running' AND s.state = 'active'
           AND d.status IN ('queued', 'pending', 'running', 'publishing_artifact', 'awaiting_artifact_approval'))
          OR (r.state = 'awaiting_approval' AND s.state = 'awaiting_approval' AND d.status = 'pending_approval')
      )
  )))
ORDER BY r.id ASC;

-- name: ListRolloutStageDetails :many
SELECT sqlc.embed(s),
       CASE WHEN d.status = 'cleanup_unconfirmed'
         OR EXISTS (SELECT 1 FROM argocd_sync_requests a WHERE a.deployment_id = d.id)
         OR EXISTS (SELECT 1 FROM remote_deployment_claims c WHERE c.deployment_id = d.id)
         OR EXISTS (SELECT 1 FROM remote_step_runs step WHERE step.deployment_id = d.id)
       THEN 1 ELSE 0 END AS needs_cleanup_check,
       COALESCE(d.status, CASE WHEN s.state = 'skipped' THEN 'succeeded' ELSE '' END) AS deployment_status
FROM release_rollout_stages s
LEFT JOIN deployments d ON d.id = s.deployment_id
WHERE s.rollout_id IN (sqlc.slice('rollout_ids'))
ORDER BY s.rollout_id ASC, s.position ASC;

-- name: ListRolloutOwners :many
SELECT id, project_id, invoking_token_id FROM release_rollouts
WHERE id IN (sqlc.slice('rollout_ids'));

-- name: ListReleaseRolloutStages :many
SELECT * FROM release_rollout_stages
WHERE rollout_id = ?
ORDER BY position ASC;

-- name: UpdateReleaseRolloutStageState :execrows
UPDATE release_rollout_stages
SET state = sqlc.arg(state),
    deployment_id = COALESCE(sqlc.narg(deployment_id), deployment_id),
    activated_at = COALESCE(sqlc.narg(activated_at), activated_at),
    finished_at = COALESCE(sqlc.narg(finished_at), finished_at)
WHERE id = sqlc.arg(id);

-- name: ResetReleaseRolloutStage :execrows
UPDATE release_rollout_stages
SET state = 'waiting', deployment_id = sqlc.narg(deployment_id),
    skipped_prior_deployment_id = NULL, activated_at = NULL, finished_at = NULL
WHERE id = sqlc.arg(id) AND state IN ('skipped', 'succeeded', 'awaiting_approval');

-- name: UpdateReleaseRolloutStateCAS :one
UPDATE release_rollouts
SET state = sqlc.arg(state),
    pause_requested = sqlc.arg(pause_requested),
    cancel_requested = sqlc.arg(cancel_requested),
    pause_reason = sqlc.narg(pause_reason),
    failure_reason = sqlc.narg(failure_reason),
    actor_user_id = sqlc.narg(actor_user_id),
    invoking_token_id = sqlc.narg(invoking_token_id),
    started_at = COALESCE(started_at, sqlc.narg(started_at)),
    finished_at = COALESCE(finished_at, sqlc.narg(finished_at)),
    revision = revision + 1,
    updated_at = unixepoch()
WHERE id = sqlc.arg(id) AND revision = sqlc.arg(expected_revision)
RETURNING *;

-- name: ActivateWaitingRolloutDeployment :execrows
UPDATE deployments
SET status = sqlc.arg(status),
    invoking_token_id = sqlc.narg(invoking_token_id)
WHERE id = sqlc.arg(id) AND status = 'waiting_rollout';

-- name: CancelWaitingRolloutDeployment :execrows
UPDATE deployments
SET status = 'cancelled', finished_at = unixepoch()
WHERE id = sqlc.arg(id) AND status = 'waiting_rollout';

-- name: ListUnresolvedDeploymentCleanup :many
SELECT d.id FROM deployments d
WHERE d.id IN (sqlc.slice('deployment_ids')) AND (
    EXISTS (SELECT 1 FROM argocd_sync_requests a WHERE a.deployment_id = d.id
        AND a.state IN ('submitting', 'observing', 'uncertain'))
    OR (d.status = 'cleanup_unconfirmed' AND (d.container_namespace IS NOT NULL OR (
        d.cleanup_confirmed_at IS NULL AND d.cleanup_overridden_at IS NULL
        AND NOT EXISTS (SELECT 1 FROM remote_step_runs s
            WHERE s.deployment_id = d.id AND s.state = 'cleanup_unconfirmed')
        AND NOT EXISTS (SELECT 1 FROM remote_deployment_claims c
            WHERE c.deployment_id = d.id AND c.state = 'cleanup_unconfirmed')
    )))
    OR EXISTS (SELECT 1 FROM remote_deployment_claims c
        WHERE c.deployment_id = d.id AND (c.state IN ('claimed', 'started', 'cancel_requested')
            OR (c.state IN ('lost', 'cancel_unconfirmed') AND c.cleanup_overridden_at IS NULL)
            OR (c.state = 'cleanup_unconfirmed' AND c.cleanup_confirmed_at IS NULL AND c.cleanup_overridden_at IS NULL)))
    OR EXISTS (SELECT 1 FROM remote_step_runs s
        WHERE s.deployment_id = d.id AND (s.state IN ('claimed', 'started', 'cancel_requested')
            OR (s.state IN ('lost', 'cancel_unconfirmed') AND s.cleanup_overridden_at IS NULL)
            OR (s.state = 'cleanup_unconfirmed' AND s.cleanup_confirmed_at IS NULL AND s.cleanup_overridden_at IS NULL)))
);

-- name: ListSuccessfulDeploymentsForReleaseEnv :many
SELECT d.id, d.environment_name_snapshot FROM deployments d
WHERE d.release_id = ? AND d.environment_id = ?
  AND d.kind = 'deployment'
  AND d.status = 'succeeded'
  AND d.operation = 'script'
  AND COALESCE(d.ansible_check_mode, 0) = 0
  AND NOT EXISTS (
      SELECT 1 FROM deployment_steps s
      WHERE s.deployment_id = d.id AND s.included = 0
  )
  AND NOT EXISTS (
      SELECT 1 FROM deployment_steps s
      WHERE d.ansible_check_mode IS NULL AND s.deployment_id = d.id
        AND s.included = 1 AND s.kind = 'ansible' AND s.ansible_json LIKE '%"check":true%'
  )
  AND NOT EXISTS (
      SELECT 1 FROM deployment_step_retries sr WHERE sr.child_deployment_id = d.id
  )
ORDER BY d.created_at DESC, d.id DESC;

-- name: ListSuccessfulArgoDeploymentsForReleaseEnv :many
SELECT d.id, d.environment_name_snapshot,
       COALESCE(b.settings_key, '') AS settings_key,
       COALESCE(b.render_inputs_digest, '') AS render_inputs_digest
FROM deployments d
JOIN argocd_sync_requests s ON s.deployment_id = d.id
LEFT JOIN argocd_package_operations op ON op.deployment_id = d.id
LEFT JOIN argocd_package_bundles b ON b.id = op.bundle_id
WHERE d.release_id = sqlc.arg(release_id)
  AND d.environment_id = sqlc.arg(environment_id)
  AND d.kind = 'deployment'
  AND d.operation = 'argocd_sync'
  AND d.status = 'succeeded'
  AND s.state = 'finished'
  AND (
      (CAST(sqlc.arg(require_package) AS INTEGER) = 0 AND op.deployment_id IS NULL)
      OR (CAST(sqlc.arg(require_package) AS INTEGER) = 1
          AND b.artifact_key = CAST(sqlc.arg(artifact_key) AS TEXT)
          AND b.artifact_sha256 = CAST(sqlc.arg(artifact_sha256) AS TEXT))
  )
ORDER BY d.created_at DESC, d.id DESC;

-- name: HasSuccessfulArgoPackageDeployment :one
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM deployments d
    JOIN argocd_sync_requests s ON s.deployment_id = d.id
    JOIN argocd_package_operations op ON op.deployment_id = d.id
    JOIN argocd_package_bundles b ON b.id = op.bundle_id
    WHERE d.id = sqlc.arg(deployment_id)
      AND d.status = 'succeeded'
      AND s.state = 'finished'
      AND b.artifact_key = CAST(sqlc.arg(artifact_key) AS TEXT)
      AND b.artifact_sha256 = CAST(sqlc.arg(artifact_sha256) AS TEXT)
) THEN 1 ELSE 0 END;

-- name: GetRolloutCancellationTarget :one
SELECT d.* FROM release_rollouts r
JOIN release_rollout_stages s ON s.rollout_id = r.id
JOIN deployments d ON d.id = s.deployment_id
WHERE r.id = ? AND r.cancel_requested = 1
  AND r.state IN ('running', 'awaiting_approval', 'paused')
  AND s.state IN ('active', 'awaiting_approval');

-- name: HasActiveRolloutForRelease :one
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM release_rollouts
    WHERE release_id = ? AND state IN ('running', 'awaiting_approval', 'paused')
) THEN 1 ELSE 0 END;

-- name: HasActiveRolloutForProject :one
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM release_rollouts
    WHERE project_id = ? AND state IN ('running', 'awaiting_approval', 'paused')
) THEN 1 ELSE 0 END;

-- name: HasActiveRolloutForEnvironment :one
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM release_rollout_stages s
    JOIN release_rollouts r ON r.id = s.rollout_id
    WHERE s.environment_id = ? AND r.state IN ('running', 'awaiting_approval', 'paused')
) THEN 1 ELSE 0 END;

-- name: HasActiveRolloutForLifecycle :one
SELECT CASE WHEN EXISTS (
    SELECT 1 FROM release_rollouts r
    WHERE r.lifecycle_id = sqlc.arg(lifecycle_id)
      AND (
          r.state IN ('running', 'awaiting_approval', 'paused')
          OR EXISTS (
              SELECT 1 FROM release_rollout_stages st
              JOIN deployments d ON (d.id = st.deployment_id OR d.id = st.skipped_prior_deployment_id)
              WHERE st.rollout_id = r.id
                AND (
                    EXISTS (
                        SELECT 1 FROM argocd_sync_requests a
                        WHERE a.deployment_id = d.id
                          AND a.state IN ('submitting', 'observing', 'uncertain')
                    )
                    OR (d.status = 'cleanup_unconfirmed'
                        AND (d.container_namespace IS NOT NULL OR (
                            d.cleanup_confirmed_at IS NULL
                            AND d.cleanup_overridden_at IS NULL
                            AND NOT EXISTS (
                                SELECT 1 FROM remote_step_runs sr
                                WHERE sr.deployment_id = d.id AND sr.state = 'cleanup_unconfirmed'
                            )
                            AND NOT EXISTS (
                                SELECT 1 FROM remote_deployment_claims c
                                WHERE c.deployment_id = d.id AND c.state = 'cleanup_unconfirmed'
                            )
                        )))
                    OR EXISTS (
                        SELECT 1 FROM remote_deployment_claims c
                        WHERE c.deployment_id = d.id
                          AND (c.state IN ('claimed', 'started', 'cancel_requested')
                            OR (c.state IN ('lost', 'cancel_unconfirmed') AND c.cleanup_overridden_at IS NULL)
                            OR (c.state = 'cleanup_unconfirmed' AND c.cleanup_confirmed_at IS NULL AND c.cleanup_overridden_at IS NULL))
                    )
                    OR EXISTS (
                        SELECT 1 FROM remote_step_runs sr
                        WHERE sr.deployment_id = d.id
                          AND (sr.state IN ('claimed', 'started', 'cancel_requested')
                            OR (sr.state IN ('lost', 'cancel_unconfirmed') AND sr.cleanup_overridden_at IS NULL)
                            OR (sr.state = 'cleanup_unconfirmed' AND sr.cleanup_confirmed_at IS NULL AND sr.cleanup_overridden_at IS NULL))
                    )
                )
          )
      )
) THEN 1 ELSE 0 END;

-- name: ClearRolloutDeploymentReference :exec
UPDATE release_rollout_stages
SET deployment_id = CASE WHEN deployment_id = sqlc.arg(deployment_id) THEN NULL ELSE deployment_id END,
    skipped_prior_deployment_id = CASE WHEN skipped_prior_deployment_id = sqlc.arg(deployment_id) THEN NULL ELSE skipped_prior_deployment_id END
WHERE deployment_id = sqlc.arg(deployment_id) OR skipped_prior_deployment_id = sqlc.arg(deployment_id);

-- name: ClearRolloutStageEnvironmentReference :exec
UPDATE release_rollout_stages
SET environment_id = NULL
WHERE environment_id = ?;

-- name: ClearRolloutLifecycleReference :exec
UPDATE release_rollouts
SET lifecycle_id = NULL
WHERE lifecycle_id = ?;

-- name: DeleteRolloutsByRelease :exec
DELETE FROM release_rollouts WHERE release_id = ?;

-- name: DeleteRolloutsByProject :exec
DELETE FROM release_rollouts WHERE project_id = ?;
