package repository

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gate"
	"github.com/google/uuid"
)

func (r *Repository) createArgoPackageSync(
	ctx context.Context,
	projectID int64,
	input ArgoSyncInput,
	request IdempotencyRequest,
) (DeploymentResult, error) {
	var result DeploymentResult
	if input.ReleaseID <= 0 || input.ActorID <= 0 || input.EnvironmentID <= 0 ||
		input.ConnectionRevision <= 0 ||
		len(input.PlanID) != 36 {
		return result, argocd.ErrInvalid
	}
	bundle, err := r.Queries.GetArgoPackageBundle(ctx, input.PlanID)
	if err != nil {
		return result, err
	}
	if bundle.ProjectID != projectID || bundle.ReleaseID != input.ReleaseID ||
		bundle.EnvironmentID != input.EnvironmentID ||
		bundle.Fingerprint != input.Fingerprint ||
		bundle.ConnectionRevision != input.ConnectionRevision {
		return result, argocd.ErrChanged
	}
	config, _, err := r.ArgoConfig(ctx, projectID, bundle.EnvironmentID)
	if err != nil {
		return result, err
	}
	client, err := argocd.NewClient(config)
	if err != nil {
		return result, err
	}
	defer client.Close()
	settings, err := r.Queries.GetArgoPackageConfig(
		ctx,
		db.GetArgoPackageConfigParams{
			ProjectID: projectID, EnvironmentID: bundle.EnvironmentID,
		},
	)
	if err != nil {
		return result, err
	}
	observed, err := r.packageApplication(ctx, client, settings)
	if err != nil {
		return result, err
	}
	var before argocd.ManagedCheckpoint
	var definition argocd.ManagedDefinition
	if json.Unmarshal([]byte(bundle.BeforeJson), &before) != nil ||
		observed.Checkpoint != before ||
		json.Unmarshal([]byte(bundle.DefinitionJson), &definition) != nil {
		return result, argocd.ErrChanged
	}
	if err := checkArgoPackageReconnect(client, settings, observed, definition); err != nil {
		return result, err
	}
	reconnect := settings.ActiveBundleID == "" && before.UID != "" &&
		definition.ReplacesUID == ""
	err = r.withReleaseLifecycleQueueTx(
		ctx,
		input.ReleaseID,
		func(ctx context.Context, q *db.Queries) error {
			var err error
			result, err = r.admitArgoPackageSync(
				ctx,
				q,
				input,
				request,
				bundle,
				argoPackageConfigKey(
					config.Key(),
					definition.PackageConfigScope(),
				),
				before,
				reconnect,
			)
			return err
		},
	)
	return result, err
}

func (r *Repository) lockArgoPackagePlan(
	ctx context.Context,
	q *db.Queries,
	bundle db.ArgocdPackageBundle,
	input ArgoSyncInput,
	configKey string,
) (db.Release, db.ArgocdConnection, error) {
	release, err := lockArgoSyncRelease(ctx, q, bundle.ProjectID, input)
	if err != nil {
		return release, db.ArgocdConnection{}, err
	}
	target := argoTargetKey{
		ProjectID:     bundle.ProjectID,
		EnvironmentID: bundle.EnvironmentID,
	}
	connection, err := q.GetArgoConnectionForEnvironment(ctx, target)
	if err != nil {
		return release, connection, err
	}
	if connection.Revision != input.ConnectionRevision ||
		connection.EnvironmentID != input.EnvironmentID {
		return release, connection, argocd.ErrChanged
	}
	current, err := q.GetArgoPackageConfig(
		ctx,
		db.GetArgoPackageConfigParams(target),
	)
	if err != nil {
		return release, connection, err
	}
	if argoPackageKey(current, connection) != bundle.SettingsKey ||
		configKey != bundle.ConfigKey {
		return release, connection, argocd.ErrChanged
	}
	source, err := q.GetArgoPackageSourceForEnvironment(ctx,
		db.GetArgoPackageSourceForEnvironmentParams(target))
	if err != nil || source.SourceKey != bundle.SourceKey {
		return release, connection, argocd.ErrChanged
	}
	if err := verifyArgoBundleSource(
		ctx, q, release.ID, bundle,
	); err != nil {
		return release, connection, err
	}
	return release, connection, nil
}

