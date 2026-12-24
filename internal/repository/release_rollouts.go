package repository

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/containerenv"
	"durpdeploy/internal/db"
	"durpdeploy/internal/roles"
)

const (
	RolloutStateRunning          = "running"
	RolloutStateAwaitingApproval = "awaiting_approval"
	RolloutStatePaused           = "paused"
	RolloutStateSucceeded        = "succeeded"
	RolloutStateFailed           = "failed"
	RolloutStateCancelled        = "cancelled"

	RolloutStageSkipped          = "skipped"
	RolloutStageWaiting          = "waiting"
	RolloutStageAwaitingApproval = "awaiting_approval"
	RolloutStageActive           = "active"
	RolloutStageSucceeded        = "succeeded"
	RolloutStageFailed           = "failed"
	RolloutStageCancelled        = "cancelled"

	DeploymentStatusWaitingRollout = "waiting_rollout"
)

var (
	ErrRolloutNoLifecycle = errors.New(
		"project has no lifecycle assigned",
	)
	ErrRolloutNoStages          = errors.New("assigned lifecycle has no stages")
	ErrRolloutNoRemainingStages = errors.New(
		"release already succeeded across all lifecycle stages",
	)
	ErrRolloutMissingArgoTarget = errors.New(
		"lifecycle stage has no ArgoCD target configured",
	)
	ErrRolloutMissingArgoPackage = errors.New(
		"release has no attached package or Git snapshot for ArgoCD rollout",
	)
	ErrRolloutArgoStageIncompatible = errors.New(
		"package ArgoCD stage cannot follow an existing-source ArgoCD stage in a rollout",
	)
	ErrRolloutConflict = errors.New(
		"release rollout cannot be modified in its current state",
	)
	ErrRolloutApprovalRequired = errors.New(
		"rollout is waiting for deployment approval; approve the pending deployment instead",
	)
	ErrRolloutNotFound            = errors.New("release rollout not found")
	ErrRolloutAuthorizationDenied = errors.New(
		"operator is not authorized to deploy this project",
	)
)

const rolloutAuthRevokedPauseReason = "Paused: operator or API token no longer has permission to deploy this project. An authorized operator may resume this rollout."

type ReleaseRolloutRequest struct {
	ProjectID             int64
	ReleaseID             int64
	ActorUserID           int64
	ActorEmail            string
	RestartFromFirstStage bool
	ManualPromotion       bool
	ExpectedEnvironmentID int64
	autoDeploy            bool
	Note                  string
}

type ReleaseRolloutStageView struct {
	Stage                    db.ReleaseRolloutStage `json:"stage"`
	DeploymentStatus         string                 `json:"deployment_status,omitempty"`
	QueuePosition            int64                  `json:"queue_position,omitempty"`
	CleanupUnconfirmed       bool                   `json:"cleanup_unconfirmed,omitempty"`
	AwaitingArtifactApproval bool                   `json:"awaiting_artifact_approval,omitempty"`
}

type ReleaseRolloutDetail struct {
	Rollout        db.ReleaseRollout         `json:"rollout"`
	ProjectName    string                    `json:"project_name"`
	ReleaseVersion string                    `json:"release_version"`
	ActorEmail     string                    `json:"actor_email,omitempty"`
	Stages         []ReleaseRolloutStageView `json:"stages"`
}

type RolloutCreateResult struct {
	Detail              ReleaseRolloutDetail
	ActivatedDeployment *DeploymentResult
}

type RolloutAdvanceResult struct {
	Rollout             db.ReleaseRollout
	ActivatedDeployment *DeploymentResult
	Transitioned        bool
}

type RolloutCancelResult struct {
	Rollout          db.ReleaseRollout
	ActiveDeployment *db.Deployment
}

func IsTerminalRolloutState(state string) bool {
	return state == RolloutStateSucceeded ||
		state == RolloutStateFailed ||
		state == RolloutStateCancelled
}

func rolloutUserID(id int64) sql.NullInt64 {
	return sql.NullInt64{Int64: id, Valid: id > 0}
}

func rolloutEffectiveNote(note string, rolloutID int64) string {
	if note != "" {
		return note
	}
	return fmt.Sprintf("Rollout #%d", rolloutID)
}

// CreateReleaseRollout creates a durable rollout for one release across the
// project's lifecycle stages. Scripted rollouts pre-capture every planned
// stage as a dormant waiting_rollout deployment before activating the first
// eligible stage. ArgoCD rollouts freeze stage order, variable digests, and
// package/Git pins, then prepare and admit each stage live at activation time.
func (r *Repository) CreateReleaseRollout(
	ctx context.Context,
	req ReleaseRolloutRequest,
	idempotency IdempotencyRequest,
	inv TokenInvocation,
) (RolloutCreateResult, error) {
	if req.ProjectID <= 0 || req.ReleaseID <= 0 || req.ActorUserID <= 0 {
		return RolloutCreateResult{}, ErrRolloutConflict
	}
	if err := r.MaintainArtifactGates(ctx); err != nil {
		return RolloutCreateResult{}, err
	}
	const maxCandidateRetries = 5
	for range maxCandidateRetries {
		candLC, candEnvIDs, err := r.rolloutCandidate(ctx, req.ProjectID)
		if err != nil {
			return RolloutCreateResult{}, err
		}
		argoPlans := r.prefetchRolloutArgo(ctx, req, candEnvIDs)
		res, err := r.createRolloutAttempt(
			ctx, req, candLC, candEnvIDs, argoPlans, idempotency, inv,
		)
		if errors.Is(err, errDeploymentLifecycleChanged) {
			continue
		}
		if err != nil {
			return RolloutCreateResult{}, err
		}
		if res.Detail.Rollout.Operation == ArgoSyncOperation {
			adv, advErr := r.AdvanceReleaseRollout(ctx, res.Detail.Rollout.ID)
			if advErr == nil {
				res.ActivatedDeployment = adv.ActivatedDeployment
			}
			if detail, loadErr := r.GetReleaseRolloutDetailForInvocation(
				ctx, req.ProjectID, res.Detail.Rollout.ID, inv,
			); loadErr == nil {
				res.Detail = detail
				// Keep cached idempotent response aligned with the returned
				// post-activation representation only while still owned.
				_ = idempotency.Complete(ctx, r.Queries, res.Detail)
			}
		}
		r.NotifyRollout()
		return res, nil
	}
	return RolloutCreateResult{}, errors.New(
		"project lifecycle changed concurrently",
	)
}

func (r *Repository) resolveDeferredArgoRolloutPackage(
	ctx context.Context, projectID, releaseID int64,
) {
	targets, err := r.Queries.CountArgoPackageTargets(ctx, projectID)
	if err != nil || targets == 0 {
		return
	}
	if _, err := r.Queries.GetReleaseArgoGitSnapshot(
		ctx, releaseID,
	); err == nil {
		return
	}
	pin, err := r.Queries.GetReleaseArtifact(ctx, releaseID)
	if err != nil || pin.Sha256 != "" {
		return
	}
	if _, download, err := r.pullArgoPackage(
		ctx, projectID, releaseID,
	); err == nil && download.Path != "" {
		_ = os.Remove(download.Path)
	}
}

func (r *Repository) prefetchRolloutArgo(
	ctx context.Context, req ReleaseRolloutRequest, envIDs []int64,
) map[int64]ArgoSyncPlan {
	conns, err := r.Queries.ListArgoConnections(ctx, req.ProjectID)
	if err != nil || len(conns) == 0 {
		return nil
	}
	r.resolveDeferredArgoRolloutPackage(ctx, req.ProjectID, req.ReleaseID)
	if req.RestartFromFirstStage {
		return nil
	}
	plans := make(map[int64]ArgoSyncPlan, len(envIDs))
	for _, envID := range envIDs {
		plan, err := r.ArgoSyncPlan(ctx, req.ProjectID, envID)
		if err != nil {
			// Package targets return ErrChanged and unreachable clusters fail
			// cleanly; skip matching simply executes the stage if unsure.
			continue
		}
		plans[envID] = plan
	}
	return plans
}

func (r *Repository) rolloutCandidate(
	ctx context.Context, projectID int64,
) (int64, []int64, error) {
	project, err := r.Queries.GetProject(ctx, projectID)
	if err != nil {
		return 0, nil, err
	}
	if !project.LifecycleID.Valid {
		return 0, nil, ErrRolloutNoLifecycle
	}
	stages, err := r.Queries.ListLifecycleStages(ctx, project.LifecycleID.Int64)
	if err != nil {
		return 0, nil, err
	}
	if len(stages) == 0 {
		return 0, nil, ErrRolloutNoStages
	}
	return project.LifecycleID.Int64, lifecycleEnvironmentIDs(stages), nil
}

