-- name: GetProjectGitSteps :one
SELECT * FROM project_git_steps WHERE project_id = ?;

-- name: ListDueProjectGitSteps :many
SELECT * FROM project_git_steps WHERE next_check_at <= ?
ORDER BY next_check_at, project_id LIMIT 8;

-- name: ListProjectGitSources :many
SELECT project_id, source_json, pending_argocd_snapshot, applied_argocd_snapshot
FROM project_git_steps ORDER BY project_id ASC;

-- name: UpdateProjectGitSourceCiphertext :exec
UPDATE project_git_steps
SET source_json = ?, pending_argocd_snapshot = ?, applied_argocd_snapshot = ?
WHERE project_id = ?;

-- name: CreateProjectGitSteps :exec
INSERT INTO project_git_steps (project_id, generation, source_json, next_check_at)
VALUES (?, ?, ?, ?);

-- name: ReplaceProjectGitSourceCredential :exec
UPDATE project_git_steps
SET source_json = ?, generation = ?, next_check_at = ?,
    applied_runbooks_sha = ?, runbooks_checked_sha = '', pending_runbooks = '', runbooks_error = '',
    checked_at = 0, pending_sha = '', pending_steps = '',
    pending_argocd_snapshot = '', last_error = ''
WHERE project_id = ?;

-- name: DeleteProjectGitSteps :exec
DELETE FROM project_git_steps WHERE project_id = ?;

-- name: ClaimProjectGitSteps :execrows
UPDATE project_git_steps SET next_check_at = sqlc.arg(next_due)
WHERE project_id = sqlc.arg(project_id)
    AND generation = sqlc.arg(generation)
    AND next_check_at = sqlc.arg(previous_due);

-- name: SaveProjectGitCheck :exec
UPDATE project_git_steps
SET checked_at = ?, pending_sha = ?, pending_steps = ?,
    pending_argocd_snapshot = ?, last_error = ?,
    runbooks_checked_sha = ?, pending_runbooks = ?, runbooks_error = ?
WHERE project_id = ? AND generation = ? AND next_check_at = ?;

-- name: SetAppliedProjectGitSHA :exec
UPDATE project_git_steps
SET applied_sha = ?, applied_source_json = ?, applied_steps_revision = ?,
    applied_argocd_revision = ?, applied_argocd_source_json = ?,
    applied_argocd_snapshot = ?,
    pending_sha = '', pending_steps = '', pending_argocd_snapshot = ''
WHERE project_id = ?;

-- name: BackfillProjectGitAppliedSource :exec
UPDATE project_git_steps
SET applied_source_json = ?
WHERE project_id = ? AND applied_source_json = '';

-- name: CreateReleaseArgoGitSnapshot :exec
INSERT INTO release_argocd_git_snapshots (
    release_id, project_id, repository_url, branch, folder, commit_sha,
    workload_path, manifest_paths_json, snapshot_revision, inferred_provenance,
    archive_sha256, archive_size, archive_ciphertext, created_at
)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: BumpReleaseArgoGitSnapshotRevision :exec
UPDATE release_argocd_git_snapshots
SET snapshot_revision = ?
WHERE release_id = ?;

-- name: GetReleaseArgoGitSnapshot :one
SELECT * FROM release_argocd_git_snapshots WHERE release_id = ?;

-- name: DeleteReleaseArgoGitSnapshot :exec
DELETE FROM release_argocd_git_snapshots WHERE release_id = ?;

-- name: DeleteProjectReleaseArgoGitSnapshots :exec
DELETE FROM release_argocd_git_snapshots WHERE project_id = ?;

-- name: ListReleaseArgoGitSnapshotRotationKeys :many
SELECT release_id FROM release_argocd_git_snapshots ORDER BY release_id ASC;

-- name: UpdateReleaseArgoGitSnapshotCiphertext :exec
UPDATE release_argocd_git_snapshots SET archive_ciphertext = ? WHERE release_id = ?;

-- name: ListArgoPackageConfigsByProject :many
SELECT c.project_id, c.environment_id, e.name AS environment_name,
       c.manifest_path, c.legacy_manifest_path, c.owner_key, c.active_bundle_id
FROM argocd_package_configs c
JOIN environments e ON e.id = c.environment_id
WHERE c.project_id = ?
ORDER BY e.name ASC, c.environment_id ASC;

-- name: UpdateArgoPackageManifestPath :exec
UPDATE argocd_package_configs
SET legacy_manifest_path = CASE
        WHEN legacy_manifest_path = '' THEN manifest_path
        ELSE legacy_manifest_path
    END,
    manifest_path = ?
WHERE project_id = ? AND environment_id = ?;

-- name: RestoreArgoPackageLegacyManifestPath :exec
UPDATE argocd_package_configs
SET manifest_path = legacy_manifest_path,
    legacy_manifest_path = ''
WHERE project_id = ? AND environment_id = ? AND legacy_manifest_path != '';

-- name: UpdateReleaseProvenance :exec
UPDATE releases
SET repository_url = ?, commit_sha = ?
WHERE id = ? AND project_id = ?;

-- name: ApplyGitRunbooks :exec
UPDATE project_git_steps SET applied_runbooks_sha = runbooks_checked_sha,
    pending_runbooks = '' WHERE project_id = ?;
