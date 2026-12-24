package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"durpdeploy/internal/config"
	"durpdeploy/internal/db"
	"durpdeploy/internal/stepdefinition"
	"durpdeploy/internal/verification"
)

func (r *Repository) VerificationBashImage() string {
	mirror, _ := r.StartupLookup("DURPDEPLOY_DOCKERHUB_MIRROR")
	return config.DockerHubImage(verification.BashImage, mirror)
}

func snapshotVerification(
	ctx context.Context, q *db.Queries, deployment db.Deployment,
	steps []DeploymentStepSnapshot, bashImage string, replayFrom int64,
) ([]DeploymentStepSnapshot, error) {
	if deployment.Kind != "deployment" {
		return steps, nil
	}
	if replayFrom != 0 {
		return replayVerification(ctx, q, deployment.ID, replayFrom, steps)
	}
	environment, err := q.GetEnvironment(ctx, deployment.EnvironmentID)
	if err != nil {
		return nil, fmt.Errorf("get verification environment: %w", err)
	}
	if environment.VerificationType == "" {
		return steps, nil
	}
	index := int64(len(steps))
	if environment.VerificationType == string(verification.Bash) {
		if len(steps) == 0 && deployment.Operation != ArgoSyncOperation {
			//nolint:staticcheck // Preserve the public validation message.
			return nil, fmt.Errorf(
				"Bash verification needs a deployment step: %w",
				verification.ErrInvalid,
			)
		}
		step := DeploymentStepSnapshot{}
		step.VariableNames = "[]"
		if len(steps) > 0 {
			step = steps[len(steps)-1]
		}
		step.Kind = stepdefinition.Script
		step.AnsibleJson = ""
		step.Name = verification.LogStepName
		// The encrypted target is the source of truth, not a plaintext script copy.
		step.ScriptBody = ""
		step.Interpreter = "bash"
		step.ExecutionTarget = "local"
		step.ContainerImage = bashImage
		step.Selectors = nil
		step.ApprovalArtifactPath = ""
		step.ApprovalReviewPath = ""
		step.ApprovalReviewFormat = ""
		step.SkipApprovalWhenNoChanges = 0
		step.RequiresPreviousStaging = sql.NullInt64{Int64: 1, Valid: true}
		step.SkipReason = ""
		step.TimeoutSeconds = environment.VerificationTimeoutSeconds
		step.MaxRetries = 0
		step.SourceStepID.Valid = false
		steps = append(steps, step)
	}
	err = q.CreateDeploymentVerification(ctx,
		db.CreateDeploymentVerificationParams{
			DeploymentID:   deployment.ID,
			Type:           environment.VerificationType,
			Target:         environment.VerificationTarget,
			TimeoutSeconds: environment.VerificationTimeoutSeconds,
			StepIndex:      index,
		})
	return steps, err
}

func (r *Repository) VerificationStepScript(
	ctx context.Context, q *db.Queries, step db.DeploymentStep,
) (string, error) {
	check, err := q.GetDeploymentVerification(ctx, step.DeploymentID)
	if errors.Is(err, sql.ErrNoRows) {
		return step.ScriptBody, nil
	}
	if err != nil {
		return "", err
	}
	if check.Type != string(verification.Bash) ||
		check.StepIndex != step.StepIndex {
		return step.ScriptBody, nil
	}
	return r.DecryptVerificationTarget(check.Target)
}
