package main

import (
	"context"
	"encoding/json"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

func rotateGitSourceCredentials(
	ctx context.Context, q *db.Queries, rotation secretKeyRotation,
) error {
	rows, err := q.ListProjectGitSources(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		var source repository.StoredGitStepSource
		if err := json.Unmarshal([]byte(row.SourceJson), &source); err != nil {
			return err
		}
		changed := false
		sourceJSON := row.SourceJson
		if source.EncryptedCredential != "" {
			ciphertext, err := rotateServerCiphertext(
				source.EncryptedCredential, rotation,
			)
			if err != nil {
				return err
			}
			source.EncryptedCredential = ciphertext
			data, err := json.Marshal(source)
			if err != nil {
				return err
			}
			sourceJSON = string(data)
			changed = true
		}
		pendingSnapshot := row.PendingArgocdSnapshot
		if pendingSnapshot != "" {
			ciphertext, err := rotateServerCiphertext(
				pendingSnapshot, rotation,
			)
			if err != nil {
				return err
			}
			pendingSnapshot = ciphertext
			changed = true
		}
		appliedSnapshot := row.AppliedArgocdSnapshot
		if appliedSnapshot != "" {
			ciphertext, err := rotateServerCiphertext(
				appliedSnapshot, rotation,
			)
			if err != nil {
				return err
			}
			appliedSnapshot = ciphertext
			changed = true
		}
		if !changed {
			continue
		}
		if err := q.UpdateProjectGitSourceCiphertext(
			ctx, db.UpdateProjectGitSourceCiphertextParams{
				SourceJson:            sourceJSON,
				PendingArgocdSnapshot: pendingSnapshot,
				AppliedArgocdSnapshot: appliedSnapshot,
				ProjectID:             row.ProjectID,
			},
		); err != nil {
			return err
		}
	}
	keys, err := q.ListReleaseArgoGitSnapshotRotationKeys(ctx)
	if err != nil {
		return err
	}
	for _, releaseID := range keys {
		row, err := q.GetReleaseArgoGitSnapshot(ctx, releaseID)
		if err != nil {
			return err
		}
		ciphertext, err := rotateServerCiphertext(
			row.ArchiveCiphertext, rotation,
		)
		if err != nil {
			return err
		}
		if err := q.UpdateReleaseArgoGitSnapshotCiphertext(
			ctx, db.UpdateReleaseArgoGitSnapshotCiphertextParams{
				ArchiveCiphertext: ciphertext,
				ReleaseID:         releaseID,
			},
		); err != nil {
			return err
		}
	}
	return nil
}
