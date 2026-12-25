-- name: CreateAccessGroup :one
INSERT INTO access_groups (name, name_key, description)
VALUES (?, ?, ?)
RETURNING *;

-- name: GetAccessGroup :one
SELECT * FROM access_groups WHERE id = ?;

-- name: UpdateAccessGroup :one
UPDATE access_groups
SET name = ?, name_key = ?, description = ?
WHERE id = ?
RETURNING *;

-- name: DeleteAccessGroup :execrows
DELETE FROM access_groups WHERE id = ?;

-- name: ListAccessGroups :many
SELECT
    ag.id,
    ag.name,
    ag.name_key,
    ag.description,
    ag.created_at,
    (SELECT COUNT(DISTINCT agm.user_id)
     FROM access_group_members agm
     WHERE agm.access_group_id = ag.id) AS member_count,
    (SELECT COUNT(*)
     FROM project_access_groups pag
     WHERE pag.access_group_id = ag.id) AS project_count,
    (SELECT COUNT(*)
     FROM oidc_access_group_mappings m
     WHERE m.access_group_id = ag.id) AS mapping_count
FROM access_groups ag
ORDER BY LOWER(ag.name) ASC, ag.id ASC;

-- name: ListAccessGroupsPaginated :many
SELECT
    ag.id,
    ag.name,
    ag.name_key,
    ag.description,
    ag.created_at,
    (SELECT COUNT(DISTINCT agm.user_id)
     FROM access_group_members agm
     WHERE agm.access_group_id = ag.id) AS member_count,
    (SELECT COUNT(*)
     FROM project_access_groups pag
     WHERE pag.access_group_id = ag.id) AS project_count,
    (SELECT COUNT(*)
     FROM oidc_access_group_mappings m
     WHERE m.access_group_id = ag.id) AS mapping_count
FROM access_groups ag
ORDER BY LOWER(ag.name) ASC, ag.id ASC
LIMIT ? OFFSET ?;

-- name: CountAccessGroups :one
SELECT COUNT(*) FROM access_groups;

-- name: ListAccessGroupOptions :many
SELECT id, name, description
FROM access_groups
ORDER BY LOWER(name) ASC, id ASC;

-- name: AddAccessGroupLocalMember :one
INSERT INTO access_group_members (access_group_id, user_id, source_kind, oidc_mapping_id)
VALUES (?, ?, 'local', NULL)
RETURNING *;

-- name: AddAccessGroupOIDCMember :one
INSERT INTO access_group_members (access_group_id, user_id, source_kind, oidc_mapping_id)
VALUES (?, ?, 'oidc', ?)
RETURNING *;

-- name: RemoveAccessGroupLocalMember :execrows
DELETE FROM access_group_members
WHERE access_group_id = ? AND user_id = ? AND source_kind = 'local';

-- name: DeleteAccessGroupMembersByGroup :exec
DELETE FROM access_group_members WHERE access_group_id = ?;

-- name: DeleteAccessGroupMembersByMapping :execrows
DELETE FROM access_group_members
WHERE oidc_mapping_id = ? AND source_kind = 'oidc';

-- name: DeleteAccessGroupOIDCMemberByID :execrows
DELETE FROM access_group_members
WHERE id = ? AND source_kind = 'oidc';

-- name: ListAccessGroupMembers :many
SELECT
    agm.id,
    agm.access_group_id,
    agm.user_id,
    agm.source_kind,
    agm.oidc_mapping_id,
    agm.created_at,
    u.name AS user_name,
    u.email AS user_email,
    u.role AS user_global_role,
    m.issuer AS oidc_issuer,
    m.provider_group AS oidc_provider_group,
    m.enabled AS oidc_mapping_enabled
FROM access_group_members agm
JOIN users u ON u.id = agm.user_id
LEFT JOIN oidc_access_group_mappings m ON m.id = agm.oidc_mapping_id
WHERE agm.access_group_id = ?
ORDER BY u.name ASC, u.email ASC, agm.source_kind ASC, agm.id ASC;

-- name: ListAccessGroupMembersPaginated :many
SELECT
    agm.id,
    agm.access_group_id,
    agm.user_id,
    agm.source_kind,
    agm.oidc_mapping_id,
    agm.created_at,
    u.name AS user_name,
    u.email AS user_email,
    u.role AS user_global_role,
    m.issuer AS oidc_issuer,
    m.provider_group AS oidc_provider_group,
    m.enabled AS oidc_mapping_enabled
FROM access_group_members agm
JOIN users u ON u.id = agm.user_id
LEFT JOIN oidc_access_group_mappings m ON m.id = agm.oidc_mapping_id
WHERE agm.access_group_id = ?
ORDER BY u.name ASC, u.email ASC, agm.source_kind ASC, agm.id ASC
LIMIT ? OFFSET ?;

-- name: CountAccessGroupMembers :one
SELECT COUNT(*) FROM access_group_members WHERE access_group_id = ?;

-- name: ListUserOIDCAccessGroupMembersByIssuer :many
SELECT
    agm.id,
    agm.access_group_id,
    agm.user_id,
    agm.oidc_mapping_id,
    m.issuer,
    m.provider_group,
    m.enabled
