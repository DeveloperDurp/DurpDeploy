package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/db"
	"durpdeploy/internal/stepdefinition"
)

const (
	ArtifactDecisionManual             = "manual"
	ArtifactDecisionAutomaticNoChanges = "automatic_no_changes"
	ArtifactDecisionReasonNoChanges    = "terraform_plan_no_changes"
	AuditActionArtifactApprovalSkipped = "artifact_approval_skipped"
)

func (r *Repository) BeginArtifactGateRun(
	ctx context.Context,
	deploymentID int64,
) (db.ArtifactGateRun, bool, error) {
	run, err := r.Queries.GetArtifactGateRun(ctx, deploymentID)
	if errors.Is(err, sql.ErrNoRows) {
		return run, false, nil
	}
	if err != nil {
		return run, true, err
	}
	err = r.WithDeploymentTx(
		ctx,
		deploymentID,
		func(ctx context.Context, q *db.Queries) error {
			if _, err := q.LockArtifactGateDeployment(
				ctx,
				deploymentID,
			); err != nil {
				return err
			}
			run, err = q.GetArtifactGateRun(ctx, deploymentID)
			if err != nil {
				return err
			}
			n, err := q.ClaimArtifactGateRun(ctx, deploymentID)
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrArtifactGate
			}
			started, err := startLocalDeployment(ctx, q, deploymentID)
			if err != nil {
				return err
			}
			if !started {
				return ErrArtifactGate
			}
			return nil
		},
	)
	return run, true, err
}

func (r *Repository) PauseArtifactGate(
	ctx context.Context,
	deploymentID, nextStep int64,
) error {
	return r.WithDeploymentTx(
		ctx,
		deploymentID,
		func(ctx context.Context, q *db.Queries) error {
			n, err := q.PauseArtifactGateDeployment(ctx, deploymentID)
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrArtifactGate
			}
			return q.AdvanceArtifactGateRun(
				ctx,
				db.AdvanceArtifactGateRunParams{
					DeploymentID: deploymentID,
					NextStep:     nextStep,
				},
			)
		},
	)
}

func (r *Repository) ApproveArtifact(
	ctx context.Context,
	deploymentID, stepIndex, revision, userID int64,
	checksum string,
) error {
	verified, err := r.Queries.GetArtifactGate(ctx, db.GetArtifactGateParams{
		DeploymentID: deploymentID, StepIndex: stepIndex,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return ErrArtifactGate
	}
	if err != nil {
		return err
	}
	if verified.Status != "awaiting" || verified.Revision != revision ||
		verified.ArtifactSha256 != checksum {
		return ErrArtifactGate
	}
	now, err := r.Queries.CurrentUnixTime(ctx)
	if err != nil {
		return err
	}
	if verified.ExpiresAt <= now {
		return ErrArtifactGate
	}
	// Chunks are immutable. Scan without a write lock, then recheck identity.
	if err := r.WriteArtifactGateBundle(
		ctx,
		r.Queries,
		verified,
		io.Discard,
	); err != nil {
		return err
	}
	return r.WithDeploymentTx(
		ctx,
		deploymentID,
		func(ctx context.Context, q *db.Queries) error {
			if _, err := q.LockArtifactGateDeployment(
				ctx,
				deploymentID,
			); err != nil {
				return err
			}
			deployment, err := q.GetDeployment(ctx, deploymentID)
			if err != nil {
				return err
			}
			if deployment.Status != "awaiting_artifact_approval" {
				return ErrArtifactGate
			}
			gate, err := q.GetArtifactGate(
				ctx,
				db.GetArtifactGateParams{
					DeploymentID: deploymentID,
					StepIndex:    stepIndex,
				},
			)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrArtifactGate
			}
			if err != nil {
				return err
			}
			now, err := q.CurrentUnixTime(ctx)
			if err != nil {
				return err
			}
			if gate.Status != "awaiting" || gate.Revision != revision ||
				gate.ArtifactSha256 != checksum ||
				gate.BundleSha256 != verified.BundleSha256 || gate.BundleSize != verified.BundleSize ||
				gate.ExpiresAt <= now {
				return ErrArtifactGate
			}
			n, err := q.ApproveArtifactGate(
				ctx,
				db.ApproveArtifactGateParams{
					DeploymentID:   deploymentID,
					StepIndex:      stepIndex,
					Revision:       revision,
					ArtifactSha256: checksum,
					Now:            now,
					ApprovedBy: sql.NullInt64{
						Int64: userID,
						Valid: true,
					},
					ApprovedAt: sql.NullInt64{Int64: now, Valid: true},
				},
			)
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrArtifactGate
			}
			n, err = q.ResumeArtifactGateDeployment(ctx, deploymentID)
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrArtifactGate
			}
			return nil
		},
	)
}