func (r *Repository) admitArgoPackageSync(
	ctx context.Context,
	q *db.Queries,
	input ArgoSyncInput,
	request IdempotencyRequest,
	bundle db.ArgocdPackageBundle,
	configKey string,
	before argocd.ManagedCheckpoint,
	reconnect bool,
) (DeploymentResult, error) {
	var result DeploymentResult
	if err := request.Claim(ctx, q); err != nil {
		return result, err
	}
	release, connection, err := r.lockArgoPackagePlan(
		ctx,
		q,
		bundle,
		input,
		configKey,
	)
	if err != nil {
		return result, err
	}
	identity, err := argoIdentity(connection)
	var definition argocd.ManagedDefinition
	if err != nil ||
		json.Unmarshal([]byte(bundle.DefinitionJson), &definition) != nil ||
		!matchesArgoPackageWriteUID(
			identity.UID,
			before.UID,
			definition.ReplacesUID,
		) {
		return result, argocd.ErrChanged
	}
	project, err := q.GetProject(ctx, bundle.ProjectID)
	if err != nil {
		return result, err
	}
	blocked, reason, approval, err := gate.CheckArgoAndApproval(
		ctx,
		q,
		project,
		release,
		input.EnvironmentID,
		&db.ReleaseArtifact{
			ResolutionKey: bundle.ArtifactKey,
			Sha256:        bundle.ArtifactSha256,
		},
	)
	if err != nil {
		return result, err
	}
	if blocked {
		return result, fmt.Errorf("%w. %s", ErrArgoPromotion, reason)
	}
	snapshot, err := prepareArgoPackageSnapshotTx(
		ctx, q, bundle, &connection, before, definition, reconnect,
	)
	if err != nil {
		return result, err
	}
	status := "pending"
	if approval || snapshot.AppProjectToCreate != "" ||
		snapshot.AppProjectToUpdate != "" {
		status = "pending_approval"
	}
	result, err = r.createDeploymentWithSteps(
		ctx,
		q,
		db.CreateDeploymentParams{
			ReleaseID:     input.ReleaseID,
			EnvironmentID: input.EnvironmentID,
			Status:        status,
		},
		nil,
		"[]",
		"",
		ArgoSyncOperation,
	)
	if err != nil {
		return result, err
	}
	if err := r.createArgoPackageRequest(ctx, q, result.Deployment.ID, input.ActorID, bundle, connection, snapshot); err != nil {
		return result, err
	}
	return result, request.Complete(ctx, q, result.Deployment)
}

func prepareArgoPackageSnapshotTx(
	ctx context.Context,
	q *db.Queries,
	bundle db.ArgocdPackageBundle,
	connection *db.ArgocdConnection,
	before argocd.ManagedCheckpoint,
	definition argocd.ManagedDefinition,
	reconnect bool,
) (argocd.Snapshot, error) {
	if reconnect {
		if err := pinArgoPackageReconnect(ctx, q, connection, before.UID); err != nil {
			return argocd.Snapshot{}, err
		}
	}
	if err := checkArgoAppProjectUpdateAdmission(
		ctx, q, bundle.ProjectID, definition.AppProjectUpdate,
	); err != nil {
		return argocd.Snapshot{}, err
	}
	snapshot := argocd.Snapshot{
		Fingerprint:        before.Fingerprint,
		Revisions:          []string{bundle.ChartVersion},
		AppProjectToCreate: definition.AppProjectName(),
		AppProjectToUpdate: definition.AppProjectUpdateName(),
	}
	if definition.AppProjectUpdate != nil {
		snapshot.AppProjectResourceKinds = definition.AppProjectUpdateResourceKinds()
		if len(snapshot.AppProjectResourceKinds) == 0 ||
			definition.AppProjectUpdateAddsTarget() {
			snapshot.AppProjectSource = definition.RepositoryURL
		}
	}
	return snapshot, nil
}

