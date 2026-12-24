package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"durpdeploy/internal/db"
	"durpdeploy/internal/mssqldriver"
)

// ProjectAutoDeployStatus summarizes whether newly created releases for a
// project automatically deploy to stage 1 of its lifecycle.
type ProjectAutoDeployStatus struct {
	Enabled          bool   `json:"enabled"`
	LifecycleEnabled bool   `json:"lifecycle_enabled"`
	ProjectDisabled  bool   `json:"project_disabled"`
	EnvironmentID    int64  `json:"environment_id,omitempty"`
	EnvironmentName  string `json:"environment_name,omitempty"`
	RequiresApproval bool   `json:"requires_approval,omitempty"`
	Reason           string `json:"reason,omitempty"`
}

// ResolveProjectAutoDeployStatus computes the effective stage-1 auto-deploy
// status from already-loaded lifecycle stages and environment metadata.
func ResolveProjectAutoDeployStatus(
	project db.Project,
	stages []db.LifecycleStage,
	envNames map[int64]string,
	argoLinked bool,
) ProjectAutoDeployStatus {
	status := ProjectAutoDeployStatus{
		ProjectDisabled: project.AutoDeployDisabled != 0,
	}
	if !project.LifecycleID.Valid {
		status.Reason = "Project has no lifecycle assigned."
		return status
	}
	if len(stages) == 0 {
		status.Reason = "Assigned lifecycle has no stages."
		return status
	}
	first := stages[0]
	status.EnvironmentID = first.EnvironmentID
	status.EnvironmentName = envNames[first.EnvironmentID]
	status.RequiresApproval = first.RequiresApproval != 0
	status.LifecycleEnabled = first.AutoDeploy != 0
	if !status.LifecycleEnabled {
		status.Reason = "Lifecycle stage 1 does not enable automatic deployment."
		return status
	}
	if argoLinked {
		status.Reason = "ArgoCD-linked projects do not run scripted automatic deployments."
		return status
	}
	if status.ProjectDisabled {
		status.Reason = "Automatic deployments are disabled for this project."
		return status
	}
	status.Enabled = true
	return status
}

// ProjectAutoDeployStatus loads the project's lifecycle stage 1, environment
// name, and ArgoCD target linkage to resolve effective auto-deploy state.
func (r *Repository) ProjectAutoDeployStatus(
	ctx context.Context,
	project db.Project,
) (ProjectAutoDeployStatus, error) {
	if !project.LifecycleID.Valid {
		return ResolveProjectAutoDeployStatus(project, nil, nil, false), nil
	}
	stages, err := r.Queries.ListLifecycleStages(ctx, project.LifecycleID.Int64)
	if err != nil {
		return ProjectAutoDeployStatus{}, err
	}
	envNames := make(map[int64]string, 1)
	if len(stages) > 0 {
		env, err := r.Queries.GetEnvironment(ctx, stages[0].EnvironmentID)
		if err != nil {
			return ProjectAutoDeployStatus{}, err
		}
		envNames[env.ID] = env.Name
	}
	argoTargets, err := r.ArgoTargets(ctx, project.ID)
	if err != nil {
		return ProjectAutoDeployStatus{}, err
	}
	return ResolveProjectAutoDeployStatus(
		project,
		stages,
		envNames,
		len(argoTargets) > 0,
	), nil
}

// CreateAutoDeployment atomically resolves stage-1 auto-deploy eligibility and
// approval policy using the repository's acyclic lock order
// (lifecycle -> environment -> project -> release) and creates the deployment
// in the same queue transaction. A concurrent policy change cannot mix an
// earlier auto_deploy=1 read with a later requires_approval=0 read.
func (r *Repository) CreateAutoDeployment(
	ctx context.Context,
	projectID, releaseID int64,
	note string, inv TokenInvocation,
) (DeploymentResult, bool, error) {
	const maxTargetRetries = 5
	for attempt := range maxTargetRetries {
		target, err := r.autoDeployCandidate(ctx, projectID)
		if err != nil {
			return DeploymentResult{}, false, fmt.Errorf(
				"create auto deployment: %w", err,
			)
		}
		if target.envID == 0 {
			return DeploymentResult{}, false, nil
		}
		if attempt == 0 {
			if err := r.MaintainArtifactGates(ctx); err != nil {
				return DeploymentResult{}, false, err
			}
		}
		if target.promote != nil {
			res, err := r.createRolloutAttempt(ctx, ReleaseRolloutRequest{
				ProjectID: projectID, ReleaseID: releaseID,
				ActorUserID: inv.UserID, RestartFromFirstStage: true,
				Note: note, autoDeploy: true,
			}, target.lifecycleID, target.promote, nil, IdempotencyRequest{}, inv)
			if errors.Is(err, errDeploymentLifecycleChanged) {
				continue
			}
			if err != nil {
				return DeploymentResult{}, false, err
			}
			// ArgoCD-linked projects skip automatic deployment.
			if res.ActivatedDeployment == nil {
				return DeploymentResult{}, false, nil
			}
			r.NotifyRollout()
			return *res.ActivatedDeployment, true, nil
		}
		result, triggered, retry, err := r.createAutoDeploymentAttempt(
			ctx, projectID, releaseID, target.lifecycleID, target.envID, note,
		)
		if err != nil {
			return DeploymentResult{}, false, fmt.Errorf(
				"create auto deployment: %w", err,
			)
		}
		if retry {
			continue
		}
		return result, triggered, nil
	}
	return DeploymentResult{}, false, fmt.Errorf(
		"create auto deployment: stage 1 target changed concurrently",
	)
}

