-- +goose Up
ALTER TABLE argocd_instances ADD COLUMN certificate_pin TEXT NOT NULL DEFAULT '';

-- +goose Down
CREATE TABLE argocd_certificate_pin_rollback_guard (guard INTEGER CHECK (guard = 0));
INSERT INTO argocd_certificate_pin_rollback_guard (guard)
SELECT 1 FROM argocd_instances WHERE certificate_pin <> '' LIMIT 1;
DROP TABLE argocd_certificate_pin_rollback_guard;
ALTER TABLE argocd_instances DROP COLUMN certificate_pin;
