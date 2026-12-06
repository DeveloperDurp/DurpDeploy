//go:build e2e

package api_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

func TestArgoPackagePermissionPrerequisitesAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	upstream.RemoveAppProject()
	settings := setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "1.0.0")
	for _, permission := range []argocd.Permission{
		{Resource: "applications", Action: "create", Object: "applications/application"},
		{Resource: "projects", Action: "create", Object: "applications"},
		{Resource: "repositories", Action: "get", Object: "applications/" + settings.SourceURL},
		{Resource: "repositories", Action: "create", Object: "applications/" + settings.SourceURL},
	} {
		upstream.DenyPermission(permission)
		input := map[string]int64{
			"release_id":     release.ID,
			"environment_id": f.environment.ID,
		}
		result := f.api(
			t,
			"POST",
			f.base()+"/argocd/application-plan",
			input,
			422,
		)
		var body struct {
			Permission argocd.Permission `json:"permission"`
		}
		decodeLifecycleTest(t, result, &body)
		if body.Permission != permission {
			t.Fatalf(
				"permission: got %+v, want %+v",
				body.Permission,
				permission,
			)
		}
		upstream.AllowPermission(permission)
	}
	upstream.SetMode("repository-list-unavailable")
	input := map[string]int64{
		"release_id":     release.ID,
		"environment_id": f.environment.ID,
	}
	if result := f.api(t, "POST", f.base()+"/argocd/application-plan", input, 422); !strings.Contains(
		string(result),
		argocd.ErrPermissionUnverified.Error(),
	) {
		t.Fatal(
			"missing repository collection did not block uncertain discovery",
		)
	}
	repositories, applications := upstream.ManagedWrites()
	if upstream.AppProjectWrites() != 0 || repositories != 0 ||
		applications != 0 ||
		upstream.Posts() != 0 {
		t.Fatal("denied plans wrote to ArgoCD")
	}
}

func TestArgoPackageHelmIndexPrerequisiteAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	settings := setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "1.0.0")
	spec := map[string]any{
		"destinations": []argocd.Destination{
			settings.Connection.Application.Destination,
		},
		"sourceRepos": []string{},
	}
	external := map[string]any{
		"metadata": map[string]string{
			"name":      upstream.Config.Project,
			"namespace": "argocd",
		},
		"spec": spec,
	}
	upstream.SetAppProject(external)
	input := map[string]int64{
		"release_id":     release.ID,
		"environment_id": f.environment.ID,
	}
	plan := prepareArgoPackage(t, f, release.ID)
	if !slices.ContainsFunc(plan.Warnings, func(warning string) bool {
		return strings.Contains(
			warning,
			"verify the AppProject's source policy after",
		)
	}) {
		t.Fatalf(
			"review omitted the deferred source policy check: %v",
			plan.Warnings,
		)
	}
	upstream.SetMode("helm-index-unreachable")
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(plan), 201),
		&deployment,
	)
	settleArgoPackage(t, f, deployment, "failed")
	if repositories, applications := upstream.ManagedWrites(); repositories != 1 ||
		applications != 0 ||
		upstream.Posts() != 0 {
		t.Fatal(
			"an unreadable Helm index did not block the first Application write",
		)
	}
	// The registered project-scoped source is now part of the effective policy.
	if result := f.api(t, "POST", f.base()+"/argocd/application-plan", input, 422); !strings.Contains(
		string(result),
		argocd.ErrHelmIndex.Error(),
	) {
		t.Fatal(
			"review did not report the existing Helm repository index failure",
		)
	}
}

func TestArgoPackageUnreadableExternalProjectAPIWebE2E(t *testing.T) {
	f, upstream := setupUnreadableExternalArgoProject(t)
	release := verificationRelease(t, f, "1.0.0")
	plan := prepareArgoPackage(t, f, release.ID)
	if plan.AppProjectToCreate != "" || plan.AppProjectToUpdate != "" ||
		plan.CreateNamespace ||
		!slices.ContainsFunc(plan.Warnings, func(warning string) bool {
			return strings.Contains(warning, argoExternalProjectWarning)
		}) {
		t.Fatalf("invalid plan for unreadable external project: %+v", plan)
	}
	review := fmt.Sprintf(
		"/projects/%d/deploy?operation=argocd&release_id=%d&environment_id=%d&plan_id=%s",
		f.project.ID,
		release.ID,
		f.environment.ID,
		plan.ID,
	)
	if page := f.web(t, "GET", review, nil, 200); !strings.Contains(
		page, argoExternalProjectWarning,
	) || !strings.Contains(page, plan.Fingerprint) {
		t.Fatal("web review omitted the plan or AppProject warning")
	}
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(plan), 201),
		&deployment,
	)
	settleArgoPackage(t, f, deployment, "succeeded")
	if repositories, applications := upstream.ManagedWrites(); repositories != 1 ||
		applications != 1 ||
		upstream.Posts() != 1 ||
		upstream.AppProjectWrites() != 0 {
		t.Fatal(
			"deployment did not register and sync once without AppProject writes",
		)
	}
}