func lifecycleEnvironmentIDs(stages []db.LifecycleStage) []int64 {
	ids := make([]int64, len(stages))
	for i, stage := range stages {
		ids[i] = stage.EnvironmentID
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func (req ReleaseRolloutRequest) checkConflicts(
	ctx context.Context, q *db.Queries,
) error {
	if req.ManualPromotion {
		err := checkReleaseIdle(ctx, q, req.ReleaseID)
		if errors.Is(err, ErrReleaseHasActiveDeployment) {
			return ErrRolloutConflict
		}
		return err
	}
	active, err := q.HasActiveRolloutForRelease(ctx, req.ReleaseID)
	if err != nil {
		return err
	}
	if active != 0 {
		return ErrRolloutConflict
	}
	return nil
}

func (r *Repository) createRolloutAttempt(
	ctx context.Context,
	req ReleaseRolloutRequest,
	candLC int64,
	candEnvIDs []int64,
	argoPlans map[int64]ArgoSyncPlan,
	idempotency IdempotencyRequest,
	inv TokenInvocation,
) (RolloutCreateResult, error) {
	var res RolloutCreateResult
	err := r.withRolloutTx(
		ctx,
		nil,
		func(ctx context.Context, q *db.Queries) error {
			res = RolloutCreateResult{}
			plan, err := lockRolloutPlan(ctx, q, req, candLC, candEnvIDs, inv)
			if err != nil {
				return err
			}
			if err := req.checkConflicts(ctx, q); err != nil {
				return err
			}
			if err := idempotency.Claim(ctx, q); err != nil {
				return err
			}
			ctx = context.WithValue(
				ctx, lockedLifecycleKey{}, plan.row.LifecycleID,
			)
			txRepo := *r
			txRepo.Queries = q
			if req.autoDeploy {
				conns, err := q.ListArgoConnections(ctx, req.ProjectID)
				if err != nil || len(conns) != 0 {
					return err
				}
			}
			res, err = txRepo.createPlannedRollout(
				ctx, plan, argoPlans, req.ExpectedEnvironmentID,
			)
			if err != nil {
				return err
			}
			if inv.Scope == TokenScopeExecute {
				res.Detail.HidePriorDeployments()
			}
			if req.autoDeploy {
				rolloutAudit(
					ctx,
					&res.Detail.Rollout,
					"create_release_rollout",
					map[string]any{
						"trigger":    "auto_deploy",
						"release_id": req.ReleaseID,
					},
				)
			}
			return idempotency.Complete(ctx, q, res.Detail)
		},
	)
	return res, err
}

// Both execution modes use the same locked lifecycle, release and actor.
type rolloutPlan struct {
	row          db.CreateReleaseRolloutParams
	project      db.Project
	release      db.Release
	stages       []db.CreateReleaseRolloutStageParams
	environments map[int64]db.Environment
	restart      bool
	preview      bool
	inputs       deploymentInputs
}

func lockRolloutPlan(
	ctx context.Context, q *db.Queries, req ReleaseRolloutRequest,
	lifecycleID int64, envIDs []int64, inv TokenInvocation,
) (*rolloutPlan, error) {
	locked, err := q.LockLifecycle(ctx, lifecycleID)
	if err != nil {
		return nil, err
	}
	if locked == 0 {
		return nil, errDeploymentLifecycleChanged
	}
	lc, err := q.GetLifecycle(ctx, lifecycleID)
	if err != nil {
		return nil, err
	}
	stages, err := q.ListLifecycleStages(ctx, lifecycleID)
	if err != nil {
		return nil, err
	}
	if req.autoDeploy && (len(stages) < 2 || stages[0].AutoDeploy == 0) {
		return nil, errDeploymentLifecycleChanged
	}
	if len(stages) == 0 {
		return nil, ErrRolloutNoStages
	}
	envs, err := lockRolloutEnvironments(ctx, q, stages, envIDs)
	if err != nil {
		return nil, err
	}
	plan := &rolloutPlan{
		restart: req.RestartFromFirstStage, environments: envs,
		row: db.CreateReleaseRolloutParams{
			ProjectID: req.ProjectID, ReleaseID: req.ReleaseID,
			LifecycleID:           sql.NullInt64{Int64: lc.ID, Valid: true},
			LifecycleNameSnapshot: lc.Name, Operation: "script",
			InitiatedByUserID: rolloutUserID(req.ActorUserID),
			ActorUserID:       rolloutUserID(req.ActorUserID),
			InvokingTokenID:   nullable(inv.TokenID),
			State:             RolloutStateRunning, Note: req.Note,
		},
	}
	plan.setStages(stages)
	if req.ManualPromotion {
		plan.row.ManualPromotion = 1
	}
	if err := plan.lockRelease(ctx, q); err != nil {
		return nil, err
	}
	if req.autoDeploy &&
		(plan.project.AutoPromote == 0 || plan.project.AutoDeployDisabled != 0) {
		return nil, errDeploymentLifecycleChanged
	}
	actorEmail, err := verifyRolloutActorAndTokenTx(
		ctx, q, req.ActorUserID, req.ProjectID, inv,
	)
	if err != nil {
		return nil, err
	}
	if req.ActorEmail != "" {
		actorEmail = req.ActorEmail
	}
	plan.row.InitiatedByEmail = actorEmail
	return plan, nil
}

func (plan *rolloutPlan) setStages(stages []db.LifecycleStage) {
	for i, stage := range stages {
		plan.stages = append(plan.stages, db.CreateReleaseRolloutStageParams{
			Position: int64(i), State: RolloutStageWaiting,
			EnvironmentID: sql.NullInt64{
				Int64: stage.EnvironmentID,
				Valid: true,
			},
			EnvironmentNameSnapshot: plan.environments[stage.EnvironmentID].Name,
			RequiresApproval:        stage.RequiresApproval,
		})
	}
}

func lockRolloutEnvironments(
	ctx context.Context,
	q *db.Queries,
	stages []db.LifecycleStage,
	envIDs []int64,
) (map[int64]db.Environment, error) {
	if !slices.Equal(lifecycleEnvironmentIDs(stages), envIDs) {
		return nil, errDeploymentLifecycleChanged
	}
	envs := make(map[int64]db.Environment, len(envIDs))
	for _, id := range envIDs {
		locked, err := q.LockDeploymentEnvironment(ctx, id)
		if err != nil {
			return nil, err
		}
		if locked == 0 {
			return nil, errDeploymentLifecycleChanged
		}
		env, err := q.GetEnvironment(ctx, id)
		if err != nil {
			return nil, err
		}
		envs[id] = env
	}
	return envs, nil
}

func (p *rolloutPlan) lockRelease(ctx context.Context, q *db.Queries) error {
	locked, err := q.LockProject(ctx, p.row.ProjectID)
	if err != nil {
		return err
	}
	if locked == 0 {
		return sql.ErrNoRows
	}
	project, err := q.GetProject(ctx, p.row.ProjectID)
	if err != nil {
		return err
	}
	if !project.LifecycleID.Valid {
		return ErrRolloutNoLifecycle
	}
	if project.LifecycleID != p.row.LifecycleID {
		return errDeploymentLifecycleChanged
	}
	locked, err = q.LockRelease(ctx, p.row.ReleaseID)
	if err != nil {
		return err
	}
	if locked == 0 {
		return sql.ErrNoRows
	}
	release, err := q.GetDeploymentRelease(ctx, p.row.ReleaseID)
	if err != nil {
		return err
	}
	if release.ProjectID != project.ID {
		return sql.ErrNoRows
	}
	p.project, p.release = project, release
	return nil
}

func verifyRolloutActorAndTokenTx(
	ctx context.Context,
	q *db.Queries,
	actorUserID, projectID int64,
	inv TokenInvocation,
) (string, error) {
	if actorUserID <= 0 {
		return "", ErrRolloutAuthorizationDenied
	}
	user, err := q.GetUserByID(ctx, actorUserID)
	if err != nil {
		return "", ErrRolloutAuthorizationDenied
	}
	effective, member, err := EffectiveProjectRole(ctx, q, user, projectID)
	if err != nil || !member || !roles.AtLeast(effective, "deployer") {
		return "", ErrRolloutAuthorizationDenied
	}
	if err := verifyRolloutTokenTx(ctx, q, inv, projectID); err != nil {
		return "", err
	}
	return user.Email, nil
}

func verifyRolloutTokenTx(
	ctx context.Context, q *db.Queries, inv TokenInvocation, projectID int64,
) error {
	if inv.TokenID == "" {
		return nil
	}
	token, user, err := loadActiveTokenAndOwnerTx(ctx, q, inv)
	if err != nil {
		return err
	}
	effective, member, err := EffectiveProjectRole(ctx, q, user, projectID)
	if err != nil || !member || !roles.AtLeast(effective, "deployer") {
		return ErrTokenExecutionDenied
	}
	switch token.Scope {
	case TokenScopeGlobal:
		if token.TokenRole != "" &&
			!roles.AtLeast(token.TokenRole, "deployer") {
			return ErrTokenExecutionDenied
		}
		return nil
	case TokenScopeScoped:
		if !roles.AtLeast(token.TokenRole, "deployer") {
			return ErrTokenExecutionDenied
		}
		projectIDs, err := q.ListApiTokenProjectIDs(ctx, token.ID)
		if err != nil || !slices.Contains(projectIDs, projectID) {
			return ErrTokenExecutionDenied
		}
		return nil
	case TokenScopeExecute:
		return VerifyExecuteTokenForDeploymentTx(ctx, q, inv, projectID)
	default:
		return ErrTokenExecutionDenied
	}
}

func (r *Repository) firstRolloutStage(
	ctx context.Context, plan *rolloutPlan, argoPlans map[int64]ArgoSyncPlan,
) (int, error) {
	conns, err := r.Queries.ListArgoConnections(ctx, plan.row.ProjectID)
	if err != nil {
		return -1, err
	}
	// Capture inherited variables once, even at READ COMMITTED isolation.
	plan.inputs.variables, err = r.projectDeploymentVariables(
		ctx, plan.project, plan.release.ID,
	)
	if err != nil {
		return -1, err
	}
	if len(conns) > 0 {
		plan.row.Operation = ArgoSyncOperation
		err = r.planArgoStages(ctx, plan, conns, argoPlans)
	} else {
		err = r.planScriptStages(ctx, plan)
	}
	if err != nil {
		return -1, err
	}
	first := slices.IndexFunc(
		plan.stages,
		func(s db.CreateReleaseRolloutStageParams) bool {
			return !s.SkippedPriorDeploymentID.Valid
		},
	)
	if first < 0 {
		return -1, ErrRolloutNoRemainingStages
	}
	return first, nil
}

func (r *Repository) createPlannedRollout(
	ctx context.Context, plan *rolloutPlan, argoPlans map[int64]ArgoSyncPlan,
	expectedEnv int64,
) (RolloutCreateResult, error) {
	first, err := r.firstRolloutStage(ctx, plan, argoPlans)
	if err != nil {
		return RolloutCreateResult{}, err
	}
	if expectedEnv != 0 &&
		plan.stages[first].EnvironmentID.Int64 != expectedEnv {
		return RolloutCreateResult{}, ErrRolloutConflict
	}
	if plan.row.Operation == "script" &&
		plan.stages[first].RequiresApproval != 0 {
		plan.row.State = RolloutStateAwaitingApproval
	}
	now, err := r.Queries.CurrentUnixTime(ctx)
	if err != nil {
		return RolloutCreateResult{}, err
	}
	plan.row.StartedAt = sql.NullInt64{Int64: now, Valid: true}
	row, err := r.Queries.CreateReleaseRollout(ctx, plan.row)
	if err != nil {
		return RolloutCreateResult{}, err
	}
	return r.insertRolloutStages(ctx, plan, row, first)
}

func (r *Repository) planScriptStages(
	ctx context.Context, plan *rolloutPlan,
) error {
	steps, err := r.deploymentStepsFromRelease(plan.release.StepsJson)
	if err != nil {
		return err
	}
	plan.inputs.steps = steps
	if plan.inputs.variables == nil {
		plan.inputs.variables = []db.ReleaseVariable{}
	}
	if plan.restart {
		return nil
	}
	var expectedArtifact *db.ReleaseArtifact
	if art, err := r.Queries.GetReleaseArtifact(ctx, plan.release.ID); err == nil {
		expectedArtifact = &art
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	for i, stage := range plan.stages {
		env := plan.environments[stage.EnvironmentID.Int64]
		prior, err := r.priorScriptDeployment(ctx, plan, env, expectedArtifact)
		if err != nil || !prior.Valid {
			return err
		}
		plan.stages[i].SkippedPriorDeploymentID = prior
	}
	return nil
}

func (r *Repository) insertRolloutStages(
	ctx context.Context, plan *rolloutPlan, row db.ReleaseRollout, first int,
) (RolloutCreateResult, error) {
	result := RolloutCreateResult{Detail: ReleaseRolloutDetail{
		Rollout: row, ProjectName: plan.project.Name,
		ReleaseVersion: plan.release.Version, ActorEmail: row.InitiatedByEmail,
	}}
	for i, stage := range plan.stages {
		stage.RolloutID = row.ID
		var view ReleaseRolloutStageView
		switch {
		case i < first:
			stage.State = RolloutStageSkipped
			stage.FinishedAt = plan.row.StartedAt
			view.DeploymentStatus = "succeeded"
		case row.Operation == "script":
			dep, err := r.snapshotScriptStage(
				ctx, row, plan.inputs, &stage, i == first,
			)
			if err != nil {
				return RolloutCreateResult{}, err
			}
			view.DeploymentStatus = dep.Deployment.Status
			if i == first {
				result.ActivatedDeployment = &dep
			}
		}
		saved, err := r.Queries.CreateReleaseRolloutStage(ctx, stage)
		if err != nil {
			return RolloutCreateResult{}, err
		}
		view.Stage = saved
		result.Detail.Stages = append(result.Detail.Stages, view)
	}
	return result, nil
}

// Snapshot dormant deployments without a token. Bind the operator at activation.
func (r *Repository) snapshotScriptStage(
	ctx context.Context, row db.ReleaseRollout, inputs deploymentInputs,
	stage *db.CreateReleaseRolloutStageParams, activate bool,
) (DeploymentResult, error) {
	q := r.Queries
	dep, err := r.createDeploymentWithStepsAndVariables(
		ctx,
		q,
		db.CreateDeploymentParams{
			ReleaseID: row.ReleaseID, EnvironmentID: stage.EnvironmentID.Int64,
			Status: DeploymentStatusWaitingRollout, AnsibleCheckMode: AnsibleCheckMode(false),
			Note: nullable(rolloutEffectiveNote(row.Note, row.ID)),
		},
		inputs,
		"",
		"",
		"script",
	)
	if err != nil {
		return DeploymentResult{}, err
	}
	stage.DeploymentID = sql.NullInt64{Int64: dep.Deployment.ID, Valid: true}
	if err := q.CopyReleaseArtifactToDeployment(ctx, db.CopyReleaseArtifactToDeploymentParams{
		ReleaseID: row.ReleaseID, DeploymentID: dep.Deployment.ID,
	}); err != nil {
		return DeploymentResult{}, err
	}
	if !activate {
		return dep, nil
	}
	stage.State = RolloutStageActive
	if stage.RequiresApproval != 0 {
		stage.State = RolloutStageAwaitingApproval
	}
	stage.ActivatedAt = row.StartedAt
	dep.Deployment, err = activateScriptDeploymentTx(
		ctx,
		q,
		row,
		stage.DeploymentID.Int64,
		stage.EnvironmentID.Int64,
		stage.RequiresApproval != 0,
	)
	if err != nil {
		return DeploymentResult{}, err
	}
	auditStageActivation(ctx, row, stage.Position, dep.Deployment)
	return dep, nil
}

func (r *Repository) priorScriptDeployment(
	ctx context.Context,
	plan *rolloutPlan,
	env db.Environment,
	artifact *db.ReleaseArtifact,
) (sql.NullInt64, error) {
	candidates, err := r.Queries.ListSuccessfulDeploymentsForReleaseEnv(
		ctx, db.ListSuccessfulDeploymentsForReleaseEnvParams{
			ReleaseID: plan.release.ID, EnvironmentID: env.ID,
		})
	if err != nil || len(candidates) == 0 {
		return sql.NullInt64{}, err
	}
	vars, err := canonicalResolvedVariables(plan.inputs.variables, env.ID)
	if err != nil {
		return sql.NullInt64{}, err
	}
	target, err := r.DecryptVerificationTarget(env.VerificationTarget)
	if err != nil {
		return sql.NullInt64{}, err
	}
	for _, cand := range candidates {
		ok, err := r.scriptDeploymentMatchesInputsTx(
			ctx, cand, env, plan.inputs.steps, vars, artifact, target,
		)
		if err != nil || ok {
			return sql.NullInt64{Int64: cand.ID, Valid: ok}, err
		}
	}
	return sql.NullInt64{}, nil
}

// canonicalResolvedVariables resolves environment overrides using the runner's
// exact precedence rules so global vs environment-scoped swaps are never
// conflated.
func canonicalResolvedVariables(
	vars []db.ReleaseVariable, envID int64,
) ([]containerenv.ResolvedVariable, error) {
	resolved, err := containerenv.ResolveReleaseVariables(vars, envID)
	if err != nil {
		return nil, err
	}
	resolved = slices.DeleteFunc(
		resolved,
		func(v containerenv.ResolvedVariable) bool {
			return containerenv.IsEnvironmentIdentity(v.Name)
		},
	)
	slices.SortFunc(resolved, func(a, b containerenv.ResolvedVariable) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return resolved, nil
}

func resolvedVariablesDigest(
	vars []db.ReleaseVariable, envID int64, envName string,
) (string, error) {
	resolved, err := canonicalResolvedVariables(vars, envID)
	if err != nil {
		return "", err
	}
	globalPaths := map[string]string{}
	scopedPaths := map[string]string{}
	for _, input := range vars {
		if !input.EnvironmentID.Valid {
			globalPaths[input.Name] = input.HelmPath
		} else if input.EnvironmentID.Int64 == envID {
			scopedPaths[input.Name] = input.HelmPath
		}
	}
	type digestVariable struct {
		Name     string `json:"name"`
		Value    string `json:"value"`
		Secret   bool   `json:"secret"`
		HelmPath string `json:"helm_path,omitempty"`
	}
	entries := make([]digestVariable, 0, len(resolved))
	for _, v := range resolved {
		hp := scopedPaths[v.Name]
		if hp == "" {
			hp = globalPaths[v.Name]
		}
		entries = append(entries, digestVariable{
			Name:     v.Name,
			Value:    v.Value,
			Secret:   v.Secret,
			HelmPath: hp,
		})
	}
	encoded, err := json.Marshal(struct {
		EnvName   string           `json:"env_name"`
		Variables []digestVariable `json:"variables"`
	}{envName, entries})
	if err != nil {
		return "", err
	}
	return argocd.Digest(encoded), nil
}

func argoStageInputsDigestFromVarDigest(
	varDigest, verifType, verifTarget string, verifTimeout int64,
) (string, error) {
	encoded, err := json.Marshal(struct {
		VariablesDigest     string `json:"variables_digest"`
		VerificationType    string `json:"verification_type"`
		VerificationTarget  string `json:"verification_target"`
		VerificationTimeout int64  `json:"verification_timeout"`
	}{
		varDigest, verifType, verifTarget, verifTimeout,
	})
	if err != nil {
		return "", err
	}
	return argocd.Digest(encoded), nil
}

func (r *Repository) argoStageInputsDigest(
	vars []db.ReleaseVariable, env db.Environment,
) (string, error) {
	varDigest, err := resolvedVariablesDigest(vars, env.ID, env.Name)
	if err != nil {
		return "", err
	}
	verifTarget := ""
	verifTimeout := int64(0)
	if env.VerificationType != "" {
		verifTarget, err = r.DecryptVerificationTarget(env.VerificationTarget)
		if err != nil {
			return "", err
		}
		verifTimeout = env.VerificationTimeoutSeconds
	}
	return argoStageInputsDigestFromVarDigest(
		varDigest, env.VerificationType, verifTarget, verifTimeout,
	)
}

// frozenDeploymentVariablesTx loads ONLY an explicit frozen deployment variable
// snapshot, failing closed (hasSnap=false) on legacy deployments that lack one
// so refreshed release variables can never falsely match an older execution.
func (r *Repository) frozenDeploymentVariablesTx(
	ctx context.Context, q *db.Queries, deploymentID int64,
) ([]db.ReleaseVariable, bool, error) {
	row, err := q.GetDeploymentVariableSnapshot(ctx, deploymentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("get deployment variables: %w", err)
	}
	vars, err := r.decodeDeploymentVariables(row.Value)
	return vars, true, err
}

// A prior success must have used the same injected environment name
// and have no outstanding local, remote, or Argo CD cleanup.
func (r *Repository) priorDeploymentReady(
	ctx context.Context, id int64, name sql.NullString, env db.Environment,
) (bool, error) {
	if !name.Valid || name.String != env.Name {
		return false, nil
	}
	pending, err := r.Queries.ListUnresolvedDeploymentCleanup(ctx, []int64{id})
	return len(pending) == 0, err
}

func (r *Repository) scriptDeploymentMatchesInputsTx(
	ctx context.Context,
	cand db.ListSuccessfulDeploymentsForReleaseEnvRow,
	env db.Environment,
	expectedSteps []DeploymentStepSnapshot,
	expectedVars []containerenv.ResolvedVariable,
	expectedArtifact *db.ReleaseArtifact,
	expectedVerifTarget string,
) (bool, error) {
	q := r.Queries
	ok, err := r.priorDeploymentReady(
		ctx, cand.ID, cand.EnvironmentNameSnapshot, env,
	)
	if err != nil || !ok {
		return false, err
	}

	// 1. Compare frozen step snapshot (fail closed if legacy snapshot is absent).
	src, err := q.GetDeploymentStepSource(ctx, cand.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	candSteps, err := r.deploymentStepsFromRelease(src.StepsJson)
	if err != nil || !equalStepSnapshots(expectedSteps, candSteps) {
		return false, nil
	}

	// 2. Compare frozen variable snapshot with environment override precedence
	// (fail closed if legacy variable snapshot is absent).
	candVars, hasSnap, err := r.frozenDeploymentVariablesTx(ctx, q, cand.ID)
	if err != nil || !hasSnap {
		return false, err
	}
	candResolved, err := canonicalResolvedVariables(candVars, env.ID)
	if err != nil || !slices.Equal(expectedVars, candResolved) {
		return false, nil
	}

	// 3. Compare frozen package artifact pin.
	candArt, err := q.GetDeploymentArtifact(ctx, cand.ID)
	if errors.Is(err, sql.ErrNoRows) {
		if expectedArtifact != nil {
			return false, nil
		}
	} else if err != nil {
		return false, err
	} else if expectedArtifact == nil ||
		candArt.RepositoryID != expectedArtifact.RepositoryID ||
		candArt.Url != expectedArtifact.Url ||
		candArt.Version != expectedArtifact.Version ||
		candArt.Sha256 != expectedArtifact.Sha256 ||
		candArt.Size != expectedArtifact.Size {
		return false, nil
	}

	// 4. Compare frozen verification inputs.
	return r.deploymentVerificationMatchesTx(
		ctx, cand.ID, env, expectedVerifTarget,
	)
}

func (r *Repository) deploymentVerificationMatchesTx(
	ctx context.Context,
	candID int64,
	env db.Environment,
	expectedVerifTarget string,
) (bool, error) {
	candVerif, err := r.Queries.GetDeploymentVerification(ctx, candID)
	if errors.Is(err, sql.ErrNoRows) {
		return env.VerificationType == "", nil
	}
	if err != nil {
		return false, err
	}
	if candVerif.Type != env.VerificationType ||
		candVerif.TimeoutSeconds != env.VerificationTimeoutSeconds {
		return false, nil
	}
	candTarget, err := r.DecryptVerificationTarget(candVerif.Target)
	if err != nil {
		return false, err
	}
	return candTarget == expectedVerifTarget, nil
}

func equalStepSnapshots(a, b []DeploymentStepSnapshot) bool {
	return slices.EqualFunc(a, b, func(x, y DeploymentStepSnapshot) bool {
		if x.CreateDeploymentStepParams != y.CreateDeploymentStepParams {
			return false
		}
		if slices.Equal(x.Selectors, y.Selectors) {
			return true
		}
		sx, sy := slices.Clone(x.Selectors), slices.Clone(y.Selectors)
		slices.Sort(sx)
		slices.Sort(sy)
		return slices.Equal(sx, sy)
	})
}

// GetReleaseRolloutDetail loads a rollout and enriches each stage with live
// deployment status, queue position, and unresolved cleanup/artifact flags.
func (r *Repository) GetReleaseRolloutDetail(
	ctx context.Context, projectID, rolloutID int64,
) (ReleaseRolloutDetail, error) {
	return r.GetReleaseRolloutDetailForInvocation(
		ctx, projectID, rolloutID, TokenInvocation{},
	)
}

func (r *Repository) GetReleaseRolloutDetailForInvocation(
	ctx context.Context, projectID, rolloutID int64, inv TokenInvocation,
) (ReleaseRolloutDetail, error) {
	row, err := r.Queries.GetReleaseRolloutForProject(
		ctx,
		db.GetReleaseRolloutForProjectParams{
			ID:        rolloutID,
			ProjectID: projectID,
		},
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ReleaseRolloutDetail{}, ErrRolloutNotFound
	}
	if err != nil {
		return ReleaseRolloutDetail{}, err
	}
	headers := []db.ListRolloutHeadersRow{db.ListRolloutHeadersRow(row)}
	items, err := r.rolloutDetails(ctx, headers, inv)
	if err != nil {
		return ReleaseRolloutDetail{}, err
	}
	if len(items) == 0 {
		return ReleaseRolloutDetail{}, ErrRolloutNotFound
	}
	return items[0], nil
}

func (r *Repository) ListRollouts(
	ctx context.Context, projectID, limit, offset int64, inv TokenInvocation,
) ([]ReleaseRolloutDetail, int64, error) {
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	page := db.ListRolloutHeadersParams{
		ProjectID: projectID, PageLimit: limit, PageOffset: offset,
	}
	if inv.Scope == TokenScopeExecute {
		page.Scoped, page.InvokingTokenID = 1, nullable(inv.TokenID)
	}
	rows, err := r.Queries.ListRolloutHeaders(ctx, page)
	if err != nil {
		return nil, 0, err
	}
	items, err := r.rolloutDetails(ctx, rows, inv)
	if err != nil {
		return nil, 0, err
	}
	total, err := r.Queries.CountReleaseRolloutsByProject(ctx,
		db.CountReleaseRolloutsByProjectParams{
			ProjectID: projectID, Scoped: page.Scoped, InvokingTokenID: page.InvokingTokenID,
		})
	return items, total, err
}

// A skipped stage can refer to a successful deployment owned by another token.
func (d *ReleaseRolloutDetail) HidePriorDeployments() {
	for i := range d.Stages {
		if v := &d.Stages[i]; v.Stage.State == RolloutStageSkipped {
			v.Stage.SkippedPriorDeploymentID = sql.NullInt64{}
			v.DeploymentStatus = ""
		}
	}
}

// Keep page order and check ownership on both sides of the live status reads.
// A handoff can move a rollout out of an execution token's page mid-request.
func (r *Repository) rolloutDetails(
	ctx context.Context,
	rows []db.ListRolloutHeadersRow,
	inv TokenInvocation,
) ([]ReleaseRolloutDetail, error) {
	items := make([]ReleaseRolloutDetail, 0, len(rows))
	ids := make([]int64, 0, len(rows))
	byID := make(map[int64]*ReleaseRolloutDetail, len(rows))
	scoped := inv.Scope == TokenScopeExecute
	token := nullable(inv.TokenID)
	for _, header := range rows {
		row := header.ReleaseRollout
		if scoped && (!token.Valid || row.InvokingTokenID != token) {
			continue
		}
		ids = append(ids, row.ID)
		items = append(items, ReleaseRolloutDetail{
			Rollout: row, ActorEmail: header.ActorEmail,
			ProjectName: header.ProjectName, ReleaseVersion: header.ReleaseVersion,
		})
		byID[row.ID] = &items[len(items)-1]
	}
	if len(ids) == 0 {
		return items, nil
	}
	if err := r.loadRolloutStages(ctx, ids, byID); err != nil {
		return nil, err
	}
	var owned map[int64]bool
	if scoped {
		owners, err := r.Queries.ListRolloutOwners(ctx, ids)
		if err != nil {
			return nil, err
		}
		owned = make(map[int64]bool, len(owners))
		for _, owner := range owners {
			owned[owner.ID] = owner.ProjectID == rows[0].ReleaseRollout.ProjectID &&
				owner.InvokingTokenID == token
			byID[owner.ID].HidePriorDeployments()
		}
	}
	return slices.DeleteFunc(items, func(d ReleaseRolloutDetail) bool {
		return len(d.Stages) == 0 || (owned != nil && !owned[d.Rollout.ID])
	}), nil
}

func (r *Repository) loadRolloutStages(
	ctx context.Context, ids []int64, byID map[int64]*ReleaseRolloutDetail,
) error {
	stages, err := r.Queries.ListRolloutStageDetails(ctx, ids)
	if err != nil {
		return err
	}
	cleanup, err := r.rolloutCleanup(ctx, stages)
	if err != nil {
		return err
	}
	// Most rows on a page share a lifecycle and have the same stage count.
	perRollout := len(stages) / len(ids)
	for _, id := range ids {
		byID[id].Stages = make([]ReleaseRolloutStageView, 0, perRollout)
	}
	for _, s := range stages {
		stage := s.ReleaseRolloutStage
		d := byID[stage.RolloutID]
		view := ReleaseRolloutStageView{
			Stage: stage, DeploymentStatus: s.DeploymentStatus,
			AwaitingArtifactApproval: s.DeploymentStatus == "awaiting_artifact_approval",
			CleanupUnconfirmed:       cleanup[stage.DeploymentID.Int64],
		}
		if s.DeploymentStatus == "queued" {
			state, err := r.Queries.GetDeploymentQueueState(
				ctx,
				db.GetDeploymentQueueStateParams{
					IsAdmin: 1, DeploymentID: stage.DeploymentID.Int64,
				},
			)
			if err != nil {
				return err
			}
			view.QueuePosition = state.QueuePosition
		}
		d.Stages = append(d.Stages, view)
	}
	return nil
}

func (r *Repository) rolloutCleanup(
	ctx context.Context, stages []db.ListRolloutStageDetailsRow,
) (map[int64]bool, error) {
	var ids []int64
	for _, s := range stages {
		id := s.ReleaseRolloutStage.DeploymentID
		if id.Valid && s.NeedsCleanupCheck != 0 {
			ids = append(ids, id.Int64)
		}
	}
	pending := make(map[int64]bool)
	// A page can contain more deployments than SQL Server allows parameters.
	for batch := range slices.Chunk(ids, 1000) {
		unresolved, err := r.Queries.ListUnresolvedDeploymentCleanup(ctx, batch)
		if err != nil {
			return nil, err
		}
		for _, id := range unresolved {
			pending[id] = true
		}
	}
	return pending, nil
}

// Recheck the cancellation flag and active stage after the coordinator scan.
func (r *Repository) RolloutActiveCancellationTarget(
	ctx context.Context, id int64,
) (db.Deployment, bool, error) {
	dep, err := r.Queries.GetRolloutCancellationTarget(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return db.Deployment{}, false, nil
	}
	return dep, err == nil && !isTerminalDeploymentStatus(dep.Status), err
}

// AdvanceReleaseRollout advances one rollout by at most one durable state
// transition using CAS revision checks. Repeated calls are safe and idempotent.
func (r *Repository) AdvanceReleaseRollout(
	ctx context.Context, rolloutID int64,
) (RolloutAdvanceResult, error) {
	rollout, err := r.Queries.GetReleaseRollout(ctx, rolloutID)
	if err != nil {
		return RolloutAdvanceResult{}, err
	}
	if IsTerminalRolloutState(rollout.State) {
		return RolloutAdvanceResult{Rollout: rollout}, nil
	}

	res, needsArgoActivation, err := r.advanceRolloutTx(ctx, rolloutID)
	if err != nil {
		return RolloutAdvanceResult{}, err
	}
	if needsArgoActivation {
		return r.activateNextArgoRolloutStage(ctx, rolloutID)
	}
	return res, nil
}

// Before the rollout lock, a restart can make any earlier stage active.
// Advance, cancel and redeploy must lock the same environments in ID order.
func rolloutLockEnvironments(preStages []db.ReleaseRolloutStage) []int64 {
	envIDs := make([]int64, 0, len(preStages))
	for _, s := range preStages {
		if s.EnvironmentID.Valid {
			envIDs = append(envIDs, s.EnvironmentID.Int64)
		}
	}
	slices.Sort(envIDs)
	return slices.Compact(envIDs)
}

func (r *Repository) withRolloutTx(
	ctx context.Context,
	envIDs []int64,
	fn func(context.Context, *db.Queries) error,
) error {
	return withSQLiteBusyRetry(ctx, func() error {
		return r.withQueueTx(
			ctx,
			func(ctx context.Context, q *db.Queries) error {
				for _, id := range envIDs {
					if _, err := q.LockDeploymentEnvironment(ctx, id); err != nil {
						return err
					}
				}
				return fn(ctx, q)
			},
		)
	})
}

func (r *Repository) advanceRolloutTx(
	ctx context.Context, rolloutID int64,
) (RolloutAdvanceResult, bool, error) {
	preStages, err := r.Queries.ListReleaseRolloutStages(ctx, rolloutID)
	if err != nil {
		return RolloutAdvanceResult{}, false, err
	}
	envIDs := rolloutLockEnvironments(preStages)

	var (
		res                 RolloutAdvanceResult
		needsArgoActivation bool
	)
	err = r.withRolloutTx(
		ctx,
		envIDs,
		func(ctx context.Context, q *db.Queries) error {
			res, needsArgoActivation = RolloutAdvanceResult{}, false
			var err error
			res.Rollout, err = q.LockReleaseRollout(ctx, rolloutID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil || IsTerminalRolloutState(res.Rollout.State) {
				return err
			}
			needsArgoActivation, err = r.advanceLockedRollout(ctx, q, &res)
			return err
		},
	)
	return res, needsArgoActivation, err
}

// Return true only when the next stage needs ArgoCD preflight outside the lock.
func (r *Repository) advanceLockedRollout(
	ctx context.Context, q *db.Queries, res *RolloutAdvanceResult,
) (bool, error) {
	row := &res.Rollout
	stages, err := q.ListReleaseRolloutStages(ctx, row.ID)
	if err != nil {
		return false, err
	}
	now, err := q.CurrentUnixTime(ctx)
	if err != nil {
		return false, err
	}
	if idx := slices.IndexFunc(stages, activeRolloutStage); idx >= 0 {
		res.Transitioned, err = r.settleActiveRolloutStageTx(
			ctx, q, row, stages, idx, now,
		)
		if err != nil || !res.Transitioned || row.State != RolloutStateRunning {
			return false, err
		}
	}
	if row.State != RolloutStateRunning {
		return false, nil
	}
	if row.CancelRequested != 0 {
		res.Transitioned = true
		return false, r.endRolloutTx(
			ctx, q, row, stages, now, RolloutStateCancelled, "",
		)
	}

	next := slices.IndexFunc(stages, func(stage db.ReleaseRolloutStage) bool {
		return stage.State == RolloutStageWaiting
	})
	if next < 0 {
		res.Transitioned = true
		return false, r.endRolloutTx(
			ctx, q, row, stages, now, RolloutStateSucceeded, "",
		)
	}
	// Only pause on the transition out of a successful stage. A resume
	// has no active predecessor and can therefore admit exactly one stage.
	if res.Transitioned && row.ManualPromotion != 0 && row.PauseRequested == 0 {
		row.State = RolloutStatePaused
		row.PauseReason = nullable("Ready for manual promotion.")
		rolloutAudit(
			ctx,
			row,
			"await_release_promotion",
			map[string]any{"next_stage_position": next},
		)
		return false, saveRolloutStateTx(ctx, q, row)
	}
	if row.PauseRequested != 0 ||
		verifyRolloutStoredAuthorizationTx(ctx, q, *row) != nil {
		res.Transitioned = true
		return false, pauseBetweenStagesTx(ctx, q, row, next)
	}
	if row.Operation == ArgoSyncOperation {
		return true, nil
	}
	stage := stages[next]
	if !stage.DeploymentID.Valid || !stage.EnvironmentID.Valid {
		return false, r.failRolloutTx(ctx, q, row, stages, next, now,
			"Stage deployment snapshot is missing.")
	}
	dep, err := activateScriptDeploymentTx(
		ctx,
		q,
		*row,
		stage.DeploymentID.Int64,
		stage.EnvironmentID.Int64,
		stage.RequiresApproval != 0,
	)
	if err != nil {
		return false, err
	}
	return false, linkRolloutStageTx(
		ctx, q, res, stage, deploymentResult(dep), now,
	)
}

func pauseBetweenStagesTx(
	ctx context.Context, q *db.Queries, row *db.ReleaseRollout, next int,
) error {
	action, key := "pause_release_rollout_auth_revoked", "stage_position"
	reason := rolloutAuthRevokedPauseReason
	if row.PauseRequested != 0 {
		action, key = "pause_release_rollout_completed", "next_stage_position"
		reason = "Paused by operator."
	}
	row.State, row.PauseRequested, row.PauseReason = RolloutStatePaused, 0, nullable(
		reason,
	)
	if err := saveRolloutStateTx(ctx, q, row); err != nil {
		return err
	}
	rolloutAudit(ctx, row, action, map[string]any{key: next})
	return nil
}

func activateScriptDeploymentTx(
	ctx context.Context,
	q *db.Queries,
	row db.ReleaseRollout,
	id, envID int64,
	requiresApproval bool,
) (db.Deployment, error) {
	status := "queued"
	if requiresApproval {
		status = "pending_approval"
	}
	// Bind the current operator's token only when the stage activates.
	err := requireRolloutChange(q.ActivateWaitingRolloutDeployment(
		ctx,
		db.ActivateWaitingRolloutDeploymentParams{
			ID: id, Status: status, InvokingTokenID: row.InvokingTokenID,
		},
	))
	if err != nil {
		return db.Deployment{}, err
	}
	queueAudit(ctx, id, "deployment_queue_created")
	if status == "queued" {
		if err := advanceEnvironmentQueue(ctx, q, envID); err != nil {
			return db.Deployment{}, err
		}
	}
	return q.GetDeployment(ctx, id)
}

func requireRolloutChange(changed int64, err error) error {
	if err == nil && changed != 1 {
		return ErrRolloutConflict
	}
	return err
}

func linkRolloutStageTx(
	ctx context.Context, q *db.Queries, res *RolloutAdvanceResult,
	stage db.ReleaseRolloutStage, dep DeploymentResult, now int64,
) error {
	row := &res.Rollout
	stageState := RolloutStageActive
	row.State = RolloutStateRunning
	if dep.Deployment.Status == "pending_approval" {
		stageState = RolloutStageAwaitingApproval
		row.State = RolloutStateAwaitingApproval
	}
	if err := requireRolloutChange(q.UpdateReleaseRolloutStageState(ctx, db.UpdateReleaseRolloutStageStateParams{
		ID: stage.ID, State: stageState,
		DeploymentID: sql.NullInt64{Int64: dep.Deployment.ID, Valid: true},
		ActivatedAt:  sql.NullInt64{Int64: now, Valid: true},
	})); err != nil {
		return err
	}
	if err := saveRolloutStateTx(ctx, q, row); err != nil {
		return err
	}
	auditStageActivation(ctx, *row, stage.Position, dep.Deployment)
	res.ActivatedDeployment = &dep
	res.Transitioned = true
	return nil
}

func auditStageActivation(
	ctx context.Context,
	row db.ReleaseRollout,
	position int64,
	dep db.Deployment,
) {
	rolloutAudit(ctx, &row, "activate_release_rollout_stage", map[string]any{
		"stage_position": position, "environment_id": dep.EnvironmentID,
		"deployment_id": dep.ID, "status": dep.Status,
	})
}

func verifyRolloutStoredAuthorizationTx(
	ctx context.Context, q *db.Queries, rollout db.ReleaseRollout,
) error {
	if !rollout.ActorUserID.Valid {
		return ErrRolloutAuthorizationDenied
	}
	inv := TokenInvocation{}
	if rollout.InvokingTokenID.Valid && rollout.InvokingTokenID.String != "" {
		inv = TokenInvocation{
			TokenID: rollout.InvokingTokenID.String,
			UserID:  rollout.ActorUserID.Int64,
		}
	}
	_, err := verifyRolloutActorAndTokenTx(
		ctx, q, rollout.ActorUserID.Int64, rollout.ProjectID, inv,
	)
	return err
}

func (r *Repository) settleActiveRolloutStageTx(
	ctx context.Context,
	q *db.Queries,
	rollout *db.ReleaseRollout,
	stages []db.ReleaseRolloutStage,
	idx int,
	now int64,
) (bool, error) {
	stage := stages[idx]
	if !stage.DeploymentID.Valid {
		err := r.failRolloutTx(
			ctx, q, rollout, stages, idx, now,
			fmt.Sprintf(
				"Stage %s deployment record is missing.",
				stage.EnvironmentNameSnapshot,
			),
		)
		return err == nil, err
	}
	dep, err := q.GetDeployment(ctx, stage.DeploymentID.Int64)
	if err != nil {
		return false, err
	}
	unresolved, err := q.ListUnresolvedDeploymentCleanup(ctx, []int64{dep.ID})
	if err != nil {
		return false, err
	}

	if rollout.CancelRequested != 0 {
		cancelled, err := cancelStageBeforeExecution(ctx, q, dep, now)
		if err != nil {
			return false, err
		}
		if cancelled {
			dep.Status = "cancelled"
		}
	}
	switch dep.Status {
	case "pending_approval", "queued", "pending", "running",
		"publishing_artifact", "awaiting_artifact_approval":
		return false, syncRolloutApprovalTx(ctx, q, rollout, stage, dep.Status)
	case "failed", "rejected", "expired", "cleanup_unconfirmed":
		if rollout.CancelRequested == 0 {
			reason := fmt.Sprintf(
				"Stage %s %s.", stage.EnvironmentNameSnapshot, dep.Status,
			)
			if dep.Status == "cleanup_unconfirmed" {
				reason = fmt.Sprintf(
					"Stage %s stopped with unconfirmed cleanup.",
					stage.EnvironmentNameSnapshot,
				)
			}
			err := r.failRolloutTx(ctx, q, rollout, stages, idx, now, reason)
			return err == nil, err
		}
	case "succeeded", "cancelled":
	default:
		return false, nil
	}
	if len(unresolved) != 0 {
		return false, nil
	}
	return r.finishActiveRolloutStageTx(
		ctx, q, rollout, stages, idx, now, dep.Status,
	)
}

func (r *Repository) finishActiveRolloutStageTx(
	ctx context.Context, q *db.Queries, rollout *db.ReleaseRollout,
	stages []db.ReleaseRolloutStage, idx int, now int64, status string,
) (bool, error) {
	state := RolloutStageFailed
	switch status {
	case "succeeded":
		state = RolloutStageSucceeded
	case "cancelled", "cleanup_unconfirmed":
		state = RolloutStageCancelled
	}
	if err := finishRolloutStageTx(ctx, q, stages[idx].ID, state, now); err != nil {
		return false, err
	}
	if rollout.CancelRequested != 0 || state == RolloutStageCancelled {
		err := r.endRolloutTx(
			ctx, q, rollout, stages, now, RolloutStateCancelled, "",
		)
		return err == nil, err
	}
	// An approved deployment can finish between coordinator polls.
	if rollout.State != RolloutStateRunning {
		rollout.State = RolloutStateRunning
		rollout.FailureReason = sql.NullString{}
		err := saveRolloutStateTx(ctx, q, rollout)
		return err == nil, err
	}
	return true, nil
}

func finishRolloutStageTx(
	ctx context.Context, q *db.Queries, id int64, state string, now int64,
) error {
	return requireRolloutChange(q.UpdateReleaseRolloutStageState(
		ctx,
		db.UpdateReleaseRolloutStageStateParams{
			ID: id, State: state, FinishedAt: sql.NullInt64{Int64: now, Valid: true},
		},
	))
}

func syncRolloutApprovalTx(
	ctx context.Context, q *db.Queries, rollout *db.ReleaseRollout,
	stage db.ReleaseRolloutStage, status string,
) error {
	stageState, state := RolloutStageActive, RolloutStateRunning
	if status == "pending_approval" {
		stageState, state = RolloutStageAwaitingApproval, RolloutStateAwaitingApproval
	}
	if stage.State == stageState && rollout.State == state {
		return nil
	}
	if err := requireRolloutChange(q.UpdateReleaseRolloutStageState(ctx, db.UpdateReleaseRolloutStageStateParams{
		ID: stage.ID, State: stageState,
	})); err != nil {
		return err
	}
	rollout.State = state
	return saveRolloutStateTx(ctx, q, rollout)
}

// Only a pre-write conflict can defer cancellation to the runner.
// A failure after any write must roll back the entire transaction.
func cancelStageBeforeExecution(
	ctx context.Context, q *db.Queries, dep db.Deployment, now int64,
) (bool, error) {
	var err error
	switch {
	case dep.Status == "queued", dep.Status == "pending_approval",
		dep.Status == "pending" && !dep.AssignedAgentID.Valid:
		err = cancelPrestartDeploymentInTx(ctx, q, dep)
		if errors.Is(err, ErrDeploymentQueueConflict) {
			return false, nil
		}
	case dep.Status == "awaiting_artifact_approval":
		err = cancelAwaitingArtifactDeploymentInTx(ctx, q, dep, now)
		if errors.Is(err, ErrArtifactGate) {
			return false, nil
		}
	default:
		return false, nil
	}
	return err == nil, err
}

func cancelPrestartDeploymentInTx(
	ctx context.Context, q *db.Queries, dep db.Deployment,
) error {
	changed, err := q.CancelQueuedDeployment(ctx, dep.ID)
	if err != nil {
		return err
	}
	if changed != 1 {
		return ErrDeploymentQueueConflict
	}
	if dep.Status == "queued" {
		if err := recordQueuedCancellation(ctx, q, dep.ID); err != nil {
			return err
		}
	}
	if err := q.CancelWaitingQueuedRemoteClaim(ctx, dep.ID); err != nil {
		return err
	}
	if err := q.FinishDeploymentVerification(
		ctx,
		db.FinishDeploymentVerificationParams{
			DeploymentID: dep.ID,
			Status:       "cancelled",
		},
	); err != nil {
		return err
	}
	queueAudit(ctx, dep.ID, "deployment_queue_cancelled")
	return advanceEnvironmentQueue(ctx, q, dep.EnvironmentID)
}

func cancelAwaitingArtifactDeploymentInTx(
	ctx context.Context, q *db.Queries, dep db.Deployment, now int64,
) error {
	if _, err := q.LockArtifactGateDeployment(ctx, dep.ID); err != nil {
		return err
	}
	current, err := q.GetDeployment(ctx, dep.ID)
	if err != nil {
		return err
	}
	if current.Status != "awaiting_artifact_approval" {
		return ErrArtifactGate
	}
	if err := q.FinishArtifactGates(
		ctx,
		db.FinishArtifactGatesParams{
			DeploymentID: dep.ID,
			Status:       "cancelled",
		},
	); err != nil {
		return err
	}
	if err := q.UpdateDeploymentStatus(
		ctx,
		db.UpdateDeploymentStatusParams{
			ID:         dep.ID,
			Status:     "cancelled",
			FinishedAt: sql.NullInt64{Int64: now, Valid: true},
		},
	); err != nil {
		return err
	}
	if err := q.ReconcileTerminalVerifications(ctx); err != nil {
		return err
	}
	return advanceEnvironmentQueue(ctx, q, dep.EnvironmentID)
}

func (r *Repository) cancelWaitingRolloutStagesTx(
	ctx context.Context,
	q *db.Queries,
	stages []db.ReleaseRolloutStage,
	now int64,
) error {
	for _, s := range stages {
		if s.State != RolloutStageWaiting {
			continue
		}
		if s.DeploymentID.Valid {
			if err := requireRolloutChange(q.CancelWaitingRolloutDeployment(
				ctx, s.DeploymentID.Int64,
			)); err != nil {
				return err
			}
		}
		if err := finishRolloutStageTx(ctx, q, s.ID, RolloutStageCancelled, now); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repository) failRolloutTx(
	ctx context.Context, q *db.Queries, row *db.ReleaseRollout,
	stages []db.ReleaseRolloutStage, idx int, now int64, reason string,
) error {
	stage := &stages[idx]
	stage.State = RolloutStageFailed
	if err := finishRolloutStageTx(ctx, q, stage.ID, stage.State, now); err != nil {
		return err
	}
	return r.endRolloutTx(ctx, q, row, stages, now, RolloutStateFailed, reason)
}

func (r *Repository) endRolloutTx(
	ctx context.Context, q *db.Queries, row *db.ReleaseRollout,
	stages []db.ReleaseRolloutStage, now int64, state, reason string,
) error {
	if state != RolloutStateSucceeded {
		if err := r.cancelWaitingRolloutStagesTx(ctx, q, stages, now); err != nil {
			return err
		}
	}
	action := "complete_release_rollout"
	row.PauseRequested, row.CancelRequested = 0, 0
	switch state {
	case RolloutStateFailed:
		action = "fail_release_rollout"
	case RolloutStateCancelled:
		action, row.CancelRequested = "cancel_release_rollout_completed", 1
	}
	row.State = state
	row.PauseReason, row.FailureReason = sql.NullString{}, nullable(reason)
	row.FinishedAt = sql.NullInt64{Int64: now, Valid: true}
	return saveRolloutOutcome(ctx, q, row, action, reason)
}

func saveRolloutOutcome(
	ctx context.Context,
	q *db.Queries,
	row *db.ReleaseRollout,
	action, reason string,
) error {
	if err := saveRolloutStateTx(ctx, q, row); err != nil {
		return err
	}
	details := map[string]any{
		"project_id": row.ProjectID,
		"release_id": row.ReleaseID,
	}
	if reason != "" {
		details["reason"] = reason
	}
	rolloutAudit(ctx, row, action, details)
	return nil
}

func saveRolloutStateTx(
	ctx context.Context, q *db.Queries, row *db.ReleaseRollout,
) error {
	updated, err := q.UpdateReleaseRolloutStateCAS(
		ctx,
		db.UpdateReleaseRolloutStateCASParams{
			ID: row.ID, ExpectedRevision: row.Revision, State: row.State,
			PauseRequested: row.PauseRequested, CancelRequested: row.CancelRequested,
			PauseReason: row.PauseReason, FailureReason: row.FailureReason,
			ActorUserID: row.ActorUserID, InvokingTokenID: row.InvokingTokenID,
			FinishedAt: row.FinishedAt,
		},
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRolloutConflict
	}
	if err == nil {
		*row = updated
	}
	return err
}

func lockRolloutControlTx(
	ctx context.Context, q *db.Queries,
	projectID, rolloutID int64, inv TokenInvocation,
) (db.ReleaseRollout, error) {
	row, err := q.LockReleaseRollout(ctx, rolloutID)
	if errors.Is(err, sql.ErrNoRows) ||
		(err == nil && row.ProjectID != projectID) {
		return db.ReleaseRollout{}, ErrRolloutNotFound
	}
	if err != nil {
		return db.ReleaseRollout{}, err
	}
	if err := verifyRolloutControlTokenOwnershipTx(
		ctx, q, row, inv,
	); err != nil {
		return db.ReleaseRollout{}, err
	}
	return row, nil
}

// Pause and resume both serialize on the rollout. Cancellation also locks all
// potentially active environments before taking the rollout lock.
func (r *Repository) controlRollout(
	ctx context.Context,
	projectID, id int64,
	inv TokenInvocation,
	envIDs []int64,
	fn func(context.Context, *db.Queries, *db.ReleaseRollout) error,
) (db.ReleaseRollout, error) {
	var row db.ReleaseRollout
	err := r.withRolloutTx(
		ctx,
		envIDs,
		func(ctx context.Context, q *db.Queries) error {
			var err error
			row, err = lockRolloutControlTx(ctx, q, projectID, id, inv)
			if err != nil {
				return err
			}
			return fn(ctx, q, &row)
		},
	)
	if err != nil {
		return db.ReleaseRollout{}, err
	}
	r.NotifyRollout()
	return row, nil
}

func (r *Repository) PauseReleaseRollout(ctx context.Context,
	projectID, id, _ int64, inv TokenInvocation,
) (db.ReleaseRollout, error) {
	return r.controlRollout(ctx, projectID, id, inv, nil,
		func(ctx context.Context, q *db.Queries, row *db.ReleaseRollout) error {
			if IsTerminalRolloutState(row.State) {
				return ErrRolloutConflict
			}
			if row.State == RolloutStatePaused {
				return nil
			}
			stages, err := q.ListReleaseRolloutStages(ctx, id)
			if err != nil {
				return err
			}
			if slices.ContainsFunc(stages, activeRolloutStage) {
				row.PauseRequested = 1
				row.PauseReason = nullable(
					"Pause requested; rollout will pause after the current stage completes.",
				)
			} else {
				row.State, row.PauseRequested = RolloutStatePaused, 0
				row.PauseReason = nullable("Paused by operator.")
			}
			return saveRolloutStateTx(ctx, q, row)
		})
}

// Resume transfers authority only between stages or on a pending pause.
// Deployment approvals must still go through the approval endpoint.
func (r *Repository) ResumeReleaseRollout(ctx context.Context,
	projectID, id, operatorID int64, inv TokenInvocation,
) (db.ReleaseRollout, error) {
	return r.ResumeReleaseRolloutAtRevision(
		ctx, projectID, id, operatorID, inv, 0,
	)
}

func (r *Repository) ResumeReleaseRolloutAtRevision(ctx context.Context,
	projectID, id, operatorID int64, inv TokenInvocation, revision int64,
) (db.ReleaseRollout, error) {
	return r.controlRollout(ctx, projectID, id, inv, nil,
		func(ctx context.Context, q *db.Queries, row *db.ReleaseRollout) error {
			if _, err := verifyRolloutActorAndTokenTx(ctx, q, operatorID, projectID, inv); err != nil {
				return err
			}
			if IsTerminalRolloutState(row.State) {
				return ErrRolloutConflict
			}
			if revision != 0 && revision != row.Revision {
				return ErrRolloutConflict
			}
			if row.State == RolloutStateAwaitingApproval {
				return ErrRolloutApprovalRequired
			}
			if row.State == RolloutStateRunning && row.PauseRequested == 0 {
				return ErrRolloutConflict
			}
			resumeRolloutAs(ctx, row, operatorID, inv)
			return saveRolloutStateTx(ctx, q, row)
		})
}

func resumeRolloutAs(
	ctx context.Context,
	row *db.ReleaseRollout,
	operatorID int64,
	inv TokenInvocation,
) {
	previous := row.ActorUserID
	row.State = RolloutStateRunning
	row.PauseRequested, row.PauseReason = 0, sql.NullString{}
	row.ActorUserID = rolloutUserID(operatorID)
	row.InvokingTokenID = nullable(inv.TokenID)
	if previous != row.ActorUserID {
		rolloutAudit(
			ctx,
			row,
			"change_release_rollout_actor",
			map[string]any{
				"previous_actor_user_id": previous.Int64, "new_actor_user_id": operatorID,
			},
		)
	}
}

// CancelReleaseRollout immediately cancels dormant waiting stages and any
// prestart active deployment transactionally, and marks the rollout for
// cancellation. If an active deployment is already running (or remote/ArgoCD),
// it is returned so the caller invokes runner.CancelDeployment while the
// durable coordinator also retries cancellation until cleanup is confirmed.
func (r *Repository) CancelReleaseRollout(
	ctx context.Context, projectID, rolloutID int64, inv TokenInvocation,
) (RolloutCancelResult, error) {
	preStages, err := r.Queries.ListReleaseRolloutStages(ctx, rolloutID)
	if err != nil {
		return RolloutCancelResult{}, err
	}
	envIDs := rolloutLockEnvironments(preStages)

	var res RolloutCancelResult
	_, err = r.controlRollout(ctx, projectID, rolloutID, inv, envIDs,
		func(ctx context.Context, q *db.Queries, row *db.ReleaseRollout) error {
			if IsTerminalRolloutState(row.State) {
				return ErrRolloutConflict
			}
			res = RolloutCancelResult{Rollout: *row}
			now, err := q.CurrentUnixTime(ctx)
			if err != nil {
				return err
			}
			stages, err := q.ListReleaseRolloutStages(ctx, row.ID)
			if err != nil {
				return err
			}
			return r.cancelRolloutStagesTx(ctx, q, &res, stages, now)
		})
	if err != nil {
		return RolloutCancelResult{}, err
	}
	return res, nil
}

func (r *Repository) cancelRolloutStagesTx(
	ctx context.Context, q *db.Queries, res *RolloutCancelResult,
	stages []db.ReleaseRolloutStage, now int64,
) error {
	row := &res.Rollout
	for _, stage := range stages {
		if !activeRolloutStage(stage) || !stage.DeploymentID.Valid {
			continue
		}
		dep, err := q.GetDeployment(ctx, stage.DeploymentID.Int64)
		if err != nil {
			return err
		}
		cancelled, err := cancelStageBeforeExecution(ctx, q, dep, now)
		if err != nil {
			return err
		}
		if cancelled {
			if err := finishRolloutStageTx(ctx, q, stage.ID, RolloutStageCancelled, now); err != nil {
				return err
			}
			break
		}
		if err := r.cancelWaitingRolloutStagesTx(ctx, q, stages, now); err != nil {
			return err
		}
		res.ActiveDeployment = &dep
		row.PauseRequested, row.CancelRequested = 0, 1
		row.PauseReason = sql.NullString{}
		return saveRolloutStateTx(ctx, q, row)
	}
	return r.endRolloutTx(ctx, q, row, stages, now, RolloutStateCancelled, "")
}

func activeRolloutStage(stage db.ReleaseRolloutStage) bool {
	return stage.State == RolloutStageActive ||
		stage.State == RolloutStageAwaitingApproval
}

func verifyRolloutControlTokenOwnershipTx(
	ctx context.Context,
	q *db.Queries,
	rollout db.ReleaseRollout,
	inv TokenInvocation,
) error {
	if inv.TokenID == "" {
		return nil
	}
	token, err := q.GetApiTokenByID(ctx, inv.TokenID)
	if err != nil {
		return ErrTokenExecutionDenied
	}
	if token.Scope != TokenScopeExecute {
		if inv.Scope == TokenScopeExecute {
			return ErrTokenExecutionDenied
		}
		return nil
	}
	if !rollout.InvokingTokenID.Valid ||
		rollout.InvokingTokenID.String != inv.TokenID {
		return ErrTokenExecutionDenied
	}
	return nil
}

// argoExistingSnapshotMatches compares a candidate prior ArgoCD sync request
// snapshot against a freshly fetched live ArgoSyncPlan and bound connection
// identity so existing-source stages are only skipped when equivalence holds.
func argoExistingSnapshotMatches(
	ctx context.Context,
	q *db.Queries,
	candID int64,
	conn db.ArgocdConnection,
	plan ArgoSyncPlan,
) bool {
	if plan.ConnectionRevision != conn.Revision ||
		plan.Fingerprint != argoPlanFingerprint(conn, plan.Snapshot) {
		return false
	}
	reqRow, err := q.GetArgoSyncRequest(ctx, candID)
	if err != nil {
		return false
	}
	var priorSnap argocd.Snapshot
	if err := json.Unmarshal([]byte(reqRow.SnapshotJson), &priorSnap); err != nil {
		return false
	}
	identity, err := argoIdentity(conn)
	if err != nil {
		return false
	}
	if priorSnap.Identity != identity {
		return false
	}
	if priorSnap.Fingerprint != plan.Snapshot.Fingerprint {
		return false
	}
	return slices.Equal(priorSnap.Revisions, plan.Snapshot.Revisions)
}
