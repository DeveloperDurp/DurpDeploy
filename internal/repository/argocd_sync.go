package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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

const ArgoSyncOperation = "argocd_sync"

var ErrArgoOperation = errors.New(
	"use the project's ArgoCD sync action for this deployment",
)

var ErrArgoPending = errors.New(
	"ArgoCD operation completion is unconfirmed; the queue remains blocked",
)

var ErrArgoEnvironment = errors.New(
	"ArgoCD sync must use the environment bound to this connection",
)

var ErrArgoPromotion = errors.New(
	"the project lifecycle blocks this deployment",
)

var ErrArgoHistory = errors.New(
	"ArgoCD synchronization history is retained; this project or release cannot be deleted",
)

// swagger:model ArgoSyncInput
type ArgoSyncInput struct {
	PlanID             string   `json:"plan_id,omitempty"`
	ReleaseID          int64    `json:"release_id"`
	EnvironmentID      int64    `json:"environment_id"`
	ConnectionRevision int64    `json:"connection_revision"`
	Fingerprint        string   `json:"fingerprint"`
	Revisions          []string `json:"revisions"`
	ActorID            int64    `json:"-"`
}

// swagger:model ArgoSyncPlan
type ArgoSyncPlan struct {
	ConnectionRevision int64           `json:"connection_revision"`
	Fingerprint        string          `json:"fingerprint"`
	EnvironmentID      int64           `json:"environment_id"`
	EnvironmentName    string          `json:"environment_name"`
	Snapshot           argocd.Snapshot `json:"snapshot"`
	Warnings           []string        `json:"warnings,omitempty"`
}

func (r *Repository) ArgoSyncPlan(
	ctx context.Context,
	projectID int64,
	environmentID ...int64,
) (ArgoSyncPlan, error) {
	config, row, err := r.ArgoConfig(ctx, projectID, environmentID...)
	if err != nil {
		return ArgoSyncPlan{}, err
	}
	target := db.GetArgoPackageConfigParams{
		ProjectID:     projectID,
		EnvironmentID: row.EnvironmentID,
	}
	if _, err := r.Queries.GetArgoPackageConfig(ctx, target); err == nil {
		return ArgoSyncPlan{}, argocd.ErrChanged
	} else if !errors.Is(err, sql.ErrNoRows) {
		return ArgoSyncPlan{}, err
	}
	environment, err := r.Queries.GetEnvironment(ctx, row.EnvironmentID)
	if err != nil {
		return ArgoSyncPlan{}, err
	}
	client, err := argocd.NewClient(config)
	if err != nil {
		return ArgoSyncPlan{}, err
	}
	defer client.Close()
	warnings, err := client.CheckApplicationPermissions(ctx, "get", "sync")
	if err != nil {
		return ArgoSyncPlan{}, err
	}
	app, err := r.ReadArgoApplication(ctx, projectID, true, row.EnvironmentID)
	if err != nil {
		return ArgoSyncPlan{}, err
	}
	snapshot, err := app.Snapshot()
	if err != nil {
		return ArgoSyncPlan{}, err
	}
	warnings = append(warnings, client.ReviewSyncOverride(ctx, app)...)
	return ArgoSyncPlan{
		ConnectionRevision: row.Revision,
		Fingerprint:        argoPlanFingerprint(row, snapshot),
		EnvironmentID:      row.EnvironmentID,
		EnvironmentName:    environment.Name,
		Snapshot:           snapshot,
		Warnings:           warnings,
	}, nil
}