FROM access_group_members agm
JOIN oidc_access_group_mappings m ON m.id = agm.oidc_mapping_id
WHERE agm.user_id = ? AND agm.source_kind = 'oidc' AND m.issuer = ?
ORDER BY agm.id ASC;

-- name: CreateOIDCAccessGroupMapping :one
INSERT INTO oidc_access_group_mappings (access_group_id, issuer, provider_group, enabled)
VALUES (?, ?, ?, ?)
RETURNING *;

-- name: GetOIDCAccessGroupMapping :one
SELECT * FROM oidc_access_group_mappings
WHERE access_group_id = ? AND id = ?;

-- name: UpdateOIDCAccessGroupMapping :one
UPDATE oidc_access_group_mappings
SET issuer = ?, provider_group = ?, enabled = ?
WHERE access_group_id = ? AND id = ?
RETURNING *;

-- name: DeleteOIDCAccessGroupMapping :execrows
DELETE FROM oidc_access_group_mappings
WHERE access_group_id = ? AND id = ?;

-- name: DeleteOIDCAccessGroupMappingsByGroup :exec
DELETE FROM oidc_access_group_mappings WHERE access_group_id = ?;

-- name: ListOIDCAccessGroupMappings :many
SELECT * FROM oidc_access_group_mappings
WHERE access_group_id = ?
ORDER BY issuer ASC, provider_group ASC, id ASC;

-- name: ListEnabledOIDCAccessGroupMappingsByIssuer :many
SELECT * FROM oidc_access_group_mappings
WHERE issuer = ? AND enabled = 1
ORDER BY access_group_id ASC, id ASC;

-- name: AssignProjectAccessGroup :one
INSERT INTO project_access_groups (project_id, access_group_id, role)
VALUES (?, ?, ?)
RETURNING *;

-- name: GetProjectAccessGroup :one
SELECT * FROM project_access_groups
WHERE project_id = ? AND access_group_id = ?;

-- name: UpdateProjectAccessGroupRole :one
UPDATE project_access_groups
SET role = ?
WHERE project_id = ? AND access_group_id = ?
RETURNING *;

-- name: RemoveProjectAccessGroup :execrows
DELETE FROM project_access_groups
WHERE project_id = ? AND access_group_id = ?;

-- name: ListProjectAccessGroups :many
SELECT
    pag.project_id,
    pag.access_group_id,
    pag.role,
    pag.created_at,
    ag.name AS group_name,
    ag.description AS group_description,
    (SELECT COUNT(DISTINCT agm.user_id)
     FROM access_group_members agm
     WHERE agm.access_group_id = ag.id) AS member_count
FROM project_access_groups pag
JOIN access_groups ag ON ag.id = pag.access_group_id
WHERE pag.project_id = ?
ORDER BY LOWER(ag.name) ASC, pag.access_group_id ASC;

-- name: ListProjectsForAccessGroup :many
SELECT
    pag.project_id,
    pag.access_group_id,
    pag.role,
    pag.created_at,
    p.name AS project_name
FROM project_access_groups pag
JOIN projects p ON p.id = pag.project_id
WHERE pag.access_group_id = ?
ORDER BY LOWER(p.name) ASC, pag.project_id ASC;

-- name: IsEffectiveProjectMember :one
SELECT CASE WHEN EXISTS(
    SELECT 1 FROM effective_project_members
    WHERE project_id = ? AND user_id = ?
) THEN 1 ELSE 0 END;

-- name: GetEffectiveProjectMember :one
SELECT project_id, user_id, role
FROM effective_project_members
WHERE project_id = ? AND user_id = ?;

-- name: ListEffectiveProjectMembers :many
SELECT
    epm.project_id,
    epm.user_id,
    epm.role,
    u.name AS user_name,
    u.email AS user_email,
    u.role AS user_global_role
FROM effective_project_members epm
JOIN users u ON u.id = epm.user_id
WHERE epm.project_id = ?
ORDER BY u.name ASC, u.email ASC, epm.user_id ASC;

-- name: ListProjectDirectGrantSources :many
SELECT pm.user_id, pm.role
FROM project_members pm
WHERE pm.project_id = ?
ORDER BY pm.user_id ASC;

-- name: ListProjectGroupGrantSources :many
SELECT
    agm.user_id,
    pag.access_group_id,
    ag.name AS group_name,
    pag.role,
    agm.source_kind,
    agm.oidc_mapping_id,
    m.issuer AS oidc_issuer,
    m.provider_group AS oidc_provider_group
FROM project_access_groups pag
JOIN access_groups ag ON ag.id = pag.access_group_id
JOIN access_group_members agm ON agm.access_group_id = pag.access_group_id
LEFT JOIN oidc_access_group_mappings m ON m.id = agm.oidc_mapping_id
WHERE pag.project_id = ?
  AND (agm.source_kind = 'local' OR (agm.source_kind = 'oidc' AND m.enabled = 1))
ORDER BY agm.user_id ASC, LOWER(ag.name) ASC, agm.source_kind ASC, agm.id ASC;
