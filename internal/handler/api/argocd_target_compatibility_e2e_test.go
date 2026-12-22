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
	// Mixing an unresolved cluster name with a server URL on the same controller is rejected.
	input.URL = "https://argocd.example"
	input.Destination.Server, input.Destination.Name = "", "registered"
	f.api(t, "PUT", f.base()+"/argocd/application", input, 409)
	input.Destination.Name = ""
	input.Destination.Server = "https://kubernetes.default.svc"
	input.URL = "https://bücher.example/argocd"
	input.Application = "dev"
	input.EnvironmentID, input.Revision = f.environment.ID, 1
	f.api(t, "PUT", f.base()+"/argocd/application", input, 200)
	// Same controller in-cluster destination conflicts across equivalent URL spellings.
	input.EnvironmentID, input.Revision = other.ID, 0
	input.Application = "tst"
	input.URL = "https://bücher.example//argocd"
	f.api(t, "PUT", f.base()+"/argocd/application", input, 409)
	input.URL = "https://xn--bcher-kva.example/argocd"
	f.api(t, "PUT", f.base()+"/argocd/application", input, 409)
	// Same Application name on the same controller conflicts even in a different namespace.
	input.Destination.Namespace = "tst"
	input.Application = "dev"
	input.URL = "https://bücher.example//argocd"
	f.api(t, "PUT", f.base()+"/argocd/application", input, 409)
	input.URL = "https://xn--bcher-kva.example/argocd"
	f.api(t, "PUT", f.base()+"/argocd/application", input, 409)
	// Same namespace on a distinct remote cluster on the same controller succeeds.
	input.Destination.Namespace = "shared"
	input.Destination.Server = "https://dmz.k8s.example:6443"
	input.Application = "tst"
	input.URL = "https://bücher.example/argocd"
	f.api(t, "PUT", f.base()+"/argocd/application", input, 200)
	// Same namespace on in-cluster of a separate ArgoCD controller succeeds.
	third, err := f.h.repo.Queries.CreateEnvironment(
		t.Context(),
		db.CreateEnvironmentParams{Name: "prod"},
	)
	if err != nil {
		t.Fatal(err)
	}
	input.EnvironmentID, input.Revision = third.ID, 0
	input.Application = "prod"
	input.URL = "https://other-argocd.example"
	input.Destination.Server = "https://kubernetes.default.svc"
	f.api(t, "PUT", f.base()+"/argocd/application", input, 200)
}

