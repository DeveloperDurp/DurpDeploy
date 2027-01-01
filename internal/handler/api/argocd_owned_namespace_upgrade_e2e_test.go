//go:build e2e

package api_test

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/db"
)

func TestArgoPackageOwnedPrecreatedNamespacePolicySurvivesUpgradeAPIE2E(
	t *testing.T,
) {
	fixture := newArgoOwnedProjectFixtureWithExistingNamespaces(t, true)
	f, upstream := fixture.f, fixture.argo
	// The unrestricted registration now permits cluster-scoped resources.
	upstream.SetClusterNamespaces()
	projectUpdate := argocd.Permission{
		Resource: "projects", Action: "update", Object: upstream.Config.Project,
	}
	upstream.DenyPermission(projectUpdate)
	release := verificationRelease(t, f, "1.0.1")
	plan := prepareArgoPromotion(
		t, f, release.ID, fixture.first.Connection.EnvironmentID,
	)
	if plan.AppProjectToUpdate != "" || plan.CreateNamespace {
		t.Fatal(
			"an unchanged target must keep its pre-created namespace policy",
		)
	}
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(plan), 201),
		&deployment,
	)
	if deployment.Status == "pending_approval" {
		t.Fatal("an unchanged policy must not require AppProject approval")
	}
	settleArgoPackage(t, f, deployment, "succeeded")
	if upstream.AppProjectWrites() != 1 ||
		!bytes.Equal(upstream.AppProject(), fixture.before) {
		t.Fatal("the next release changed the existing AppProject policy")
	}

	upstream.AllowPermission(projectUpdate)
	promotion := prepareArgoPromotion(
		t, f, release.ID, fixture.second.Connection.EnvironmentID,
	)
	if promotion.AppProjectToUpdate != upstream.Config.Project ||
		promotion.CreateNamespace || slices.ContainsFunc(
		promotion.Warnings,
		func(warning string) bool { return strings.Contains(warning, "clusters, update") },
	) {
		t.Fatal(
			"promotion must add only the source and destination on the existing cluster",
		)
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/argocd/sync",
			argoPackageInput(promotion),
			201,
		),
		&deployment,
	)
	if deployment.Status != "pending_approval" ||
		upstream.AppProjectWrites() != 1 {
		t.Fatal("the scope extension must wait for AppProject approval")
	}
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/approve", deployment.ID),
		nil,
		200,
	)
	settleArgoPackage(t, f, deployment, "succeeded")
	fixture.requireScopeOnlyPolicy(t)
	if upstream.AppProjectWrites() != 2 || upstream.Posts() != 3 {
		t.Fatal("the approved extension must update the policy and deploy once")
	}
}

func TestArgoPackageOwnedMixedNamespacePolicySurvivesUpgradeAPIE2E(
	t *testing.T,
) {
	fixture := newArgoOwnedProjectFixtureWithExistingNamespaces(t, true)
	f, upstream := fixture.f, fixture.argo
	first := fixture.first.Connection.Application.Destination
	second := fixture.second.Connection.Application.Destination
	var project map[string]any
	decodeLifecycleTest(t, fixture.before, &project)
	metadata := project["metadata"].(map[string]any)
	metadata["annotations"].(map[string]any)["durpdeploy.io/create-workload-namespace"] = "shared"
	spec := project["spec"].(map[string]any)
	spec["destinations"] = []argocd.Destination{first, second}
	spec["sourceRepos"] = []string{
		fixture.first.SourceURL,
		fixture.second.SourceURL,
	}
	spec["clusterResourceWhitelist"] = []map[string]string{
		{"group": "*", "kind": "*"},
		{"group": "", "kind": "Namespace", "name": first.Namespace},
	}
	delete(spec, "clusterResourceBlacklist")
	upstream.SetAppProject(project)
	before := upstream.AppProject()

	upstream.SetClusterNamespaces()
	upstream.DenyPermission(argocd.Permission{
		Resource: "projects", Action: "update", Object: upstream.Config.Project,
	})
	plan := prepareArgoPromotion(
		t, f, fixture.release.ID, fixture.second.Connection.EnvironmentID,
	)
	if plan.AppProjectToUpdate != "" || plan.CreateNamespace {
		t.Fatal(
			"the known destination must keep its pre-created namespace policy",
		)
	}
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	settleArgoPackage(t, f, deployment, "succeeded")
	if upstream.AppProjectWrites() != 1 || upstream.Posts() != 2 ||
		!bytes.Equal(upstream.AppProject(), before) {
		t.Fatal("promotion must synchronize without changing AppProject policy")
	}
}

func TestArgoPackageLegacyClusterGrantsAPIE2E(t *testing.T) {
	fixture := newArgoOwnedProjectFixtureWithExistingNamespaces(t, true)
	f, upstream := fixture.f, fixture.argo
	var project map[string]any
	decodeLifecycleTest(t, fixture.before, &project)
	spec := project["spec"].(map[string]any)
	delete(spec, "clusterResourceWhitelist")
	spec["clusterResourceBlacklist"] = []argocd.NamespaceResource{
		{Group: "*", Kind: "*"},
	}
	spec["namespaceResourceWhitelist"] = []argocd.NamespaceResource{
		{Kind: "Service"},
	}
	upstream.SetAppProject(project)
	before := upstream.AppProject()
	permission := argocd.Permission{
		Resource: "clusters",
		Action:   "update",
		Object:   "https://kubernetes.default.svc",
	}
	upstream.DenyPermission(permission)
	review := prepareArgoPromotion(
		t,
		f,
		fixture.release.ID,
		fixture.first.Connection.EnvironmentID,
	)
	if !slices.ContainsFunc(review.Warnings, func(w string) bool {
		return strings.Contains(w, "clusters, update")
	}) {
		t.Fatal("expected warning for unverified cluster update permission")
	}
	upstream.AllowPermission(permission)
	plan := prepareArgoPromotion(
		t,
		f,
		fixture.release.ID,
		fixture.first.Connection.EnvironmentID,
	)
	if plan.CreateNamespace ||
		plan.AppProjectToUpdate != upstream.Config.Project ||
		!slices.Contains(
			plan.AppProjectResourceKinds,
			"All namespaced and cluster-scoped resources (*/*)",
		) {
		t.Fatalf("missing wildcard review: %+v", plan)
	}
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(plan), 201),
		&deployment,
	)
	if deployment.Status != "pending_approval" ||
		!bytes.Equal(upstream.AppProject(), before) {
		t.Fatal("changed legacy policy before approval")
	}
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/approve", deployment.ID),
		nil,
		200,
	)
	settleArgoPackage(t, f, deployment, "succeeded")
	var after struct {
		Spec struct {
			ClusterResourceWhitelist, ClusterResourceBlacklist, NamespaceResourceWhitelist []argocd.NamespaceResource
		}
	}
	decodeLifecycleTest(t, upstream.AppProject(), &after)
	all := argocd.NamespaceResource{Group: "*", Kind: "*"}
	if len(after.Spec.ClusterResourceBlacklist) != 0 ||
		!slices.Contains(after.Spec.ClusterResourceWhitelist, all) ||
		!slices.Contains(after.Spec.NamespaceResourceWhitelist, all) {
		t.Fatalf("missing reviewed grants: %+v", after.Spec)
	}
}