func pinArgoPackageReconnect(
	ctx context.Context,
	q *db.Queries,
	connection *db.ArgocdConnection,
	uid string,
) error {
	identity, err := argoIdentity(*connection)
	if err != nil {
		return err
	}
	if identity.UID != "" && identity.UID != uid {
		return argocd.ErrChanged
	}
	// Persist the proven UID before either version of a rolling worker can claim the job.
	identity.UID = uid
	encoded, _ := json.Marshal(identity)
	connection.IdentityJson = string(encoded)
	return q.BindArgoPackageUID(ctx, db.BindArgoPackageUIDParams{
		ProjectID: connection.ProjectID, EnvironmentID: connection.EnvironmentID,
		IdentityJson: connection.IdentityJson,
	})
}

func (r *Repository) createArgoPackageRequest(
	ctx context.Context,
	q *db.Queries,
	id, actorID int64,
	bundle db.ArgocdPackageBundle,
	connection db.ArgocdConnection,
	snapshot argocd.Snapshot,
) error {
	identity, err := argoIdentity(connection)
	if err != nil {
		return err
	}
	config, err := r.argoConnectionConfig(ctx, q, connection)
	if err != nil {
		return err
	}
	if !matchesArgoPackageConfig(bundle, config.Key()) {
		return argocd.ErrChanged
	}
	ciphertext, err := r.encryptArgoConfig(config.Config)
	if err != nil {
		return err
	}
	snapshot.Identity = identity
	snapshotJSON, _ := json.Marshal(snapshot)
	if err := q.CreateArgoSyncRequest(ctx, db.CreateArgoSyncRequestParams{DeploymentID: id, ConfigCiphertext: ciphertext, ConfigKey: bundle.ConfigKey, SnapshotJson: string(snapshotJSON), OperationKey: uuid.NewString(), ActorID: actorID, CreatedAt: time.Now().Unix()}); err != nil {
		return err
	}
	if err := q.CreateArgoPackageOperation(ctx, db.CreateArgoPackageOperationParams{DeploymentID: id, BundleID: bundle.ID}); err != nil {
		return err
	}
	return q.CopyReleaseArtifactToDeployment(
		ctx,
		db.CopyReleaseArtifactToDeploymentParams{
			DeploymentID: id,
			ReleaseID:    bundle.ReleaseID,
		},
	)
}

func (r *Repository) ArgoPackageClient(
	ctx context.Context,
	request db.ArgocdSyncRequest,
	bundle db.ArgocdPackageBundle,
) (*argocd.Client, error) {
	if bundle.ConfigKey != request.ConfigKey {
		return nil, argocd.ErrChanged
	}
	config, err := r.decryptArgoConfig(request.ConfigCiphertext)
	if err != nil {
		return nil, err
	}
	if current, _, err := r.ArgoConfig(ctx, bundle.ProjectID, bundle.EnvironmentID); err == nil &&
		matchesArgoPackageConfig(bundle, current.Key()) {
		config = current
	}
	if !matchesArgoPackageConfig(bundle, config.Key()) {
		return nil, argocd.ErrChanged
	}
	return argocd.NewClient(config)
}

// claimArgoPackage locks the same environment and project as existing admission.
func (r *Repository) withArgoPackageLock(
	ctx context.Context,
	id int64,
	fn func(context.Context, *db.Queries, db.Deployment, db.ArgocdSyncRequest, db.ArgocdPackageOperation) error,
) error {
	return withSQLiteBusyRetry(ctx, func() error {
		return r.withQueueTx(
			ctx,
			func(ctx context.Context, q *db.Queries) error {
				return lockedArgoPackageOperation(ctx, q, id, fn)
			},
		)
	})
}

func lockedArgoPackageOperation(
	ctx context.Context,
	q *db.Queries,
	id int64,
	fn func(context.Context, *db.Queries, db.Deployment, db.ArgocdSyncRequest, db.ArgocdPackageOperation) error,
) error {
	deployment, err := q.GetDeployment(ctx, id)
	if err != nil {
		return err
	}
	if deployment.Operation != ArgoSyncOperation {
		return ErrArgoOperation
	}
	if _, err := q.LockDeploymentEnvironment(ctx, deployment.EnvironmentID); err != nil {
		return err
	}
	release, err := q.GetRelease(ctx, deployment.ReleaseID)
	if err != nil {
		return err
	}
	if _, err := q.LockProject(ctx, release.ProjectID); err != nil {
		return err
	}
	request, err := q.GetArgoSyncRequest(ctx, id)
	if err != nil {
		return err
	}
	op, err := q.GetArgoPackageOperation(ctx, id)
	if err != nil {
		return err
	}
	return fn(ctx, q, deployment, request, op)
}

