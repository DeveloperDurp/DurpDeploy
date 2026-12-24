package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/db"
	"durpdeploy/internal/verification"
	"github.com/google/uuid"
)

func (r *Repository) planArgoStages(
	ctx context.Context, plan *rolloutPlan, conns []db.ArgocdConnection,
	argoPlans map[int64]ArgoSyncPlan,
) error {
	byEnv := make(map[int64]db.ArgocdConnection, len(conns))
	for _, conn := range conns {
		byEnv[conn.EnvironmentID] = conn
	}
	key, sha, err := argoRolloutReleasePinTx(ctx, r.Queries, plan.release.ID)
	if err != nil {
		return err
	}
	plan.row.ArgoArtifactKey, plan.row.ArgoArtifactSha256 = key, sha
	skip := !plan.restart
	for i := range plan.stages {
		stage := &plan.stages[i]
		env := plan.environments[stage.EnvironmentID.Int64]
		conn, ok := byEnv[env.ID]
		if !ok {
			return fmt.Errorf("%w: %s", ErrRolloutMissingArgoTarget, env.Name)
		}
		cfg, err := r.argoStageConfig(ctx, plan, i)
		if err != nil {
			return err
		}
		stage.FrozenInputsDigest, err = r.argoStageInputsDigest(
			plan.inputs.variables, env,
		)
		if err != nil {
			return err
		}
		if !skip {
			continue
		}
		prior, err := r.matchPriorArgoStageTx(
			ctx, plan, env, conn, cfg, argoPlans,
		)
		if err != nil {
			return err
		}
		stage.SkippedPriorDeploymentID = prior
		skip = prior.Valid
	}
	return nil
}