// AutoApproveNoChangeArtifact atomically skips manual approval for an eligible
// Terraform no-change gate without recording a human approver.
func (r *Repository) AutoApproveNoChangeArtifact(
	ctx context.Context,
	deploymentID, stepIndex, revision int64,
	checksum string,
) error {
	verified, err := r.Queries.GetArtifactGate(ctx, db.GetArtifactGateParams{
		DeploymentID: deploymentID, StepIndex: stepIndex,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return ErrArtifactGate
	}
	if err != nil {
		return err
	}
	if verified.Status != "awaiting" || verified.Revision != revision ||
		verified.ArtifactSha256 != checksum ||
		verified.NoChangeClassification != artifact.ClassificationNoChanges {
		return ErrArtifactGate
	}
	now, err := r.Queries.CurrentUnixTime(ctx)
	if err != nil {
		return err
	}
	if verified.ExpiresAt <= now {
		return ErrArtifactGate
	}
	if err := r.verifyAutoApproveStepSnapshot(
		ctx,
		r.Queries,
		deploymentID,
		stepIndex,
		verified.ArtifactPath,
	); err != nil {
		return err
	}
	// Chunks are immutable. Verify bundle integrity before taking the lock.
	if err := r.WriteArtifactGateBundle(
		ctx,
		r.Queries,
		verified,
		io.Discard,
	); err != nil {
		return err
	}
	return r.WithDeploymentTx(
		ctx,
		deploymentID,
		func(ctx context.Context, q *db.Queries) error {
			if _, err := q.LockArtifactGateDeployment(
				ctx,
				deploymentID,
			); err != nil {
				return err
			}
			deployment, err := q.GetDeployment(ctx, deploymentID)
			if err != nil {
				return err
			}
			if deployment.Status != "awaiting_artifact_approval" {
				return ErrArtifactGate
			}
			if err := r.verifyAutoApproveStepSnapshot(
				ctx,
				q,
				deploymentID,
				stepIndex,
				verified.ArtifactPath,
			); err != nil {
				return err
			}
			gate, err := q.GetArtifactGate(
				ctx,
				db.GetArtifactGateParams{
					DeploymentID: deploymentID,
					StepIndex:    stepIndex,
				},
			)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrArtifactGate
			}
			if err != nil {
				return err
			}
			now, err := q.CurrentUnixTime(ctx)
			if err != nil {
				return err
			}
			if gate.Status != "awaiting" || gate.Revision != revision ||
				gate.ArtifactSha256 != checksum ||
				gate.BundleSha256 != verified.BundleSha256 ||
				gate.BundleSize != verified.BundleSize ||
				gate.NoChangeClassification != artifact.ClassificationNoChanges ||
				gate.ExpiresAt <= now {
				return ErrArtifactGate
			}
			n, err := q.AutoApproveArtifactGate(
				ctx,
				db.AutoApproveArtifactGateParams{
					DeploymentID:   deploymentID,
					StepIndex:      stepIndex,
					Revision:       revision,
					ArtifactSha256: checksum,
					DecisionReason: ArtifactDecisionReasonNoChanges,
					Now:            now,
					ApprovedAt:     sql.NullInt64{Int64: now, Valid: true},
				},
			)
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrArtifactGate
			}
			n, err = q.ResumeArtifactGateDeployment(ctx, deploymentID)
			if err != nil {
				return err
			}
			if n != 1 {
				return ErrArtifactGate
			}
			return recordArtifactApprovalSkippedAudit(
				ctx,
				q,
				deploymentID,
				stepIndex,
				revision,
				checksum,
				gate.ClassificationReason,
			)
		},
	)
}

