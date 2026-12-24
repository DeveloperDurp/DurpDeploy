package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gate"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
)

var (
	ErrInvalidDeploymentOperation = errors.New(
		"operation must be script or argocd",
	)
	ErrNoArgoTargets = errors.New(
		"this project has no ArgoCD deployment targets",
	)
)

// DeploymentTargetEnvironment describes one environment's eligibility for a
// release deployment, ordered by lifecycle stage when a lifecycle is assigned.
type DeploymentTargetEnvironment struct {
	EnvironmentID    int64  `json:"environment_id"`
	EnvironmentName  string `json:"environment_name"`
	Deployable       bool   `json:"deployable"`
	AlreadyDeployed  bool   `json:"already_deployed"`
	Bypassable       bool   `json:"bypassable"`
	RequiresApproval bool   `json:"requires_approval"`
	Reason           string `json:"reason"`
}

// ReleaseDeploymentTargets describes the ordered deployment target options for
// a release and the auto-selected next lifecycle environment, if any.
type ReleaseDeploymentTargets struct {
	Promotion            *repository.ReleasePromotion  `json:"promotion,omitempty"`
	ReleaseID            int64                         `json:"release_id"`
	Operation            string                        `json:"operation"`
	DefaultEnvironmentID *int64                        `json:"default_environment_id"`
	Environments         []DeploymentTargetEnvironment `json:"environments"`
}

// DefaultLifecycleDeploymentTarget returns the first lifecycle stage
// environment that is deployable and not already deployed for release.
// Free-floating projects, nil releases, and fully deployed releases return 0.
func DefaultLifecycleDeploymentTarget(
	project db.Project,
	release *db.Release,
	envs []pages.AvailableEnv,
) int64 {
	if !project.LifecycleID.Valid || release == nil {
		return 0
	}
	return nextDeploymentEnvironment(envs).Environment.ID
}

func nextDeploymentEnvironment(envs []pages.AvailableEnv) pages.AvailableEnv {
	for _, env := range envs {
		if env.State.Deployable && !env.State.AlreadyDeployed {
			return env
		}
	}
	return pages.AvailableEnv{}
}

// ResolveDeploymentTargetEnvironment honors an explicit deployable environment
// selection first, and otherwise falls back to the lifecycle default.
func ResolveDeploymentTargetEnvironment(
	project db.Project,
	release *db.Release,
	envs []pages.AvailableEnv,
	requestedEnvID int64,
) (int64, bool) {
	if release == nil {
		return 0, false
	}
	if requestedEnvID > 0 {
		for _, env := range envs {
			if env.Environment.ID == requestedEnvID && env.State.Deployable {
				return requestedEnvID, false
			}
		}
	}
	defaultID := DefaultLifecycleDeploymentTarget(project, release, envs)
	return defaultID, defaultID > 0
}