// ArgoPackageCreateIntent cannot equal a Kubernetes-assigned Application UID.
// Older workers treat it as a UID and cannot acknowledge the new create.
const ArgoPackageCreateIntent = ":create-only:"

// Use the update-aware write phase so older servers also retain the cancellation
// barrier. This marker distinguishes policy writes from Application writes.
const ArgoPackageProjectUpdateIntent = ":app-project-update:"

func (r *Repository) ClaimArgoPackagePhase(
	ctx context.Context,
	id int64,
	expected, next string,
) (bool, error) {
	return r.claimArgoPackageWrite(ctx, id, expected, next, "")
}

func (r *Repository) ClaimArgoPackageApplicationWrite(
	ctx context.Context,
	id int64,
	uid string,
) (bool, error) {
	return r.claimArgoPackageWrite(
		ctx,
		id,
		"application_ready",
		"application_writing",
		uid,
	)
}

func (r *Repository) ClaimArgoAppProjectUpdate(
	ctx context.Context, id int64,
) (bool, error) {
	return r.claimArgoPackageWrite(
		ctx,
		id,
		"project_ready",
		"application_writing",
		ArgoPackageProjectUpdateIntent,
	)
}

func (r *Repository) claimArgoPackageWrite(
	ctx context.Context,
	id int64,
	expected, next, uid string,
) (bool, error) {
	claimed := false
	err := r.withArgoPackageLock(
		ctx,
		id,
		func(ctx context.Context, q *db.Queries, deployment db.Deployment, request db.ArgocdSyncRequest, op db.ArgocdPackageOperation) error {
			var err error
			claimed, err = r.claimArgoPackagePhase(
				ctx,
				q,
				deployment,
				request,
				op,
				expected,
				next,
				uid,
			)
			return err
		},
	)
	return claimed, err
}

func (r *Repository) claimArgoPackagePhase(
	ctx context.Context,
	q *db.Queries,
	deployment db.Deployment,
	request db.ArgocdSyncRequest,
	op db.ArgocdPackageOperation,
	expected, next, uid string,
) (bool, error) {
	id := deployment.ID
	if op.Phase != expected || request.State == "finished" ||
		request.CancelRequested != 0 ||
		deployment.Status != "running" {
		return false, nil
	}
	if expected == "ready" {
		if err := r.validateArgoPackageReady(ctx, q, deployment, request, op); err != nil {
			return false, err
		}
		n, err := q.SubmitArgoSyncRequest(ctx, id)
		if err != nil || n != 1 {
			return false, err
		}
	}
	if expected == "application_ready" {
		if err := persistArgoPackageWriteIntent(ctx, q, op, uid); err != nil {
			return false, err
		}
	}
	if uid == ArgoPackageProjectUpdateIntent {
		n, err := q.ClaimArgoAppProjectUpdatePhase(
			ctx, db.ClaimArgoAppProjectUpdatePhaseParams{
				DeploymentID: id, WriteUid: uid,
			},
		)
		return n == 1, err
	}
	n, err := q.AdvanceArgoPackageOperation(
		ctx,
		db.AdvanceArgoPackageOperationParams{
			DeploymentID:  id,
			ExpectedPhase: expected,
			NextPhase:     next,
		},
	)
	return n == 1, err
}

func persistArgoPackageWriteIntent(
	ctx context.Context,
	q *db.Queries,
	op db.ArgocdPackageOperation,
	uid string,
) error {
	bundle, err := q.GetArgoPackageBundle(ctx, op.BundleID)
	if err != nil {
		return err
	}
	identity, err := argoPackageConnectionIdentity(ctx, q, bundle)
	if err != nil {
		return err
	}
	var definition argocd.ManagedDefinition
	if json.Unmarshal([]byte(bundle.DefinitionJson), &definition) != nil ||
		!matchesArgoPackageWriteUID(identity.UID, uid, definition.ReplacesUID) {
		return argocd.ErrChanged
	}
	if definition.ReplacesUID != "" {
		var before argocd.ManagedCheckpoint
		if json.Unmarshal([]byte(bundle.BeforeJson), &before) != nil ||
			uid != before.UID {
			return argocd.ErrChanged
		}
	}
	if uid == "" {
		uid = ArgoPackageCreateIntent
	}
	return q.SetArgoPackageWriteUID(ctx, db.SetArgoPackageWriteUIDParams{
		DeploymentID: op.DeploymentID, WriteUid: uid,
	})
}

