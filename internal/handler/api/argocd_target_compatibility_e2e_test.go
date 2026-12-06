//go:build e2e

package api_test

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"testing"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

func TestArgoMigratedPackageSettingsRemainEditableOfflineAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	path := f.base() + "/argocd/application"
	input := repository.ArgoPackageInput{
		Config: argocd.Config{
			URL:          "https://offline-argocd.invalid",
			Token:        "legacy-test-credential",
			Project:      "applications",
			AppNamespace: "argocd",
			Application:  "offline-application",
		},
		EnvironmentID: f.environment.ID,
		ManifestPath:  "manifests",
		Destination: argocd.Destination{
			Server:    "https://kubernetes.default.svc",
			Namespace: "application-dev",
		},
	}
	var first repository.ArgoPackageSettings
	decodeLifecycleTest(t, f.api(t, "PUT", path, input, 200), &first)
	if err := f.h.repo.MigrateArgoInstances(t.Context()); err != nil {
		t.Fatal(err)
	}
	var migrated repository.ArgoPackageSettings
	decodeLifecycleTest(t, f.api(t, "GET", path, nil, 200), &migrated)
	if migrated.Connection.GrantID == "" {
		t.Fatal("migration did not bind a catalog grant")
	}
	input.Revision = migrated.Connection.Revision
	input.Config.Token = ""
	input.ManifestPath = "updated/manifests"
	var saved repository.ArgoPackageSettings
	decodeLifecycleTest(t, f.api(t, "PUT", path, input, 200), &saved)
	if saved.Connection.GrantID != migrated.Connection.GrantID ||
		saved.Connection.Revision != first.Connection.Revision+1 ||
		saved.ManifestPath != input.ManifestPath {
		t.Fatal(
			"offline edit did not retain its migrated binding and save the manifest path",
		)
	}
	input.Config = argocd.Config{}
	input.Destination = argocd.Destination{}
	input.GrantID = saved.Connection.GrantID
	input.Revision = saved.Connection.Revision
	input.ManifestPath = "new-folder"
	decodeLifecycleTest(t, f.api(t, "PUT", path, input, 200), &saved)
	if saved.Connection.GrantID != migrated.Connection.GrantID ||
		saved.ManifestPath != input.ManifestPath {
		t.Fatal("an offline edit by grant did not retain its migrated binding")
	}
}

func TestArgoLegacyChartSourceIsolationAPIWebE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	setupArgoPackage(t, f, argocdtest.NewManaged(t))
	release := verificationRelease(t, f, "1.0.0")
	target := f.environment.ID
	first := prepareArgoPromotion(t, f, release.ID, target)
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(first), 201),
		&deployment,
	)
	settleArgoPackage(t, f, deployment, "succeeded")
	legacy := prepareArgoPromotion(t, f, release.ID, target)
	q := f.h.repo.Queries
	source, err := q.GetArgoPackageSource(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	simulateReboundArgoTarget(t, f, first.ID, source.SourceKey)
	f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(legacy), 409)
	assertHistoricalArgoSourceReadOnly(t, f, deployment.ID, first.ID, legacy.ID)
	page := f.web(
		t,
		"POST",
		fmt.Sprintf("/projects/%d/argocd/application-plan", f.project.ID),
		url.Values{
			"release_id":     {fmt.Sprint(release.ID)},
			"environment_id": {fmt.Sprint(target)},
		},
		200,
	)
	if !strings.Contains(page, "data-argocd-package-review") {
		t.Fatal("a preserved legacy Application could not prepare a new review")
	}
	assertLegacyArgoSourceIsolation(t, f, source, target)
}

