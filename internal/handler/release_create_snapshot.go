package handler

import (
	"context"
	"errors"

	"durpdeploy/internal/db"
	"durpdeploy/internal/provenance"
	"durpdeploy/internal/repository"
)

var ErrReleaseRepositoryDefault = errors.New(
	"the project repository URL default is invalid. Update it in project settings or enter a repository URL for this release",
)

var ErrReleaseStepsRevision = errors.New(
	"project steps changed; preview and import the intended revision again",
)

var (
	ErrReleaseGitImportNotFound = errors.New("git source not configured")
	ErrReleaseGitImportConflict = errors.New("git import conflict")
)

type ReleaseGitRevision struct {
	Generation string
	SHA        string
}

type ReleaseGitCheck func(context.Context, int64) (ReleaseGitRevision, error)

type ApplyReleaseGit func(
	ctx context.Context, q *db.Queries, projectID int64,
	previewToken string, confirmReplacement bool, checked ReleaseGitRevision,
) (provenance.Source, bool, error)

type ReleaseGitImport struct {
	Check              ReleaseGitCheck
	Apply              ApplyReleaseGit
	PreviewToken       string
	ConfirmReplacement bool
	AppliedSHA         string
}

func CreateReleaseSnapshot(
	ctx context.Context,
	repo *repository.Repository,
	projectID int64,
	version string,
) (db.Release, error) {
	return CreateReleaseWithProvenance(ctx, repo, projectID, version,
		provenance.Source{}, repository.IdempotencyRequest{})
}

func CreateReleaseWithProvenance(
	ctx context.Context, repo *repository.Repository,
	projectID int64, version string, source provenance.Source,
	request repository.IdempotencyRequest,
) (db.Release, error) {
	return CreateReleaseWithStepRevision(ctx, repo, projectID, version, source,
		request, "")
}

func CreateReleaseWithStepRevision(
	ctx context.Context, repo *repository.Repository,
	projectID int64, version string, source provenance.Source,
	request repository.IdempotencyRequest, stepsRevision string,
) (db.Release, error) {
	return CreateReleaseWithGitImport(
		ctx, repo, projectID, version, source, request, stepsRevision, nil,
	)
}

