package main

import (
	"context"
	"database/sql"

	"durpdeploy/internal/db"
)

func rotateArgoInstanceCredentials(
	ctx context.Context,
	q *db.Queries,
	rotation secretKeyRotation,
) error {
	keys, err := q.ListArgoInstanceCredentialRotationKeys(ctx)
	if err != nil {
		return err
	}
	for _, id := range keys {
		stored, err := q.GetArgoInstanceCredential(ctx, id)
		if err != nil {
			return err
		}
		value, err := rotateServerCiphertext(stored.TokenCiphertext, rotation)
		if err != nil {
			return err
		}
		count, err := q.UpdateArgoInstanceCredentialToken(
			ctx, db.UpdateArgoInstanceCredentialTokenParams{
				ID: id, InstanceID: stored.InstanceID, TokenCiphertext: value,
			},
		)
		if err != nil {
			return err
		}
		if count != 1 {
			return sql.ErrNoRows
		}
	}
	return nil
}

func rotateArgoConnections(
	ctx context.Context,
	q *db.Queries,
	rotation secretKeyRotation,
) error {
	keys, err := q.ListArgoConnectionRotationKeys(ctx)
	if err != nil {
		return err
	}
	for _, key := range keys {
		stored, err := q.GetArgoConnectionForEnvironment(
			ctx,
			db.GetArgoConnectionForEnvironmentParams(key),
		)
		if err != nil {
			return err
		}
		value, err := rotateServerCiphertext(stored.ConfigCiphertext, rotation)
		if err != nil {
			return err
		}
		if err := q.UpdateArgoConnectionRotationValue(ctx, db.UpdateArgoConnectionRotationValueParams{
			ProjectID: key.ProjectID, EnvironmentID: key.EnvironmentID, ConfigCiphertext: value,
		}); err != nil {
			return err
		}
	}
	return nil
}

func rotateArgoSyncCredentials(
	ctx context.Context,
	q *db.Queries,
	rotation secretKeyRotation,
) error {
	keys, err := q.ListArgoSyncRotationKeys(ctx)
	if err != nil {
		return err
	}
	for _, id := range keys {
		stored, err := q.GetArgoSyncRotationValue(ctx, id)
		if err != nil {
			return err
		}
		value, err := rotateServerCiphertext(stored, rotation)
		if err != nil {
			return err
		}
		if err := q.UpdateArgoSyncRotationValue(ctx, db.UpdateArgoSyncRotationValueParams{
			DeploymentID: id, ConfigCiphertext: value,
		}); err != nil {
			return err
		}
	}
	return nil
}

func rotateArgoPackageSources(
	ctx context.Context,
	q *db.Queries,
	rotation secretKeyRotation,
) error {
	keys, err := q.ListArgoPackageSourceRotationKeys(ctx)
	if err != nil {
		return err
	}
	for _, key := range keys {
		stored, err := q.GetArgoPackageSourceByKey(ctx, key)
		if err != nil {
			return err
		}
		value, err := rotateServerCiphertext(
			stored.CredentialCiphertext,
			rotation,
		)
		if err != nil {
			return err
		}
		if err := q.UpdateArgoPackageSourceCiphertext(ctx, db.UpdateArgoPackageSourceCiphertextParams{SourceKey: key, CredentialCiphertext: value}); err != nil {
			return err
		}
	}
	return nil
}

func rotateArgoPackageBundles(
	ctx context.Context,
	q *db.Queries,
	rotation secretKeyRotation,
) error {
	keys, err := q.ListArgoPackageBundleRotationKeys(ctx)
	if err != nil {
		return err
	}
	for _, id := range keys {
		stored, err := q.GetArgoPackageBundle(ctx, id)
		if err != nil {
			return err
		}
		value, err := rotateServerCiphertext(stored.ChartCiphertext, rotation)
		if err != nil {
			return err
		}
		if err := q.UpdateArgoPackageBundleCiphertext(ctx, db.UpdateArgoPackageBundleCiphertextParams{ID: id, ChartCiphertext: value}); err != nil {
			return err
		}
	}
	return nil
}