func argoPlanFingerprint(
	connection db.ArgocdConnection,
	snapshot argocd.Snapshot,
) string {
	// Randomized ciphertext binds a plan to this saved connection even after
	// unlink/recreate. Admitted requests retain their separate spec snapshot.
	encoded, _ := json.Marshal([]any{
		connection.ConfigCiphertext, connection.EnvironmentID, snapshot,
	})
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func (r *Repository) CreateArgoSync(
	ctx context.Context,
	projectID int64,
	input ArgoSyncInput,
	request IdempotencyRequest,
) (DeploymentResult, error) {
	if input.PlanID != "" {
		return r.createArgoPackageSync(ctx, projectID, input, request)
	}
	target := db.GetArgoPackageConfigParams{
		ProjectID:     projectID,
		EnvironmentID: input.EnvironmentID,
	}
	if _, err := r.Queries.GetArgoPackageConfig(ctx, target); err == nil {
		return DeploymentResult{}, argocd.ErrChanged
	} else if !errors.Is(err, sql.ErrNoRows) {
		return DeploymentResult{}, err
	}
	if input.ReleaseID <= 0 || input.EnvironmentID <= 0 || input.ActorID <= 0 ||
		input.ConnectionRevision <= 0 {
		return DeploymentResult{}, argocd.ErrInvalid
	}
	config, row, err := r.ArgoConfig(ctx, projectID, input.EnvironmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return DeploymentResult{}, ErrArgoEnvironment
	}
	if err != nil {
		return DeploymentResult{}, err
	}
	if row.Revision != input.ConnectionRevision {
		return DeploymentResult{}, argocd.ErrChanged
	}
	if row.EnvironmentID != input.EnvironmentID {
		return DeploymentResult{}, ErrArgoEnvironment
	}
	app, err := r.ReadArgoApplication(ctx, projectID, true, input.EnvironmentID)
	if err != nil {
		return DeploymentResult{}, err
	}
	snapshot, err := app.Snapshot()
	if err != nil {
		return DeploymentResult{}, err
	}
	if argoPlanFingerprint(row, snapshot) != input.Fingerprint ||
		!slices.Equal(snapshot.Revisions, input.Revisions) {
		return DeploymentResult{}, argocd.ErrChanged
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return DeploymentResult{}, err
	}
	ciphertext, err := r.encryptArgoConfig(config)
	if err != nil {
		return DeploymentResult{}, err
	}
	return r.admitArgoSync(
		ctx,
		projectID,
		input,
		request,
		snapshot,
		db.CreateArgoSyncRequestParams{
			ConfigCiphertext: ciphertext, ConfigKey: config.Key(),
			SnapshotJson: string(encoded), ActorID: input.ActorID,
		},
	)
}

func (r *Repository) admitArgoSync(
	ctx context.Context,
	projectID int64,
	input ArgoSyncInput,
	request IdempotencyRequest,
	snapshot argocd.Snapshot,
	syncRequest db.CreateArgoSyncRequestParams,
) (DeploymentResult, error) {
	var result DeploymentResult
	err := withSQLiteBusyRetry(ctx, func() error {
		return r.withQueueTx(
			ctx,
			func(ctx context.Context, q *db.Queries) error {
				status, err := argoSyncAdmission(
					ctx,
					q,
					projectID,
					input,
					snapshot,
					request,
				)
				if err != nil {
					return err
				}
				result, err = r.createDeploymentWithSteps(
					ctx,
					q,
					db.CreateDeploymentParams{
						ReleaseID: input.ReleaseID, EnvironmentID: input.EnvironmentID, Status: status},
					nil,
					"[]",
					"",
					ArgoSyncOperation,
				)
				if err != nil {
					return err
				}
				syncRequest.DeploymentID = result.Deployment.ID
				syncRequest.OperationKey = uuid.NewString()
				syncRequest.CreatedAt = time.Now().Unix()
				if err := q.CreateArgoSyncRequest(ctx, syncRequest); err != nil {
					return err
				}
				return request.Complete(ctx, q, result.Deployment)
			},
		)
	})
	return result, err
}

func lockArgoSyncRelease(
	ctx context.Context,
	q *db.Queries,
	projectID int64,
	input ArgoSyncInput,
) (db.Release, error) {
	if n, err := q.LockDeploymentEnvironment(ctx, input.EnvironmentID); err != nil {
		return db.Release{}, err
	} else if n != 1 {
		return db.Release{}, sql.ErrNoRows
	}
	// Match release refresh's project-before-release lock order.
	if n, err := q.LockProject(ctx, projectID); err != nil {
		return db.Release{}, err
	} else if n != 1 {
		return db.Release{}, sql.ErrNoRows
	}
	if err := lockRelease(ctx, q, input.ReleaseID); err != nil {
		return db.Release{}, err
	}
	release, err := q.GetRelease(ctx, input.ReleaseID)
	if err != nil {
		return release, err
	}
	if release.ProjectID != projectID || release.Kind != "deployment" {
		return release, sql.ErrNoRows
	}
	return release, nil
}

func argoSyncAdmission(
	ctx context.Context,
	q *db.Queries,
	projectID int64,
	input ArgoSyncInput,
	snapshot argocd.Snapshot,
	request IdempotencyRequest,
) (string, error) {
	if err := request.Claim(ctx, q); err != nil {
		return "", err
	}
	release, err := lockArgoSyncRelease(ctx, q, projectID, input)
	if err != nil {
		return "", err
	}
	connection, err := q.GetArgoConnectionForEnvironment(ctx, argoTargetKey{
		ProjectID: projectID, EnvironmentID: input.EnvironmentID,
	})
	if err != nil {
		return "", err
	}
	if connection.Revision != input.ConnectionRevision {
		return "", argocd.ErrChanged
	}
	if connection.EnvironmentID != input.EnvironmentID {
		return "", ErrArgoEnvironment
	}
	if argoPlanFingerprint(connection, snapshot) != input.Fingerprint {
		return "", argocd.ErrChanged
	}
	project, err := q.GetProject(ctx, projectID)
	if err != nil {
		return "", err
	}
	blocked, reason, approval, err := gate.CheckArgoAndApproval(
		ctx, q, project, release, input.EnvironmentID, nil,
	)
	if err != nil {
		return "", err
	}
	if blocked {
		return "", fmt.Errorf("%w. %s", ErrArgoPromotion, reason)
	}
	if approval {
		return "pending_approval", nil
	}
	return "pending", nil
}

func (r *Repository) ArgoSyncClient(
	ctx context.Context,
	deployment db.Deployment,
	request db.ArgocdSyncRequest,
) (*argocd.Client, argocd.Snapshot, error) {
	var snapshot argocd.Snapshot
	if json.Unmarshal([]byte(request.SnapshotJson), &snapshot) != nil {
		return nil, snapshot, argocd.ErrChanged
	}
	config, err := r.decryptArgoConfig(request.ConfigCiphertext)
	if err != nil {
		return nil, snapshot, err
	}
	if config.Key() != request.ConfigKey {
		return nil, snapshot, argocd.ErrChanged
	}
	release, err := r.Queries.GetRelease(ctx, deployment.ReleaseID)
	if err != nil {
		return nil, snapshot, err
	}
	current, row, err := r.ArgoConfig(
		ctx,
		release.ProjectID,
		deployment.EnvironmentID,
	)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, snapshot, err
	}
	if err == nil && current.Key() == request.ConfigKey {
		if request.State == "ready" &&
			row.EnvironmentID != deployment.EnvironmentID {
			return nil, snapshot, argocd.ErrChanged
		}
		identity, err := argoIdentity(row)
		if err != nil || identity != snapshot.Identity {
			return nil, snapshot, argocd.ErrChanged
		}
		config = current // A replacement token stays with the same endpoint.
	} else if request.State == "ready" {
		return nil, snapshot, argocd.ErrChanged
	}
	client, err := argocd.NewClient(config)
	return client, snapshot, err
}

