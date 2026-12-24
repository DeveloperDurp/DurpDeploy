-- +goose Up
ALTER TABLE projects ADD COLUMN auto_promote INTEGER NOT NULL DEFAULT 0 CHECK (auto_promote IN (0, 1));
ALTER TABLE release_rollouts ADD COLUMN manual_promotion INTEGER NOT NULL DEFAULT 0 CHECK (manual_promotion IN (0, 1));

-- +goose Down
-- Older coordinators would advance manual rollouts without operator input.
CREATE TABLE manual_promotion_guard (active INTEGER CHECK (active = 0));
INSERT INTO manual_promotion_guard SELECT COUNT(*) FROM release_rollouts
WHERE manual_promotion = 1 AND state IN ('running', 'paused', 'awaiting_approval');
DROP TABLE manual_promotion_guard;
ALTER TABLE release_rollouts DROP COLUMN manual_promotion;
ALTER TABLE projects DROP COLUMN auto_promote;