func (r *Repository) verifyAutoApproveStepSnapshot(
	ctx context.Context,
	q *db.Queries,
	deploymentID, stepIndex int64,
	artifactPath string,
) error {
	steps, err := q.ListDeploymentSteps(ctx, deploymentID)
	if err != nil {
		return err
	}
	if stepIndex < 0 || stepIndex >= int64(len(steps)) {
		return ErrArtifactGate
	}
	step := steps[stepIndex]
	if step.StepIndex != stepIndex ||
		step.Included != 1 ||
		(step.Kind != "" && step.Kind != stepdefinition.Script) ||
		step.ExecutionTarget != "local" ||
		step.SkipApprovalWhenNoChanges != 1 ||
		step.ApprovalReviewFormat != "terraform" ||
		step.ApprovalArtifactPath != artifactPath {
		return ErrArtifactGate
	}
	return nil
}

func recordArtifactApprovalSkippedAudit(
	ctx context.Context,
	q *db.Queries,
	deploymentID, stepIndex, revision int64,
	checksum, classificationReason string,
) error {
	encoded, err := json.Marshal(struct {
		StepIndex              int64  `json:"step_index"`
		Revision               int64  `json:"revision"`
		ArtifactSHA256         string `json:"artifact_sha256"`
		NoChangeClassification string `json:"no_change_classification"`
		ClassificationReason   string `json:"classification_reason"`
		DecisionKind           string `json:"decision_kind"`
		DecisionReason         string `json:"decision_reason"`
	}{
		StepIndex:              stepIndex,
		Revision:               revision,
		ArtifactSHA256:         checksum,
		NoChangeClassification: artifact.ClassificationNoChanges,
		ClassificationReason:   classificationReason,
		DecisionKind:           ArtifactDecisionAutomaticNoChanges,
		DecisionReason:         ArtifactDecisionReasonNoChanges,
	})
	if err != nil {
		return err
	}
	_, err = q.CreateAuditLog(ctx, db.CreateAuditLogParams{
		UserID:     sql.NullInt64{},
		Action:     AuditActionArtifactApprovalSkipped,
		EntityType: "deployment",
		EntityID:   sql.NullInt64{Int64: deploymentID, Valid: true},
		Details:    sql.NullString{String: string(encoded), Valid: true},
	})
	return err
}

// RecoverAutoApproveArtifactGates finds eligible no-change gates stranded in
// awaiting_artifact_approval and atomically transitions each single winner.
func (r *Repository) RecoverAutoApproveArtifactGates(
	ctx context.Context,
) ([]db.ListRecoverableAutoApproveArtifactGatesRow, error) {
	now, err := r.Queries.CurrentUnixTime(ctx)
	if err != nil {
		return nil, err
	}
	candidates, err := r.Queries.ListRecoverableAutoApproveArtifactGates(
		ctx,
		now,
	)
	if err != nil {
		return nil, err
	}
	recovered := make(
		[]db.ListRecoverableAutoApproveArtifactGatesRow,
		0,
		len(candidates),
	)
	for _, candidate := range candidates {
		err := r.AutoApproveNoChangeArtifact(
			ctx,
			candidate.DeploymentID,
			candidate.StepIndex,
			candidate.Revision,
			candidate.ArtifactSha256,
		)
		if err == nil {
			recovered = append(recovered, candidate)
			continue
		}
		if !errors.Is(err, ErrArtifactGate) {
			slog.Error(
				"recover automatic artifact gate approval",
				"deployment_id", candidate.DeploymentID,
				"step_index", candidate.StepIndex,
				"err", err,
			)
		}
	}
	return recovered, nil
}