// ClaimArgoSyncSubmission serializes the final connection check with save and
// unlink. No network request runs while the project lock is held.
func (r *Repository) ClaimArgoSyncSubmission(
	ctx context.Context,
	id int64,
) (bool, error) {
	claimed := false
	err := withSQLiteBusyRetry(ctx, func() error {
		claimed = false
		return r.withQueueTx(
			ctx,
			func(ctx context.Context, q *db.Queries) error {
				var err error
				claimed, err = r.claimArgoSyncSubmission(ctx, q, id)
				return err
			},
		)
	})
	return claimed, err
}

func (r *Repository) claimArgoSyncSubmission(
	ctx context.Context,
	q *db.Queries,
	id int64,
) (bool, error) {
	deployment, err := q.GetDeployment(ctx, id)
	if err != nil {
		return false, err
	}
	if deployment.Operation != ArgoSyncOperation {
		return false, ErrArgoOperation
	}
	if _, err := q.LockDeploymentEnvironment(ctx, deployment.EnvironmentID); err != nil {
		return false, err
	}
	release, err := q.GetRelease(ctx, deployment.ReleaseID)
	if err != nil {
		return false, err
	}
	if _, err := q.LockProject(ctx, release.ProjectID); err != nil {
		return false, err
	}
	request, err := q.GetArgoSyncRequest(ctx, id)
	if err != nil {
		return false, err
	}
	if request.State != "ready" {
		return false, nil
	}
	connection, err := q.GetArgoConnectionForEnvironment(ctx, argoTargetKey{
		ProjectID: release.ProjectID, EnvironmentID: deployment.EnvironmentID,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, argocd.ErrChanged
	}
	if err != nil {
		return false, err
	}
	if err := r.checkArgoSubmission(
		ctx, q, connection, deployment, request,
	); err != nil {
		return false, err
	}
	changed, err := q.SubmitArgoSyncRequest(ctx, id)
	return changed == 1, err
}

func (r *Repository) checkArgoSubmission(
	ctx context.Context,
	q *db.Queries,
	connection db.ArgocdConnection,
	deployment db.Deployment,
	request db.ArgocdSyncRequest,
) error {
	config, err := r.argoConnectionConfig(ctx, q, connection)
	if err != nil {
		return err
	}
	identity, err := argoIdentity(connection)
	if err != nil {
		return err
	}
	var snapshot argocd.Snapshot
	if json.Unmarshal([]byte(request.SnapshotJson), &snapshot) != nil {
		return argocd.ErrChanged
	}
	if connection.EnvironmentID != deployment.EnvironmentID ||
		config.Key() != request.ConfigKey || identity != snapshot.Identity {
		return argocd.ErrChanged
	}
	return nil
}

func (r *Repository) RequestArgoCancellation(
	ctx context.Context,
	deploymentID int64,
) (bool, error) {
	deployment, err := r.Queries.GetDeployment(ctx, deploymentID)
	if err != nil || deployment.Operation != ArgoSyncOperation {
		return false, err
	}
	var (
		cancelledSetup bool
		cancelledDep   db.Deployment
		finishedAt     int64
	)
	err = r.WithDeploymentTx(
		ctx,
		deploymentID,
		func(ctx context.Context, q *db.Queries) error {
			cancelledSetup = false
			release, err := q.GetRelease(ctx, deployment.ReleaseID)
			if err != nil {
				return err
			}
			if _, err := q.LockProject(ctx, release.ProjectID); err != nil {
				return err
			}
			changed, err := q.CancelArgoSyncRequest(ctx, deploymentID)
			if err != nil {
				return err
			}
			if changed != 1 {
				return ErrDeploymentQueueConflict
			}
			err = lockedArgoPackageOperation(
				ctx,
				q,
				deploymentID,
				func(ctx context.Context, q *db.Queries, deployment db.Deployment, request db.ArgocdSyncRequest, op db.ArgocdPackageOperation) error {
					var err error
					cancelledSetup, err = cancelArgoSetup(
						ctx,
						q,
						deployment,
						request,
						op,
					)
					if err != nil || !cancelledSetup {
						return err
					}
					cancelledDep = deployment
					finishedAt, err = q.CurrentUnixTime(ctx)
					return err
				},
			)
			if errors.Is(err, sql.ErrNoRows) {
				return nil // Existing-source connections have no package operation.
			}
			return err
		},
	)
	if err == nil && cancelledSetup &&
		!isTerminalDeploymentStatus(cancelledDep.Status) {
		r.recordDeploymentCompleted(
			cancelledDep.Kind,
			cancelledDep.Operation,
			"cancelled",
			cancelledDep.StartedAt,
			finishedAt,
		)
	}
	return true, err
}

// swagger:model ArgoSyncRecord
type ArgoSyncRecord struct {
	DeploymentID          int64           `json:"deployment_id"`
	EnvironmentID         int64           `json:"environment_id"`
	Status                string          `json:"status"`
	State                 string          `json:"state"`
	Phase                 string          `json:"phase"`
	CancellationRequested bool            `json:"cancellation_requested"`
	LastCheckedAt         int64           `json:"last_checked_at"`
	Snapshot              argocd.Snapshot `json:"snapshot"`
}

func (r *Repository) ArgoSyncRecord(
	ctx context.Context,
	projectID, deploymentID int64,
) (ArgoSyncRecord, error) {
	deployment, err := r.Queries.GetDeployment(ctx, deploymentID)
	if err != nil {
		return ArgoSyncRecord{}, err
	}
	release, err := r.Queries.GetRelease(ctx, deployment.ReleaseID)
	if err != nil {
		return ArgoSyncRecord{}, err
	}
	if release.ProjectID != projectID ||
		deployment.Operation != ArgoSyncOperation {
		return ArgoSyncRecord{}, sql.ErrNoRows
	}
	request, err := r.Queries.GetArgoSyncRequest(ctx, deploymentID)
	if err != nil {
		return ArgoSyncRecord{}, err
	}
	var snapshot argocd.Snapshot
	if json.Unmarshal([]byte(request.SnapshotJson), &snapshot) != nil {
		return ArgoSyncRecord{}, argocd.ErrChanged
	}
	return ArgoSyncRecord{
		DeploymentID:          deploymentID,
		EnvironmentID:         deployment.EnvironmentID,
		Status:                deployment.Status,
		State:                 request.State,
		Phase:                 request.Phase,
		CancellationRequested: request.CancelRequested != 0,
		LastCheckedAt:         request.LastCheckedAt,
		Snapshot:              snapshot,
	}, nil
}