type autoDeployTarget struct {
	lifecycleID, envID int64
	promote            []int64
}

func shouldAutoPromote(project db.Project, stages []db.LifecycleStage) bool {
	return project.AutoPromote != 0 && len(stages) > 1
}

func (r *Repository) autoDeployCandidate(
	ctx context.Context,
	projectID int64,
) (autoDeployTarget, error) {
	// A cascading lifecycle delete can deadlock the stage read. Rediscover
	// the project assignment before taking any admission locks.
	var target autoDeployTarget
	err := mssqldriver.RetryDeadlock(ctx, func() error {
		var err error
		target, err = r.autoDeployCandidateWithHook(
			ctx, projectID, nil,
		)
		return err
	})
	return target, err
}

func (r *Repository) autoDeployCandidateWithHook(
	ctx context.Context,
	projectID int64,
	afterProjectRead func(),
) (autoDeployTarget, error) {
	const maxCandidateRetries = 5
	for range maxCandidateRetries {
		project, err := r.Queries.GetProject(ctx, projectID)
		if err != nil {
			return autoDeployTarget{}, err
		}
		if !project.LifecycleID.Valid || project.AutoDeployDisabled != 0 {
			return autoDeployTarget{}, nil
		}
		if afterProjectRead != nil {
			afterProjectRead()
		}
		stages, err := r.Queries.ListLifecycleStages(
			ctx, project.LifecycleID.Int64,
		)
		if err != nil {
			return autoDeployTarget{}, err
		}
		if len(stages) > 0 && stages[0].AutoDeploy != 0 {
			target := autoDeployTarget{
				lifecycleID: project.LifecycleID.Int64, envID: stages[0].EnvironmentID,
			}
			if shouldAutoPromote(project, stages) {
				target.promote = lifecycleEnvironmentIDs(stages)
			}
			return target, nil
		}
		// Recheck the project's lifecycle assignment before accepting a
		// negative stage lookup in case the project moved concurrently
		// between GetProject and ListLifecycleStages.
		rechecked, err := r.Queries.GetProject(ctx, projectID)
		if err != nil {
			return autoDeployTarget{}, err
		}
		if !rechecked.LifecycleID.Valid ||
			rechecked.AutoDeployDisabled != 0 ||
			rechecked.LifecycleID == project.LifecycleID {
			return autoDeployTarget{}, nil
		}
	}
	return autoDeployTarget{}, errors.New(
		"project lifecycle changed concurrently",
	)
}

func (r *Repository) createAutoDeploymentAttempt(
	ctx context.Context,
	projectID, releaseID, candidateLC, candidateEnv int64,
	note string,
) (DeploymentResult, bool, bool, error) {
	var (
		result    DeploymentResult
		triggered bool
		retry     bool
	)
	err := withSQLiteBusyRetry(ctx, func() error {
		result = DeploymentResult{}
		triggered = false
		retry = false
		return r.withQueueTx(
			ctx,
			func(ctx context.Context, q *db.Queries) error {
				lockedLC, err := q.LockLifecycle(ctx, candidateLC)
				if err != nil {
					return err
				}
				if lockedLC == 0 {
					retry = true
					return nil
				}
				stages, err := q.ListLifecycleStages(ctx, candidateLC)
				if err != nil {
					return err
				}
				if len(stages) == 0 || stages[0].AutoDeploy == 0 {
					// Confirm the project still targets candidateLC before
					// returning a policy skip; if it moved to another
					// lifecycle concurrently, retry discovery.
					lockedProj, err := q.LockProject(ctx, projectID)
					if err != nil {
						return err
					}
					if lockedProj == 0 {
						return sql.ErrNoRows
					}
					project, err := q.GetProject(ctx, projectID)
					if err != nil {
						return err
					}
					if project.LifecycleID.Valid &&
						project.LifecycleID.Int64 != candidateLC {
						retry = true
					}
					return nil
				}
				if stages[0].EnvironmentID != candidateEnv {
					retry = true
					return nil
				}
				lockedEnv, err := q.LockDeploymentEnvironment(
					ctx, candidateEnv,
				)
				if err != nil {
					return err
				}
				if lockedEnv == 0 {
					retry = true
					return nil
				}
				lockedProj, err := q.LockProject(ctx, projectID)
				if err != nil {
					return err
				}
				if lockedProj == 0 {
					return sql.ErrNoRows
				}
				project, err := q.GetProject(ctx, projectID)
				if err != nil {
					return err
				}
				if !project.LifecycleID.Valid ||
					project.AutoDeployDisabled != 0 {
					return nil
				}
				if project.LifecycleID.Int64 != candidateLC ||
					shouldAutoPromote(project, stages) {
					retry = true
					return nil
				}
				argoConns, err := q.ListArgoConnections(ctx, projectID)
				if err != nil {
					return err
				}
				if len(argoConns) > 0 {
					return nil
				}
				stage1 := stages[0]
				initialStatus := "pending"
				if stage1.RequiresApproval != 0 {
					initialStatus = "pending_approval"
				}
				result, err = r.createDeploymentWithSelection(
					ctx,
					q,
					db.CreateDeploymentParams{
						ReleaseID:     releaseID,
						EnvironmentID: stage1.EnvironmentID,
						Status:        initialStatus,
						Forced:        0,
						Note: sql.NullString{
							String: note,
							Valid:  note != "",
						},
					},
					nil,
				)
				if err != nil {
					return err
				}
				triggered = true
				return nil
			},
		)
	})
	return result, triggered, retry, err
}
