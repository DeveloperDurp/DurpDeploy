-- +goose Up
CREATE TABLE access_groups (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL CHECK (length(name) <= 100),
    name_key TEXT NOT NULL UNIQUE CHECK (length(name_key) <= 100),
    description TEXT NOT NULL DEFAULT '' CHECK (length(description) <= 500),
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE oidc_access_group_mappings (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    access_group_id INTEGER NOT NULL REFERENCES access_groups(id) ON DELETE CASCADE,
    issuer TEXT NOT NULL CHECK (length(issuer) > 0 AND length(issuer) <= 512),
    provider_group TEXT NOT NULL CHECK (length(provider_group) > 0 AND length(provider_group) <= 255),
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE (issuer, provider_group, access_group_id)
);

CREATE INDEX idx_oidc_access_group_mappings_group
    ON oidc_access_group_mappings(access_group_id);
CREATE INDEX idx_oidc_access_group_mappings_issuer
    ON oidc_access_group_mappings(issuer, enabled);

CREATE TABLE access_group_members (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    access_group_id INTEGER NOT NULL REFERENCES access_groups(id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source_kind TEXT NOT NULL CHECK (source_kind IN ('local', 'oidc')),
    oidc_mapping_id INTEGER REFERENCES oidc_access_group_mappings(id),
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    CHECK (
        (source_kind = 'local' AND oidc_mapping_id IS NULL)
        OR (source_kind = 'oidc' AND oidc_mapping_id IS NOT NULL)
    )
);

CREATE UNIQUE INDEX idx_access_group_members_local
    ON access_group_members(access_group_id, user_id)
    WHERE source_kind = 'local';
CREATE UNIQUE INDEX idx_access_group_members_oidc
    ON access_group_members(access_group_id, user_id, oidc_mapping_id)
    WHERE source_kind = 'oidc';
CREATE INDEX idx_access_group_members_user
    ON access_group_members(user_id);
CREATE INDEX idx_access_group_members_mapping
    ON access_group_members(oidc_mapping_id);

CREATE TABLE project_access_groups (
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    access_group_id INTEGER NOT NULL REFERENCES access_groups(id) ON DELETE CASCADE,
    role TEXT NOT NULL CHECK (role IN ('viewer', 'deployer', 'maintainer', 'admin')),
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    PRIMARY KEY (project_id, access_group_id)
);

CREATE INDEX idx_project_access_groups_group
    ON project_access_groups(access_group_id);

CREATE VIEW effective_project_members AS
SELECT
    grants.project_id,
    grants.user_id,
    CASE MAX(grants.role_rank)
        WHEN 4 THEN 'admin'
        WHEN 3 THEN 'maintainer'
        WHEN 2 THEN 'deployer'
        ELSE 'viewer'
    END AS role
FROM (
    SELECT
        pm.project_id,
        pm.user_id,
        CASE pm.role
            WHEN 'admin' THEN 4
            WHEN 'maintainer' THEN 3
            WHEN 'deployer' THEN 2
            ELSE 1
        END AS role_rank
    FROM project_members pm
    UNION ALL
    SELECT
        pag.project_id,
        agm.user_id,
        CASE pag.role
            WHEN 'admin' THEN 4
            WHEN 'maintainer' THEN 3
            WHEN 'deployer' THEN 2
            ELSE 1
        END AS role_rank
    FROM project_access_groups pag
    JOIN access_group_members agm ON agm.access_group_id = pag.access_group_id
    LEFT JOIN oidc_access_group_mappings m ON m.id = agm.oidc_mapping_id
    WHERE agm.source_kind = 'local'
        OR (agm.source_kind = 'oidc' AND m.enabled = 1)
) grants
GROUP BY grants.project_id, grants.user_id;

-- +goose Down
DROP VIEW effective_project_members;
DROP INDEX idx_project_access_groups_group;
DROP TABLE project_access_groups;
DROP INDEX idx_access_group_members_mapping;
DROP INDEX idx_access_group_members_user;
DROP INDEX idx_access_group_members_oidc;
DROP INDEX idx_access_group_members_local;
DROP TABLE access_group_members;
DROP INDEX idx_oidc_access_group_mappings_issuer;
DROP INDEX idx_oidc_access_group_mappings_group;
DROP TABLE oidc_access_group_mappings;
DROP TABLE access_groups;
