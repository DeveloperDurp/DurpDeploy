//go:build e2e

package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
)

func TestArgoPackageNamedNamespaceOnScopedClusterAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	argo := argocdtest.NewManaged(t)
	argo.SetMode("namespace-scoped-cluster-resources")
	argo.RemoveAppProject()
	argo.RemoveWorkloadNamespace()
	settings := setupArgoPackage(t, f, argo)
	release := verificationRelease(t, f, "1.0.0")
	plan := prepareArgoPackage(t, f, release.ID)
	if !plan.CreateNamespace || plan.AppProjectToCreate != argo.Config.Project {
		t.Fatal("expected a reviewed Namespace rule for the scoped cluster")
	}
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	approveArgoPackageBootstrap(t, f, argo, deployment)
	settleArgoPackage(t, f, deployment, "succeeded")
	checkArgoAppProjectScope(t, argo, settings.SourceURL, plan)
	if !argo.WorkloadNamespaceExists() || argo.Posts() != 1 {
		t.Fatal("the approved synchronization did not create the namespace")
	}
}

func TestArgoPackageOwnedAppProjectUpdateWithExistingNamespacesAPIE2E(
	t *testing.T,
) {
	fixture := newArgoOwnedProjectFixtureWithExistingNamespaces(t, true)
	f := fixture.f
	stage := fixture.second.Connection.EnvironmentID
	plan := prepareArgoPromotion(t, f, fixture.release.ID, stage)
	if plan.AppProjectToUpdate != fixture.argo.Config.Project ||
		plan.AppProjectToCreate != "" || plan.CreateNamespace {
		t.Fatal("expected a scope-only update of the shared AppProject")
	}
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	if deployment.Status != "pending_approval" ||
		fixture.argo.AppProjectWrites() != 1 ||
		!bytes.Equal(fixture.argo.AppProject(), fixture.before) {
		t.Fatal("AppProject policy changed before approval")
	}

	started, resume := fixture.argo.PauseNextAppProjectUpdate(t)
	go f.h.runner.ServeQueue(t.Context())
	path := fmt.Sprintf("/api/v1/deployments/%d", deployment.ID)
	f.api(t, "POST", path+"/approve", nil, 200)
	select {
	case <-started:
	case <-time.After(12 * time.Second):
		t.Fatal("AppProject update was not dispatched")
	}
	f.api(t, "POST", path+"/cancel", nil, 200)
	resume()
	settleArgoPackage(t, f, deployment, "cancelled")
	fixture.requireScopeOnlyPolicy(t)
	if repos, apps := fixture.argo.ManagedWrites(); repos != 1 || apps != 1 ||
		fixture.argo.Posts() != 1 {
		t.Fatal(
			"cancellation must stop setup after confirming the policy write",
		)
	}

	retryPlan := prepareArgoPromotion(t, f, fixture.release.ID, stage)
	if retryPlan.AppProjectToUpdate != "" || retryPlan.CreateNamespace {
		t.Fatal("retry must use the approved policy already on the AppProject")
	}
	var retry db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(retryPlan), 201), &retry)
	if retry.Status == "pending_approval" {
		path := fmt.Sprintf("/api/v1/deployments/%d/approve", retry.ID)
		f.api(t, "POST", path, nil, 200)
	}
	settleArgoPackage(t, f, retry, "succeeded")
	if fixture.argo.AppProjectWrites() != 2 || fixture.argo.Posts() != 2 {
		t.Fatal(
			"retry must synchronize once using the shared, unchanged policy",
		)
	}
	dev := prepareArgoPromotion(
		t, f, fixture.release.ID, fixture.first.Connection.EnvironmentID,
	)
	if dev.AppProjectToUpdate != "" || dev.CreateNamespace {
		t.Fatal("the existing environment must also be able to use the policy")
	}
}

func (fixture argoOwnedProjectFixture) requireScopeOnlyPolicy(t *testing.T) {
	t.Helper()
	var before, after struct {
		Metadata struct{ UID string }
		Spec     struct {
			Destinations             []argocd.Destination
			SourceRepos              []string
			ClusterResourceWhitelist json.RawMessage
			ClusterResourceBlacklist json.RawMessage
		}
	}
	decodeLifecycleTest(t, fixture.before, &before)
	decodeLifecycleTest(t, fixture.argo.AppProject(), &after)
	first := fixture.first.Connection.Application.Destination
	second := fixture.second.Connection.Application.Destination
	if after.Metadata.UID != before.Metadata.UID ||
		!slices.Equal(
			after.Spec.Destinations,
			[]argocd.Destination{first, second},
		) ||
		!slices.Equal(after.Spec.SourceRepos,
			[]string{fixture.first.SourceURL, fixture.second.SourceURL}) ||
		!bytes.Equal(
			after.Spec.ClusterResourceWhitelist,
			before.Spec.ClusterResourceWhitelist,
		) ||
		!bytes.Equal(
			after.Spec.ClusterResourceBlacklist,
			before.Spec.ClusterResourceBlacklist,
		) {
		t.Fatalf("expected an exact shared scope extension: %+v", after.Spec)
	}
}

func TestArgoPackageOwnedAppProjectUpdateRequiresExpectedApplicationAPIE2E(
	t *testing.T,
) {
	fixture := newArgoOwnedProjectFixture(t)
	deployment := fixture.submit(t)
	const name = "application-tst"
	fixture.argo.SetManagedApplication(name, map[string]any{
		"metadata": map[string]string{
			"name": name, "namespace": "argocd", "uid": "different-uid",
		},
		"spec": map[string]any{
			"project": fixture.argo.Config.Project,
			"source": map[string]string{
				"repoURL": "https://example.com/git",
			},
			"destination": fixture.second.Connection.Application.Destination,
		},
	})
	path := fmt.Sprintf("/api/v1/deployments/%d/approve", deployment.ID)
	fixture.f.api(t, "POST", path, nil, 200)
	settleArgoPackage(t, fixture.f, deployment, "failed")
	fixture.requireNoExtensionWrites(t)
}