// DeploymentTargetsForRelease computes ordered deployment targets and the
// default lifecycle environment for a project release.
func DeploymentTargetsForRelease(
	ctx context.Context,
	repo *repository.Repository,
	project db.Project,
	release db.Release,
	operation string,
) (ReleaseDeploymentTargets, error) {
	switch operation {
	case "", scriptDeploymentOperation, argoDeploymentOperation:
	default:
		return ReleaseDeploymentTargets{}, ErrInvalidDeploymentOperation
	}

	var (
		targets []repository.ArgoTarget
		err     error
	)
	if operation != scriptDeploymentOperation {
		targets, err = repo.ArgoTargets(ctx, project.ID)
		if err != nil {
			return ReleaseDeploymentTargets{}, err
		}
	}
	if operation == argoDeploymentOperation && len(targets) == 0 {
		return ReleaseDeploymentTargets{}, ErrNoArgoTargets
	}

	resolvedOp := scriptDeploymentOperation
	var envs []pages.AvailableEnv
	if len(targets) > 0 {
		resolvedOp = argoDeploymentOperation
		envs, err = argoDeployEnvironmentsForRelease(
			ctx, repo, project, &release, targets,
		)
	} else {
		envs, err = availableEnvsForRelease(ctx, repo, project, &release)
	}
	if err != nil {
		return ReleaseDeploymentTargets{}, err
	}

	var defaultEnvID *int64
	if id := DefaultLifecycleDeploymentTarget(
		project, &release, envs,
	); id > 0 {
		defaultEnvID = &id
	}
	items := make([]DeploymentTargetEnvironment, len(envs))
	for i, env := range envs {
		items[i] = DeploymentTargetEnvironment{
			EnvironmentID:    env.Environment.ID,
			EnvironmentName:  env.Environment.Name,
			Deployable:       env.State.Deployable,
			AlreadyDeployed:  env.State.AlreadyDeployed,
			Bypassable:       env.State.Bypassable,
			RequiresApproval: env.State.RequiresApproval,
			Reason:           env.State.Reason,
		}
	}
	var promotion *repository.ReleasePromotion
	if auth.CanDeploy(ctx) && !auth.IsExecuteToken(ctx) {
		environments := make([]db.Environment, len(envs))
		for i, env := range envs {
			environments[i] = env.Environment
		}
		target, err := repo.NextReleasePromotion(
			ctx,
			project,
			release,
			environments,
		)
		if err != nil {
			// Rollout preflight must not block standalone deployments.
			target = repository.ReleasePromotion{Unavailable: true}
		}
		if target != (repository.ReleasePromotion{}) {
			promotion = &target
		}
	}
	return ReleaseDeploymentTargets{
		Promotion:            promotion,
		ReleaseID:            release.ID,
		Operation:            resolvedOp,
		DefaultEnvironmentID: defaultEnvID,
		Environments:         items,
	}, nil
}

func availableEnvsForRelease(
	ctx context.Context,
	repo *repository.Repository,
	project db.Project,
	release *db.Release,
) ([]pages.AvailableEnv, error) {
	all, err := repo.Queries.ListEnvironments(ctx)
	if err != nil {
		return nil, err
	}
	var envs []pages.AvailableEnv
	if project.LifecycleID.Valid {
		stages, err := repo.Queries.ListLifecycleStages(
			ctx,
			project.LifecycleID.Int64,
		)
		if err != nil {
			return nil, err
		}
		byID := make(map[int64]db.Environment, len(all))
		for _, env := range all {
			byID[env.ID] = env
		}
		envs = lifecycleDeployEnvironments(stages, byID)
	} else {
		envs = make([]pages.AvailableEnv, len(all))
		for i, env := range all {
			envs[i] = pages.AvailableEnv{Environment: env, State: pages.GateState{Deployable: true}}
		}
	}
	if release != nil {
		err = scriptDeploymentStates(ctx, repo, project, *release, envs)
	}
	return envs, err
}

func lifecycleDeployEnvironments(
	stages []db.LifecycleStage, byID map[int64]db.Environment,
) []pages.AvailableEnv {
	envs := make([]pages.AvailableEnv, 0, len(stages))
	for _, stage := range stages {
		if env, ok := byID[stage.EnvironmentID]; ok {
			envs = append(envs, pages.AvailableEnv{
				Environment: env,
				State: pages.GateState{
					Deployable:       true,
					RequiresApproval: stage.RequiresApproval != 0,
				},
			})
		}
	}
	return envs
}

func scriptDeploymentStates(
	ctx context.Context, repo *repository.Repository, project db.Project,
	release db.Release, envs []pages.AvailableEnv,
) error {
	ids, err := repo.Queries.ListSuccessfulReleaseEnvironments(ctx, release.ID)
	if err != nil {
		return err
	}
	deployed := make(map[int64]bool, len(ids))
	for _, id := range ids {
		deployed[id] = true
	}
	for i := range envs {
		state := &envs[i].State
		state.AlreadyDeployed = deployed[envs[i].Environment.ID]
		if project.LifecycleID.Valid && i > 0 &&
			!envs[i-1].State.AlreadyDeployed {
			state.Deployable = false
			state.Bypassable = true
			state.Reason = fmt.Sprintf(
				"Deploy %s successfully to %s first.",
				release.Version,
				envs[i-1].Environment.Name,
			)
		}
	}
	return nil
}

func argoDeployEnvironmentsForRelease(
	ctx context.Context,
	repo *repository.Repository,
	project db.Project,
	release *db.Release,
	targets []repository.ArgoTarget,
) ([]pages.AvailableEnv, error) {
	envs, err := availableEnvsForRelease(ctx, repo, project, nil)
	if err != nil {
		return nil, err
	}
	return argoDeploymentTargets(ctx, repo, project, release, targets, envs)
}

