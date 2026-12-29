-- +goose Up
-- Older checks could stage runbooks before deployment step validation failed.
-- Invalidate only ambiguous cached previews. Keep approved content intact.
UPDATE project_git_steps
SET runbooks_checked_sha = '', pending_runbooks = '', next_check_at = 0
WHERE DATALENGTH(last_error) > 0 AND DATALENGTH(runbooks_checked_sha) > 0
  AND DATALENGTH(applied_steps_revision) = 0 AND DATALENGTH(pending_steps) = 0
  AND DATALENGTH(applied_argocd_snapshot) = 0 AND DATALENGTH(pending_argocd_snapshot) = 0;

-- +goose Down
-- The next Git check rebuilds the preview.
SELECT 1;
