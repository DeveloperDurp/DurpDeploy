package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"durpdeploy/internal/agentexecution"
	"durpdeploy/internal/config"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gitargocd"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/mssqldriver"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/stepdefinition"

	"github.com/google/uuid"
)

const (
	argoGitInferredRepo   int64 = 1 << 0
	argoGitInferredCommit int64 = 1 << 1
)

type argoGitReleaseSnapshot struct {
	RepositoryURL      string
	Branch             string
	Folder             string
	CommitSHA          string
	WorkloadPath       string
	ManifestPathsJSON  string
	InferredProvenance int64
	ArchiveSHA256      string
	ArchiveSize        int64
	ArchiveZIP         []byte
}

func (s *argoGitReleaseSnapshot) insert(
	ctx context.Context,
	repo *repository.Repository,
	queries *db.Queries,
	projectID, releaseID int64,
) error {
	if s == nil {
		return nil
	}
	ciphertext, err := repo.EncryptArgoGitArchive(
		releaseID,
		s.CommitSHA,
		s.ArchiveSHA256,
		s.ArchiveZIP,
	)
	if err != nil {
		return err
	}
	manifestPathsJSON := s.ManifestPathsJSON
	if manifestPathsJSON == "" {
		manifestPathsJSON = "{}"
	}
	return queries.CreateReleaseArgoGitSnapshot(
		ctx,
		db.CreateReleaseArgoGitSnapshotParams{
			ReleaseID:          releaseID,
			ProjectID:          projectID,
			RepositoryUrl:      s.RepositoryURL,
			Branch:             s.Branch,
			Folder:             s.Folder,
			CommitSha:          s.CommitSHA,
			WorkloadPath:       s.WorkloadPath,
			ManifestPathsJson:  manifestPathsJSON,
			SnapshotRevision:   uuid.NewString(),
			InferredProvenance: s.InferredProvenance,
			ArchiveSha256:      s.ArchiveSHA256,
			ArchiveSize:        s.ArchiveSize,
			ArchiveCiphertext:  ciphertext,
			CreatedAt:          time.Now().Unix(),
		},
	)
}

type releaseSnapshotData struct {
	stepsJSON      string
	variables      []db.CreateReleaseVariableParams
	artifact       *repository.ArtifactSnapshot
	argoGit        *argoGitReleaseSnapshot
	argoGitVersion argoGitRevisionKey
}

type argoGitRevisionKey struct {
	generation      string
	appliedSHA      string
	appliedStepsRev string
	appliedRev      string
	appliedSnap     string
}

func readArgoGitRevisionKey(
	ctx context.Context,
	queries *db.Queries,
	projectID int64,
) (argoGitRevisionKey, error) {
	row, err := queries.GetProjectGitSteps(ctx, projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return argoGitRevisionKey{}, nil
	}
	if err != nil {
		return argoGitRevisionKey{}, err
	}
	return argoGitRevisionKey{
		generation:      row.Generation,
		appliedSHA:      row.AppliedSha,
		appliedStepsRev: row.AppliedStepsRevision,
		appliedRev:      row.AppliedArgocdRevision,
		appliedSnap:     row.AppliedArgocdSnapshot,
	}, nil
}

