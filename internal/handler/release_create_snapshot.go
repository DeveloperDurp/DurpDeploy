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
	scrubber := repo.NewScrubber(nil)
	if err := source.ValidateWithScrubber(scrubber); err != nil {
		return db.Release{}, err
	}
	snapshot, err := buildReleaseSnapshot(ctx, repo, projectID, stepsRevision)
	if err != nil {
		return db.Release{}, err
	}
	snapshot.artifact, err = repo.CaptureProjectArtifact(
		ctx, projectID, version,
	)
	if err != nil {
		return db.Release{}, err
	}
	var release db.Release
	err = repo.WithCreationTx(ctx, func(queries *db.Queries) error {
		if _, err := queries.LockProject(ctx, projectID); err != nil {
			return err
		}
		if err := request.Claim(ctx, queries); err != nil {
			return err
		}
		repositoryURL := source.RepositoryURL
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
		var err error
		release, err = queries.CreateReleaseWithProvenance(ctx,
			db.CreateReleaseWithProvenanceParams{
				ProjectID:     projectID,
				Version:       version,
				StepsJson:     snapshot.stepsJSON,
				RepositoryUrl: repositoryURL,
				CommitSha:     source.CommitSHA,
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
			snapshot.variables,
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
		if err := snapshot.artifact.Insert(
			ctx,
			queries,
			release.ID,
		); err != nil {
			return err
		}
		return request.Complete(ctx, queries, release)
	})
	return release, err
}
