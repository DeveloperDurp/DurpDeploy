package repository

import (
	"context"
	"crypto/subtle"
	"errors"
	"strings"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/db"
)

func (r *Repository) AuthorizeArgoSource(
	ctx context.Context,
	key, username, password string,
) (db.ArgocdPackageSource, error) {
	var empty db.ArgocdPackageSource
	if len(key) != 36 || len(password) != 64 || username != "dd-"+key {
		return empty, argocd.ErrDenied
	}
	source, err := r.Queries.GetArgoPackageSourceByKey(ctx, key)
	if err != nil {
		return empty, argocd.ErrDenied
	}
	digest := argocd.Digest([]byte(password))
	if subtle.ConstantTimeCompare(
		[]byte(digest),
		[]byte(source.CredentialHash),
	) != 1 {
		return empty, argocd.ErrDenied
	}
	return source, nil
}

func (r *Repository) ArgoSourcePassword(
	source db.ArgocdPackageSource,
) (string, error) {
	if r.secrets == nil {
		return "", argocd.ErrInvalid
	}
	plain, err := r.secrets.Decrypt(source.CredentialCiphertext)
	if err != nil {
		return "", err
	}
	prefix := source.SourceKey + "\n"
	if !strings.HasPrefix(plain, prefix) {
		return "", argocd.ErrChanged
	}
	password := strings.TrimPrefix(plain, prefix)
	if len(password) != 64 ||
		argocd.Digest([]byte(password)) != source.CredentialHash {
		return "", argocd.ErrChanged
	}
	return password, nil
}

func (r *Repository) ArgoSourceChart(
	ctx context.Context,
	source db.ArgocdPackageSource,
	name, version string,
) ([]byte, error) {
	bundle, err := r.Queries.GetPublishedArgoPackageChart(
		ctx,
		db.GetPublishedArgoPackageChartParams{
			SourceKey:    source.SourceKey,
			ChartName:    name,
			ChartVersion: version,
		},
	)
	if err != nil {
		return nil, err
	}
	return r.argoBundleChart(bundle)
}

func (r *Repository) argoBundleChart(
	bundle db.ArgocdPackageBundle,
) ([]byte, error) {
	if r.secrets == nil ||
		len(bundle.ChartCiphertext) > 8*argocd.MaxManifestBytes {
		return nil, argocd.ErrInvalid
	}
	plain, err := r.secrets.Decrypt(bundle.ChartCiphertext)
	if err != nil {
		return nil, err
	}
	prefix := bundle.SourceKey + "/" + bundle.ID + "/" + bundle.ChartSha256 + "\n"
	if !strings.HasPrefix(plain, prefix) {
		return nil, argocd.ErrChanged
	}
	data := []byte(strings.TrimPrefix(plain, prefix))
	if len(data) > 2*argocd.MaxManifestBytes ||
		argocd.Digest(data) != bundle.ChartSha256 {
		return nil, argocd.ErrChanged
	}
	return data, nil
}

var ErrArgoSourceCapacity = errors.New(
	"ArgoCD source reached its 1000 retained package-version limit",
)

func (r *Repository) PublishArgoPackage(
	ctx context.Context,
	deploymentID int64,
	bundle db.ArgocdPackageBundle,
) error {
	return r.withArgoPackageLock(
		ctx,
		deploymentID,
		func(ctx context.Context, q *db.Queries, deployment db.Deployment, request db.ArgocdSyncRequest, op db.ArgocdPackageOperation) error {
			if op.BundleID != bundle.ID || op.Phase != "repository_ready" ||
				deployment.Status != "running" || request.State == "finished" ||
				request.CancelRequested != 0 {
				return argocd.ErrChanged
			}
			stored, err := q.GetArgoPackageBundle(ctx, bundle.ID)
			if err != nil {
				return err
			}
			if stored.ProjectID != bundle.ProjectID {
				return argocd.ErrChanged
			}
			source, err := q.GetArgoPackageSourceByKey(ctx, stored.SourceKey)
			if err != nil {
				return err
			}
			if source.ProjectID != stored.ProjectID ||
				source.EnvironmentID != stored.EnvironmentID {
				return argocd.ErrChanged
			}
			if stored.Published != 0 {
				return nil
			}
			versions, err := q.ListPublishedArgoPackageBundles(
				ctx,
				stored.SourceKey,
			)
			if err != nil {
				return err
			}
			if err := argoPackageVersionAllowed(versions, stored); err != nil {
				return err
			}
			_, err = q.PublishArgoPackageBundle(ctx, bundle.ID)
			return err
		},
	)
}

func argoPackageVersionAllowed(
	versions []db.ListPublishedArgoPackageBundlesRow,
	bundle db.ArgocdPackageBundle,
) error {
	found := false
	for _, version := range versions {
		if version.ChartName == bundle.ChartName &&
			version.ChartVersion == bundle.ChartVersion {
			if version.ChartSha256 != bundle.ChartSha256 {
				return argocd.ErrChanged
			}
			found = true
		}
	}
	if !found && len(versions) >= 1000 {
		return ErrArgoSourceCapacity
	}
	return nil
}
