package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/containerenv"
	"durpdeploy/internal/db"
)

func (r *Repository) createDeploymentFromDeployment(
	ctx context.Context, q *db.Queries, arg db.CreateDeploymentParams,
	sourceDeploymentID int64,
) (DeploymentResult, error) {
	if rows, err := q.LockDeploymentEnvironment(
		ctx,
		arg.EnvironmentID,
	); err != nil {
		return DeploymentResult{}, err
	} else if rows == 0 {
		return DeploymentResult{}, ErrDeploymentParent
	}
	if err := lockRelease(ctx, q, arg.ReleaseID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return DeploymentResult{}, ErrDeploymentParent
		}
		return DeploymentResult{}, err
	}
	source, err := q.GetDeployment(ctx, sourceDeploymentID)
	if err != nil {
		return DeploymentResult{}, fmt.Errorf("get source deployment: %w", err)
	}
	if source.Operation == ArgoSyncOperation {
		return DeploymentResult{}, ErrArgoOperation
	}
	if _, err := q.GetDeploymentStepRetryByChild(ctx, source.ID); err == nil {
		return DeploymentResult{}, ErrStepRetryWholeDeploymentRepeat
	} else if !errors.Is(err, sql.ErrNoRows) {
		return DeploymentResult{}, err
	}
	unconfirmed, err := q.HasUnconfirmedContainerCleanup(ctx, source.ID)
	if err != nil {
		return DeploymentResult{}, err
	}
	if unconfirmed != 0 {
		return DeploymentResult{}, ErrContainerCleanupUnconfirmed
	}
	if source.ReleaseID != arg.ReleaseID {
		return DeploymentResult{}, errors.New(
			"source deployment release mismatch",
		)
	}
	arg.AnsibleCheckMode = source.AnsibleCheckMode
	stepSource, err := q.GetDeploymentStepSource(ctx, sourceDeploymentID)
	if errors.Is(err, sql.ErrNoRows) {
		release, releaseErr := q.GetRelease(ctx, arg.ReleaseID)
		if releaseErr != nil {
			return DeploymentResult{}, fmt.Errorf(
				"get source release steps: %w",
				releaseErr,
			)
		}
		stepSource.StepsJson = release.StepsJson
	} else if err != nil {
		return DeploymentResult{}, fmt.Errorf(
			"get source deployment steps: %w",
			err,
		)
	}
	return r.repeatScriptDeployment(
		ctx,
		q,
		arg,
		sourceDeploymentID,
		stepSource,
		deploymentInputs{},
	)
}

func (r *Repository) repeatScriptDeployment(
	ctx context.Context, q *db.Queries, arg db.CreateDeploymentParams,
	sourceID int64, stepSource db.DeploymentStepSource, inputs deploymentInputs,
) (DeploymentResult, error) {
	var err error
	inputs.steps, err = r.deploymentStepsFromRelease(stepSource.StepsJson)
	if err != nil {
		return DeploymentResult{}, err
	}
	selectionJSON, err := applyFrozenSelectionJSON(
		stepSource.StepsJson,
		stepSource.SelectionJson,
		inputs.steps,
	)
	if err != nil {
		return DeploymentResult{}, err
	}
	result, err := r.createDeploymentWithStepsAndVariables(
		ctx, q, arg, inputs,
		stepSource.StepsJson,
		selectionJSON,
		"script",
	)
	if err != nil {
		return DeploymentResult{}, err
	}
	if err := q.CopyDeploymentArtifact(ctx, db.CopyDeploymentArtifactParams{
		DeploymentID: result.Deployment.ID, DeploymentID_2: sourceID,
	}); err != nil {
		return DeploymentResult{}, err
	}
	return result, nil
}

func (r *Repository) createDeployment(
	ctx context.Context,
	q *db.Queries,
	arg db.CreateDeploymentParams,
) (DeploymentResult, error) {
	return r.createDeploymentWithSelection(ctx, q, arg, nil)
}

var errDeploymentLifecycleChanged = errors.New("deployment lifecycle changed")

