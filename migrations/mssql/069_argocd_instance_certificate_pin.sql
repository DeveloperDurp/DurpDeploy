-- +goose Up
ALTER TABLE argocd_instances ADD certificate_pin NVARCHAR(64) NOT NULL
    CONSTRAINT DF_argocd_instances_certificate_pin DEFAULT '';

-- +goose Down
IF EXISTS (SELECT 1 FROM argocd_instances WHERE certificate_pin <> '')
    THROW 50000, 'Remove pinned ArgoCD instances before downgrading.', 1;
ALTER TABLE argocd_instances DROP CONSTRAINT DF_argocd_instances_certificate_pin;
ALTER TABLE argocd_instances DROP COLUMN certificate_pin;
