package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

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
	for _, env := range envs {
		if env.State.Deployable && !env.State.AlreadyDeployed {
			return env.Environment.ID
		}
	}
	return 0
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
	return ReleaseDeploymentTargets{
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
	if !project.LifecycleID.Valid {
		all, err := repo.Queries.ListEnvironments(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]pages.AvailableEnv, len(all))
		for i, e := range all {
			alreadyDeployed := false
			if release != nil {
				alreadyDeployed, err = releaseHasSuccessfulDeployment(
					ctx, repo, release.ID, e.ID,
				)
				if err != nil {
					return nil, err
				}
			}
			out[i] = pages.AvailableEnv{
				Environment: e,
				State: pages.GateState{
					Deployable:      true,
					AlreadyDeployed: alreadyDeployed,
				},
			}
		}
		return out, nil
	}

	stages, err := repo.Queries.ListLifecycleStages(
		ctx,
		project.LifecycleID.Int64,
	)
	if err != nil {
		return nil, err
	}

	all, err := repo.Queries.ListEnvironments(ctx)
	if err != nil {
		return nil, err
	}
	envByID := make(map[int64]db.Environment, len(all))
	for _, e := range all {
		envByID[e.ID] = e
	}

	stageEnvs := make([]db.Environment, 0, len(stages))
	approvalByEnv := make(map[int64]bool, len(stages))
	for _, s := range stages {
		if e, ok := envByID[s.EnvironmentID]; ok {
			stageEnvs = append(stageEnvs, e)
		}
		approvalByEnv[s.EnvironmentID] = s.RequiresApproval != 0
	}

	if release == nil {
		out := make([]pages.AvailableEnv, len(stageEnvs))
		for i, e := range stageEnvs {
			out[i] = pages.AvailableEnv{
				Environment: e,
				State: pages.GateState{
					Deployable:       true,
					RequiresApproval: approvalByEnv[e.ID],
				},
			}
		}
		return out, nil
	}

	out := make([]pages.AvailableEnv, 0, len(stageEnvs))
	for i, e := range stageEnvs {
		state, err := stageGateStateForRelease(
			ctx, repo, release, i, stageEnvs, e,
		)
		if err != nil {
			return nil, err
		}
		state.RequiresApproval = approvalByEnv[e.ID]
		out = append(out, pages.AvailableEnv{Environment: e, State: state})
	}
	return out, nil
}

func stageGateStateForRelease(
	ctx context.Context,
	repo *repository.Repository,
	release *db.Release,
	index int,
	stageEnvs []db.Environment,
	e db.Environment,
) (pages.GateState, error) {
	alreadyDeployed, err := releaseHasSuccessfulDeployment(
		ctx, repo, release.ID, e.ID,
	)
	if err != nil {
		return pages.GateState{}, err
	}
	if index > 0 {
		prior := stageEnvs[index-1]
		priorSucceeded, err := releaseHasSuccessfulDeployment(
			ctx, repo, release.ID, prior.ID,
		)
		if err != nil {
			return pages.GateState{}, err
		}
		if !priorSucceeded {
			return pages.GateState{
				Bypassable:      true,
				AlreadyDeployed: alreadyDeployed,
				Reason: fmt.Sprintf(
					"Deploy %s successfully to %s first.",
					release.Version,
					prior.Name,
				),
			}, nil
		}
	}

	return pages.GateState{
		Deployable:      true,
		AlreadyDeployed: alreadyDeployed,
	}, nil
}

func releaseHasSuccessfulDeployment(
	ctx context.Context,
	repo *repository.Repository,
	releaseID, environmentID int64,
) (bool, error) {
	deployed, err := repo.Queries.GetLatestSuccessfulDeploymentForReleaseEnv(
		ctx,
		db.GetLatestSuccessfulDeploymentForReleaseEnvParams{
			ReleaseID:     releaseID,
			EnvironmentID: environmentID,
		},
	)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return deployed.ReleaseID == releaseID, nil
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
	envs = slices.DeleteFunc(envs, func(env pages.AvailableEnv) bool {
		return !slices.ContainsFunc(
			targets,
			func(target repository.ArgoTarget) bool {
				return target.EnvironmentID == env.Environment.ID
			},
		)
	})
	if release != nil {
		err = argoPromotionStatesForRelease(
			ctx, repo, project, *release, targets, envs,
		)
	}
	return envs, err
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
