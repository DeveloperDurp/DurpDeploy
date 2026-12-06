package repository

import (
	"context"
	"errors"
	"slices"
	"time"

	"durpdeploy/internal/argocd"
)

// swagger:model ArgoDeploymentView
type ArgoDeploymentDetails struct {
	EnvironmentID   int64                    `json:"environment_id"`
	EnvironmentName string                   `json:"environment_name"`
	Application     string                   `json:"application"`
	ReconciledAt    time.Time                `json:"reconciled_at"`
	Deployment      argocd.DeploymentDetails `json:"deployment"`
}

// swagger:model ArgoComponentView
type ArgoComponentDetails struct {
	EnvironmentID   int64                   `json:"environment_id"`
	EnvironmentName string                  `json:"environment_name"`
	Application     string                  `json:"application"`
	ReconciledAt    time.Time               `json:"reconciled_at"`
	Component       argocd.ComponentDetails `json:"component"`
}

// swagger:model ArgoComponentManifest
type ArgoComponentManifest struct {
	EnvironmentID   int64                    `json:"environment_id"`
	EnvironmentName string                   `json:"environment_name"`
	Application     string                   `json:"application"`
	ReconciledAt    time.Time                `json:"reconciled_at"`
	Resource        argocd.Resource          `json:"resource"`
	Comparison      argocd.ComponentManifest `json:"comparison"`
}

var errArgoComparisonUpdated = errors.New(
	"ArgoCD reconciled during the comparison",
)

func (r *Repository) ReadArgoDeployment(
	ctx context.Context, projectID, environmentID int64, name string,
) (ArgoDeploymentDetails, error) {
	data, err := r.ReadArgoComponent(ctx, projectID, environmentID,
		argocd.ComponentKey{Group: "apps", Kind: "Deployment", Name: name},
	)
	result := ArgoDeploymentDetails{
		EnvironmentID: data.EnvironmentID, EnvironmentName: data.EnvironmentName,
		Application: data.Application, ReconciledAt: data.ReconciledAt,
		Deployment: argocd.DeploymentDetails{Resource: data.Component.Resource},
	}
	if errors.Is(err, argocd.ErrComponentMissing) {
		err = argocd.ErrDeploymentMissing
	}
	if err == nil {
		result.Deployment = *data.Component.Deployment
	}
	return result, err
}

func (r *Repository) ReadArgoComponent(
	ctx context.Context,
	projectID, environmentID int64,
	key argocd.ComponentKey,
) (ArgoComponentDetails, error) {
	var details argocd.ComponentDetails
	source, err := r.readArgoResource(
		ctx,
		projectID,
		environmentID,
		key,
		false,
		func(ctx context.Context, client *argocd.Client, app argocd.Application, _ argocd.Resource) error {
			var err error
			details, err = client.ReadComponent(ctx, app, key)
			return err
		},
	)
	if err == nil {
		details.Resource = source.resource
		if details.Deployment != nil {
			details.Deployment.Resource = source.resource
		}
	} else {
		details = argocd.ComponentDetails{Resource: source.resource}
	}
	return ArgoComponentDetails{
		EnvironmentID: source.environmentID, EnvironmentName: source.environmentName,
		ReconciledAt: source.reconciledAt, Application: source.application,
		Component: details,
	}, err
}

func (r *Repository) ReadArgoComponentManifest(
	ctx context.Context,
	projectID, environmentID int64,
	key argocd.ComponentKey,
) (ArgoComponentManifest, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var comparison argocd.ComponentManifest
	read := func(ctx context.Context, client *argocd.Client, _ argocd.Application, resource argocd.Resource) error {
		var err error
		comparison, err = client.ReadComponentManifestComparison(ctx, resource)
		return err
	}
	source, err := r.readArgoResource(
		ctx, projectID, environmentID, key, true, read,
	)
	if errors.Is(err, errArgoComparisonUpdated) {
		source, err = r.readArgoResource(
			ctx, projectID, source.environmentID, key, true, read,
		)
		if errors.Is(err, errArgoComparisonUpdated) {
			err = argocd.ErrComparisonPending
		}
	}
	result := ArgoComponentManifest{
		EnvironmentID: source.environmentID, EnvironmentName: source.environmentName,
		ReconciledAt: source.reconciledAt,
		Application:  source.application, Resource: source.resource,
	}
	if err == nil {
		result.Comparison = comparison
	}
	return result, err
}

