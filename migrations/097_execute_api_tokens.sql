-- +goose Up
CREATE TABLE execute_tokens_scope_backup AS SELECT id, scope FROM api_tokens;
ALTER TABLE api_tokens DROP COLUMN scope;
ALTER TABLE api_tokens ADD COLUMN scope TEXT NOT NULL DEFAULT 'global'
    CHECK (scope IN ('global', 'scoped', 'execute'));
UPDATE api_tokens SET scope = (
    SELECT old.scope FROM execute_tokens_scope_backup old
    WHERE old.id = api_tokens.id
)
WHERE id IN (SELECT id FROM execute_tokens_scope_backup);
DROP TABLE execute_tokens_scope_backup;

CREATE TABLE api_token_execute_policies (
    token_id TEXT PRIMARY KEY REFERENCES api_tokens(id) ON DELETE CASCADE,
    coverage TEXT NOT NULL CHECK (coverage IN ('global', 'scoped', 'pinned')),
    allow_projects INTEGER NOT NULL DEFAULT 0 CHECK (allow_projects IN (0, 1)),
    allow_runbooks INTEGER NOT NULL DEFAULT 0 CHECK (allow_runbooks IN (0, 1))
);

CREATE TABLE api_token_runbook_grants (
    token_id TEXT NOT NULL REFERENCES api_tokens(id) ON DELETE CASCADE,
    project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    environment_id INTEGER NOT NULL REFERENCES environments(id) ON DELETE CASCADE,
    runbook_id INTEGER NOT NULL REFERENCES runbooks(id) ON DELETE CASCADE,
    version_id INTEGER NOT NULL REFERENCES runbook_versions(id) ON DELETE CASCADE,
    version_digest TEXT NOT NULL,
    PRIMARY KEY (token_id, project_id, environment_id, runbook_id, version_id)
);
CREATE INDEX idx_api_token_runbook_grants_project
    ON api_token_runbook_grants(project_id);
CREATE INDEX idx_api_token_runbook_grants_runbook
    ON api_token_runbook_grants(runbook_id);
CREATE INDEX idx_api_token_runbook_grants_env
    ON api_token_runbook_grants(environment_id);

ALTER TABLE runbook_executions ADD COLUMN invoking_token_id TEXT;
CREATE INDEX idx_runbook_executions_invoking_token
    ON runbook_executions(invoking_token_id);

ALTER TABLE deployments ADD COLUMN invoking_token_id TEXT;
CREATE INDEX idx_deployments_invoking_token
    ON deployments(invoking_token_id);

-- +goose Down
-- Refuse rollback if any execute token, grant, or token-invoked execution exists.
CREATE TABLE execute_api_tokens_rollback_guard (
    pending INTEGER CHECK (pending = 0)
);
INSERT INTO execute_api_tokens_rollback_guard
SELECT (SELECT COUNT(*) FROM api_tokens WHERE scope = 'execute')
     + (SELECT COUNT(*) FROM api_token_execute_policies)
     + (SELECT COUNT(*) FROM api_token_runbook_grants)
     + (SELECT COUNT(*) FROM runbook_executions WHERE invoking_token_id IS NOT NULL)
     + (SELECT COUNT(*) FROM deployments WHERE invoking_token_id IS NOT NULL);
DROP TABLE execute_api_tokens_rollback_guard;

DROP INDEX idx_deployments_invoking_token;
ALTER TABLE deployments DROP COLUMN invoking_token_id;
DROP INDEX idx_runbook_executions_invoking_token;
ALTER TABLE runbook_executions DROP COLUMN invoking_token_id;
DROP TABLE api_token_runbook_grants;
DROP TABLE api_token_execute_policies;

CREATE TABLE execute_tokens_scope_restore AS SELECT id, scope FROM api_tokens;
ALTER TABLE api_tokens DROP COLUMN scope;
ALTER TABLE api_tokens ADD COLUMN scope TEXT NOT NULL DEFAULT 'global'
    CHECK (scope IN ('global', 'scoped'));
UPDATE api_tokens SET scope = (
    SELECT old.scope FROM execute_tokens_scope_restore old
    WHERE old.id = api_tokens.id
)
WHERE id IN (SELECT id FROM execute_tokens_scope_restore);
DROP TABLE execute_tokens_scope_restore;