func (r *Repository) createDeploymentWithSelection(
	ctx context.Context,
	q *db.Queries,
	arg db.CreateDeploymentParams,
	selection *StepSelectionRequest,
) (DeploymentResult, error) {
	if !arg.AnsibleCheckMode.Valid {
		arg.AnsibleCheckMode = AnsibleCheckMode(false)
	}
	if rows, err := q.LockDeploymentEnvironment(
		ctx,
		arg.EnvironmentID,
	); err != nil {
		return DeploymentResult{}, err
	} else if rows == 0 {
		return DeploymentResult{}, ErrDeploymentParent
	}
	if err := lockRelease(ctx, q, arg.ReleaseID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return DeploymentResult{}, ErrDeploymentParent
		}
		return DeploymentResult{}, err
	}
	release, err := q.GetRelease(ctx, arg.ReleaseID)
	if err != nil {
		return DeploymentResult{}, fmt.Errorf("get release: %w", err)
	}
	steps, err := r.deploymentStepsFromRelease(release.StepsJson)
	if err != nil {
		return DeploymentResult{}, err
	}
	_, selectionJSON, err := applyStepSelection(
		release.StepsJson,
		steps,
		selection,
	)
	if err != nil {
		return DeploymentResult{}, err
	}
	result, err := r.createDeploymentWithSteps(
		ctx, q, arg, steps, "", selectionJSON, "script",
	)
	if err != nil {
		return result, err
	}
	if err := q.CopyReleaseArtifactToDeployment(
		ctx,
		db.CopyReleaseArtifactToDeploymentParams{
			DeploymentID: result.Deployment.ID,
			ReleaseID:    arg.ReleaseID,
		},
	); err != nil {
		return DeploymentResult{}, err
	}
	return result, nil
}

func (r *Repository) createDeploymentWithSteps(
	ctx context.Context,
	q *db.Queries,
	arg db.CreateDeploymentParams,
	steps []DeploymentStepSnapshot,
	stepsJSON, selectionJSON, operation string,
) (DeploymentResult, error) {
	return r.createDeploymentWithStepsAndVariables(
		ctx,
		q,
		arg,
		deploymentInputs{steps: steps},
		stepsJSON,
		selectionJSON,
		operation,
	)
}

type deploymentInputs struct {
	steps            []DeploymentStepSnapshot
	variables        []db.ReleaseVariable
	verificationFrom int64
}

