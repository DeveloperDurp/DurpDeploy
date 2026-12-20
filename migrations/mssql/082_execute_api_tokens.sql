-- +goose Up
ALTER TABLE api_tokens DROP CONSTRAINT ck_api_tokens_scope;
ALTER TABLE api_tokens ADD CONSTRAINT ck_api_tokens_scope
    CHECK (scope IN ('global', 'scoped', 'execute'));

CREATE TABLE api_token_execute_policies (
    token_id NVARCHAR(255) NOT NULL PRIMARY KEY
        CONSTRAINT FK_api_token_execute_policies_token
        REFERENCES api_tokens(id) ON DELETE CASCADE,
    coverage NVARCHAR(16) NOT NULL
        CONSTRAINT CK_api_token_execute_policies_coverage
        CHECK (coverage IN ('global', 'scoped', 'pinned')),
    allow_projects BIGINT NOT NULL
        CONSTRAINT DF_api_token_execute_policies_projects DEFAULT 0
        CONSTRAINT CK_api_token_execute_policies_projects
        CHECK (allow_projects IN (0, 1)),
    allow_runbooks BIGINT NOT NULL
        CONSTRAINT DF_api_token_execute_policies_runbooks DEFAULT 0
        CONSTRAINT CK_api_token_execute_policies_runbooks
        CHECK (allow_runbooks IN (0, 1))
);

CREATE TABLE api_token_runbook_grants (
    token_id NVARCHAR(255) NOT NULL,
    project_id BIGINT NOT NULL,
    environment_id BIGINT NOT NULL,
    runbook_id BIGINT NOT NULL,
    version_id BIGINT NOT NULL,
    version_digest NVARCHAR(128) NOT NULL,
    CONSTRAINT PK_api_token_runbook_grants
        PRIMARY KEY (token_id, project_id, environment_id, runbook_id, version_id),
    CONSTRAINT FK_api_token_runbook_grants_token FOREIGN KEY (token_id)
        REFERENCES api_tokens(id) ON DELETE CASCADE,
    CONSTRAINT FK_api_token_runbook_grants_project FOREIGN KEY (project_id)
        REFERENCES projects(id),
    CONSTRAINT FK_api_token_runbook_grants_environment FOREIGN KEY (environment_id)
        REFERENCES environments(id),
    CONSTRAINT FK_api_token_runbook_grants_runbook FOREIGN KEY (runbook_id)
        REFERENCES runbooks(id),
    CONSTRAINT FK_api_token_runbook_grants_version FOREIGN KEY (version_id)
        REFERENCES runbook_versions(id)
);
CREATE INDEX idx_api_token_runbook_grants_project
    ON api_token_runbook_grants(project_id);
CREATE INDEX idx_api_token_runbook_grants_runbook
    ON api_token_runbook_grants(runbook_id);
CREATE INDEX idx_api_token_runbook_grants_env
    ON api_token_runbook_grants(environment_id);

ALTER TABLE runbook_executions ADD invoking_token_id NVARCHAR(255) NULL;
CREATE INDEX idx_runbook_executions_invoking_token
    ON runbook_executions(invoking_token_id);

ALTER TABLE deployments ADD invoking_token_id NVARCHAR(255) NULL;
CREATE INDEX idx_deployments_invoking_token
    ON deployments(invoking_token_id);

-- +goose Down
-- +goose StatementBegin
CREATE TABLE execute_api_tokens_rollback_guard (
    pending BIGINT CHECK (pending = 0)
);
INSERT INTO execute_api_tokens_rollback_guard
SELECT (SELECT COUNT_BIG(*) FROM api_tokens WHERE scope = 'execute')
     + (SELECT COUNT_BIG(*) FROM api_token_execute_policies)
     + (SELECT COUNT_BIG(*) FROM api_token_runbook_grants)
     + (SELECT COUNT_BIG(*) FROM runbook_executions WHERE invoking_token_id IS NOT NULL)
     + (SELECT COUNT_BIG(*) FROM deployments WHERE invoking_token_id IS NOT NULL);
DROP TABLE execute_api_tokens_rollback_guard;
-- +goose StatementEnd
-- +goose StatementBegin
DROP INDEX idx_deployments_invoking_token ON deployments;
ALTER TABLE deployments DROP COLUMN invoking_token_id;
DROP INDEX idx_runbook_executions_invoking_token ON runbook_executions;
ALTER TABLE runbook_executions DROP COLUMN invoking_token_id;
DROP TABLE api_token_runbook_grants;
DROP TABLE api_token_execute_policies;
ALTER TABLE api_tokens DROP CONSTRAINT ck_api_tokens_scope;
ALTER TABLE api_tokens ADD CONSTRAINT ck_api_tokens_scope
    CHECK (scope IN ('global', 'scoped'));
-- +goose StatementEnd