func (r *Repository) argoStageConfig(
	ctx context.Context, plan *rolloutPlan, i int,
) (*db.ArgocdPackageConfig, error) {
	stage := &plan.stages[i]
	cfg, err := r.Queries.GetArgoPackageConfig(
		ctx,
		db.GetArgoPackageConfigParams{
			ProjectID: plan.row.ProjectID, EnvironmentID: stage.EnvironmentID.Int64,
		},
	)
	if errors.Is(err, sql.ErrNoRows) {
		stage.ArgoSourceMode = "existing_source"
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	stage.ArgoSourceMode = "package"
	if i > 0 && plan.stages[i-1].ArgoSourceMode != "package" {
		return nil, fmt.Errorf(
			"%w: %s follows %s",
			ErrRolloutArgoStageIncompatible,
			stage.EnvironmentNameSnapshot,
			plan.stages[i-1].EnvironmentNameSnapshot,
		)
	}
	// A deferred ZIP has a key at release creation. Only POST resolves it.
	if plan.row.ArgoArtifactKey == "" ||
		(!plan.preview && plan.row.ArgoArtifactSha256 == "") {
		return nil, ErrRolloutMissingArgoPackage
	}
	return &cfg, nil
}

func (r *Repository) rolloutArgoSnapshot(
	ctx context.Context, projectID, envID int64, refresh bool,
) (argocd.Snapshot, error) {
	app, err := r.ReadArgoApplication(ctx, projectID, refresh, envID)
	if err != nil {
		return argocd.Snapshot{}, err
	}
	return app.Snapshot()
}

func (r *Repository) matchPriorArgoStageTx(
	ctx context.Context,
	plan *rolloutPlan,
	env db.Environment,
	conn db.ArgocdConnection,
	cfg *db.ArgocdPackageConfig,
	plans map[int64]ArgoSyncPlan,
) (sql.NullInt64, error) {
	params := db.ListSuccessfulArgoDeploymentsForReleaseEnvParams{
		ReleaseID: plan.release.ID, EnvironmentID: env.ID,
		ArtifactKey: plan.row.ArgoArtifactKey, ArtifactSha256: plan.row.ArgoArtifactSha256,
	}
	argoPlan, hasPlan := plans[env.ID]
	if cfg != nil {
		params.RequirePackage = 1
	} else if !hasPlan && !plan.preview {
		return sql.NullInt64{}, nil
	}
	candidates, err := r.Queries.ListSuccessfulArgoDeploymentsForReleaseEnv(
		ctx, params,
	)
	if err != nil || len(candidates) == 0 {
		return sql.NullInt64{}, err
	}
	// The release page only reads existing-source targets with prior
	// successes. Do not request a refresh or fetch a package on a GET.
	if cfg == nil && plan.preview {
		snapshot, err := r.rolloutArgoSnapshot(
			ctx, plan.row.ProjectID, env.ID, false,
		)
		if err != nil {
			return sql.NullInt64{}, err
		}
		argoPlan = ArgoSyncPlan{
			ConnectionRevision: conn.Revision, Snapshot: snapshot,
			Fingerprint: argoPlanFingerprint(conn, snapshot),
		}
	}
	target, err := r.DecryptVerificationTarget(env.VerificationTarget)
	if err != nil {
		return sql.NullInt64{}, err
	}
	digest, err := resolvedVariablesDigest(
		plan.inputs.variables, env.ID, env.Name,
	)
	if err != nil {
		return sql.NullInt64{}, err
	}
	for _, candidate := range candidates {
		ok, err := r.argoCandidateMatches(
			ctx, candidate, env, target, digest, cfg == nil,
		)
		if err != nil {
			return sql.NullInt64{}, err
		}
		switch {
		case !ok:
			continue
		case cfg != nil:
			ok = candidate.SettingsKey == argoPackageKey(*cfg, conn) &&
				candidate.RenderInputsDigest != "" && candidate.RenderInputsDigest == digest
		default:
			ok = argoExistingSnapshotMatches(
				ctx, r.Queries, candidate.ID, conn, argoPlan,
			)
		}
		if ok {
			return sql.NullInt64{Int64: candidate.ID, Valid: true}, nil
		}
	}
	return sql.NullInt64{}, nil
}

func (r *Repository) argoCandidateMatches(
	ctx context.Context,
	candidate db.ListSuccessfulArgoDeploymentsForReleaseEnvRow,
	env db.Environment,
	target, digest string,
	existingSource bool,
) (bool, error) {
	ready, err := r.priorDeploymentReady(
		ctx,
		candidate.ID,
		candidate.EnvironmentNameSnapshot,
		env,
	)
	if err != nil || !ready {
		return false, err
	}
	ok, err := r.deploymentVerificationMatchesTx(ctx, candidate.ID, env, target)
	if err != nil || !ok {
		return false, err
	}
	if !existingSource && env.VerificationType != string(verification.Bash) {
		return true, nil
	}
	vars, found, err := r.frozenDeploymentVariablesTx(
		ctx,
		r.Queries,
		candidate.ID,
	)
	if err != nil || !found {
		return false, err
	}
	actual, err := resolvedVariablesDigest(vars, env.ID, env.Name)
	return err == nil && actual == digest, nil
}

func argoRolloutReleasePinTx(
	ctx context.Context, q *db.Queries, releaseID int64,
) (string, string, error) {
	gitSnap, gitErr := q.GetReleaseArgoGitSnapshot(ctx, releaseID)
	if gitErr == nil {
		return ArgoGitArtifactKey(
			gitSnap.ManifestPathsJson, gitSnap.SnapshotRevision,
		), gitSnap.ArchiveSha256, nil
	}
	if !errors.Is(gitErr, sql.ErrNoRows) {
		return "", "", gitErr
	}
	pin, err := q.GetReleaseArtifact(ctx, releaseID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	return pin.ResolutionKey, pin.Sha256, nil
}

func (r *Repository) activateNextArgoRolloutStage(
	ctx context.Context, rolloutID int64,
) (RolloutAdvanceResult, error) {
	rollout, err := r.Queries.GetReleaseRollout(ctx, rolloutID)
	if err != nil {
		return RolloutAdvanceResult{}, err
	}
	if rollout.State != RolloutStateRunning ||
		rollout.CancelRequested != 0 ||
		rollout.PauseRequested != 0 {
		return RolloutAdvanceResult{Rollout: rollout}, nil
	}
	stages, err := r.Queries.ListReleaseRolloutStages(ctx, rollout.ID)
	if err != nil {
		return RolloutAdvanceResult{}, err
	}
	if slices.ContainsFunc(stages, activeRolloutStage) {
		return RolloutAdvanceResult{Rollout: rollout}, nil
	}
	next := slices.IndexFunc(stages, func(stage db.ReleaseRolloutStage) bool {
		return stage.State == RolloutStageWaiting
	})
	if next < 0 {
		return RolloutAdvanceResult{Rollout: rollout}, nil
	}
	stage := stages[next]
	res, err := r.prepareArgoRolloutStage(ctx, rollout, stages, next)
	if err != nil {
		action := "pause_release_rollout_preflight"
		reason := safeArgoRolloutPauseReason(stage.EnvironmentNameSnapshot, err)
		if errors.Is(err, ErrRolloutAuthorizationDenied) ||
			errors.Is(err, ErrTokenExecutionDenied) {
			action = "pause_release_rollout_auth_revoked"
			reason = rolloutAuthRevokedPauseReason
		}
		return r.pauseArgoRolloutWithReason(ctx, rollout, action, reason)
	}
	if res.Transitioned {
		select {
		case r.queueReady <- struct{}{}:
		default:
		}
	}
	return res, nil
}

var (
	errArgoStageInputsChanged = errors.New("rollout inputs changed")
	errArgoStagePinChanged    = errors.New("rollout package pin changed")
)

func (r *Repository) prepareArgoRolloutStage(
	ctx context.Context, rollout db.ReleaseRollout,
	stages []db.ReleaseRolloutStage, next int,
) (RolloutAdvanceResult, error) {
	stage := stages[next]
	if !stage.EnvironmentID.Valid {
		return RolloutAdvanceResult{}, ErrArgoEnvironment
	}
	if !rollout.ActorUserID.Valid {
		return RolloutAdvanceResult{}, ErrRolloutAuthorizationDenied
	}
	// Check before rendering. Admission checks the persisted snapshots again.
	if stage.FrozenInputsDigest != "" {
		env, err := r.Queries.GetEnvironment(ctx, stage.EnvironmentID.Int64)
		if err != nil {
			return RolloutAdvanceResult{}, err
		}
		vars, err := r.deploymentVariableInputs(ctx, rollout.ReleaseID)
		if err != nil {
			return RolloutAdvanceResult{}, err
		}
		digest, err := r.argoStageInputsDigest(vars, env)
		if err != nil || digest != stage.FrozenInputsDigest {
			return RolloutAdvanceResult{}, errArgoStageInputsChanged
		}
	}
	if stage.ArgoSourceMode != "package" {
		return r.activateArgoExistingRolloutStage(ctx, rollout, stage)
	}
	var prevStage *db.ReleaseRolloutStage
	if next > 0 {
		prevStage = &stages[next-1]
	}
	return r.activateArgoPackageRolloutStage(ctx, rollout, stage, prevStage)
}

func lockArgoRolloutTx(
	ctx context.Context,
	q *db.Queries,
	expected db.ReleaseRollout,
	res *RolloutAdvanceResult,
) (bool, error) {
	current, err := q.LockReleaseRollout(ctx, expected.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	res.Rollout = current
	if current.Revision != expected.Revision ||
		current.State != RolloutStateRunning ||
		current.CancelRequested != 0 ||
		current.PauseRequested != 0 {
		return false, nil
	}
	return true, verifyRolloutStoredAuthorizationTx(ctx, q, current)
}

func checkPackagePredecessor(
	ctx context.Context,
	q *db.Queries,
	prev *db.ReleaseRolloutStage,
	bundle db.ArgocdPackageBundle,
) error {
	if prev == nil {
		return nil
	}
	id := prev.DeploymentID
	if prev.State == RolloutStageSkipped {
		id = prev.SkippedPriorDeploymentID
	}
	if !id.Valid {
		return ErrArgoPromotion
	}
	matched, err := q.HasSuccessfulArgoPackageDeployment(
		ctx,
		db.HasSuccessfulArgoPackageDeploymentParams{
			DeploymentID: id.Int64, ArtifactKey: bundle.ArtifactKey, ArtifactSha256: bundle.ArtifactSha256,
		},
	)
	if err != nil {
		return err
	}
	if matched == 0 {
		return ErrArgoPromotion
	}
	return nil
}

func (r *Repository) createArgoStageDeploymentTx(
	ctx context.Context, q *db.Queries, row db.ReleaseRollout,
	stage db.ReleaseRolloutStage, projectApproval bool,
) (DeploymentResult, error) {
	status := "pending"
	if stage.RequiresApproval != 0 || projectApproval {
		status = "pending_approval"
	}
	result, err := r.createDeploymentWithSteps(
		ctx,
		q,
		db.CreateDeploymentParams{
			ReleaseID: row.ReleaseID, EnvironmentID: stage.EnvironmentID.Int64, Status: status,
			Note: nullable(rolloutEffectiveNote(row.Note, row.ID)),
		},
		nil,
		"[]",
		"",
		ArgoSyncOperation,
	)
	if err != nil || !row.InvokingTokenID.Valid ||
		row.InvokingTokenID.String == "" {
		return result, err
	}
	if err := q.SetDeploymentInvokingToken(ctx, db.SetDeploymentInvokingTokenParams{
		InvokingTokenID: row.InvokingTokenID, ID: result.Deployment.ID,
	}); err != nil {
		return DeploymentResult{}, err
	}
	result.Deployment.InvokingTokenID = row.InvokingTokenID
	return result, nil
}

func (r *Repository) activateArgoPackageRolloutStage(
	ctx context.Context,
	rollout db.ReleaseRollout,
	stage db.ReleaseRolloutStage,
	prevStage *db.ReleaseRolloutStage,
) (RolloutAdvanceResult, error) {
	envID := stage.EnvironmentID.Int64
	plan, err := r.PrepareArgoPackage(
		ctx, rollout.ProjectID, rollout.ReleaseID, envID,
	)
	if err != nil {
		return RolloutAdvanceResult{}, err
	}
	bundle, err := r.Queries.GetArgoPackageBundle(ctx, plan.ID)
	if err != nil {
		return RolloutAdvanceResult{}, err
	}
	if bundle.ArtifactKey != rollout.ArgoArtifactKey ||
		bundle.ArtifactSha256 != rollout.ArgoArtifactSha256 {
		return RolloutAdvanceResult{}, errArgoStagePinChanged
	}
	config, _, err := r.ArgoConfig(ctx, rollout.ProjectID, envID)
	if err != nil {
		return RolloutAdvanceResult{}, err
	}
	settings, err := r.Queries.GetArgoPackageConfig(
		ctx,
		db.GetArgoPackageConfigParams{
			ProjectID:     rollout.ProjectID,
			EnvironmentID: envID,
		},
	)
	if err != nil {
		return RolloutAdvanceResult{}, err
	}
	client, err := argocd.NewClient(config)
	if err != nil {
		return RolloutAdvanceResult{}, err
	}
	defer client.Close()
	observed, err := r.packageApplication(ctx, client, settings)
	if err != nil {
		return RolloutAdvanceResult{}, err
	}
	var before argocd.ManagedCheckpoint
	var definition argocd.ManagedDefinition
	if json.Unmarshal([]byte(bundle.BeforeJson), &before) != nil ||
		observed.Checkpoint != before ||
		json.Unmarshal([]byte(bundle.DefinitionJson), &definition) != nil {
		return RolloutAdvanceResult{}, argocd.ErrChanged
	}
	if err := checkArgoPackageReconnect(
		client, settings, observed, definition,
	); err != nil {
		return RolloutAdvanceResult{}, err
	}
	reconnect := settings.ActiveBundleID == "" && before.UID != "" &&
		definition.ReplacesUID == ""
	input := ArgoSyncInput{
		PlanID:             plan.ID,
		ReleaseID:          rollout.ReleaseID,
		EnvironmentID:      envID,
		ConnectionRevision: plan.ConnectionRevision,
		Fingerprint:        plan.Fingerprint,
		ActorID:            rollout.ActorUserID.Int64,
	}
	configKey := argoPackageConfigKey(
		config.Key(), definition.PackageConfigScope(),
	)

	var res RolloutAdvanceResult
	err = r.withReleaseLifecycleQueueTx(
		ctx,
		rollout.ReleaseID,
		func(ctx context.Context, q *db.Queries) error {
			res = RolloutAdvanceResult{}
			_, connection, err := r.lockArgoPackagePlan(
				ctx, q, bundle, input, configKey,
			)
			if err != nil {
				return err
			}
			ok, err := lockArgoRolloutTx(ctx, q, rollout, &res)
			if err != nil || !ok {
				return err
			}
			if stage.FrozenInputsDigest != "" &&
				bundle.RenderInputsDigest == "" {
				return argocd.ErrChanged
			}
			if err := checkPackagePredecessor(ctx, q, prevStage, bundle); err != nil {
				return err
			}
			identity, err := argoIdentity(connection)
			if err != nil || !matchesArgoPackageWriteUID(
				identity.UID, before.UID, definition.ReplacesUID,
			) {
				return argocd.ErrChanged
			}
			snapshot, err := prepareArgoPackageSnapshotTx(
				ctx, q, bundle, &connection, before, definition, reconnect,
			)
			if err != nil {
				return err
			}
			depRes, err := r.createArgoStageDeploymentTx(
				ctx,
				q,
				res.Rollout,
				stage,
				snapshot.AppProjectToCreate != "" ||
					snapshot.AppProjectToUpdate != "",
			)
			if err != nil {
				return err
			}
			if err := r.createArgoPackageRequest(
				ctx, q, depRes.Deployment.ID, res.Rollout.ActorUserID.Int64,
				bundle, connection, snapshot,
			); err != nil {
				return err
			}
			return r.linkActivatedArgoStageTx(
				ctx, q, stage, depRes, bundle.RenderInputsDigest, &res,
			)
		},
	)
	return res, err
}

func (r *Repository) activateArgoExistingRolloutStage(
	ctx context.Context,
	rollout db.ReleaseRollout,
	stage db.ReleaseRolloutStage,
) (RolloutAdvanceResult, error) {
	envID := stage.EnvironmentID.Int64
	plan, err := r.ArgoSyncPlan(ctx, rollout.ProjectID, envID)
	if err != nil {
		return RolloutAdvanceResult{}, err
	}
	config, row, err := r.ArgoConfig(ctx, rollout.ProjectID, envID)
	if err != nil {
		return RolloutAdvanceResult{}, err
	}
	if row.Revision != plan.ConnectionRevision ||
		row.EnvironmentID != envID {
		return RolloutAdvanceResult{}, argocd.ErrChanged
	}
	snapshot, err := r.rolloutArgoSnapshot(ctx, rollout.ProjectID, envID, true)
	if err != nil {
		return RolloutAdvanceResult{}, err
	}
	if argoPlanFingerprint(row, snapshot) != plan.Fingerprint ||
		!slices.Equal(snapshot.Revisions, plan.Snapshot.Revisions) {
		return RolloutAdvanceResult{}, argocd.ErrChanged
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return RolloutAdvanceResult{}, err
	}
	ciphertext, err := r.encryptArgoConfig(config)
	if err != nil {
		return RolloutAdvanceResult{}, err
	}
	input := ArgoSyncInput{
		ReleaseID:          rollout.ReleaseID,
		EnvironmentID:      envID,
		ConnectionRevision: plan.ConnectionRevision,
		Fingerprint:        plan.Fingerprint,
		Revisions:          plan.Snapshot.Revisions,
		ActorID:            rollout.ActorUserID.Int64,
	}

	var res RolloutAdvanceResult
	err = r.withReleaseLifecycleQueueTx(
		ctx,
		rollout.ReleaseID,
		func(ctx context.Context, q *db.Queries) error {
			res = RolloutAdvanceResult{}
			if _, err := lockArgoSyncRelease(
				ctx, q, rollout.ProjectID, input,
			); err != nil {
				return err
			}
			ok, err := lockArgoRolloutTx(ctx, q, rollout, &res)
			if err != nil || !ok {
				return err
			}
			connection, err := q.GetArgoConnectionForEnvironment(
				ctx, argoTargetKey{
					ProjectID: rollout.ProjectID, EnvironmentID: envID,
				},
			)
			if err != nil {
				return err
			}
			if connection.Revision != input.ConnectionRevision ||
				argoPlanFingerprint(connection, snapshot) != input.Fingerprint {
				return argocd.ErrChanged
			}
			depRes, err := r.createArgoStageDeploymentTx(
				ctx, q, res.Rollout, stage, false,
			)
			if err != nil {
				return err
			}
			if err := q.CreateArgoSyncRequest(ctx, db.CreateArgoSyncRequestParams{
				DeploymentID:     depRes.Deployment.ID,
				ConfigCiphertext: ciphertext,
				ConfigKey:        config.Key(),
				SnapshotJson:     string(encoded),
				OperationKey:     uuid.NewString(),
				ActorID:          res.Rollout.ActorUserID.Int64,
				CreatedAt:        time.Now().Unix(),
			}); err != nil {
				return err
			}
			return r.linkActivatedArgoStageTx(ctx, q, stage, depRes, "", &res)
		},
	)
	return res, err
}

func (r *Repository) linkActivatedArgoStageTx(
	ctx context.Context, q *db.Queries, stage db.ReleaseRolloutStage,
	dep DeploymentResult, renderDigest string, res *RolloutAdvanceResult,
) error {
	if stage.FrozenInputsDigest != "" {
		digest, err := r.persistedArgoStageDigest(
			ctx, q, dep.Deployment, renderDigest,
		)
		if err != nil {
			return err
		}
		if digest != stage.FrozenInputsDigest {
			return argocd.ErrChanged
		}
	}
	now, err := q.CurrentUnixTime(ctx)
	if err != nil {
		return err
	}
	return linkRolloutStageTx(ctx, q, res, stage, dep, now)
}

// Read the snapshots that will actually run, under the admission transaction.
func (r *Repository) persistedArgoStageDigest(
	ctx context.Context, q *db.Queries, dep db.Deployment, renderDigest string,
) (string, error) {
	if !dep.EnvironmentNameSnapshot.Valid {
		return "", argocd.ErrChanged
	}
	vars, ok, err := r.frozenDeploymentVariablesTx(ctx, q, dep.ID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", argocd.ErrChanged
	}
	digest, err := resolvedVariablesDigest(
		vars, dep.EnvironmentID, dep.EnvironmentNameSnapshot.String,
	)
	if err != nil || (renderDigest != "" && renderDigest != digest) {
		return "", argocd.ErrChanged
	}
	verif, err := q.GetDeploymentVerification(ctx, dep.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	var target string
	if verif.Type != "" {
		target, err = r.DecryptVerificationTarget(verif.Target)
		if err != nil {
			return "", err
		}
	}
	return argoStageInputsDigestFromVarDigest(
		digest, verif.Type, target, verif.TimeoutSeconds,
	)
}

func (r *Repository) pauseArgoRolloutWithReason(
	ctx context.Context, expected db.ReleaseRollout, auditAction, reason string,
) (RolloutAdvanceResult, error) {
	var res RolloutAdvanceResult
	err := r.withRolloutTx(
		ctx,
		nil,
		func(ctx context.Context, q *db.Queries) error {
			row, err := q.LockReleaseRollout(ctx, expected.ID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			res.Rollout = row
			if row.Revision != expected.Revision ||
				row.State != RolloutStateRunning {
				return nil
			}
			row.State = RolloutStatePaused
			row.PauseRequested = 0
			row.PauseReason = nullable(reason)
			row.FailureReason = sql.NullString{}
			if err := saveRolloutOutcome(ctx, q, &row, auditAction, reason); err != nil {
				return err
			}
			res.Rollout = row
			res.Transitioned = true
			return nil
		},
	)
	return res, err
}

func safeArgoRolloutPauseReason(envName string, err error) string {
	switch {
	case errors.Is(err, errArgoStageInputsChanged):
		return fmt.Sprintf(
			"Paused: deployment variables or verification settings for %s changed since rollout creation; start a new rollout to promote the updated values.",
			envName,
		)
	case errors.Is(err, errArgoStagePinChanged):
		return fmt.Sprintf(
			"Paused: release package or Git snapshot changed since rollout creation before activating %s.",
			envName,
		)
	case errors.Is(err, ErrArgoPromotion):
		return fmt.Sprintf(
			"Paused: predecessor stage did not deploy the matching package pin required for %s.",
			envName,
		)
	case errors.Is(err, argocd.ErrChanged):
		return fmt.Sprintf(
			"Paused: ArgoCD target state or deployment inputs changed for %s; inspect and resume or start a new rollout.",
			envName,
		)
	case errors.Is(err, ErrArgoEnvironment), errors.Is(err, sql.ErrNoRows):
		return fmt.Sprintf(
			"Paused: ArgoCD target configuration for %s is missing or changed; update it and resume.",
			envName,
		)
	case argocd.ConfirmedAuthDenial(err):
		return fmt.Sprintf(
			"Paused: ArgoCD denied access for %s; verify ArgoCD credentials and resume.",
			envName,
		)
	default:
		return fmt.Sprintf(
			"Paused: could not prepare ArgoCD deployment for %s; verify ArgoCD connectivity and resume.",
			envName,
		)
	}
}
