-- name: GetArgoInstance :one
SELECT * FROM argocd_instances WHERE id = ?;

-- name: ListArgoInstances :many
SELECT * FROM argocd_instances ORDER BY name, id;

-- name: CreateArgoInstance :exec
INSERT INTO argocd_instances (id, name, endpoint, ca, certificate_pin)
VALUES (?, ?, ?, ?, ?);

-- name: RenameArgoInstance :execrows
UPDATE argocd_instances SET name = ? WHERE id = ?;

-- name: DeleteArgoInstance :execrows
DELETE FROM argocd_instances WHERE id = ?;

-- name: GetArgoInstanceCredential :one
SELECT * FROM argocd_instance_credentials WHERE id = ?;

-- name: ListArgoInstanceCredentials :many
SELECT * FROM argocd_instance_credentials WHERE instance_id = ? ORDER BY name, id;

-- name: CreateArgoInstanceCredential :exec
INSERT INTO argocd_instance_credentials (id, instance_id, name, token_ciphertext)
VALUES (?, ?, ?, ?);

-- name: UpdateArgoInstanceCredentialToken :execrows
UPDATE argocd_instance_credentials SET token_ciphertext = ? WHERE instance_id = ? AND id = ?;

-- name: LockArgoInstanceGrantCredential :execrows
UPDATE argocd_instance_credentials SET name = name -- NOSONAR: intentional write lock
WHERE id = ? AND instance_id = ? AND token_ciphertext = ?;

-- name: DeleteArgoInstanceCredentials :exec
DELETE FROM argocd_instance_credentials WHERE instance_id = ?;

-- name: CountArgoInstanceBindings :one
SELECT COUNT(*)
FROM argocd_instance_bindings b
JOIN argocd_connections a ON a.project_id = b.project_id AND a.environment_id = b.environment_id
JOIN argocd_instance_grants g ON g.id = b.grant_id
JOIN argocd_instance_credentials c ON c.id = g.credential_id
WHERE c.instance_id = ?;

-- name: DeleteOrphanArgoInstanceBindings :exec
DELETE FROM argocd_instance_bindings
WHERE grant_id IN (
    SELECT g.id FROM argocd_instance_grants g
    JOIN argocd_instance_credentials c ON c.id = g.credential_id
    WHERE c.instance_id = ?
)
AND NOT EXISTS (
    SELECT 1 FROM argocd_connections a
    WHERE a.project_id = argocd_instance_bindings.project_id
    AND a.environment_id = argocd_instance_bindings.environment_id
);

-- name: DeleteArgoInstanceGrants :exec
DELETE FROM argocd_instance_grants
WHERE credential_id IN (SELECT id FROM argocd_instance_credentials WHERE instance_id = ?);

-- name: CountArgoEnvironmentConnections :one
SELECT COUNT(*) FROM argocd_connections WHERE environment_id = ?;

-- name: DeleteArgoEnvironmentBindings :exec
DELETE FROM argocd_instance_bindings WHERE environment_id = ?;

-- name: DeleteArgoEnvironmentGrants :exec
DELETE FROM argocd_instance_grants WHERE environment_id = ?;

-- name: ListArgoInstanceCredentialRotationKeys :many
SELECT id FROM argocd_instance_credentials ORDER BY id;

-- name: GetArgoInstanceGrant :one
SELECT g.*, i.id AS instance_id, i.name AS instance_name, c.name AS credential_name,
    p.name AS project_name, e.name AS environment_name
FROM argocd_instance_grants g
JOIN argocd_instance_credentials c ON c.id = g.credential_id
JOIN argocd_instances i ON i.id = c.instance_id
JOIN projects p ON p.id = g.project_id
JOIN environments e ON e.id = g.environment_id
WHERE g.id = ?;

-- name: ListArgoInstanceGrants :many
SELECT g.*, i.id AS instance_id, i.name AS instance_name, c.name AS credential_name,
    p.name AS project_name, e.name AS environment_name
FROM argocd_instance_grants g
JOIN argocd_instance_credentials c ON c.id = g.credential_id
JOIN argocd_instances i ON i.id = c.instance_id
JOIN projects p ON p.id = g.project_id
JOIN environments e ON e.id = g.environment_id
WHERE i.id = ?
ORDER BY p.name, e.name, g.id;

-- name: ListProjectArgoInstanceGrants :many
SELECT g.*, i.id AS instance_id, i.name AS instance_name, c.name AS credential_name,
    p.name AS project_name, e.name AS environment_name
FROM argocd_instance_grants g
JOIN argocd_instance_credentials c ON c.id = g.credential_id
JOIN argocd_instances i ON i.id = c.instance_id
JOIN projects p ON p.id = g.project_id
JOIN environments e ON e.id = g.environment_id
WHERE g.project_id = ?
ORDER BY e.name, i.name, g.id;

-- name: CreateArgoInstanceGrant :exec
INSERT INTO argocd_instance_grants (id, project_id, environment_id, credential_id, identity_json)
VALUES (?, ?, ?, ?, ?);

-- name: DeleteArgoInstanceGrant :execrows
DELETE FROM argocd_instance_grants WHERE id = ?;

-- name: DeleteOrphanArgoGrantBinding :exec
DELETE FROM argocd_instance_bindings
WHERE grant_id = ? AND NOT EXISTS (
    SELECT 1 FROM argocd_connections a
    WHERE a.project_id = argocd_instance_bindings.project_id
    AND a.environment_id = argocd_instance_bindings.environment_id
);

-- name: GetArgoInstanceBinding :one
SELECT * FROM argocd_instance_bindings WHERE project_id = ? AND environment_id = ?;

-- name: CreateArgoInstanceBinding :exec
INSERT INTO argocd_instance_bindings (project_id, environment_id, grant_id) VALUES (?, ?, ?);

-- name: DeleteArgoInstanceBinding :execrows
DELETE FROM argocd_instance_bindings WHERE project_id = ? AND environment_id = ?;

-- name: ListUnboundArgoConnections :many
SELECT c.* FROM argocd_connections c
WHERE NOT EXISTS (
    SELECT 1 FROM argocd_instance_bindings b
    WHERE b.project_id = c.project_id AND b.environment_id = c.environment_id
)
ORDER BY c.project_id, c.environment_id;

-- name: ClaimArgoInstanceMigration :execrows
DELETE FROM argocd_instance_migration WHERE pending = 1;