func RefreshReleaseSnapshot(
	ctx context.Context,
	repo *repository.Repository,
	release db.Release,
) (db.Release, error) {
	if err := repo.ValidateRefreshableRelease(ctx, release.ID); err != nil {
		return db.Release{}, err
	}
	snapshot, err := buildReleaseSnapshot(ctx, repo, release.ProjectID, "")
	if err != nil {
		return db.Release{}, err
	}
	snapshot.artifact, err = repo.ResolveProjectArtifact(
		ctx,
		release.ProjectID,
		release.Version,
	)
	if err != nil {
		return db.Release{}, err
	}
	tx, err := repo.DB.BeginTx(ctx, nil)
	if err != nil {
		return db.Release{}, err
	}
	defer func() {
		repository.LogRollbackError(tx.Rollback())
	}()
	queries := repo.Queries.WithTx(tx)
	if err := lockReleaseForRefresh(ctx, queries, release); err != nil {
		return db.Release{}, err
	}
	currentArgoKey, err := readArgoGitRevisionKey(
		ctx, queries, release.ProjectID,
	)
	if err != nil {
		return db.Release{}, err
	}
	if currentArgoKey != snapshot.argoGitVersion {
		refreshed, err := buildReleaseSnapshotInTx(
			ctx, repo, queries, release.ProjectID, "",
		)
		if err != nil {
			return db.Release{}, err
		}
		refreshed.artifact = snapshot.artifact
		snapshot = refreshed
	}
	argoGit := snapshot.argoGit
	updated, err := queries.UpdateRelease(ctx, db.UpdateReleaseParams{
		ID: release.ID, ProjectID: release.ProjectID,
		Version: release.Version, StepsJson: snapshot.stepsJSON,
	})
	if err != nil {
		return db.Release{}, err
	}
	if err := queries.DeleteReleaseVariablesByRelease(
		ctx,
		release.ID,
	); err != nil {
		return db.Release{}, err
	}
	if err := repository.InsertPreparedReleaseVariables(
		ctx,
		queries,
		release.ID,
		snapshot.variables,
	); err != nil {
		return db.Release{}, err
	}
	if err := repo.SyncRotatedReleaseCredentials(
		ctx,
		queries,
		release.ProjectID,
		release.ID,
	); err != nil {
		return db.Release{}, err
	}
	if err := queries.DeleteReleaseArtifact(ctx, release.ID); err != nil {
		return db.Release{}, err
	}
	if err := snapshot.artifact.Insert(ctx, queries, release.ID); err != nil {
		return db.Release{}, err
	}
	if argoGit != nil {
		prevGitSnap, prevGitErr := queries.GetReleaseArgoGitSnapshot(
			ctx,
			release.ID,
		)
		if prevGitErr != nil && !errors.Is(prevGitErr, sql.ErrNoRows) {
			return db.Release{}, prevGitErr
		}
		if err := queries.DeleteReleaseArgoGitSnapshot(
			ctx,
			release.ID,
		); err != nil {
			return db.Release{}, err
		}
		const inferredPair = argoGitInferredRepo | argoGitInferredCommit
		var inferred int64
		if prevGitErr == nil {
			if prevGitSnap.InferredProvenance&inferredPair == inferredPair {
				inferred = inferredPair
			}
		} else if updated.RepositoryUrl == "" && updated.CommitSha == "" {
			inferred = inferredPair
		}
		argoGit.InferredProvenance = inferred
		if err := argoGit.insert(
			ctx, repo, queries, release.ProjectID, release.ID,
		); err != nil {
			return db.Release{}, err
		}
		if argoGit.InferredProvenance == inferredPair {
			newRepo := argoGit.RepositoryURL
			newSHA := argoGit.CommitSHA
			if newRepo != updated.RepositoryUrl ||
				newSHA != updated.CommitSha {
				if err := queries.UpdateReleaseProvenance(
					ctx,
					db.UpdateReleaseProvenanceParams{
						RepositoryUrl: newRepo,
						CommitSha:     newSHA,
						ID:            release.ID,
						ProjectID:     release.ProjectID,
					},
				); err != nil {
					return db.Release{}, err
				}
				updated.RepositoryUrl = newRepo
				updated.CommitSha = newSHA
			}
		}
	} else {
		if err := queries.BumpReleaseArgoGitSnapshotRevision(
			ctx,
			db.BumpReleaseArgoGitSnapshotRevisionParams{
				SnapshotRevision: uuid.NewString(),
				ReleaseID:        release.ID,
			},
		); err != nil {
			return db.Release{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return db.Release{}, err
	}
	return updated, nil
}

func buildReleaseSnapshot(
	ctx context.Context,
	repo *repository.Repository,
	projectID int64,
	expectedStepsRevision string,
) (releaseSnapshotData, error) {
	// SQL Server needs range locks, PostgreSQL needs a stable snapshot, and
	// SQLite keeps one read view for the transaction. Do not hold this
	// transaction across artifact network requests or release persistence.
	var (
		snapshots []releaseStepSnapshot
		argoGit   *argoGitReleaseSnapshot
		argoKey   argoGitRevisionKey
	)
	err := mssqldriver.RetryDeadlock(ctx, func() error {
		tx, err := repo.DB.BeginTx(ctx, &sql.TxOptions{
			Isolation: sql.LevelSerializable,
		})
		if err != nil {
			return err
		}
		defer func() { repository.LogRollbackError(tx.Rollback()) }()
		queries := repo.Queries.WithTx(tx)
		steps, err := queries.ListStepsByProject(ctx, projectID)
		if err != nil {
			return err
		}
		snapshots, err = releaseStepSnapshots(
			ctx,
			queries,
			steps,
			repo.ResourceLimits().Execution,
		)
		if err != nil {
			return err
		}
		argoGit, argoKey, err = loadArgoGitReleaseSnapshotWithKey(
			ctx, repo, queries, projectID,
		)
		if err != nil {
			return err
		}
		return tx.Commit()
	})
	if err != nil {
		return releaseSnapshotData{}, err
	}
	data, err := finalizeReleaseSnapshot(
		ctx, repo, projectID, snapshots, expectedStepsRevision,
	)
	if err != nil {
		return releaseSnapshotData{}, err
	}
	data.argoGit = argoGit
	data.argoGitVersion = argoKey
	return data, nil
}

func buildReleaseSnapshotInTx(
	ctx context.Context,
	repo *repository.Repository,
	queries *db.Queries,
	projectID int64,
	expectedStepsRevision string,
) (releaseSnapshotData, error) {
	steps, err := queries.ListStepsByProject(ctx, projectID)
	if err != nil {
		return releaseSnapshotData{}, err
	}
	snapshots, err := releaseStepSnapshots(
		ctx,
		queries,
		steps,
		repo.ResourceLimits().Execution,
	)
	if err != nil {
		return releaseSnapshotData{}, err
	}
	argoGit, argoKey, err := loadArgoGitReleaseSnapshotWithKey(
		ctx, repo, queries, projectID,
	)
	if err != nil {
		return releaseSnapshotData{}, err
	}
	txRepo := *repo
	txRepo.Queries = queries
	data, err := finalizeReleaseSnapshot(
		ctx, &txRepo, projectID, snapshots, expectedStepsRevision,
	)
	if err != nil {
		return releaseSnapshotData{}, err
	}
	data.argoGit = argoGit
	data.argoGitVersion = argoKey
	return data, nil
}

func finalizeReleaseSnapshot(
	ctx context.Context,
	repo *repository.Repository,
	projectID int64,
	snapshots []releaseStepSnapshot,
	expectedStepsRevision string,
) (releaseSnapshotData, error) {
	stepsJSON, err := json.Marshal(snapshots)
	if err != nil {
		return releaseSnapshotData{}, err
	}
	if expectedStepsRevision != "" {
		definitions := make([]stepdefinition.Definition, len(snapshots))
		for i, step := range snapshots {
			definitions[i] = stepdefinition.Definition(step)
		}
		revision, err := gitsteps.StepsRevision(definitions)
		if err != nil {
			return releaseSnapshotData{}, err
		}
		if revision != expectedStepsRevision {
			return releaseSnapshotData{}, ErrReleaseStepsRevision
		}
	}
	variables, err := repo.PrepareReleaseVariables(ctx, projectID)
	if err != nil {
		return releaseSnapshotData{}, err
	}
	return releaseSnapshotData{
		stepsJSON: string(stepsJSON),
		variables: variables,
	}, nil
}

func loadArgoGitReleaseSnapshotWithKey(
	ctx context.Context,
	repo *repository.Repository,
	queries *db.Queries,
	projectID int64,
) (*argoGitReleaseSnapshot, argoGitRevisionKey, error) {
	row, err := queries.GetProjectGitSteps(ctx, projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, argoGitRevisionKey{}, nil
	}
	if err != nil {
		return nil, argoGitRevisionKey{}, err
	}
	key := argoGitRevisionKey{
		generation:      row.Generation,
		appliedSHA:      row.AppliedSha,
		appliedStepsRev: row.AppliedStepsRevision,
		appliedRev:      row.AppliedArgocdRevision,
		appliedSnap:     row.AppliedArgocdSnapshot,
	}
	if row.AppliedSha == "" || row.AppliedArgocdSnapshot == "" {
		return nil, key, nil
	}
	configs, err := queries.ListArgoPackageConfigsByProject(ctx, projectID)
	if err != nil {
		return nil, key, err
	}
	snap, err := prepareArgoGitReleaseSnapshot(repo, row, configs)
	return snap, key, err
}

func prepareArgoGitReleaseSnapshot(
	repo *repository.Repository,
	row db.ProjectGitStep,
	argoConfigs []db.ListArgoPackageConfigsByProjectRow,
) (*argoGitReleaseSnapshot, error) {
	var stored repository.StoredGitStepSource
	if err := json.Unmarshal([]byte(row.SourceJson), &stored); err != nil {
		return nil, errors.New("saved Git source is invalid")
	}
	appliedSource := stored.Source
	if row.AppliedArgocdSourceJson != "" {
		var savedApplied gitsteps.Source
		if err := json.Unmarshal(
			[]byte(row.AppliedArgocdSourceJson),
			&savedApplied,
		); err != nil {
			return nil, errors.New("saved applied Git ArgoCD source is invalid")
		}
		appliedSource = savedApplied
	}
	snap, err := repo.DecryptGitArgoSnapshot(row.AppliedArgocdSnapshot)
	if err != nil {
		return nil, err
	}
	zipBytes, archiveSHA, err := gitargocd.BuildWorkloadZIP(snap.Files)
	if err != nil {
		return nil, err
	}
	if archiveSHA != snap.ArchiveSHA256 ||
		int64(len(zipBytes)) != snap.ArchiveSize {
		return nil, errors.New("applied Git ArgoCD snapshot digest mismatch")
	}
	frozenTargets := make(
		map[string]string,
		len(snap.Manifest.Targets),
	)
	frozenTargetIDs := make(map[int64]string, len(argoConfigs))
	for envName, spec := range snap.Manifest.Targets {
		if spec.ManifestPath != "" {
			frozenTargets[envName] = spec.ManifestPath
		}
	}
	for _, cfg := range argoConfigs {
		approvedPath := snap.ApprovedTargetPaths[cfg.EnvironmentID]
		if approvedPath == "" {
			approvedPath = snap.Manifest.EffectiveManifestPath(
				cfg.EnvironmentName,
			)
		}
		if approvedPath != "" {
			frozenTargetIDs[cfg.EnvironmentID] = approvedPath
		}
	}
	manifestPathsBytes, err := json.Marshal(repository.FrozenGitManifestPaths{
		Default:   snap.Manifest.ManifestPath,
		Targets:   frozenTargets,
		TargetIDs: frozenTargetIDs,
	})
	if err != nil {
		return nil, err
	}
	folder := appliedSource.Folder
	if folder == "" {
		folder = gitsteps.DefaultFolder
	}
	commitSHA := snap.CommitSHA
	if commitSHA == "" {
		commitSHA = row.AppliedSha
	}
	return &argoGitReleaseSnapshot{
		RepositoryURL:     appliedSource.RepositoryURL,
		Branch:            appliedSource.Branch,
		Folder:            folder,
		CommitSHA:         commitSHA,
		WorkloadPath:      snap.Manifest.WorkloadPath,
		ManifestPathsJSON: string(manifestPathsBytes),
		ArchiveSHA256:     archiveSHA,
		ArchiveSize:       int64(len(zipBytes)),
		ArchiveZIP:        zipBytes,
	}, nil
}

type releaseStepSnapshot stepdefinition.Definition

func (step releaseStepSnapshot) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		stepdefinition.Definition
		AgentSelectors []string `json:"agent_selectors,omitempty"`
	}{stepdefinition.Definition(step), step.AgentSelectors})
}

func releaseStepSnapshots(
	ctx context.Context,
	queries *db.Queries,
	steps []db.Step,
	limits config.ExecutionLimits,
) ([]releaseStepSnapshot, error) {
	ids := make([]int64, len(steps))
	for index, step := range steps {
		ids[index] = step.ID
	}
	selectors, err := repository.StepSelectors(ctx, queries, ids)
	if err != nil {
		return nil, err
	}
	snapshots := make([]releaseStepSnapshot, len(steps))
	for index, step := range steps {
		if err := agentexecution.ValidateLimitsWithPolicy(step.TimeoutSeconds, step.MaxRetries, limits); err != nil {
			return nil, fmt.Errorf("step %q: %w", step.Name, err)
		}
		definition, err := stepdefinition.FromStep(step, selectors[step.ID])
		if err != nil {
			return nil, err
		}
		snapshots[index] = releaseStepSnapshot(definition)
	}
	return snapshots, nil
}