func (r *Repository) RejectArtifact(
	ctx context.Context,
	deploymentID int64,
	status string,
) error {
	return r.rejectArtifact(ctx, deploymentID, status, nil)
}

func (r *Repository) RejectArtifactGate(
	ctx context.Context,
	deploymentID, stepIndex, revision int64,
	checksum string,
) error {
	return r.rejectArtifact(
		ctx,
		deploymentID,
		"rejected",
		func(q *db.Queries) error {
			gate, err := q.GetArtifactGate(
				ctx,
				db.GetArtifactGateParams{
					DeploymentID: deploymentID,
					StepIndex:    stepIndex,
				},
			)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrArtifactGate
			}
			if err != nil {
				return err
			}
			now, err := q.CurrentUnixTime(ctx)
			if err != nil {
				return err
			}
			if gate.Status != "awaiting" || gate.ExpiresAt <= now ||
				gate.Revision != revision ||
				gate.ArtifactSha256 != checksum {
				return ErrArtifactGate
			}
			return nil
		},
	)
}

func (r *Repository) rejectArtifact(
	ctx context.Context,
	deploymentID int64,
	status string,
	validate func(*db.Queries) error,
) error {
	if status != "rejected" && status != "cancelled" {
		return ErrArtifactGate
	}
	var (
		dep        db.Deployment
		finishedAt int64
	)
	err := r.WithDeploymentTx(
		ctx,
		deploymentID,
		func(ctx context.Context, q *db.Queries) error {
			if _, err := q.LockArtifactGateDeployment(
				ctx,
				deploymentID,
			); err != nil {
				return err
			}
			deployment, err := q.GetDeployment(ctx, deploymentID)
			if err != nil {
				return err
			}
			if deployment.Status != "awaiting_artifact_approval" {
				return ErrArtifactGate
			}
			if validate != nil {
				if err := validate(q); err != nil {
					return err
				}
			}
			now, err := q.CurrentUnixTime(ctx)
			if err != nil {
				return err
			}
			dep = deployment
			finishedAt = now
			if err := q.FinishArtifactGates(
				ctx,
				db.FinishArtifactGatesParams{
					DeploymentID: deploymentID,
					Status:       status,
				},
			); err != nil {
				return err
			}
			if err := q.UpdateDeploymentStatus(
				ctx,
				db.UpdateDeploymentStatusParams{
					ID:         deploymentID,
					Status:     status,
					FinishedAt: sql.NullInt64{Int64: now, Valid: true},
				},
			); err != nil {
				return err
			}
			return q.ReconcileTerminalVerifications(ctx)
		},
	)
	if err == nil {
		r.recordDeploymentCompleted(
			dep.Kind,
			dep.Operation,
			status,
			dep.StartedAt,
			finishedAt,
		)
	}
	return err
}

func (r *Repository) MaintainArtifactGates(ctx context.Context) error {
	var (
		expired    []db.ExpireArtifactGateDeploymentsRow
		finishedAt int64
	)
	err := r.WithQueueMaintenanceTx(
		ctx,
		func(ctx context.Context, q *db.Queries) error {
			expired = nil
			now, err := q.CurrentUnixTime(ctx)
			if err != nil {
				return err
			}
			finishedAt = now
			expired, err = q.ExpireArtifactGateDeployments(
				ctx,
				sql.NullInt64{Int64: now, Valid: true},
			)
			if err != nil {
				return err
			}
			if err := q.ExpireArtifactGates(ctx, now); err != nil {
				return err
			}
			if err := q.ReconcileTerminalVerifications(ctx); err != nil {
				return err
			}
			if err := q.CancelTerminalArtifactGates(ctx); err != nil {
				return err
			}
			return q.DeleteExpiredArtifactGateChunks(
				ctx,
				sql.NullInt64{Int64: now - 7*24*60*60, Valid: true},
			)
		},
	)
	if err == nil {
		for _, row := range expired {
			r.recordDeploymentCompleted(
				row.Kind,
				row.Operation,
				"expired",
				row.StartedAt,
				finishedAt,
			)
		}
	}
	return err
}