func matchesArgoPackageWriteUID(bound, observed, replaced string) bool {
	if replaced != "" {
		return bound == replaced
	}
	return bound == "" || bound == observed
}

func argoPackageConnectionIdentity(
	ctx context.Context, q *db.Queries, bundle db.ArgocdPackageBundle,
) (argocd.Identity, error) {
	connection, err := q.GetArgoConnectionForEnvironment(ctx, argoTargetKey{
		ProjectID: bundle.ProjectID, EnvironmentID: bundle.EnvironmentID,
	})
	if err != nil {
		return argocd.Identity{}, err
	}
	return argoIdentity(connection)
}

func (r *Repository) validateArgoPackageReady(
	ctx context.Context,
	q *db.Queries,
	deployment db.Deployment,
	request db.ArgocdSyncRequest,
	op db.ArgocdPackageOperation,
) error {
	bundle, err := q.GetArgoPackageBundle(ctx, op.BundleID)
	if err != nil {
		return err
	}
	var snapshot argocd.Snapshot
	if json.Unmarshal([]byte(request.SnapshotJson), &snapshot) != nil {
		return argocd.ErrChanged
	}
	if snapshot.AppProjectToCreate != "" || snapshot.AppProjectToUpdate != "" {
		approval, err := q.GetApprovalByDeployment(ctx, deployment.ID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return argocd.ErrChanged
			}
			return err
		}
		if snapshot.AppProjectToUpdate != "" &&
			approval.RequiredApproverRole != argoAppProjectApproverRole {
			return argocd.ErrChanged
		}
	}
	target := argoTargetKey{
		ProjectID:     bundle.ProjectID,
		EnvironmentID: bundle.EnvironmentID,
	}
	connection, err := q.GetArgoConnectionForEnvironment(ctx, target)
	if err != nil {
		return err
	}
	settings, err := q.GetArgoPackageConfig(
		ctx,
		db.GetArgoPackageConfigParams(target),
	)
	if err != nil {
		return err
	}
	config, err := r.argoConnectionConfig(ctx, q, connection)
	if err != nil {
		return err
	}
	if bundle.ConfigKey != request.ConfigKey ||
		!matchesArgoPackageConfig(bundle, config.Key()) ||
		connection.EnvironmentID != deployment.EnvironmentID ||
		argoPackageKey(settings, connection) != bundle.SettingsKey {
		return argocd.ErrChanged
	}
	var definition argocd.ManagedDefinition
	if json.Unmarshal([]byte(bundle.DefinitionJson), &definition) != nil {
		return argocd.ErrChanged
	}
	if definition.ReplacesUID != "" {
		identity, err := argoIdentity(connection)
		if err != nil || identity.UID != definition.ReplacesUID {
			return argocd.ErrChanged
		}
	}
	return nil
}

func (r *Repository) ConfirmArgoPackagePhase(
	ctx context.Context,
	id int64,
	expected, next string,
) error {
	return r.confirmArgoPackagePhase(ctx, id, expected, next, "")
}

func (r *Repository) ConfirmArgoAppProjectCreation(
	ctx context.Context, id int64, uid string,
) error {
	return r.confirmArgoPackagePhase(
		ctx, id, "project_writing", "repository_ready", uid,
	)
}

func (r *Repository) confirmArgoPackagePhase(
	ctx context.Context, id int64, expected, next, projectUID string,
) error {
	return r.withArgoPackageLock(
		ctx,
		id,
		func(ctx context.Context, q *db.Queries, _ db.Deployment, request db.ArgocdSyncRequest, op db.ArgocdPackageOperation) error {
			if request.State == "finished" || op.Phase != expected {
				return argocd.ErrChanged
			}
			if projectUID != "" {
				if err := recordArgoAppProjectUID(ctx, q, request, projectUID); err != nil {
					return err
				}
			}
			_, err := q.AdvanceArgoPackageOperation(
				ctx,
				db.AdvanceArgoPackageOperationParams{
					DeploymentID:  id,
					ExpectedPhase: expected,
					NextPhase:     next,
				},
			)
			return err
		},
	)
}