func (r *Repository) createDeploymentWithStepsAndVariables(
	ctx context.Context,
	q *db.Queries,
	arg db.CreateDeploymentParams,
	inputs deploymentInputs,
	stepsJSON, selectionJSON, operation string,
) (DeploymentResult, error) {
	steps, preCapturedVars := inputs.steps, inputs.variables
	if operation != "script" && operation != ArgoSyncOperation {
		return DeploymentResult{}, ErrArgoOperation
	}
	executableSteps := includedStepSnapshots(steps)
	if err := validateAnsibleCheckMode(
		arg.AnsibleCheckMode.Int64,
		executableSteps,
	); err != nil {
		return DeploymentResult{}, err
	}
	releaseKind, err := q.GetRelease(ctx, arg.ReleaseID)
	if err != nil {
		return DeploymentResult{}, err
	}
	txRepo := *r
	txRepo.Queries = q
	if err := txRepo.validateAnsibleAdmission(
		ctx,
		releaseKind.ProjectID,
		arg.EnvironmentID,
		executableSteps,
	); err != nil {
		return DeploymentResult{}, err
	}
	if err := validateReleaseDeploymentVariables(ctx, q, arg.ReleaseID); err != nil {
		return DeploymentResult{}, err
	}
	gated, err := validateDeploymentArtifactGate(
		releaseKind.Kind,
		executableSteps,
	)
	if err != nil {
		return DeploymentResult{}, err
	}
	arg.AssignedAgentID = sql.NullString{}
	if arg.Status == "pending" {
		arg.Status = "queued"
	}
	// Zero is reserved for legacy history. Cancelled deployments that never
	// held the slot must not replace the last admitted rollback source.
	if arg.Status == "queued" || arg.Status == "pending_approval" ||
		arg.Status == DeploymentStatusWaitingRollout {
		arg.ActivatedSeq = -1
	}
	deployment, err := q.CreateDeployment(ctx, arg)
	if err != nil {
		if isForeignKeyViolation(err) {
			return DeploymentResult{}, ErrDeploymentParent
		}
		return DeploymentResult{}, fmt.Errorf("insert deployment: %w", err)
	}
	if operation == ArgoSyncOperation {
		if err := q.SetArgoDeploymentOperation(ctx, deployment.ID); err != nil {
			return DeploymentResult{}, err
		}
		deployment.Operation = operation
	}
	if err := txRepo.snapshotDeploymentVariables(ctx, q, deployment, preCapturedVars); err != nil {
		return DeploymentResult{}, err
	}
	if err := txRepo.validateAnsibleCapturedVariables(
		ctx,
		deployment,
		executableSteps,
	); err != nil {
		return DeploymentResult{}, err
	}
	if gated {
		if err := q.CreateArtifactGateRun(ctx, deployment.ID); err != nil {
			return DeploymentResult{}, err
		}
	}
	steps, err = snapshotVerification(
		ctx,
		q,
		deployment,
		steps,
		r.VerificationBashImage(),
		inputs.verificationFrom,
	)
	if err != nil {
		return DeploymentResult{}, err
	}
	if err := snapshotDeploymentStepsFromSource(
		ctx,
		q,
		deployment.ID,
		steps,
		stepsJSON,
		selectionJSON,
	); err != nil {
		return DeploymentResult{}, fmt.Errorf("snapshot release steps: %w", err)
	}
	// Dormant stages only need the saved deployment ID and status. The
	// queue admits them later, and the rollout response has no step list.
	if arg.Status == DeploymentStatusWaitingRollout {
		return deploymentResult(deployment), nil
	}
	queueAudit(ctx, deployment.ID, "deployment_queue_created")
	if err := advanceEnvironmentQueue(ctx, q, arg.EnvironmentID); err != nil {
		return DeploymentResult{}, err
	}
	deployment, err = q.GetDeployment(ctx, deployment.ID)
	if err != nil {
		return DeploymentResult{}, err
	}
	result := deploymentResult(deployment)
	if operation != ArgoSyncOperation {
		rows, err := q.ListDeploymentSteps(ctx, deployment.ID)
		if err != nil {
			return DeploymentResult{}, err
		}
		effectiveStepsJSON := stepsJSON
		if effectiveStepsJSON == "" {
			effectiveStepsJSON = releaseKind.StepsJson
		}
		frozen := ReadDeploymentStepSelection(
			effectiveStepsJSON,
			selectionJSON,
			rows,
		)
		result.StepSelection = &frozen
		result.Steps = BuildDeploymentStepSummaries(frozen, rows)
	}
	return result, nil
}

func validateReleaseDeploymentVariables(
	ctx context.Context,
	q *db.Queries,
	releaseID int64,
) error {
	variables, err := q.ListReleaseVariablesByRelease(ctx, releaseID)
	if err != nil {
		return err
	}
	for _, variable := range variables {
		if variable.Name == containerenv.StageVariable ||
			variable.Name == containerenv.ApprovedVariable {
			return containerenv.ErrReserved
		}
	}
	return nil
}

func validateDeploymentArtifactGate(
	kind string,
	steps []DeploymentStepSnapshot,
) (bool, error) {
	gated := false
	for _, step := range steps {
		if step.ApprovalArtifactPath != "" {
			gated = true
		}
	}
	if !gated {
		return false, nil
	}
	if kind != "deployment" ||
		steps[len(steps)-1].ApprovalArtifactPath != "" {
		return true, artifact.ErrGateConfig
	}
	for _, step := range steps {
		if step.MaxRetries != 0 {
			return true, artifact.ErrGateConfig
		}
	}
	return true, nil
}
