-- name: CreateSession :one
INSERT INTO sessions (
    id, user_id, csrf_token, expires_at, ip_address, user_agent, reauthenticated_at
) VALUES (?, ?, ?, ?, ?, ?, unixepoch()) RETURNING *;

-- name: GetSession :one
SELECT s.id, s.user_id, s.csrf_token, s.created_at, s.expires_at, s.ip_address, s.user_agent, s.reauthenticated_at, u.email, u.name, u.role, u.theme, u.ui_density FROM sessions s JOIN users u ON s.user_id = u.id WHERE s.id = ? AND s.expires_at > ?;

-- name: LockSessionForUser :execrows
UPDATE sessions SET expires_at = expires_at WHERE id = ? AND user_id = ?; -- NOSONAR: intentional write lock

-- name: DeleteSession :exec
DELETE FROM sessions WHERE id = ?;

-- name: DeleteExpiredSessions :exec
DELETE FROM sessions WHERE expires_at < ?;

-- name: TouchSession :exec
UPDATE sessions SET expires_at = ? WHERE id = ?;

-- name: MarkSessionReauthenticated :exec
UPDATE sessions SET reauthenticated_at = ? WHERE id = ?;