func argoDeploymentTargets(
	ctx context.Context,
	repo *repository.Repository,
	project db.Project,
	release *db.Release,
	targets []repository.ArgoTarget,
	envs []pages.AvailableEnv,
) ([]pages.AvailableEnv, error) {
	envs = slices.DeleteFunc(envs, func(env pages.AvailableEnv) bool {
		return !slices.ContainsFunc(
			targets,
			func(target repository.ArgoTarget) bool {
				return target.EnvironmentID == env.Environment.ID
			},
		)
	})
	if release == nil {
		return envs, nil
	}
	return envs, argoPromotionStatesForRelease(
		ctx, repo, project, *release, targets, envs,
	)
}

func argoPromotionStatesForRelease(
	ctx context.Context,
	repo *repository.Repository,
	project db.Project,
	release db.Release,
	targets []repository.ArgoTarget,
	environments []pages.AvailableEnv,
) error {
	pin, err := argoReleasePackagePin(ctx, repo, release.ID)
	if err != nil {
		return err
	}
	for i := range environments {
		slot := &environments[i]
		index := slices.IndexFunc(
			targets,
			func(target repository.ArgoTarget) bool {
				return target.EnvironmentID == slot.Environment.ID
			},
		)
		if index < 0 {
			continue
		}
		state, err := argoStagePromotionState(
			ctx,
			repo,
			project,
			release,
			targets[index],
			pin,
			*slot,
		)
		if err != nil {
			return err
		}
		slot.State = state
	}
	return nil
}

func argoReleasePackagePin(
	ctx context.Context,
	repo *repository.Repository,
	releaseID int64,
) (db.ReleaseArtifact, error) {
	gitSnap, gitErr := repo.Queries.GetReleaseArgoGitSnapshot(ctx, releaseID)
	if gitErr == nil {
		return db.ReleaseArtifact{
			ReleaseID: releaseID,
			ResolutionKey: repository.ArgoGitArtifactKey(
				gitSnap.ManifestPathsJson,
				gitSnap.SnapshotRevision,
			),
			Sha256: gitSnap.ArchiveSha256,
		}, nil
	}
	if !errors.Is(gitErr, sql.ErrNoRows) {
		return db.ReleaseArtifact{}, gitErr
	}
	pin, err := repo.Queries.GetReleaseArtifact(ctx, releaseID)
	if errors.Is(err, sql.ErrNoRows) {
		return db.ReleaseArtifact{}, nil
	}
	return pin, err
}

func argoStagePromotionState(
	ctx context.Context,
	repo *repository.Repository,
	project db.Project,
	release db.Release,
	target repository.ArgoTarget,
	pin db.ReleaseArtifact,
	slot pages.AvailableEnv,
) (pages.GateState, error) {
	environmentID := slot.Environment.ID
	requiresApproval := slot.State.RequiresApproval
	var packagePin *db.ReleaseArtifact
	if target.SourceMode == "package" {
		if pin.ReleaseID == 0 {
			return pages.GateState{
				RequiresApproval: requiresApproval,
				Reason:           "This release has no package to deploy.",
			}, nil
		}
		packagePin = &pin
	}
	blocked, reason, needsApproval, err := gate.CheckArgoAndApproval(
		ctx,
		repo.Queries,
		project,
		release,
		environmentID,
		packagePin,
	)
	if err != nil {
		return pages.GateState{}, err
	}
	params := db.CountSuccessfulArgoPromotionsParams{
		ReleaseID:     release.ID,
		EnvironmentID: environmentID,
	}
	if packagePin != nil {
		params.RequirePackage = 1
		params.ArtifactKey = packagePin.ResolutionKey
		params.ArtifactSha256 = packagePin.Sha256
	}
	prior, err := repo.Queries.CountSuccessfulArgoPromotions(ctx, params)
	if err != nil {
		return pages.GateState{}, err
	}
	return pages.GateState{
		Deployable:       !blocked,
		AlreadyDeployed:  prior > 0,
		Reason:           reason,
		RequiresApproval: requiresApproval || needsApproval,
	}, nil
}
