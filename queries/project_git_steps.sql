-- name: GetProjectGitSteps :one
SELECT * FROM project_git_steps WHERE project_id = ?;

-- name: ListDueProjectGitSteps :many
SELECT * FROM project_git_steps WHERE next_check_at <= ?
ORDER BY next_check_at, project_id LIMIT 8;

-- name: ListProjectGitSources :many
SELECT project_id, source_json FROM project_git_steps ORDER BY project_id;

-- name: UpdateProjectGitSourceCiphertext :exec
UPDATE project_git_steps SET source_json = ? WHERE project_id = ?;

-- name: CreateProjectGitSteps :exec
INSERT INTO project_git_steps (project_id, generation, source_json, next_check_at)
VALUES (?, ?, ?, ?);

-- name: ReplaceProjectGitSourceCredential :exec
UPDATE project_git_steps
SET source_json = ?, generation = ?, next_check_at = ?,
    checked_at = 0, pending_sha = '', pending_steps = '', last_error = ''
WHERE project_id = ?;

-- name: DeleteProjectGitSteps :exec
DELETE FROM project_git_steps WHERE project_id = ?;

-- name: ClaimProjectGitSteps :execrows
UPDATE project_git_steps SET next_check_at = sqlc.arg(next_due)
WHERE project_id = sqlc.arg(project_id)
    AND generation = sqlc.arg(generation)
    AND next_check_at = sqlc.arg(previous_due);

-- name: SaveProjectGitCheck :exec
UPDATE project_git_steps SET checked_at = ?, pending_sha = ?, pending_steps = ?, last_error = ?
WHERE project_id = ? AND generation = ? AND next_check_at = ?;

-- name: SetAppliedProjectGitSHA :exec
UPDATE project_git_steps
SET applied_sha = ?, applied_steps_revision = ?, pending_sha = '', pending_steps = ''
WHERE project_id = ?;
