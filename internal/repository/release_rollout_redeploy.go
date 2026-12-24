package repository

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"

	"durpdeploy/internal/db"
	"durpdeploy/internal/verification"
)

func CanRedeployStage(
	row db.ReleaseRollout,
	stage db.ReleaseRolloutStage,
) bool {
	return row.CancelRequested == 0 &&
		(row.State == RolloutStatePaused || row.State == RolloutStateAwaitingApproval) &&
		(stage.State == RolloutStageSucceeded && stage.DeploymentID.Valid ||
			stage.State == RolloutStageSkipped && stage.SkippedPriorDeploymentID.Valid)
}

// RedeployReleaseRolloutStage rewinds a stopped rollout. The coordinator
// admits the first waiting stage only after every replacement is committed.
func (r *Repository) RedeployReleaseRolloutStage(
	ctx context.Context, projectID, id, operatorID int64, inv TokenInvocation,
	revision, stageID int64,
) (db.ReleaseRollout, error) {
	stages, err := r.Queries.ListReleaseRolloutStages(ctx, id)
	if err != nil {
		return db.ReleaseRollout{}, err
	}
	envIDs := rolloutLockEnvironments(stages)
	return r.controlRollout(ctx, projectID, id, inv, envIDs,
		func(ctx context.Context, q *db.Queries, row *db.ReleaseRollout) error {
			if row.Revision != revision || revision <= 0 {
				return ErrRolloutConflict
			}
			if _, err := verifyRolloutActorAndTokenTx(ctx, q, operatorID, projectID, inv); err != nil {
				return err
			}
			stages, err := q.ListReleaseRolloutStages(ctx, id)
			if err != nil {
				return err
			}
			from := slices.IndexFunc(
				stages,
				func(s db.ReleaseRolloutStage) bool {
					return s.ID == stageID && CanRedeployStage(*row, s)
				},
			)
			if from < 0 {
				return ErrRolloutConflict
			}
			resumeRolloutAs(ctx, row, operatorID, inv)
			for _, stage := range stages[from:] {
				if stage.State == RolloutStageWaiting {
					continue
				}
				if err := r.resetRolloutStage(ctx, q, row, stage); err != nil {
					return err
				}
			}
			return saveRolloutStateTx(ctx, q, row)
		})
}

func (r *Repository) resetRolloutStage(
	ctx context.Context,
	q *db.Queries,
	row *db.ReleaseRollout,
	stage db.ReleaseRolloutStage,
) error {
	source := cmp.Or(
		stage.DeploymentID.Int64,
		stage.SkippedPriorDeploymentID.Int64,
	)
	if source == 0 || !stage.EnvironmentID.Valid {
		return ErrRolloutConflict
	}
	if stage.State == RolloutStageAwaitingApproval {
		// If approval already won, never cancel queued or executing work.
		if err := requireRolloutChange(q.LockDeploymentApproval(ctx, source)); err != nil {
			return err
		}
		dep, err := q.GetDeployment(ctx, source)
		if err != nil {
			return err
		}
		if err := cancelPrestartDeploymentInTx(ctx, q, dep); err != nil {
			return err
		}
	}
	params := db.ResetReleaseRolloutStageParams{ID: stage.ID}
	// ArgoCD preflight will recheck the original digest and artifact pin.
	if row.Operation == "script" {
		dep, err := r.replayScriptSnapshot(ctx, q, *row, stage, source)
		if err != nil {
			return err
		}
		params.DeploymentID = sql.NullInt64{Int64: dep.ID, Valid: true}
	}
	rolloutAudit(ctx, row, "reset_release_rollout_stage", map[string]any{
		"stage_position": stage.Position, "previous_deployment_id": source,
		"deployment_id": params.DeploymentID.Int64,
	})
	return requireRolloutChange(q.ResetReleaseRolloutStage(ctx, params))
}

func (r *Repository) replayScriptSnapshot(
	ctx context.Context,
	q *db.Queries,
	row db.ReleaseRollout,
	stage db.ReleaseRolloutStage,
	source int64,
) (db.Deployment, error) {
	src, err := q.GetDeploymentStepSource(ctx, source)
	if errors.Is(err, sql.ErrNoRows) {
		return db.Deployment{}, ErrRolloutConflict
	}
	if err != nil {
		return db.Deployment{}, err
	}
	vars, found, err := r.frozenDeploymentVariablesTx(ctx, q, source)
	if err != nil {
		return db.Deployment{}, err
	}
	if !found || vars == nil {
		return db.Deployment{}, ErrRolloutConflict
	}
	result, err := r.repeatScriptDeployment(ctx, q, db.CreateDeploymentParams{
		ReleaseID: row.ReleaseID, EnvironmentID: stage.EnvironmentID.Int64,
		Status: DeploymentStatusWaitingRollout, AnsibleCheckMode: AnsibleCheckMode(false),
		Note: nullable(rolloutEffectiveNote(row.Note, row.ID)),
	}, source, src, deploymentInputs{variables: vars, verificationFrom: source})
	if err != nil {
		return db.Deployment{}, err
	}
	dep := result.Deployment
	if dep.EnvironmentNameSnapshot.String != stage.EnvironmentNameSnapshot {
		return db.Deployment{}, ErrRolloutConflict
	}
	return dep, nil
}

func replayVerification(
	ctx context.Context,
	q *db.Queries,
	deploymentID, replayFrom int64,
	steps []DeploymentStepSnapshot,
) ([]DeploymentStepSnapshot, error) {
	check, err := q.GetDeploymentVerification(ctx, replayFrom)
	if errors.Is(err, sql.ErrNoRows) {
		return steps, nil
	}
	if err != nil {
		return nil, err
	}
	if check.Type == string(verification.Bash) {
		step, err := q.GetDeploymentStep(ctx, db.GetDeploymentStepParams{
			DeploymentID: replayFrom, StepIndex: check.StepIndex,
		})
		if err != nil {
			return nil, err
		}
		steps = append(
			steps,
			stepSnapshotFromDeploymentStep(
				step,
				step.ContainerImage,
				step.ResolvedImage,
			),
		)
	}
	return steps, q.CreateDeploymentVerification(
		ctx,
		db.CreateDeploymentVerificationParams{
			DeploymentID: deploymentID, Type: check.Type, Target: check.Target,
			TimeoutSeconds: check.TimeoutSeconds, StepIndex: check.StepIndex,
		},
	)
}
