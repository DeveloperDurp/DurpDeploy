package runner

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/staging"
	"durpdeploy/internal/stepdefinition"
)

const approvedMount = "/approved"

func (r *DeploymentRunner) stagingRestoreError(
	ctx context.Context, deploymentID int64, err error,
) error {
	if !errors.Is(err, staging.ErrInvalid) {
		return errors.Join(repository.ErrArtifactGate, err)
	}
	_, logErr := r.repo.Queries.CreateDeploymentLog(
		ctx,
		db.CreateDeploymentLogParams{
			DeploymentID: deploymentID,
			Line:         "Saved approval context does not satisfy the current staging policy",
		},
	)
	return errors.Join(repository.ErrArtifactGate, logErr, fmt.Errorf(
		"approval context does not satisfy the current staging policy: %w", err,
	))
}

type gateCaptureInfo struct {
	checksum       string
	revision       int64
	classification artifact.GateClassification
}

func (r *DeploymentRunner) captureArtifactGate(
	ctx context.Context,
	deploymentID, stepIndex int64,
	step deploymentStep,
	stage artifactStage,
) (captured gateCaptureInfo, result error) {
	if err := r.validateArtifactGateExport(ctx, stage.keeper); err != nil {
		return captured, err
	}
	file, err := artifact.OpenGateSpool(r.repo.ArtifactClient.TempDir)
	if err != nil {
		return captured, err
	}
	defer func() {
		result = artifact.SpoolCleanupError(ctx, result, file.Close())
	}()
	stdout, finish, err := r.startKeeperTarExport(ctx, stage.keeper)
	if err != nil {
		return captured, err
	}
	hash := sha256.New()
	checksum, review, classification, copyErr := artifact.CopyGateBundleWithLimits(
		ctx,
		stdout,
		staging.LimitWriter(
			io.MultiWriter(
				file,
				hash,
			),
			r.repo.ResourceLimits().Staging.ArchiveBytes,
		),
		step.ApprovalArtifactPath,
		step.ApprovalReviewPath,
		step.ApprovalReviewFormat,
		r.repo.ResourceLimits().Artifact,
	)
	if err := errors.Join(copyErr, finish()); err != nil {
		return captured, errors.Join(repository.ErrArtifactGate, err)
	}
	if _, err := staging.ReadWithLimits(ctx, file, r.repo.ResourceLimits().Staging); err != nil {
		return captured, errors.Join(
			repository.ErrArtifactGate,
			fmt.Errorf(
				"approval context does not satisfy the current staging policy: %w",
				err,
			),
		)
	}
	if _, err := file.Seek(0, 0); err != nil {
		return captured, err
	}
	info, err := file.Stat()
	if err != nil {
		return captured, err
	}
	encoded, err := json.Marshal(review)
	if err != nil {
		return captured, err
	}
	now, err := r.repo.Queries.CurrentUnixTime(ctx)
	if err != nil {
		return captured, err
	}
	if err := r.repo.SaveArtifactGate(ctx, db.CreateArtifactGateParams{
		DeploymentID:   deploymentID,
		StepIndex:      stepIndex,
		ArtifactPath:   step.ApprovalArtifactPath,
		ArtifactSha256: checksum,
		BundleSha256: hex.EncodeToString(
			hash.Sum(nil),
		),
		BundleSize:             info.Size(),
		Review:                 string(encoded),
		NoChangeClassification: classification.Classification,
		ClassificationReason:   classification.Reason,
		CreatedAt:              now,
		ExpiresAt:              now + 24*60*60,
	}, file); err != nil {
		return captured, err
	}
	return gateCaptureInfo{
		checksum:       checksum,
		revision:       1,
		classification: classification,
	}, nil
}

