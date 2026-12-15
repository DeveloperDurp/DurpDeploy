-- +goose Up
ALTER TABLE project_git_steps ADD pending_argocd_snapshot NVARCHAR(MAX) NOT NULL
    CONSTRAINT df_project_git_steps_pending_argocd_snapshot DEFAULT '';
ALTER TABLE project_git_steps ADD applied_source_json NVARCHAR(MAX) NOT NULL
    CONSTRAINT df_project_git_steps_applied_source_json DEFAULT '';
ALTER TABLE project_git_steps ADD applied_argocd_revision NVARCHAR(64) NOT NULL
    CONSTRAINT df_project_git_steps_applied_argocd_revision DEFAULT '';
ALTER TABLE project_git_steps ADD applied_argocd_source_json NVARCHAR(MAX) NOT NULL
    CONSTRAINT df_project_git_steps_applied_argocd_source_json DEFAULT '';
ALTER TABLE project_git_steps ADD applied_argocd_snapshot NVARCHAR(MAX) NOT NULL
    CONSTRAINT df_project_git_steps_applied_argocd_snapshot DEFAULT '';
UPDATE project_git_steps
SET pending_sha = '', pending_steps = '', next_check_at = 0
WHERE DATALENGTH(pending_sha) > 0 OR DATALENGTH(applied_sha) > 0;

CREATE TABLE release_argocd_git_snapshots (
    release_id BIGINT NOT NULL PRIMARY KEY REFERENCES releases(id) ON DELETE CASCADE,
    project_id BIGINT NOT NULL REFERENCES projects(id),
    repository_url NVARCHAR(2048) NOT NULL,
    branch NVARCHAR(255) NOT NULL,
    folder NVARCHAR(MAX) NOT NULL,
    commit_sha NVARCHAR(64) NOT NULL,
    workload_path NVARCHAR(1024) NOT NULL,
    manifest_paths_json NVARCHAR(MAX) NOT NULL DEFAULT '{}',
    snapshot_revision NVARCHAR(64) NOT NULL DEFAULT '',
    inferred_provenance BIGINT NOT NULL DEFAULT 0,
    archive_sha256 NVARCHAR(64) NOT NULL,
    archive_size BIGINT NOT NULL,
    archive_ciphertext NVARCHAR(MAX) NOT NULL,
    created_at BIGINT NOT NULL
);
CREATE INDEX idx_release_argocd_git_snapshots_project
    ON release_argocd_git_snapshots(project_id, release_id);

ALTER TABLE argocd_package_bundles ALTER COLUMN artifact_repository_id BIGINT NULL;
ALTER TABLE argocd_package_bundles ADD git_commit_sha NVARCHAR(64) NOT NULL
    CONSTRAINT df_argocd_package_bundles_git_commit_sha DEFAULT '';
ALTER TABLE argocd_package_configs ADD legacy_manifest_path NVARCHAR(4000) NOT NULL
    CONSTRAINT df_argocd_package_configs_legacy_manifest_path DEFAULT '';

-- +goose Down
IF EXISTS (SELECT 1 FROM argocd_package_bundles WHERE artifact_repository_id IS NULL)
    OR EXISTS (SELECT 1 FROM release_argocd_git_snapshots)
    THROW 50000, 'Git-backed ArgoCD releases or bundles exist; restore from backup to downgrade.', 1;

UPDATE argocd_package_configs
SET manifest_path = legacy_manifest_path
WHERE DATALENGTH(legacy_manifest_path) > 0;
ALTER TABLE argocd_package_configs DROP CONSTRAINT df_argocd_package_configs_legacy_manifest_path;
ALTER TABLE argocd_package_configs DROP COLUMN legacy_manifest_path;
ALTER TABLE argocd_package_bundles DROP CONSTRAINT df_argocd_package_bundles_git_commit_sha;
ALTER TABLE argocd_package_bundles DROP COLUMN git_commit_sha;
ALTER TABLE argocd_package_bundles ALTER COLUMN artifact_repository_id BIGINT NOT NULL;

DROP TABLE release_argocd_git_snapshots;
UPDATE project_git_steps
SET pending_sha = '', pending_steps = '', next_check_at = 0
WHERE (DATALENGTH(pending_steps) = 0 OR DATALENGTH(pending_argocd_snapshot) > 0)
  AND DATALENGTH(pending_sha) > 0;
UPDATE project_git_steps
SET applied_sha = '', next_check_at = 0
WHERE (DATALENGTH(applied_steps_revision) = 0
       OR DATALENGTH(applied_argocd_snapshot) > 0
       OR DATALENGTH(applied_argocd_source_json) > 0)
  AND DATALENGTH(applied_sha) > 0;
ALTER TABLE project_git_steps DROP CONSTRAINT df_project_git_steps_applied_argocd_snapshot;
ALTER TABLE project_git_steps DROP COLUMN applied_argocd_snapshot;
ALTER TABLE project_git_steps DROP CONSTRAINT df_project_git_steps_applied_argocd_source_json;
ALTER TABLE project_git_steps DROP COLUMN applied_argocd_source_json;
ALTER TABLE project_git_steps DROP CONSTRAINT df_project_git_steps_applied_argocd_revision;
ALTER TABLE project_git_steps DROP COLUMN applied_argocd_revision;
ALTER TABLE project_git_steps DROP CONSTRAINT df_project_git_steps_applied_source_json;
ALTER TABLE project_git_steps DROP COLUMN applied_source_json;
ALTER TABLE project_git_steps DROP CONSTRAINT df_project_git_steps_pending_argocd_snapshot;
ALTER TABLE project_git_steps DROP COLUMN pending_argocd_snapshot;