type argoResourceSource struct {
	environmentID   int64
	environmentName string
	application     string
	reconciledAt    time.Time
	resource        argocd.Resource
}

func (r *Repository) readArgoResource(
	ctx context.Context,
	projectID, environmentID int64,
	key argocd.ComponentKey,
	requireComparison bool,
	read func(context.Context, *argocd.Client, argocd.Application, argocd.Resource) error,
) (argoResourceSource, error) {
	result := argoResourceSource{environmentID: environmentID}
	resolved, row, err := r.resolveArgoConnection(ctx, projectID, environmentID)
	if err != nil {
		return result, err
	}
	result.environmentID = row.EnvironmentID
	environment, err := r.Queries.GetEnvironment(ctx, row.EnvironmentID)
	if err != nil {
		return result, err
	}
	result.environmentName = environment.Name
	client, err := argocd.NewClient(resolved.Config)
	if err != nil {
		return result, err
	}
	defer client.Close()

	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	settings, err := r.argoReadSettings(ctx, row)
	if err != nil {
		return result, argoWorkloadReadError(err)
	}
	// Reserve time for the final binding check if an upstream read is slow.
	readCtx, cancelRead := context.WithTimeout(ctx, 10*time.Second)
	defer cancelRead()
	application, err := r.readBoundArgoApplication(
		readCtx,
		client,
		row,
		settings,
		resolved.Grant,
		false,
	)
	if err != nil {
		return result, argoWorkloadReadError(err)
	}
	before, ok := application.ComponentResource(key)
	if !ok {
		return result, argocd.ErrComponentMissing
	}
	if requireComparison && (!application.HasCurrentComparison() ||
		before.Sync == "Unknown") {
		return result, argocd.ErrComparisonPending
	}
	readErr := read(readCtx, client, application, before)
	if readErr != nil && !errors.Is(readErr, argocd.ErrComponentMissing) &&
		!errors.Is(readErr, argocd.ErrDeploymentMissing) {
		return result, argoWorkloadReadError(readErr)
	}
	// Discard live data if the Application changed while querying its resources.
	after, err := r.readBoundArgoApplication(
		ctx, client, row, settings, resolved.Grant, false,
	)
	if err != nil {
		return result, argoWorkloadReadError(err)
	}
	if err := r.checkArgoReadTarget(ctx, row, settings, resolved.Grant.ID); err != nil {
		return result, argoWorkloadReadError(err)
	}
	if after.Identity != application.Identity ||
		after.Fingerprint != application.Fingerprint {
		return result, argocd.ErrChanged
	}
	resource, ok := after.ComponentResource(key)
	if !ok {
		return result, argocd.ErrComponentMissing
	}
	if resource.Version != before.Version {
		return result, argocd.ErrChanged
	}
	if requireComparison {
		if !after.HasCurrentComparison() || resource.Sync == "Unknown" {
			return result, argocd.ErrComparisonPending
		}
		if after.Sync != application.Sync || resource.Sync != before.Sync ||
			!after.ReconciledAt.Equal(application.ReconciledAt) ||
			!slices.Equal(after.Revisions, application.Revisions) {
			return result, errArgoComparisonUpdated
		}
	}
	if argoObservationStale(after.ReconciledAt) {
		resource.Sync, resource.Health = "Unknown", "Unknown"
	}
	result.resource = resource
	result.reconciledAt = after.ReconciledAt
	result.application = application.Name
	return result, readErr
}

func argoWorkloadReadError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return argocd.ErrUnavailable
	}
	return err
}