func recordArgoAppProjectUID(
	ctx context.Context,
	q *db.Queries,
	request db.ArgocdSyncRequest,
	uid string,
) error {
	var snapshot argocd.Snapshot
	if json.Unmarshal([]byte(request.SnapshotJson), &snapshot) != nil ||
		snapshot.AppProjectToCreate == "" {
		return argocd.ErrChanged
	}
	snapshot.CreatedAppProjectUID = uid
	data, _ := json.Marshal(snapshot)
	n, err := q.UpdateArgoSyncSnapshot(ctx, db.UpdateArgoSyncSnapshotParams{
		DeploymentID: request.DeploymentID, SnapshotJson: string(data),
	})
	if err == nil && n != 1 {
		return argocd.ErrChanged
	}
	return err
}

func (r *Repository) ConfirmArgoPackageApplication(
	ctx context.Context,
	id int64,
	app argocd.ManagedApplication,
) error {
	return r.confirmArgoPackageApplicationAtPhase(
		ctx,
		id,
		app,
		"application_writing",
	)
}

// ConfirmArgoPackageRecovery binds a proven cancelled create without a write intent.
func (r *Repository) ConfirmArgoPackageRecovery(
	ctx context.Context, id int64, app argocd.ManagedApplication,
) error {
	return r.confirmArgoPackageApplicationAtPhase(
		ctx,
		id,
		app,
		"application_ready",
	)
}

func (r *Repository) confirmArgoPackageApplicationAtPhase(
	ctx context.Context, id int64, app argocd.ManagedApplication, phase string,
) error {
	return r.withArgoPackageLock(
		ctx,
		id,
		func(ctx context.Context, q *db.Queries, deployment db.Deployment, request db.ArgocdSyncRequest, op db.ArgocdPackageOperation) error {
			if op.Phase != phase || request.State == "finished" {
				return argocd.ErrChanged
			}
			if phase == "application_ready" {
				if deployment.Status != "running" ||
					request.CancelRequested != 0 {
					return argocd.ErrChanged
				}
				op.WriteUid = app.Application.UID
			}
			return r.confirmArgoPackageApplication(
				ctx,
				q,
				deployment,
				request,
				op,
				app,
			)
		},
	)
}

func (r *Repository) confirmArgoPackageApplication(
	ctx context.Context,
	q *db.Queries,
	deployment db.Deployment,
	request db.ArgocdSyncRequest,
	op db.ArgocdPackageOperation,
	app argocd.ManagedApplication,
) error {
	id := deployment.ID
	bundle, err := q.GetArgoPackageBundle(ctx, op.BundleID)
	if err != nil {
		return err
	}
	bound, err := argoPackageConnectionIdentity(ctx, q, bundle)
	if err != nil {
		return err
	}
	definition, err := r.validateArgoPackageAcknowledgement(
		ctx,
		q,
		bundle,
		request,
		op,
		app,
	)
	if err != nil {
		return err
	}
	if definition.ReplacesUID != "" {
		if bound.UID != definition.ReplacesUID ||
			app.Application.UID == bound.UID {
			return argocd.ErrChanged
		}
		if err := q.InvalidateReadyArgoSyncRequests(ctx,
			db.InvalidateReadyArgoSyncRequestsParams{
				ProjectID: bundle.ProjectID, EnvironmentID: bundle.EnvironmentID,
			}); err != nil {
			return err
		}
	} else if bound.UID != "" && bound.UID != app.Application.UID {
		return argocd.ErrChanged
	}
	identity, _ := json.Marshal(app.Application.Identity)
	if err := q.BindArgoPackageUID(ctx, db.BindArgoPackageUIDParams{
		ProjectID: bundle.ProjectID, EnvironmentID: bundle.EnvironmentID, IdentityJson: string(identity),
	}); err != nil {
		return err
	}
	if err := q.SetActiveArgoPackageBundle(ctx, db.SetActiveArgoPackageBundleParams{
		ProjectID: bundle.ProjectID, EnvironmentID: bundle.EnvironmentID,
		OwnerKey: definition.Owner, ActiveBundleID: bundle.ID,
	}); err != nil {
		return err
	}
	var checkpoint argocd.Snapshot
	if json.Unmarshal([]byte(request.SnapshotJson), &checkpoint) != nil {
		return argocd.ErrChanged
	}
	checkpoint.Identity = app.Application.Identity
	checkpoint.Fingerprint = app.Application.Fingerprint
	checkpoint.Revisions = []string{bundle.ChartVersion}
	snapshot, _ := json.Marshal(checkpoint)
	n, err := q.UpdateArgoSyncSnapshot(
		ctx,
		db.UpdateArgoSyncSnapshotParams{
			DeploymentID: deployment.ID,
			SnapshotJson: string(snapshot),
		},
	)
	if err != nil {
		return err
	}
	if n != 1 {
		return argocd.ErrChanged
	}
	if _, err := q.UpdateArgoSyncObservation(ctx, db.UpdateArgoSyncObservationParams{DeploymentID: id, State: "submitting", Phase: "Application configured", LastCheckedAt: time.Now().Unix()}); err != nil {
		return err
	}
	_, err = q.AdvanceArgoPackageOperation(
		ctx,
		db.AdvanceArgoPackageOperationParams{
			DeploymentID:  id,
			ExpectedPhase: op.Phase,
			NextPhase:     "configured",
		},
	)
	return err
}

