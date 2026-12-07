-- name: BeginContainerCreate :exec
INSERT INTO container_create_intents (deployment_id, namespace, object_kind, object_name)
VALUES (?, ?, ?, ?);

-- name: SettleContainerCreate :execrows
DELETE FROM container_create_intents
WHERE deployment_id = ? AND namespace = ? AND object_kind = ? AND object_name = ?;

-- name: ListContainerCreateIntents :many
SELECT * FROM container_create_intents WHERE namespace = ?;

-- name: RecordContainerStageClaim :exec
INSERT INTO container_stage_claims (deployment_id, namespace, volume_name)
VALUES (?, ?, ?);

-- name: ListContainerStageClaims :many
SELECT * FROM container_stage_claims WHERE namespace = ?;

-- name: ReleaseContainerStageClaims :execrows
DELETE FROM container_stage_claims
WHERE container_stage_claims.deployment_id = ? AND container_stage_claims.namespace = ?
AND NOT EXISTS (SELECT 1 FROM container_create_intents i
    WHERE i.deployment_id = container_stage_claims.deployment_id);