const argoExternalProjectWarning = "DurpDeploy could not read AppProject"

func setupUnreadableExternalArgoProject(
	t *testing.T,
) (*artifactE2E, *argocdtest.Fixture) {
	t.Helper()
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	upstream.SetAppProject(externalArgoAppProject(upstream, nil))
	upstream.DenyPermission(argocd.Permission{
		Resource: "projects", Action: "get", Object: upstream.Config.Project,
	})
	target := projectArgoTestTarget(t, f, upstream)
	configureArgoInstancePackage(t, f)
	f.api(t, "PUT", f.base()+"/argocd/application", argoProjectTargetRequest{
		argoTestSelection: argoTestSelection{EnvironmentID: f.environment.ID},
		ManifestPath:      "manifests", NewTarget: &target,
	}, 200)
	return f, upstream
}

func externalArgoAppProject(
	upstream *argocdtest.Fixture,
	sources []string,
) map[string]any {
	return map[string]any{
		"metadata": map[string]string{
			"name": upstream.Config.Project, "namespace": "argocd",
		},
		"spec": map[string]any{
			"destinations": []argocd.Destination{{
				Server: "https://kubernetes.default.svc", Namespace: "application-dev",
			}},
			"sourceRepos": sources,
		},
	}
}

func TestArgoPackageExternalProjectSourceDenyAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "1.0.0")
	denied := externalArgoAppProject(
		upstream,
		[]string{"*", "!https://durpdeploy.example/**"},
	)
	upstream.SetAppProject(denied)
	const message = "The ArgoCD AppProject denies this environment's private chart source."
	input := map[string]int64{"release_id": release.ID}
	if result := f.api(t, "POST", f.base()+"/argocd/application-plan", input, 422); !strings.Contains(
		string(result),
		message,
	) {
		t.Fatal("review did not report the explicit source denial")
	}
	upstream.SetAppProject(externalArgoAppProject(upstream, []string{}))
	plan := prepareArgoPackage(t, f, release.ID)
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(plan), 201),
		&deployment,
	)
	pollArgoUntilRepositoryWrite(t, f, upstream, deployment)
	upstream.SetAppProject(denied)
	settleArgoPackage(t, f, deployment, "failed")
	if repositories, applications := upstream.ManagedWrites(); repositories != 1 ||
		applications != 0 ||
		upstream.Posts() != 0 ||
		upstream.AppProjectWrites() != 0 {
		t.Fatal("the new source denial did not stop Application writes")
	}
	path := fmt.Sprintf("/api/v1/deployments/%d/logs", deployment.ID)
	if logs := f.api(t, "GET", path, nil, 200); !strings.Contains(
		string(logs),
		message,
	) {
		t.Fatal("deployment log omitted the changed source denial")
	}
}

func pollArgoUntilRepositoryWrite(
	t *testing.T,
	f *artifactE2E,
	upstream *argocdtest.Fixture,
	deployment db.Deployment,
) {
	t.Helper()
	waitArgoState(t, f, deployment.ID, "submitting")
	for attempts := 0; attempts < 10; attempts++ {
		pollArgoNow(t, f, deployment, f.h.runner)
		if repositories, _ := upstream.ManagedWrites(); repositories == 1 {
			return
		}
	}
	t.Fatal("deployment did not register its repository")
}

func TestArgoPackageFrozenNamespacePolicyRequiresReadAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	settings := setupArgoPackage(t, f, upstream)
	project := externalArgoAppProject(upstream, []string{settings.SourceURL})
	project["metadata"] = map[string]any{
		"name": upstream.Config.Project, "namespace": "argocd",
		"annotations": map[string]string{
			"durpdeploy.io/create-workload-namespace": "true",
		},
	}
	project["spec"].(map[string]any)["clusterResourceWhitelist"] = []map[string]string{
		{
			"kind": "Namespace", "name": "application-dev",
		},
	}
	upstream.SetAppProject(project)
	plan := prepareArgoPackage(t, f, verificationRelease(t, f, "1.0.0").ID)
	if !plan.CreateNamespace || plan.AppProjectToCreate != "" ||
		plan.AppProjectToUpdate != "" {
		t.Fatalf("expected a frozen single-target Namespace policy: %+v", plan)
	}
	var deployment db.Deployment
	decodeLifecycleTest(t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(plan), 201),
		&deployment,
	)
	pollArgoUntilRepositoryWrite(t, f, upstream, deployment)
	upstream.DenyPermission(argocd.Permission{
		Resource: "projects", Action: "get", Object: upstream.Config.Project,
	})
	settleArgoPackage(t, f, deployment, "failed")
	if _, applications := upstream.ManagedWrites(); applications != 0 ||
		upstream.Posts() != 0 {
		t.Fatal(
			"deployment wrote an Application after losing the frozen policy",
		)
	}
}