func (r *Repository) validateArgoPackageAcknowledgement(
	ctx context.Context,
	q *db.Queries,
	bundle db.ArgocdPackageBundle,
	request db.ArgocdSyncRequest,
	op db.ArgocdPackageOperation,
	app argocd.ManagedApplication,
) (argocd.ManagedDefinition, error) {
	var definition argocd.ManagedDefinition
	var before argocd.ManagedCheckpoint
	if json.Unmarshal([]byte(bundle.DefinitionJson), &definition) != nil ||
		json.Unmarshal([]byte(bundle.BeforeJson), &before) != nil {
		return definition, argocd.ErrChanged
	}
	if op.Phase == "application_ready" &&
		(definition.ReplacesUID == "" || before.UID == "") {
		return definition, argocd.ErrChanged
	}
	config, err := r.decryptArgoConfig(request.ConfigCiphertext)
	if err != nil {
		return definition, err
	}
	client, err := argocd.NewClient(config)
	if err != nil {
		return definition, err
	}
	defer client.Close()
	if !client.ManagedMatches(app, definition) {
		return definition, argocd.ErrChanged
	}
	if op.WriteUid == ArgoPackageCreateIntent {
		source, err := q.GetArgoPackageSourceByKey(ctx, bundle.SourceKey)
		if err != nil {
			return definition, err
		}
		if app.MatchesCreateOperation(
			request.OperationKey,
			source.CredentialHash,
		) {
			return definition, nil
		}
	} else {
		if expectedUID := cmp.Or(op.WriteUid, before.UID); expectedUID != "" &&
			expectedUID != app.Application.UID {
			return definition, argocd.ErrChanged
		}
		if definition.ReplacesUID == "" {
			return definition, nil
		}
		if before.UID == "" || app.Checkpoint != before {
			return definition, argocd.ErrChanged
		}
	}
	settings, err := q.GetArgoPackageConfig(ctx, db.GetArgoPackageConfigParams{
		ProjectID: bundle.ProjectID, EnvironmentID: bundle.EnvironmentID,
	})
	if err != nil {
		return definition, err
	}
	if settings.ActiveBundleID != "" && definition.ReplacesUID == "" {
		return definition, argocd.ErrChanged
	}
	err = r.checkCancelledArgoPackageCreate(ctx, q, client, app, settings)
	if errors.Is(err, ErrArgoManaged) {
		err = argocd.ErrChanged
	}
	return definition, err
}

