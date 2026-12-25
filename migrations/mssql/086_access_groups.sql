-- +goose Up
CREATE TABLE access_groups (
    id BIGINT IDENTITY(1,1) PRIMARY KEY,
    name NVARCHAR(100) NOT NULL CHECK (LEN(name) <= 100),
    name_key NVARCHAR(100) COLLATE Latin1_General_100_BIN2 NOT NULL UNIQUE CHECK (LEN(name_key) <= 100),
    description NVARCHAR(500) NOT NULL CONSTRAINT df_access_groups_description DEFAULT '' CHECK (LEN(description) <= 500),
    created_at BIGINT NOT NULL CONSTRAINT df_access_groups_created_at DEFAULT DATEDIFF_BIG(SECOND, '1970-01-01T00:00:00Z', SYSUTCDATETIME())
);

CREATE TABLE oidc_access_group_mappings (
    id BIGINT IDENTITY(1,1) PRIMARY KEY,
    access_group_id BIGINT NOT NULL CONSTRAINT FK_oidc_agm_group REFERENCES access_groups(id) ON DELETE CASCADE,
    issuer NVARCHAR(512) COLLATE Latin1_General_100_BIN2 NOT NULL CHECK (LEN(issuer) > 0 AND LEN(issuer) <= 512),
    provider_group NVARCHAR(255) COLLATE Latin1_General_100_BIN2 NOT NULL CHECK (LEN(provider_group) > 0 AND LEN(provider_group) <= 255),
    enabled BIGINT NOT NULL CONSTRAINT df_oidc_agm_enabled DEFAULT 1 CHECK (enabled IN (0, 1)),
    created_at BIGINT NOT NULL CONSTRAINT df_oidc_agm_created_at DEFAULT DATEDIFF_BIG(SECOND, '1970-01-01T00:00:00Z', SYSUTCDATETIME()),
    CONSTRAINT uq_oidc_agm_issuer_group_target UNIQUE (issuer, provider_group, access_group_id)
);

CREATE INDEX idx_oidc_access_group_mappings_group
    ON oidc_access_group_mappings(access_group_id);
CREATE INDEX idx_oidc_access_group_mappings_issuer
    ON oidc_access_group_mappings(issuer, enabled);

CREATE TABLE access_group_members (
    id BIGINT IDENTITY(1,1) PRIMARY KEY,
    access_group_id BIGINT NOT NULL CONSTRAINT FK_agm_group REFERENCES access_groups(id) ON DELETE CASCADE,
    user_id BIGINT NOT NULL CONSTRAINT FK_agm_user REFERENCES users(id) ON DELETE CASCADE,
    source_kind NVARCHAR(16) COLLATE Latin1_General_100_BIN2 NOT NULL CHECK (source_kind IN ('local', 'oidc')),
    oidc_mapping_id BIGINT NULL CONSTRAINT FK_agm_oidc_mapping REFERENCES oidc_access_group_mappings(id),
    created_at BIGINT NOT NULL CONSTRAINT df_agm_created_at DEFAULT DATEDIFF_BIG(SECOND, '1970-01-01T00:00:00Z', SYSUTCDATETIME()),
    CONSTRAINT ck_agm_source CHECK (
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
    project_id BIGINT NOT NULL CONSTRAINT FK_pag_project REFERENCES projects(id) ON DELETE CASCADE,
    access_group_id BIGINT NOT NULL CONSTRAINT FK_pag_group REFERENCES access_groups(id) ON DELETE CASCADE,
    role NVARCHAR(32) COLLATE Latin1_General_100_BIN2 NOT NULL CHECK (role IN ('viewer', 'deployer', 'maintainer', 'admin')),
    created_at BIGINT NOT NULL CONSTRAINT df_pag_created_at DEFAULT DATEDIFF_BIG(SECOND, '1970-01-01T00:00:00Z', SYSUTCDATETIME()),
    CONSTRAINT PK_project_access_groups PRIMARY KEY (project_id, access_group_id)
);

CREATE INDEX idx_project_access_groups_group
    ON project_access_groups(access_group_id);

-- +goose StatementBegin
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
-- +goose StatementEnd

-- +goose Down
DROP VIEW effective_project_members;
DROP INDEX idx_project_access_groups_group ON project_access_groups;
DROP TABLE project_access_groups;
DROP INDEX idx_access_group_members_mapping ON access_group_members;
DROP INDEX idx_access_group_members_user ON access_group_members;
DROP INDEX idx_access_group_members_oidc ON access_group_members;
DROP INDEX idx_access_group_members_local ON access_group_members;
DROP TABLE access_group_members;
DROP INDEX idx_oidc_access_group_mappings_issuer ON oidc_access_group_mappings;
DROP INDEX idx_oidc_access_group_mappings_group ON oidc_access_group_mappings;
DROP TABLE oidc_access_group_mappings;
DROP TABLE access_groups;