func CreateReleaseWithGitImport(
	ctx context.Context, repo *repository.Repository,
	projectID int64, version string, source provenance.Source,
	request repository.IdempotencyRequest, stepsRevision string,
	gitImport *ReleaseGitImport,
) (db.Release, error) {
	scrubber := repo.NewScrubber(nil)
	if err := source.ValidateWithScrubber(scrubber); err != nil {
		return db.Release{}, err
	}
	var (
		snapshot releaseSnapshotData
		checked  ReleaseGitRevision
		err      error
	)
	checkGit := gitImport != nil && gitImport.PreviewToken == "" &&
		stepsRevision == "" && gitImport.Check != nil
	if checkGit {
		checked, err = gitImport.Check(ctx, projectID)
		if err != nil {
			return db.Release{}, err
		}
	}
	importingGit := gitImport != nil &&
		(gitImport.PreviewToken != "" || checked.SHA != "")
	if !importingGit {
		snapshot, err = buildReleaseSnapshot(
			ctx,
			repo,
			projectID,
			stepsRevision,
		)
		if err != nil {
			return db.Release{}, err
		}
	}
	snapshot.artifact, err = repo.CaptureProjectArtifact(
		ctx, projectID, version,
	)
	if err != nil {
		return db.Release{}, err
	}
	var release db.Release
	runTx := func(fn func(*db.Queries) error) error {
		return repo.WithCreationTx(ctx, func(queries *db.Queries) error {
			if _, err := queries.LockProject(ctx, projectID); err != nil {
				return err
			}
			return fn(queries)
		})
	}
	if importingGit {
		runTx = func(fn func(*db.Queries) error) error {
			return repo.WithProjectStepApprovalTx(ctx, projectID, fn)
		}
	}
	var appliedSHA string
	err = runTx(func(queries *db.Queries) error {
		appliedSHA = ""
		if err := request.Claim(ctx, queries); err != nil {
			return err
		}
		activeSnapshot := snapshot
		var gitSource provenance.Source
		if importingGit {
			if gitImport.Apply == nil {
				return ErrReleaseGitImportConflict
			}
			var imported bool
			var err error
			gitSource, imported, err = gitImport.Apply(
				ctx, queries, projectID, gitImport.PreviewToken,
				gitImport.ConfirmReplacement, checked,
			)
			if err != nil {
				return err
			}
			if imported {
				appliedSHA = gitSource.CommitSHA
			}
			rebuilt, err := buildReleaseSnapshotInTx(
				ctx, repo, queries, projectID, "",
			)
			if err != nil {
				return err
			}
			rebuilt.artifact = snapshot.artifact
			activeSnapshot = rebuilt
		} else {
			currentArgoKey, err := readArgoGitRevisionKey(
				ctx, queries, projectID,
			)
			if err != nil {
				return err
			}
			// A local snapshot is valid only for the source we checked.
			if checkGit && currentArgoKey.generation != checked.Generation {
				return ErrReleaseGitImportConflict
			}
			if currentArgoKey != snapshot.argoGitVersion {
				rebuilt, err := buildReleaseSnapshotInTx(
					ctx, repo, queries, projectID, stepsRevision,
				)
				if err != nil {
					return err
				}
				rebuilt.artifact = snapshot.artifact
				activeSnapshot = rebuilt
			}
		}
		repositoryURL := source.RepositoryURL
		commitSHA := source.CommitSHA
		if activeSnapshot.argoGit == nil && gitSource.CommitSHA != "" &&
			(repositoryURL == "" || repositoryURL == gitSource.RepositoryURL) &&
			(commitSHA == "" || commitSHA == gitSource.CommitSHA) {
			if err := gitSource.ValidateWithScrubber(scrubber); err != nil {
				return ErrReleaseRepositoryDefault
			}
			repositoryURL = gitSource.RepositoryURL
			commitSHA = gitSource.CommitSHA
		}
		if repositoryURL == "" {
			project, err := queries.GetProject(ctx, projectID)
			if err != nil {
				return err
			}
			inherited := provenance.Source{
				RepositoryURL: project.DefaultRepositoryUrl,
			}
			if err := inherited.ValidateWithScrubber(scrubber); err != nil {
				return ErrReleaseRepositoryDefault
			}
			repositoryURL = inherited.RepositoryURL
		}
		argoGit := activeSnapshot.argoGit
		if argoGit != nil && repositoryURL == "" && commitSHA == "" {
			repositoryURL = argoGit.RepositoryURL
			commitSHA = argoGit.CommitSHA
			argoGit.InferredProvenance = argoGitInferredRepo |
				argoGitInferredCommit
		}
		release, err = queries.CreateReleaseWithProvenance(ctx,
			db.CreateReleaseWithProvenanceParams{
				ProjectID:     projectID,
				Version:       version,
				StepsJson:     activeSnapshot.stepsJSON,
				RepositoryUrl: repositoryURL,
				CommitSha:     commitSHA,
				ArtifactRef:   source.ArtifactRef,
				CiRunUrl:      source.CIRunURL,
			})
		if err != nil {
			return err
		}
		if err := repository.InsertPreparedReleaseVariables(
			ctx,
			queries,
			release.ID,
			activeSnapshot.variables,
		); err != nil {
			return err
		}
		if err := repo.SyncRotatedReleaseCredentials(
			ctx,
			queries,
			projectID,
			release.ID,
		); err != nil {
			return err
		}
		if err := activeSnapshot.artifact.Insert(
			ctx,
			queries,
			release.ID,
		); err != nil {
			return err
		}
		if err := argoGit.insert(
			ctx,
			repo,
			queries,
			projectID,
			release.ID,
		); err != nil {
			return err
		}
		return request.Complete(ctx, queries, release)
	})
	if err == nil && importingGit {
		gitImport.AppliedSHA = appliedSHA
	}
	return release, err
}