func TestArgoSameNamespaceDifferentClustersAPIWebE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	dmzEnv, err := f.h.repo.Queries.CreateEnvironment(
		t.Context(),
		db.CreateEnvironmentParams{Name: "dmz"},
	)
	if err != nil {
		t.Fatal(err)
	}
	dupEnv, err := f.h.repo.Queries.CreateEnvironment(
		t.Context(),
		db.CreateEnvironmentParams{Name: "dup"},
	)
	if err != nil {
		t.Fatal(err)
	}
	remoteEnv, err := f.h.repo.Queries.CreateEnvironment(
		t.Context(),
		db.CreateEnvironmentParams{Name: "remote"},
	)
	if err != nil {
		t.Fatal(err)
	}
	upstream := argocdtest.NewManaged(t)
	upstream.AddCluster("dmz", "https://dmz.k8s.example:6443")
	instanceID, credentialID := registerTestArgoInstance(
		t, f, upstream.Config, "Primary ArgoCD",
	)
	const sharedNamespace = "authentik"
	// Stage 1: in-cluster in namespace "authentik" via public API.
	apiPath := f.base() + "/argocd/application"
	var first repository.ArgoPackageSettings
	decodeLifecycleTest(
		t,
		f.api(t, "PUT", apiPath, repository.ArgoPackageInput{
			EnvironmentID: f.environment.ID,
			ManifestPath:  "manifests",
			NewTarget: &repository.ArgoNewTargetInput{
				InstanceID:   instanceID,
				CredentialID: credentialID,
				Application: argocd.Identity{
					Project:   upstream.Config.Project,
					Namespace: upstream.Config.AppNamespace,
					Name:      "authentik-core",
					Destination: argocd.Destination{
						Name:      argocdtest.ClusterName,
						Namespace: sharedNamespace,
					},
				},
			},
		}, 200),
		&first,
	)
	if first.Connection.Application.Destination.Namespace != sharedNamespace ||
		first.Connection.Application.Destination.Server != "https://kubernetes.default.svc" {
		t.Fatalf("unexpected first target destination: %+v", first.Connection)
	}
	// Stage 2: distinct remote cluster "dmz" in the same namespace via web form.
	webPath := fmt.Sprintf("/projects/%d/argocd/application", f.project.ID)
	f.web(t, "POST", webPath, url.Values{
		"target_mode":           {"new"},
		"environment_id":        {fmt.Sprint(dmzEnv.ID)},
		"revision":              {"0"},
		"instance_id":           {instanceID},
		"credential_id":         {credentialID},
		"app_project":           {upstream.Config.Project},
		"app_name":              {"authentik-dmz"},
		"destination_name":      {"dmz"},
		"destination_namespace": {sharedNamespace},
		"manifest_path":         {"manifests"},
	}, 303)
	// Same ArgoCD instance + in-cluster + same namespace must still return 409.
	f.api(t, "PUT", apiPath, repository.ArgoPackageInput{
		EnvironmentID: dupEnv.ID,
		ManifestPath:  "manifests",
		NewTarget: &repository.ArgoNewTargetInput{
			InstanceID:   instanceID,
			CredentialID: credentialID,
			Application: argocd.Identity{
				Project:   upstream.Config.Project,
				Namespace: upstream.Config.AppNamespace,
				Name:      "authentik-dup",
				Destination: argocd.Destination{
					Name:      argocdtest.ClusterName,
					Namespace: sharedNamespace,
				},
			},
		},
	}, 409)
	// Separate ArgoCD instance targeting its own in-cluster in the same namespace succeeds.
	remoteUpstream := argocdtest.NewManaged(t)
	remoteInstanceID, remoteCredID := registerTestArgoInstance(
		t, f, remoteUpstream.Config, "Remote ArgoCD",
	)
	f.api(t, "PUT", apiPath, repository.ArgoPackageInput{
		EnvironmentID: remoteEnv.ID,
		ManifestPath:  "manifests",
		NewTarget: &repository.ArgoNewTargetInput{
			InstanceID:   remoteInstanceID,
			CredentialID: remoteCredID,
			Application: argocd.Identity{
				Project:   remoteUpstream.Config.Project,
				Namespace: remoteUpstream.Config.AppNamespace,
				Name:      "authentik-remote",
				Destination: argocd.Destination{
					Name:      argocdtest.ClusterName,
					Namespace: sharedNamespace,
				},
			},
		},
	}, 200)
	var dashboard repository.ArgoDashboard
	decodeLifecycleTest(
		t,
		f.api(t, "GET", f.base()+"/argocd", nil, 200),
		&dashboard,
	)
	if len(dashboard.Targets) != 3 {
		t.Fatalf(
			"targets = %d, want 3: %+v",
			len(dashboard.Targets),
			dashboard.Targets,
		)
	}
	wantServers := map[int64]string{
		f.environment.ID: "https://kubernetes.default.svc",
		dmzEnv.ID:        "https://dmz.k8s.example:6443",
		remoteEnv.ID:     "https://kubernetes.default.svc",
	}
	for _, target := range dashboard.Targets {
		if target.Application.Destination.Namespace != sharedNamespace ||
			target.Application.Destination.Server != wantServers[target.EnvironmentID] {
			t.Fatalf("unexpected target destination: %+v", target)
		}
	}
}

