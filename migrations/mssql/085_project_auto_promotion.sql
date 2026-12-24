-- +goose Up
ALTER TABLE projects ADD auto_promote BIGINT NOT NULL CONSTRAINT df_projects_auto_promote DEFAULT 0 CONSTRAINT ck_projects_auto_promote CHECK (auto_promote IN (0, 1));
ALTER TABLE release_rollouts ADD manual_promotion BIGINT NOT NULL CONSTRAINT df_rollouts_manual_promotion DEFAULT 0 CONSTRAINT ck_rollouts_manual_promotion CHECK (manual_promotion IN (0, 1));

-- +goose Down
-- +goose StatementBegin
IF EXISTS (SELECT 1 FROM release_rollouts WHERE manual_promotion = 1 AND state IN ('running', 'paused', 'awaiting_approval'))
    THROW 51000, 'Finish or cancel manual rollouts before downgrade.', 1;
-- +goose StatementEnd
ALTER TABLE release_rollouts DROP CONSTRAINT ck_rollouts_manual_promotion, df_rollouts_manual_promotion;
ALTER TABLE release_rollouts DROP COLUMN manual_promotion;
ALTER TABLE projects DROP CONSTRAINT ck_projects_auto_promote, df_projects_auto_promote;
ALTER TABLE projects DROP COLUMN auto_promote;
