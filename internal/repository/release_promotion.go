package repository

import (
	"context"
	"database/sql"
	"errors"

	"durpdeploy/internal/db"
)

// An active rollout owns its frozen stages even if the project is edited.
type ReleasePromotion struct {
	Unavailable     bool   `json:"unavailable,omitempty"`
	RolloutID       int64  `json:"rollout_id,omitempty"`
	Revision        int64  `json:"revision,omitempty"`
	EnvironmentID   int64  `json:"environment_id,omitempty"`
	EnvironmentName string `json:"environment_name,omitempty"`
}

func (detail ReleaseRolloutDetail) Promotion() ReleasePromotion {
	row := detail.Rollout
	target := ReleasePromotion{RolloutID: row.ID, Revision: row.Revision}
	if row.State == RolloutStatePaused && row.ManualPromotion != 0 &&
		row.CancelRequested == 0 {
		for _, view := range detail.Stages {
			if view.Stage.State == RolloutStageWaiting {
				target.EnvironmentID = view.Stage.EnvironmentID.Int64
				target.EnvironmentName = view.Stage.EnvironmentNameSnapshot
				break
			}
		}
	}
	return target
}

// Preview the same matching prefix as creation, without resolving packages
// or admitting work. Creation rechecks the displayed target under lock.
func (r *Repository) NextReleasePromotion(
	ctx context.Context,
	project db.Project,
	release db.Release,
	envs []db.Environment,
) (ReleasePromotion, error) {
	target, err := r.PreviewReleaseRollout(ctx, project, release, envs, false)
	if errors.Is(err, ErrRolloutNoRemainingStages) ||
		errors.Is(err, ErrReleaseHasActiveDeployment) ||
		errors.Is(err, ErrRolloutNoStages) {
		return ReleasePromotion{}, nil
	}
	return target, err
}

// PreviewReleaseRollout also explains why a manual start is unavailable.
func (r *Repository) PreviewReleaseRollout(
	ctx context.Context, project db.Project, release db.Release,
	envs []db.Environment, restart bool,
) (ReleasePromotion, error) {
	var none ReleasePromotion
	row, err := r.Queries.GetActiveReleasePromotion(ctx, release.ID)
	if err == nil {
		return ReleasePromotion{
			RolloutID: row.RolloutID, Revision: row.Revision,
			EnvironmentID: row.EnvironmentID, EnvironmentName: row.EnvironmentName,
		}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return none, err
	}
	if !project.LifecycleID.Valid {
		return none, nil
	}
	active, err := r.Queries.HasActiveReleaseDeployment(ctx, release.ID)
	if err != nil {
		return none, err
	}
	if active != 0 {
		return none, ErrReleaseHasActiveDeployment
	}
	stages, err := r.Queries.ListLifecycleStages(ctx, project.LifecycleID.Int64)
	if err != nil {
		return none, err
	}
	if len(stages) == 0 {
		return none, ErrRolloutNoStages
	}
	plan := rolloutPlan{
		release: release, project: project, preview: true, restart: restart,
		environments: make(map[int64]db.Environment, len(envs)),
		row: db.CreateReleaseRolloutParams{
			ProjectID: project.ID,
			ReleaseID: release.ID,
		},
	}
	for _, env := range envs {
		plan.environments[env.ID] = env
	}
	plan.setStages(stages)
	first, err := r.firstRolloutStage(ctx, &plan, nil)
	if err != nil {
		return none, err
	}
	stage := plan.stages[first]
	return ReleasePromotion{
		EnvironmentID:   stage.EnvironmentID.Int64,
		EnvironmentName: stage.EnvironmentNameSnapshot,
	}, nil
}