func assertHistoricalArgoSourceReadOnly(
	t *testing.T, f *artifactE2E, deploymentID int64, bundleIDs ...string,
) {
	t.Helper()
	for _, id := range bundleIDs {
		bundle, err := f.h.repo.Queries.GetArgoPackageBundle(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.h.repo.PublishArgoPackage(t.Context(), deploymentID, bundle); !errors.Is(
			err,
			argocd.ErrChanged,
		) {
			t.Fatal("the runner could register a historical chart source", err)
		}
	}
}

func simulateReboundArgoTarget(
	t *testing.T,
	f *artifactE2E,
	bundleID, sourceKey string,
) {
	t.Helper()
	ctx := t.Context()
	prior, err := f.h.repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "former-stage"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.DB.ExecContext(ctx,
		"UPDATE argocd_package_bundles SET environment_id = ? WHERE id = ?",
		prior.ID, bundleID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.DB.ExecContext(ctx,
		"UPDATE argocd_package_sources SET environment_id = 0 WHERE source_key = ?", sourceKey); err != nil {
		t.Fatal(err)
	}
}

func assertLegacyArgoSourceIsolation(
	t *testing.T,
	f *artifactE2E,
	legacy db.ArgocdPackageSource,
	environmentID int64,
) {
	t.Helper()
	source, err := f.h.repo.Queries.GetArgoPackageSourceForEnvironment(
		t.Context(),
		db.GetArgoPackageSourceForEnvironmentParams{
			ProjectID:     f.project.ID,
			EnvironmentID: environmentID,
		},
	)
	if err != nil || source.SourceKey == legacy.SourceKey {
		t.Fatal("the stage did not allocate a fresh chart source", err)
	}
	password, err := f.h.repo.ArgoSourcePassword(legacy)
	if err != nil {
		t.Fatal(err)
	}
	argoSourceRequest(t, f, legacy, "/index.yaml", password, 200)
	argoSourceRequest(t, f, source, "/index.yaml", password, 401)
}

func TestArgoEquivalentStageDestinationsRejectedAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	other, err := f.h.repo.Queries.CreateEnvironment(
		t.Context(),
		db.CreateEnvironmentParams{Name: "tst"},
	)
	if err != nil {
		t.Fatal(err)
	}
	input := repository.ArgoPackageInput{
		Config: argocd.Config{
			URL: "https://argocd.example", Project: "applications",
			Application: "dev", AppNamespace: "argocd", Token: "fixture-token",
		},
		EnvironmentID: f.environment.ID,
		Destination: argocd.Destination{
			Server: "https://k8s.example", Namespace: "shared",
		},
	}
	f.api(t, "PUT", f.base()+"/argocd/application", input, 200)
	input.EnvironmentID = other.ID
	input.Application = "tst"
	input.URL = "https://ARGOCD.example:443"
	input.Destination.Server = "https://K8S.example:443/"
	f.api(t, "PUT", f.base()+"/argocd/application", input, 409)
	input.URL = "https://other-argocd.example"
	f.api(t, "PUT", f.base()+"/argocd/application", input, 409)
	input.Destination.Server, input.Destination.Name = "", "registered"
	f.api(t, "PUT", f.base()+"/argocd/application", input, 409)
	input.Destination.Name = ""
	input.Destination.Server = "https://kubernetes.default.svc"
	input.URL = "https://bücher.example/argocd"
	input.Application = "dev"
	input.EnvironmentID, input.Revision = f.environment.ID, 1
	f.api(t, "PUT", f.base()+"/argocd/application", input, 200)
	input.URL = "https://other-argocd.example"
	input.Application = "tst"
	input.EnvironmentID, input.Revision = other.ID, 0
	f.api(t, "PUT", f.base()+"/argocd/application", input, 409)
	input.Destination.Namespace = "tst"
	input.Application = "dev"
	input.URL = "https://bücher.example//argocd"
	f.api(t, "PUT", f.base()+"/argocd/application", input, 409)
	input.URL = "https://xn--bcher-kva.example/argocd"
	f.api(t, "PUT", f.base()+"/argocd/application", input, 409)
	input.Application = "tst"
	f.api(t, "PUT", f.base()+"/argocd/application", input, 200)
}

func TestArgoActiveDestinationReservedUntilDeploymentAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	settings := setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "1.0.0")
	plan := prepareArgoPromotion(t, f, release.ID, f.environment.ID)
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	settleArgoPackage(t, f, deployment, "succeeded")

	input := repository.ArgoPackageInput{
		Config: upstream.Config, ManifestPath: settings.ManifestPath,
		Revision: settings.Connection.Revision, EnvironmentID: f.environment.ID,
		Destination: plan.Destination,
	}
	input.Destination.Namespace = "application-next"
	controller, err := url.Parse(input.URL)
	if err != nil {
		t.Fatal(err)
	}
	controller.Host = net.JoinHostPort(
		controller.Hostname(),
		"0"+controller.Port(),
	)
	input.URL = controller.String()
	var updated repository.ArgoPackageSettings
	decodeLifecycleTest(t, f.api(t, "PUT", f.base()+"/argocd/application",
		input, 200), &updated)
	if updated.Connection.URL != input.URL ||
		updated.Connection.URL == upstream.Config.URL {
		t.Fatal(
			"the test must save the equivalent controller under a distinct URL",
		)
	}
	edited := prepareArgoPromotion(t, f, release.ID, f.environment.ID)
	if edited.PreviousDestination == nil ||
		*edited.PreviousDestination != plan.Destination {
		t.Fatal("editing the URL spelling lost the confirmed destination")
	}
	input.Project = "replacement-project"
	input.Revision = updated.Connection.Revision
	decodeLifecycleTest(t, f.api(t, "PUT", f.base()+"/argocd/application",
		input, 200), &updated)
	other, err := f.h.repo.Queries.CreateEnvironment(t.Context(),
		db.CreateEnvironmentParams{Name: "tst"})
	if err != nil {
		t.Fatal(err)
	}
	peer := input
	peer.EnvironmentID, peer.Revision = other.ID, 0
	peer.Application = "another-app"
	peer.Destination = plan.Destination
	f.api(t, "PUT", f.base()+"/argocd/application", peer, 409)
	input.Project, input.Revision = upstream.Config.Project, updated.Connection.Revision
	f.api(t, "PUT", f.base()+"/argocd/application", input, 200)
	restored := prepareArgoPromotion(t, f, release.ID, f.environment.ID)
	if restored.PreviousDestination == nil ||
		*restored.PreviousDestination != plan.Destination {
		t.Fatal(
			"editing the AppProject lost access to the confirmed Application",
		)
	}
}

