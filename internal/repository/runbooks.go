package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"durpdeploy/internal/db"
)

type RunbookSave struct {
	ProjectID         int64
	RunbookID         int64
	Name              string
	Description       string
	StepsJSON         string
	ArtifactReleaseID int64
	KeepArtifactPin   bool
}

var ErrProjectHasActiveRunbook = errors.New(
	"project has active or unconfirmed deployments",
)

var ErrEnvironmentHasActiveDeployment = errors.New(
	"environment has active or unconfirmed deployments",
)

func checkEnvironmentIdle(ctx context.Context, q *db.Queries, id int64) error {
	active, err := q.HasActiveEnvironmentDeployment(ctx, id)
	if err != nil {
		return err
	}
	if active != 0 {
		return ErrEnvironmentHasActiveDeployment
	}
	activeRollout, err := q.HasActiveRolloutForEnvironment(
		ctx, sql.NullInt64{Int64: id, Valid: true},
	)
	if err != nil {
		return err
	}
	if activeRollout != 0 {
		return ErrEnvironmentHasActiveDeployment
	}
	return nil
}

func (r *Repository) DeleteEnvironment(ctx context.Context, id int64) error {
	err := withSQLiteBusyRetry(ctx, func() error {
		tx, err := r.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		q := r.Queries.WithTx(tx)
		if _, err := q.LockDeploymentEnvironment(ctx, id); err != nil {
			return err
		}
		if err := checkEnvironmentIdle(ctx, q, id); err != nil {
			return err
		}
		refs, err := q.CountEnvironmentReferences(ctx, id)
		if err != nil {
			return err
		}
		if refs != 0 {
			return fmt.Errorf(
				"%w by %d lifecycle stages; remove these references first",
				ErrEnvironmentReferenced, refs)
		}
		targets, err := q.CountArgoEnvironmentConnections(ctx, id)
		if err != nil {
			return err
		}
		if targets != 0 {
			return fmt.Errorf(
				"%w by ArgoCD targets; unlink them first",
				ErrEnvironmentReferenced,
			)
		}
		// An environment cascade must never discard an emergency pause,
		// even while a named schedule is absent from the Git manifest.
		var paused int64
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM runbook_schedules s
JOIN runbooks b ON b.id = s.runbook_id
WHERE s.environment_id = ? AND s.git_paused = 1 AND b.deleted_at IS NULL`, id).Scan(&paused); err != nil {
			return err
		}
		if paused != 0 {
			return fmt.Errorf(
				"%w by locally paused Git schedules; retarget them first",
				ErrEnvironmentReferenced,
			)
		}
		var argoHistory int64
		if err := tx.QueryRowContext(
			ctx,
			`SELECT COUNT(*) FROM deployments d
JOIN argocd_sync_requests a ON a.deployment_id = d.id
WHERE d.environment_id = ?`,
			id,
		).Scan(&argoHistory); err != nil {
			return err
		}
		if argoHistory != 0 {
			return ErrArgoHistory
		}
		deployments, err := q.ListEnvironmentDeploymentIDs(ctx, id)
		if err != nil {
			return err
		}
		for _, deploymentID := range deployments {
			if err := deleteDeploymentHistory(
				ctx,
				q,
				deploymentID,
			); err != nil {
				return err
			}
		}
		if err := q.DeleteArgoEnvironmentBindings(ctx, id); err != nil {
			return err
		}
		if err := q.DeleteArgoEnvironmentGrants(ctx, id); err != nil {
			return err
		}
		if err := q.DeleteApiTokenRunbookGrantsByEnvironment(
			ctx, id,
		); err != nil {
			return err
		}
		if err := q.ClearRolloutStageEnvironmentReference(
			ctx,
			sql.NullInt64{Int64: id, Valid: true},
		); err != nil {
			return err
		}
		if err := q.DeleteEnvironment(ctx, id); err != nil {
			return err
		}
		return tx.Commit()
	})
	if isForeignKeyViolation(err) {
		return fmt.Errorf("%w; remove dependent references and try again",
			ErrEnvironmentReferenced)
	}
	return err
}

func (r *Repository) DeleteProject(ctx context.Context, projectID int64) error {
	return withSQLiteBusyRetry(ctx, func() error {
		return r.WithTx(ctx, func(q *db.Queries) error {
			if _, err := q.LockProject(ctx, projectID); err != nil {
				return err
			}
			if err := deleteProjectArgoState(ctx, q, projectID); err != nil {
				return err
			}
			active, err := q.HasActiveProjectDeployment(
				ctx,
				projectID,
			)
			if err != nil {
				return err
			}
			if active != 0 {
				return ErrProjectHasActiveRunbook
			}
			activeRollout, err := q.HasActiveRolloutForProject(ctx, projectID)
			if err != nil {
				return err
			}
			if activeRollout != 0 {
				return ErrProjectHasActiveRunbook
			}
			if err := q.DeleteRolloutsByProject(ctx, projectID); err != nil {
				return err
			}
			deployments, err := q.ListProjectDeploymentIDs(
				ctx,
				projectID,
			)
			if err != nil {
				return err
			}
			for _, deploymentID := range deployments {
				if err := deleteDeploymentHistory(
					ctx,
					q,
					deploymentID,
				); err != nil {
					return err
				}
			}
			if err := q.DeleteApiTokenRunbookGrantsByProject(
				ctx,
				projectID,
			); err != nil {
				return err
			}
			if err := q.DeleteProjectRunbookExecutions(
				ctx,
				projectID,
			); err != nil {
				return err
			}
			if err := q.DeleteProjectRunbookSchedules(
				ctx,
				projectID,
			); err != nil {
				return err
			}
			if err := q.DeleteProjectRunbookVersions(
				ctx,
				projectID,
			); err != nil {
				return err
			}
			for _, cleanup := range []func(context.Context, int64) error{q.ClearArtifactSourceRelease, q.DeleteProjectDeploymentArtifacts, q.DeleteProjectReleaseArtifacts, q.DeleteProjectArtifactRepository, q.DeleteProjectPackageRepositories} {
				if err := cleanup(ctx, projectID); err != nil {
					return err
				}
			}
			if err := q.DeleteProjectRunbookReleases(
				ctx,
				projectID,
			); err != nil {
				return err
			}
			return q.DeleteProject(ctx, projectID)
		})
	})
}

func deleteProjectArgoState(
	ctx context.Context,
	q *db.Queries,
	projectID int64,
) error {
	if count, err := q.HasProjectArgoSyncHistory(ctx, projectID); err != nil {
		return err
	} else if count != 0 {
		return ErrArgoHistory
	}
	if count, err := q.HasPublishedArgoPackageSource(ctx, projectID); err != nil {
		return err
	} else if count != 0 {
		return ErrArgoHistory
	}
	if err := q.DeleteProjectReleaseArgoGitSnapshots(ctx, projectID); err != nil {
		return err
	}
	if err := q.DeleteUnpublishedArgoPackageProjectBundles(ctx, projectID); err != nil {
		return err
	}
	return q.DeleteUnusedArgoPackageSource(ctx, projectID)
}

func deleteDeploymentHistory(
	ctx context.Context,
	q *db.Queries,
	deploymentID int64,
) error {
	if err := q.ClearRolloutDeploymentReference(
		ctx,
		sql.NullInt64{Int64: deploymentID, Valid: true},
	); err != nil {
		return err
	}
	if err := q.DeleteDeploymentStepRetrySlotsByDeployment(
		ctx,
		db.DeleteDeploymentStepRetrySlotsByDeploymentParams{
			SourceDeploymentID: deploymentID,
			ChildDeploymentID:  deploymentID,
		},
	); err != nil {
		return err
	}
	if err := q.DeleteDeploymentStepRetriesByDeployment(
		ctx,
		db.DeleteDeploymentStepRetriesByDeploymentParams{
			SourceDeploymentID: deploymentID,
			RootDeploymentID:   deploymentID,
			ChildDeploymentID:  deploymentID,
		},
	); err != nil {
		return err
	}
	if err := q.DeleteDeploymentArtifact(ctx, deploymentID); err != nil {
		return err
	}
	for _, deletePart := range []func(context.Context, int64) error{
		q.DeleteRunbookRemoteStepLogSequences,
		q.DeleteRunbookRemoteStepRuns,
		q.DeleteRunbookLogScopes,
		q.DeleteRunbookDispatches,
		q.DeleteRunbookStepAttempts,
		q.DeleteRunbookStepSelectors,
		q.DeleteRunbookSteps,
		q.DeleteRunbookStepSource,
		q.DeleteRunbookRemoteClaim,
	} {
		if err := deletePart(ctx, deploymentID); err != nil {
			return err
		}
	}
	return q.DeleteDeployment(ctx, deploymentID)
}
