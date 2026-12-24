-- name: ListProjectPanelDeployments :many
WITH runs AS (
    SELECT d.id, d.status, d.environment_id, r.project_id, r.version,
           CASE WHEN d.activated_seq > 0 THEN d.activated_seq ELSE d.id END AS admission_order,
           CAST(CASE WHEN d.ansible_check_mode = 1 OR (d.ansible_check_mode IS NULL AND EXISTS (
               SELECT 1 FROM deployment_steps s WHERE s.deployment_id = d.id
                 AND s.included = 1 AND s.kind = 'ansible' AND s.ansible_json LIKE '%"check":true%'
           )) THEN 1 ELSE 0 END AS INTEGER) AS is_check,
           CAST(CASE WHEN EXISTS (
               SELECT 1 FROM deployment_step_retries sr
               WHERE sr.child_deployment_id = d.id
           ) THEN 1 ELSE 0 END AS INTEGER) AS is_step_retry
    FROM deployments d JOIN releases r ON r.id = d.release_id
    WHERE r.project_id IN (sqlc.slice('project_ids'))
      AND d.environment_id IN (sqlc.slice('environment_ids'))
      AND d.kind = 'deployment'
      AND d.status != 'waiting_rollout'
), ranked AS (
    SELECT runs.*,
           ROW_NUMBER() OVER (
               PARTITION BY project_id, environment_id
               ORDER BY admission_order DESC, id DESC
           ) AS recent_rank,
           ROW_NUMBER() OVER (
               PARTITION BY project_id, environment_id, status, is_check, is_step_retry
               ORDER BY admission_order DESC, id DESC
           ) AS status_rank
    FROM runs
)
SELECT sqlc.embed(d), ranked.project_id, ranked.version, ranked.is_check, ranked.is_step_retry
FROM ranked JOIN deployments d ON d.id = ranked.id
WHERE ranked.recent_rank <= 5
   OR (ranked.status = 'succeeded' AND ranked.is_check = 0 AND ranked.is_step_retry = 0 AND ranked.status_rank = 1)
ORDER BY ranked.project_id ASC, d.environment_id ASC, ranked.recent_rank ASC;