func (r *DeploymentRunner) restoreArtifactGate(
	ctx context.Context,
	deploymentID, stepIndex int64,
) (stage artifactStage, result error) {
	gate, err := r.repo.Queries.GetArtifactGate(
		ctx,
		db.GetArtifactGateParams{
			DeploymentID: deploymentID,
			StepIndex:    stepIndex,
		},
	)
	if err != nil {
		return stage, repository.ErrArtifactGate
	}
	now, err := r.repo.Queries.CurrentUnixTime(ctx)
	if err != nil {
		return stage, err
	}
	if err := r.verifyApprovedGate(ctx, deploymentID, stepIndex, gate, now); err != nil {
		return stage, err
	}
	file, err := artifact.OpenGateSpool(r.repo.ArtifactClient.TempDir)
	if err != nil {
		return stage, err
	}
	defer func() {
		result = artifact.SpoolCleanupError(ctx, result, file.Close())
	}()
	if err := r.repo.WriteArtifactGateBundle(
		ctx,
		r.repo.Queries,
		gate,
		file,
	); err != nil {
		return stage, r.stagingRestoreError(ctx, deploymentID, err)
	}
	if _, err := file.Seek(0, 0); err != nil {
		return stage, err
	}
	if err := artifact.ValidateGateBundleNodes(ctx, file, r.repo.ResourceLimits().Artifact.StagingNodes); err != nil {
		if errors.Is(err, artifact.ErrInvalid) {
			_, logErr := r.repo.Queries.CreateDeploymentLog(
				ctx,
				db.CreateDeploymentLogParams{
					DeploymentID: deploymentID,
					Line:         "Saved approval context does not satisfy the current staging-node limit",
				},
			)
			err = errors.Join(err, logErr)
		}
		return stage, errors.Join(repository.ErrArtifactGate, err)
	}
	if _, err := staging.ReadWithLimits(ctx, file, r.repo.ResourceLimits().Staging); err != nil {
		return stage, r.stagingRestoreError(ctx, deploymentID, err)
	}
	if _, err := file.Seek(0, 0); err != nil {
		return stage, err
	}
	stage, err = r.stageDeployment(ctx, deploymentID, map[string]string{})
	if err != nil {
		return stage, err
	}
	command := r.engine.command(
		ctx,
		"exec",
		"--interactive",
		stage.keeper,
		"tar",
		"-xf",
		"-",
		"-C",
		deploymentStageMount,
	)
	command.Stdin = file
	if err := command.Run(); err != nil {
		return stage, repository.ErrArtifactGate
	}
	return stage, nil
}

func (r *DeploymentRunner) verifyApprovedGate(
	ctx context.Context,
	deploymentID, stepIndex int64,
	gate db.ArtifactGate,
	now int64,
) error {
	if gate.Status != "approved" || gate.ExpiresAt <= now {
		return repository.ErrArtifactGate
	}
	switch gate.DecisionKind {
	case repository.ArtifactDecisionManual:
		if !gate.ApprovedBy.Valid {
			return repository.ErrArtifactGate
		}
		return nil
	case repository.ArtifactDecisionAutomaticNoChanges:
		return r.verifyAutomaticApprovedGate(ctx, deploymentID, stepIndex, gate)
	default:
		return repository.ErrArtifactGate
	}
}

func (r *DeploymentRunner) verifyAutomaticApprovedGate(
	ctx context.Context,
	deploymentID, stepIndex int64,
	gate db.ArtifactGate,
) error {
	if gate.ApprovedBy.Valid ||
		gate.NoChangeClassification != artifact.ClassificationNoChanges {
		return repository.ErrArtifactGate
	}
	steps, err := r.repo.Queries.ListDeploymentSteps(ctx, deploymentID)
	if err != nil || stepIndex < 0 || stepIndex >= int64(len(steps)) {
		return repository.ErrArtifactGate
	}
	step := steps[stepIndex]
	if step.StepIndex != stepIndex ||
		step.Included != 1 ||
		(step.Kind != "" && step.Kind != stepdefinition.Script) ||
		step.ExecutionTarget != "local" ||
		step.SkipApprovalWhenNoChanges != 1 ||
		step.ApprovalReviewFormat != "terraform" ||
		step.ApprovalArtifactPath != gate.ArtifactPath {
		return repository.ErrArtifactGate
	}
	return nil
}

func (r *DeploymentRunner) pinArtifactGateImages(
	ctx context.Context,
	deploymentID int64,
	steps []deploymentStep,
	included []bool,
) error {
	for index, step := range steps {
		if index < len(included) && !included[index] {
			continue
		}
		if step.ExecutionTarget == "agent" {
			continue
		}
		id, err := r.repo.Queries.GetArtifactGateImage(
			ctx,
			db.GetArtifactGateImageParams{
				DeploymentID: deploymentID,
				StepIndex:    int64(index),
			},
		)
		if err == nil {
			if err := r.retainArtifactGateImage(ctx, deploymentID,
				int64(index), id); err != nil {
				return err
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		id, err = r.artifactGateImageID(ctx, step.ContainerImage)
		if err != nil {
			return err
		}
		if err := r.saveArtifactGateImage(
			ctx,
			db.CreateArtifactGateImageParams{
				DeploymentID: deploymentID,
				StepIndex:    int64(index),
				ImageID:      id,
			},
		); err != nil {
			return err
		}
	}
	return nil
}