func TestArgoExistingSourceReleaseRetryInMixedTargetsWebE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	setupArgoPackage(t, f, argocdtest.NewManaged(t))
	dashboard := fmt.Sprintf("/projects/%d/argocd", f.project.ID)
	singleTarget := fmt.Sprintf(
		"%s?environment_id=%d",
		dashboard,
		f.environment.ID,
	)
	page := f.web(t, "GET", singleTarget, nil, 200)
	if !strings.Contains(page, fmt.Sprintf(`hx-get="%s"`, singleTarget)) {
		t.Fatal(
			"the explicitly selected dashboard dropped its target on refresh",
		)
	}
	other, err := f.h.repo.Queries.CreateEnvironment(
		t.Context(),
		db.CreateEnvironmentParams{Name: "tst"},
	)
	if err != nil {
		t.Fatal(err)
	}
	upstream := argocdtest.New(t)
	upstream.Edit(func(application map[string]any) {
		spec := application["spec"].(map[string]any)
		spec["destination"].(map[string]any)["namespace"] = "application-tst"
	})
	input := struct {
		argocd.Config
		EnvironmentID int64 `json:"environment_id"`
	}{upstream.Config, other.ID}
	f.api(t, "PUT", f.base()+"/argocd/connection", input, 200)
	destination := fmt.Sprintf("%s?environment_id=%d", dashboard, other.ID)
	syncPath := fmt.Sprintf("%s/sync?environment_id=%d", dashboard, other.ID)
	page = f.web(t, "GET", syncPath, nil, 200)
	if !strings.Contains(
		page,
		fmt.Sprintf(`href="%s">Back to Application`, destination),
	) {
		t.Fatal(
			"the first-release form lost its link to the selected Application",
		)
	}
	path := fmt.Sprintf("/projects/%d/releases", f.project.ID)
	form := url.Values{
		"return_to": {
			repository.ArgoSyncOperation,
		}, "environment_id": {fmt.Sprint(other.ID)},
	}
	page = f.web(t, "POST", path, form, 422)
	if !strings.Contains(page, "Create release label") ||
		!strings.Contains(
			page,
			fmt.Sprintf(`name="environment_id" value="%d"`, other.ID),
		) {
		t.Fatal("retry lost its existing-source target")
	}
	form.Set("version", "1.0.0")
	redirect := argoOnboardingRedirect(t, f, path, form)
	if !strings.Contains(redirect, "environment_id="+fmt.Sprint(other.ID)) {
		t.Fatal("successful release creation lost its target")
	}
	page = f.web(t, "GET", redirect, nil, 200)
	if !strings.Contains(page, fmt.Sprintf(`href="%s">Cancel`, destination)) {
		t.Fatal("the sync form lost its link to the selected Application")
	}
}
