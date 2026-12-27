package repository

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/db"
)

func (r *Repository) SaveRunbook(
	ctx context.Context,
	arg RunbookSave,
) (db.Runbook, db.RunbookVersion, error) {
	variables, operation, err := r.prepareReleaseVariables(ctx, arg.ProjectID)
	if err != nil {
		if operation != "" {
			return db.Runbook{}, db.RunbookVersion{}, fmt.Errorf(
				"%s: %w",
				operation,
				err,
			)
		}
		return db.Runbook{}, db.RunbookVersion{}, err
	}
	var runbook db.Runbook
	var version db.RunbookVersion
	err = withSQLiteBusyRetry(ctx, func() error {
		return r.WithTx(ctx, func(q *db.Queries) error {
			locked, err := q.LockProject(ctx, arg.ProjectID)
			if err != nil {
				return err
			}
			if locked == 0 {
				return sql.ErrNoRows
			}
			runbook, version, err = r.SaveRunbookVersionTx(
				ctx,
				q,
				arg,
				variables,
				false,
			)
			return err
		})
	})
	if err != nil {
		return db.Runbook{}, db.RunbookVersion{}, fmt.Errorf(
			"save runbook: %w",
			err,
		)
	}
	return runbook, version, nil
}

// SaveRunbookVersionTx requires the project lock. Only an approved Git
// import can update a managed definition.
func (r *Repository) SaveRunbookVersionTx(
	ctx context.Context,
	q *db.Queries,
	arg RunbookSave,
	variables []db.CreateReleaseVariableParams,
	fromGit bool,
) (db.Runbook, db.RunbookVersion, error) {
	var runbook db.Runbook
	var version db.RunbookVersion
	var txErr error
	if arg.RunbookID == 0 {
		runbook, txErr = q.CreateRunbook(
			ctx,
			db.CreateRunbookParams{
				ProjectID:   arg.ProjectID,
				Name:        arg.Name,
				Description: arg.Description,
			},
		)
	} else {
		runbook, txErr = q.GetRunbook(
			ctx,
			db.GetRunbookParams{
				ID:        arg.RunbookID,
				ProjectID: arg.ProjectID,
			},
		)
	}
	if txErr != nil {
		return runbook, version, txErr
	}
	if runbook.GitManaged != 0 && !fromGit {
		return runbook, version, ErrGitManaged
	}
	if err := r.ValidateRunbookArtifact(ctx, q, arg); err != nil {
		return runbook, version, err
	}
	number := int64(1)
	var latest db.RunbookVersion
	if arg.RunbookID != 0 {
		latest, txErr = q.GetLatestRunbookVersion(ctx, runbook.ID)
		if txErr != nil {
			return runbook, version, txErr
		}
		number = latest.Version + 1
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return runbook, version, err
	}
	release, err := q.CreateRelease(
		ctx,
		db.CreateReleaseParams{
			ProjectID: arg.ProjectID,
			Version: fmt.Sprintf(
				"runbook:%d:%d:%x",
				runbook.ID,
				number,
				token,
			),
			StepsJson: arg.StepsJSON,
		},
	)
	if err != nil {
		return runbook, version, err
	}
	if err := q.SetRunbookReleaseKind(ctx, release.ID); err != nil {
		return runbook, version, err
	}
	if err := copyRunbookPin(
		ctx,
		q,
		runbookPinCopy{
			releaseID:       release.ID,
			sourceReleaseID: arg.ArtifactReleaseID,
			latestReleaseID: latest.ReleaseID,
			keep:            arg.KeepArtifactPin,
		},
	); err != nil {
		return runbook, version, err
	}
	if err := InsertPreparedReleaseVariables(
		ctx,
		q,
		release.ID,
		variables,
	); err != nil {
		return runbook, version, err
	}
	if err := r.SyncRotatedReleaseCredentials(
		ctx,
		q,
		arg.ProjectID,
		release.ID,
	); err != nil {
		return runbook, version, err
	}
	version, txErr = q.CreateRunbookVersion(
		ctx,
		db.CreateRunbookVersionParams{
			RunbookID: runbook.ID,
			Version:   number,
			ReleaseID: release.ID,
		},
	)
	return runbook, version, txErr
}

type runbookPinCopy struct {
	releaseID, sourceReleaseID, latestReleaseID int64
	keep                                        bool
}

func copyRunbookPin(
	ctx context.Context,
	q *db.Queries,
	pin runbookPinCopy,
) error {
	if !pin.keep && pin.sourceReleaseID == 0 {
		return nil
	}
	var count int64
	var err error
	if pin.keep {
		count, err = q.CopyRunbookArtifact(
			ctx,
			db.CopyRunbookArtifactParams{
				ReleaseID:   pin.releaseID,
				ReleaseID_2: pin.latestReleaseID,
			},
		)
	} else {
		count, err = q.CopyReleaseArtifactToRunbook(
			ctx,
			db.CopyReleaseArtifactToRunbookParams{
				ReleaseID:   pin.releaseID,
				ReleaseID_2: pin.sourceReleaseID,
			},
		)
	}
	if err != nil {
		return err
	}
	if count != 1 {
		return artifact.ErrInvalid
	}
	return nil
}
