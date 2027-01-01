package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/db"
)

func (r *Repository) createdArgoAppProject(
	ctx context.Context, config argocd.Config, projectID int64,
	owner, operation, namespace, uid string,
) (bool, error) {
	proof, err := r.Queries.GetArgoAppProjectCreation(ctx,
		db.GetArgoAppProjectCreationParams{
			ProjectID: projectID, OwnerKey: owner, OperationKey: operation,
		})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var snapshot argocd.Snapshot
	if err := json.Unmarshal([]byte(proof.SnapshotJson), &snapshot); err != nil {
		return false, err
	}
	if uid == "" || snapshot.CreatedAppProjectUID != uid {
		return false, nil
	}
	var definition argocd.ManagedDefinition
	if err := json.Unmarshal([]byte(proof.DefinitionJson), &definition); err != nil {
		return false, err
	}
	project := definition.AppProject
	if project == nil || definition.Owner != owner ||
		project.Name != config.Project || project.ControllerNamespace != namespace {
		return false, nil
	}
	original, err := r.decryptArgoConfig(proof.ConfigCiphertext)
	if err != nil {
		return false, err
	}
	return original.URL == config.URL && original.Project == config.Project &&
		original.CA == config.CA && original.CertificatePin == config.CertificatePin, nil
}

const argoAppProjectApproverRole = "global_admin"

func requiresGlobalArgoApproval(snapshot argocd.Snapshot) bool {
	// Older create plans have no resource grants in their snapshot.
	return snapshot.AppProjectToUpdate != "" ||
		(snapshot.AppProjectToCreate != "" && len(snapshot.AppProjectResourceKinds) > 0)
}

func requireArgoAppProjectApprover(
	ctx context.Context, q *db.Queries, deployment db.Deployment,
	approval *db.CreateApprovalParams, global bool,
) error {
	if deployment.Operation != ArgoSyncOperation {
		return nil
	}
	request, err := q.GetArgoSyncRequest(ctx, deployment.ID)
	if err != nil {
		return err
	}
	var snapshot argocd.Snapshot
	if json.Unmarshal([]byte(request.SnapshotJson), &snapshot) != nil {
		return argocd.ErrChanged
	}
	if !requiresGlobalArgoApproval(snapshot) {
		return nil
	}
	if !global {
		return ErrArgoInstanceAccess
	}
	// Legacy servers record only "admin". The worker requires this scope.
	approval.RequiredApproverRole = argoAppProjectApproverRole
	return nil
}

var ErrArgoAppProjectBusy = errors.New(
	"another deployment is updating this ArgoCD AppProject",
)

func checkArgoAppProjectUpdateAdmission(
	ctx context.Context, q *db.Queries, projectID int64,
	update *argocd.ManagedAppProjectUpdate,
) error {
	if update == nil {
		return nil
	}
	// Admission holds the DurpDeploy project lock. Only this project can update
	// the AppProject, and the current deployment owns its write until it settles.
	definitions, err := q.ListUnsettledArgoPackageDefinitions(ctx, projectID)
	if err != nil {
		return err
	}
	for _, raw := range definitions {
		var other argocd.ManagedDefinition
		if err := json.Unmarshal([]byte(raw), &other); err != nil {
			return err
		}
		if other.AppProjectUpdate != nil &&
			other.AppProjectUpdate.UID == update.UID {
			return ErrArgoAppProjectBusy
		}
	}
	return nil
}
