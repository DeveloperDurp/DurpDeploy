-- name: CountActiveStagingChunks :one
SELECT COUNT(*) FROM deployment_staging_chunks c
JOIN deployments d ON d.id = c.deployment_id WHERE d.status <> 'failed';

-- name: ListStagingChunkRotationKeys :many
SELECT deployment_id, step_index, producer, chunk_index FROM deployment_staging_chunks
ORDER BY deployment_id, step_index, producer, chunk_index;

-- name: UpdateStagingChunkCiphertext :exec
UPDATE deployment_staging_chunks SET ciphertext = sqlc.arg(ciphertext)
WHERE deployment_id = sqlc.arg(deployment_id) AND step_index = sqlc.arg(step_index)
  AND producer = sqlc.arg(producer) AND chunk_index = sqlc.arg(chunk_index);

-- name: ListTOTPRotationKeys :many
SELECT user_id FROM mfa_totp ORDER BY user_id ASC;

-- name: GetTOTPRotationValue :one
SELECT encrypted_seed FROM mfa_totp WHERE user_id = ?;

-- name: UpdateTOTPRotationValue :exec
UPDATE mfa_totp SET encrypted_seed = ? WHERE user_id = ?;

-- name: ListTOTPEnrollmentRotationKeys :many
SELECT token_hash FROM mfa_challenges WHERE purpose = 'totp_enroll' ORDER BY token_hash ASC;

-- name: GetTOTPEnrollmentRotationValue :one
SELECT ceremony_json FROM mfa_challenges WHERE token_hash = ?;

-- name: UpdateTOTPEnrollmentRotationValue :exec
UPDATE mfa_challenges SET ceremony_json = ? WHERE token_hash = ?;

-- name: ListAgentIdentityRotationKeys :many
SELECT id FROM agents ORDER BY id ASC;

-- name: GetAgentIdentityRotationValue :one
SELECT encrypted_identity FROM agents WHERE id = ?;

-- name: UpdateAgentIdentityRotationValue :exec
UPDATE agents SET encrypted_identity = ? WHERE id = ?;

-- name: ListPairingIdentityRotationKeys :many
SELECT agent_id FROM agent_pairings ORDER BY agent_id ASC;

-- name: GetPairingIdentityRotationValue :one
SELECT encrypted_identity FROM agent_pairings WHERE agent_id = ?;

-- name: UpdatePairingIdentityRotationValue :exec
UPDATE agent_pairings SET encrypted_identity = ? WHERE agent_id = ?;

-- name: ListRemoteClaimLogBufferRotationKeys :many
SELECT deployment_id FROM remote_deployment_claims ORDER BY deployment_id ASC;

-- name: GetRemoteClaimLogBufferRotationValue :one
SELECT log_buffer_ciphertext FROM remote_deployment_claims WHERE deployment_id = ?;

-- name: UpdateRemoteClaimLogBufferRotationValue :exec
UPDATE remote_deployment_claims SET log_buffer_ciphertext = ? WHERE deployment_id = ?;

-- name: ListRemoteStepLogBufferRotationKeys :many
SELECT deployment_id, step_index, agent_id FROM remote_step_runs
ORDER BY deployment_id ASC, step_index ASC, agent_id ASC;

-- name: GetRemoteStepLogBufferRotationValue :one
SELECT log_buffer_ciphertext FROM remote_step_runs
WHERE deployment_id = ? AND step_index = ? AND agent_id = ?;

-- name: UpdateRemoteStepLogBufferRotationValue :exec
UPDATE remote_step_runs SET log_buffer_ciphertext = ?
WHERE deployment_id = ? AND step_index = ? AND agent_id = ?;