func TestArgoActiveNamedBundleRecordedServerConflictAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	configureArgoInstancePackage(t, f)
	upstream := argocdtest.NewManaged(t)
	const remoteServer = "https://dmz.k8s.example:6443"
	upstream.AddCluster("dmz", remoteServer)
	upstream.RemoveAppProject()
	input := repository.ArgoPackageInput{
		Config:        upstream.Config,
		EnvironmentID: f.environment.ID,
		ManifestPath:  "manifests",
		Destination: argocd.Destination{
			Name:      "dmz",
			Namespace: "authentik",
		},
	}
	var dmzSaved repository.ArgoPackageSettings
	decodeLifecycleTest(
		t,
		f.api(t, "PUT", f.base()+"/argocd/application", input, 200),
		&dmzSaved,
	)
	release := verificationRelease(t, f, "1.0.0")
	plan := prepareArgoPromotion(t, f, release.ID, f.environment.ID)
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	approveArgoPackageBootstrap(t, f, upstream, deployment)
	settleArgoPackage(t, f, deployment, "succeeded")

	other, err := f.h.repo.Queries.CreateEnvironment(t.Context(),
		db.CreateEnvironmentParams{Name: "other"})
	if err != nil {
		t.Fatal(err)
	}
	// A different controller targeting the same resolved remote server conflicts.
	peer := repository.ArgoPackageInput{
		Config: argocd.Config{
			URL:          "https://other-argocd.example",
			Project:      "applications",
			AppNamespace: "argocd",
			Application:  "authentik-other",
			Token:        "fixture-token",
		},
		EnvironmentID: other.ID,
		ManifestPath:  "manifests",
		Destination: argocd.Destination{
			Server:    remoteServer + "/",
			Namespace: "authentik",
		},
	}
	f.api(t, "PUT", f.base()+"/argocd/application", peer, 409)
	// An unresolved named candidate on a different controller also conflicts.
	peer.Destination = argocd.Destination{
		Name:      "dmz-alias",
		Namespace: "authentik",
	}
	f.api(t, "PUT", f.base()+"/argocd/application", peer, 409)
	// A different controller targeting a distinct remote server succeeds.
	peer.Destination = argocd.Destination{
		Server:    "https://distinct.k8s.example:6443",
		Namespace: "authentik",
	}
	f.api(t, "PUT", f.base()+"/argocd/application", peer, 200)
	// Re-saving the original activated named stage with only ManifestPath changed succeeds.
	input.Revision = dmzSaved.Connection.Revision
	input.ManifestPath = "updated/manifests"
	decodeLifecycleTest(
		t,
		f.api(t, "PUT", f.base()+"/argocd/application", input, 200),
		&dmzSaved,
	)
	// Changing its unresolved cluster name away from the active bundle is still rejected.
	input.Revision = dmzSaved.Connection.Revision
	input.Destination.Name = "renamed-dmz"
	f.api(t, "PUT", f.base()+"/argocd/application", input, 409)
}

func TestArgoNamedStagesRemainEditableAfterActivationAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	configureArgoInstancePackage(t, f)
	upstream := argocdtest.NewManaged(t)
	const remoteServer = "https://dmz.k8s.example:6443"
	upstream.AddCluster("dmz", remoteServer)
	upstream.RemoveAppProject()

	coreEnv, err := f.h.repo.Queries.CreateEnvironment(t.Context(),
		db.CreateEnvironmentParams{Name: "core"})
	if err != nil {
		t.Fatal(err)
	}
	mixedEnv, err := f.h.repo.Queries.CreateEnvironment(t.Context(),
		db.CreateEnvironmentParams{Name: "mixed"})
	if err != nil {
		t.Fatal(err)
	}

	dmzInput := repository.ArgoPackageInput{
		Config:        upstream.Config,
		EnvironmentID: f.environment.ID,
		ManifestPath:  "manifests",
		Destination: argocd.Destination{
			Name:      "dmz",
			Namespace: "authentik",
		},
	}
	f.api(t, "PUT", f.base()+"/argocd/application", dmzInput, 200)

	coreConfig := upstream.Config
	coreConfig.Application = "application-core"
	coreInput := repository.ArgoPackageInput{
		Config:        coreConfig,
		EnvironmentID: coreEnv.ID,
		ManifestPath:  "manifests",
		Destination: argocd.Destination{
			Name:      argocdtest.ClusterName,
			Namespace: "authentik",
		},
	}
	var coreSaved repository.ArgoPackageSettings
	decodeLifecycleTest(
		t,
		f.api(t, "PUT", f.base()+"/argocd/application", coreInput, 200),
		&coreSaved,
	)

	// Activate dmz so its frozen active bundle records the resolved remote URL.
	release := verificationRelease(t, f, "1.0.0")
	plan := prepareArgoPromotion(t, f, release.ID, f.environment.ID)
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	approveArgoPackageBootstrap(t, f, upstream, deployment)
	settleArgoPackage(t, f, deployment, "succeeded")

	// Re-saving the distinct named stage on the same controller must still succeed.
	coreInput.Revision = coreSaved.Connection.Revision
	coreInput.ManifestPath = "updated/manifests"
	f.api(t, "PUT", f.base()+"/argocd/application", coreInput, 200)

	// Genuine name/URL mixing on the same controller must remain rejected.
	mixedConfig := upstream.Config
	mixedConfig.Application = "application-mixed"
	f.api(t, "PUT", f.base()+"/argocd/application", repository.ArgoPackageInput{
		Config:        mixedConfig,
		EnvironmentID: mixedEnv.ID,
		ManifestPath:  "manifests",
		Destination: argocd.Destination{
			Server:    "https://kubernetes.default.svc",
			Namespace: "authentik",
		},
	}, 409)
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
