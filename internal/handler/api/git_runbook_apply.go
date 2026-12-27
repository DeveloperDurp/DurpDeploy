package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
)

func applyGitRunbooks(
	ctx context.Context,
	repo *repository.Repository,
	id int64,
	p gitRunbookPreview,
	updates []bookUpdate,
) error {
	q := repo.Queries
	var variables []db.CreateReleaseVariableParams
	for _, c := range updates {
		if c.After == nil {
			if _, err := repository.DeleteRunbookTx(ctx, q, db.GetRunbookParams{ID: c.ID, ProjectID: id}, true); err != nil {
				return err
			}
			continue
		}
		if c.NewVersion {
			if variables == nil {
				var err error
				variables, err = repo.PrepareReleaseVariables(ctx, id)
				if err != nil {
					return err
				}
			}
			b := c.After
			for i := range b.Steps {
				b.Steps[i].SortOrder = int64(i)
			}
			data, err := json.Marshal(b.Steps)
			if err != nil {
				return err
			}
			book, version, err := repo.SaveRunbookVersionTx(
				ctx,
				q,
				repository.RunbookSave{
					ProjectID: id, RunbookID: c.ID, Name: b.Name, Description: b.Description, StepsJSON: string(data),
					ArtifactReleaseID: b.ArtifactReleaseID, KeepArtifactPin: b.KeepArtifactPin,
				},
				variables,
				true,
			)
			if errors.Is(err, artifact.ErrInvalid) ||
				errors.Is(err, sql.ErrNoRows) ||
				isUniqueViolation(err) {
				return bookConflict("check the runbook name and artifact pin")
			}
			if err != nil {
				return err
			}
			c.ID = book.ID
			if err := q.SetRunbookVersionSource(ctx, db.SetRunbookVersionSourceParams{
				ID: version.ID, RepositoryUrl: p.Source.RepositoryURL, CommitSha: p.PendingSHA,
			}); err != nil {
				return err
			}
		}
		if err := q.ManageGitRunbook(ctx, db.ManageGitRunbookParams{
			ID: c.ID, ProjectID: id, Description: c.After.Description,
		}); err != nil {
			return err
		}
		if err := c.applySchedules(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

func (c bookUpdate) applySchedules(ctx context.Context, q *db.Queries) error {
	for _, s := range c.After.Schedules {
		target := c.Targets[s.Name]
		row, exists := c.schedules[s.Name]
		delete(c.schedules, s.Name)
		if !exists || row.Cron != s.Cron ||
			row.EnvironmentID != target.EnvironmentID ||
			row.VersionID != target.VersionID ||
			row.GitRemoved != 0 ||
			(row.GitEnabled != 0) != s.Enabled {
			parsed, err := handler.ParseAndValidateCron(s.Cron)
			if err != nil {
				return bookConflict("invalid schedule cron")
			}
			target.RunbookID = c.ID
			target.NextRunAt = parsed.Next(time.Now()).Unix()
			if !exists {
				row, err = q.CreateRunbookSchedule(ctx, target)
				if err != nil {
					return err
				}
			}
			row.Cron = s.Cron
			row.EnvironmentID = target.EnvironmentID
			row.NextRunAt = target.NextRunAt
			row.VersionID = target.VersionID
			row.GitEnabled = 0
			if s.Enabled {
				row.GitEnabled = 1
			}
			row.Enabled = row.GitEnabled
			if row.GitPaused != 0 {
				row.Enabled = 0
			}
		} else if c.Action != "adopt" {
			continue
		}
		row.GitName = s.Name
		row.GitRemoved = 0
		if err := repository.SaveGitSchedule(ctx, q, row); err != nil {
			return err
		}
	}
	return c.removeMissingSchedules(ctx, q)
}

func (c bookUpdate) removeMissingSchedules(
	ctx context.Context,
	q *db.Queries,
) error {
	for _, row := range c.schedules {
		if row.GitRemoved != 0 {
			continue
		}
		row.GitRemoved = 1
		row.GitEnabled = 0
		row.Enabled = 0
		if err := repository.SaveGitSchedule(ctx, q, row); err != nil {
			return err
		}
	}
	return nil
}
