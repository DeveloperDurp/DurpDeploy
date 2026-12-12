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
		if source.EncryptedCredential == "" {
			continue
		}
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
		if err := q.UpdateProjectGitSourceCiphertext(
			ctx, db.UpdateProjectGitSourceCiphertextParams{
				ProjectID: row.ProjectID, SourceJson: string(data),
			},
		); err != nil {
			return err
		}
	}
	return nil
}