func TestArgoPackageActiveOwnedProjectRequiresReadAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	upstream.RemoveAppProject()
	upstream.SetClusterNamespaces("application-dev")
	settings := setupArgoPackage(t, f, upstream)
	plan := prepareArgoPackage(t, f, verificationRelease(t, f, "1.0.0").ID)
	var deployment db.Deployment
	decodeLifecycleTest(t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(plan), 201),
		&deployment,
	)
	approveArgoPackageBootstrap(t, f, upstream, deployment)
	settleArgoPackage(t, f, deployment, "succeeded")
	decodeLifecycleTest(
		t,
		f.api(t, "GET", f.base()+"/argocd/application", nil, 200),
		&settings,
	)
	updatedTrust := upstream.Config
	updatedTrust.CA += upstream.Config.CA
	f.api(t, "PUT", f.base()+"/argocd/application", repository.ArgoPackageInput{
		Config: updatedTrust, Revision: settings.Connection.Revision,
		EnvironmentID: f.environment.ID, ManifestPath: settings.ManifestPath,
		Destination: settings.Connection.Application.Destination,
	}, 200)
	permission := argocd.Permission{
		Resource: "projects",
		Action:   "get",
		Object:   upstream.Config.Project,
	}
	upstream.DenyPermission(permission)
	release := verificationRelease(t, f, "1.0.1")
	var body struct {
		Permission argocd.Permission `json:"permission"`
	}
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/application-plan",
		map[string]int64{"release_id": release.ID}, 422), &body)
	if body.Permission != permission {
		t.Fatalf("permission: got %+v, want %+v", body.Permission, permission)
	}
}

func TestArgoPackageNewOwnedProjectRequiresEffectiveReadAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	upstream.RemoveAppProject()
	upstream.SetClusterNamespaces("application-dev")
	setupArgoPackage(t, f, upstream)
	plan := prepareArgoPackage(t, f, verificationRelease(t, f, "1.0.0").ID)
	if plan.CreateNamespace ||
		plan.AppProjectToCreate != upstream.Config.Project {
		t.Fatalf(
			"expected the approved AppProject to use a pre-created namespace: %+v",
			plan,
		)
	}
	var deployment db.Deployment
	decodeLifecycleTest(t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(plan), 201),
		&deployment,
	)
	approveArgoPackageBootstrap(t, f, upstream, deployment)
	pollArgoUntilRepositoryWrite(t, f, upstream, deployment)
	// The direct project read and can-i remain available after registration.
	upstream.SetMode("project-details-forbidden")
	settleArgoPackage(t, f, deployment, "failed")
	if _, applications := upstream.ManagedWrites(); applications != 0 ||
		upstream.Posts() != 0 {
		t.Fatal(
			"deployment wrote an Application without reading the effective AppProject",
		)
	}
}

func TestArgoPackagePreSyncAuthDenialReleasesQueueAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "1.0.0")
	plan := prepareArgoPackage(t, f, release.ID)
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(plan), 201),
		&deployment,
	)
	waitArgoState(t, f, deployment.ID, "submitting")
	phase := ""
	for attempts := 0; attempts < 10 && phase != "configured"; attempts++ {
		pollArgoNow(t, f, deployment, f.h.runner)
		op, err := f.h.repo.Queries.GetArgoPackageOperation(
			t.Context(),
			deployment.ID,
		)
		if err != nil {
			t.Fatal(err)
		}
		phase = op.Phase
	}
	if phase != "configured" {
		t.Fatalf("reached phase %q, want configured", phase)
	}
	upstream.SetMode("application-get-forbidden")
	settleArgoPackage(t, f, deployment, "failed")
	if upstream.Posts() != 0 {
		t.Fatal("DurpDeploy sent a sync after a pre-sync authorization denial")
	}
	path := fmt.Sprintf("/api/v1/deployments/%d/logs", deployment.ID)
	if logs := f.api(t, "GET", path, nil, 200); !strings.Contains(
		string(logs),
		"rejected the credential before synchronization",
	) {
		t.Fatal("deployment log omitted the pre-sync authorization denial")
	}
	upstream.SetMode("succeed")
	retry := prepareArgoPackage(t, f, release.ID)
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(retry), 201),
		&deployment,
	)
	settleArgoPackage(t, f, deployment, "succeeded")
	if repoWrites, _ := upstream.ManagedWrites(); repoWrites != 1 ||
		upstream.Posts() != 1 {
		t.Fatal(
			"the next deployment did not reuse the registered repository and sync once",
		)
	}
}