func (r *Repository) CancelArgoPackageBeforeSync(
	ctx context.Context,
	id int64,
) (bool, error) {
	claimed := false
	var (
		cancelledDep db.Deployment
		finishedAt   int64
	)
	err := r.withArgoPackageLock(
		ctx,
		id,
		func(ctx context.Context, q *db.Queries, deployment db.Deployment, request db.ArgocdSyncRequest, op db.ArgocdPackageOperation) error {
			var err error
			claimed = false
			claimed, err = cancelArgoSetup(ctx, q, deployment, request, op)
			if err != nil || !claimed {
				return err
			}
			cancelledDep = deployment
			finishedAt, err = q.CurrentUnixTime(ctx)
			if err != nil {
				return err
			}
			return advanceEnvironmentQueue(ctx, q, deployment.EnvironmentID)
		},
	)
	if claimed && err == nil &&
		!isTerminalDeploymentStatus(cancelledDep.Status) {
		r.recordDeploymentCompleted(
			cancelledDep.Kind,
			cancelledDep.Operation,
			"cancelled",
			cancelledDep.StartedAt,
			finishedAt,
		)
	}
	return claimed && err == nil, err
}

func cancelArgoSetup(
	ctx context.Context, q *db.Queries, deployment db.Deployment,
	request db.ArgocdSyncRequest, op db.ArgocdPackageOperation,
) (bool, error) {
	if deployment.Status != "running" || request.CancelRequested == 0 ||
		request.State == "finished" {
		return false, nil
	}
	// A late create cannot overwrite an existing resource or start sync.
	// An update must settle before another deployment can change the app.
	phase := "Cancelled"
	switch op.Phase {
	case "application_writing":
		if op.WriteUid != ArgoPackageCreateIntent {
			// An older create must retain its original read-back path.
			return false, nil
		}
		phase = "Application creation cancelled"
	case "ready", "project_ready", "project_writing", "repository_ready",
		"repository_writing", "application_ready", "configured", "cancelled":
	default:
		return false, nil
	}
	n, err := q.AdvanceArgoPackageOperation(
		ctx,
		db.AdvanceArgoPackageOperationParams{
			DeploymentID: deployment.ID, ExpectedPhase: op.Phase, NextPhase: "cancelled",
		},
	)
	if err != nil || n != 1 {
		return false, err
	}
	return true, finishArgoSetupCancellation(ctx, q, deployment.ID, phase)
}

func finishArgoSetupCancellation(
	ctx context.Context, q *db.Queries, id int64, phase string,
) error {
	n, err := q.UpdateArgoSyncObservation(
		ctx,
		db.UpdateArgoSyncObservationParams{
			DeploymentID: id, State: "finished", Phase: phase, LastCheckedAt: time.Now().Unix(),
		},
	)
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrDeploymentQueueConflict
	}
	n, err = q.CancelStepDeployment(ctx, id)
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrDeploymentQueueConflict
	}
	if err := q.FinishDeploymentVerification(ctx, db.FinishDeploymentVerificationParams{
		DeploymentID: id, Status: "cancelled",
	}); err != nil {
		return err
	}
	locked, err := q.LockDeploymentLogStream(ctx, id)
	if err != nil {
		return err
	}
	if locked != 1 {
		return sql.ErrNoRows
	}
	_, err = q.CreateDeploymentLog(ctx, db.CreateDeploymentLogParams{
		DeploymentID: id,
		StepName: sql.NullString{
			String: "ArgoCD synchronization",
			Valid:  true,
		},
		Line: "Deployment cancelled before synchronization. Completed Application setup remains in ArgoCD.",
	})
	return err
}

func (r *Repository) StopArgoPackagePhase(
	ctx context.Context,
	id int64,
	expected string,
) (bool, error) {
	claimed := false
	err := r.withArgoPackageLock(
		ctx,
		id,
		func(ctx context.Context, q *db.Queries, _ db.Deployment, request db.ArgocdSyncRequest, op db.ArgocdPackageOperation) error {
			if request.State == "finished" || op.Phase != expected ||
				!slices.Contains(
					[]string{
						"ready",
						"project_ready",
						"repository_ready",
						"application_ready",
						"configured",
					},
					expected,
				) {
				return nil
			}
			n, err := q.AdvanceArgoPackageOperation(
				ctx,
				db.AdvanceArgoPackageOperationParams{
					DeploymentID:  id,
					ExpectedPhase: expected,
					NextPhase:     "stopped",
				},
			)
			claimed = n == 1
			return err
		},
	)
	return claimed, err
}
