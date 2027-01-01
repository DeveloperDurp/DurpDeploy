//go:build e2e

package api_test

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

type argoOwnedProjectFixture struct {
	f       *artifactE2E
	argo    *argocdtest.Fixture
	first   repository.ArgoPackageSettings
	second  repository.ArgoPackageSettings
	before  []byte
	release db.Release
}

func newArgoOwnedProjectFixture(t *testing.T) argoOwnedProjectFixture {
	t.Helper()
	return newArgoOwnedProjectFixtureWithExistingNamespaces(t, false)
}

func newArgoOwnedProjectFixtureWithExistingNamespaces(
	t *testing.T, existingNamespaces bool,
) argoOwnedProjectFixture {
	t.Helper()
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	argo := argocdtest.NewManaged(t)
	argo.RemoveAppProject()
	if existingNamespaces {
		argo.SetClusterNamespaces("application-dev", "application-tst")
	}
	first := setupArgoPackage(t, f, argo)
	release := verificationRelease(t, f, "1.0.0")
	initial := prepareArgoPackage(t, f, release.ID)
	if initial.CreateNamespace == existingNamespaces {
		t.Fatal(
			"bootstrap Namespace creation must match the cluster registration",
		)
	}
	var deployment db.Deployment
	decodeLifecycleTest(
		t, f.api(t, "POST", f.base()+"/argocd/sync",
			argoPackageInput(initial), 201), &deployment,
	)
	approveArgoPackageBootstrap(t, f, argo, deployment)
	settleArgoPackage(t, f, deployment, "succeeded")

	var stage db.Environment
	decodeLifecycleTest(
		t, f.api(t, "POST", "/api/v1/environments",
			map[string]string{"name": "tst"}, 201), &stage,
	)
	config := argo.Config
	config.Application = "application-tst"
	var second repository.ArgoPackageSettings
	decodeLifecycleTest(t, f.api(t, "PUT", f.base()+"/argocd/application",
		repository.ArgoPackageInput{
			Config:        config,
			EnvironmentID: stage.ID,
			ManifestPath:  "manifests",
			Destination: argocd.Destination{
				Server:    "https://kubernetes.default.svc",
				Namespace: "application-tst",
			},
		}, 200), &second)
	if !existingNamespaces {
		argo.RemoveWorkloadNamespace()
	}
	return argoOwnedProjectFixture{
		f: f, argo: argo, first: first, second: second,
		before: argo.AppProject(), release: release,
	}
}

func (fixture argoOwnedProjectFixture) requireNoExtensionWrites(t *testing.T) {
	t.Helper()
	repositories, applications := fixture.argo.ManagedWrites()
	if fixture.argo.AppProjectWrites() != 1 ||
		!bytes.Equal(fixture.argo.AppProject(), fixture.before) ||
		repositories != 1 || applications != 1 ||
		fixture.argo.Posts() != 1 || fixture.argo.WorkloadNamespaceExists() {
		t.Fatal("AppProject, namespace, or deployment changed before approval")
	}
}

func (fixture argoOwnedProjectFixture) submit(t *testing.T) db.Deployment {
	t.Helper()
	plan := prepareArgoPromotion(t, fixture.f, fixture.release.ID,
		fixture.second.Connection.EnvironmentID)
	if plan.AppProjectToUpdate != fixture.argo.Config.Project ||
		plan.AppProjectToCreate != "" || !plan.CreateNamespace {
		t.Fatal(
			"prepared plan should update the AppProject and allow the namespace",
		)
	}
	fixture.requireNoExtensionWrites(t)
	var deployment db.Deployment
	decodeLifecycleTest(t, fixture.f.api(
		t, "POST", fixture.f.base()+"/argocd/sync",
		argoPackageInput(plan), 201,
	), &deployment)
	if deployment.Status != "pending_approval" {
		t.Fatalf(
			"AppProject policy update skipped approval: %s",
			deployment.Status,
		)
	}
	fixture.requireNoExtensionWrites(t)
	return deployment
}

func TestArgoPackageOwnedAppProjectUpdateAPIE2E(t *testing.T) {
	fixture := newArgoOwnedProjectFixture(t)
	deployment := fixture.submit(t)
	approvePath := fmt.Sprintf("/deployments/%d/approve", deployment.ID)

	f := fixture.f
	checkArgoProjectApprovalScope(t, f, approvePath)
	fixture.requireNoExtensionWrites(t)

	f.api(t, "POST", "/api/v1"+approvePath, nil, 200)
	settleArgoPackage(t, f, deployment, "succeeded")
	fixture.requireSharedPolicy(t)
}

func checkArgoProjectApprovalScope(
	t *testing.T,
	f *artifactE2E,
	approvePath string,
) {
	t.Helper()
	maintainer := seedAPIUser(
		t,
		f.h.repo,
		"project-update@argo.test",
		"maintainer",
	)
	if err := f.h.repo.Queries.AddProjectMember(
		t.Context(),
		db.AddProjectMemberParams{
			ProjectID: f.project.ID, UserID: maintainer.ID, Role: "maintainer",
		},
	); err != nil {
		t.Fatal(err)
	}
	limited := *f
	_, limited.token = seedAPIToken(t, f.h.repo, maintainer.ID)
	limited.session = memberRoleSession(t, f.h, maintainer.ID)
	limited.csrf = "member-role-csrf"
	limited.api(t, "POST", "/api/v1"+approvePath, nil, 403)
	limited.web(t, "POST", approvePath, nil, 403)
	admin := seedAPIUser(t, f.h.repo, "scoped-admin@argo.test", "admin")
	scopedToken, token := seedAPIToken(t, f.h.repo, admin.ID)
	if _, err := f.h.repo.ReplaceTokenScope(
		t.Context(), scopedToken,
		repository.TokenScope{
			Scope: "scoped", Role: "admin", ProjectIDs: []int64{f.project.ID},
		},
	); err != nil {
		t.Fatal(err)
	}
	limited.token = token
	limited.api(t, "POST", "/api/v1"+approvePath, nil, 403)
}

func (fixture argoOwnedProjectFixture) requireSharedPolicy(t *testing.T) {
	t.Helper()
	var policy struct {
		Metadata struct {
			UID         string
			Annotations map[string]string
		}
		Spec struct {
			Destinations             []argocd.Destination
			SourceRepos              []string
			ClusterResourceWhitelist []struct {
				Group, Kind, Name string
			}
		}
	}
	before := policy
	decodeLifecycleTest(t, fixture.before, &before)
	decodeLifecycleTest(t, fixture.argo.AppProject(), &policy)
	original := fixture.first.Connection.Application.Destination
	addition := fixture.second.Connection.Application.Destination
	if policy.Metadata.UID != before.Metadata.UID ||
		policy.Metadata.Annotations["durpdeploy.io/owner"] !=
			before.Metadata.Annotations["durpdeploy.io/owner"] ||
		policy.Metadata.Annotations["durpdeploy.io/configuration"] !=
			before.Metadata.Annotations["durpdeploy.io/configuration"] ||
		policy.Metadata.Annotations["durpdeploy.io/create-workload-namespace"] != "shared" ||
		!slices.Equal(
			policy.Spec.Destinations,
			[]argocd.Destination{original, addition},
		) ||
		!slices.Equal(policy.Spec.SourceRepos,
			[]string{fixture.first.SourceURL, fixture.second.SourceURL}) ||
		len(
			policy.Spec.ClusterResourceWhitelist,
		) != 3 || policy.Spec.ClusterResourceWhitelist[0].Kind != "*" {
		t.Fatalf(
			"expected an additive, exact AppProject update: %+v",
			policy.Spec,
		)
	}
	for _, namespace := range []string{original.Namespace, addition.Namespace} {
		resource := struct{ Group, Kind, Name string }{
			Kind: "Namespace",
			Name: namespace,
		}
		if !slices.Contains(policy.Spec.ClusterResourceWhitelist, resource) {
			t.Fatalf(
				"AppProject does not allow the exact namespace %q",
				namespace,
			)
		}
	}
	if fixture.argo.AppProjectWrites() != 2 ||
		fixture.argo.Posts() != 2 || !fixture.argo.WorkloadNamespaceExists() {
		t.Fatal(
			"approved deployment did not update the AppProject once and sync",
		)
	}
}

func TestArgoPackageOwnedAppProjectUpdateRejectsConflictAPIE2E(t *testing.T) {
	fixture := newArgoOwnedProjectFixture(t)
	deployment := fixture.submit(t)
	fixture.argo.SetMode("conflict-project-update")
	fixture.f.api(t, "POST", fmt.Sprintf("/api/v1/deployments/%d/approve",
		deployment.ID), nil, 200)
	settleArgoPackage(t, fixture.f, deployment, "failed")
	repositories, applications := fixture.argo.ManagedWrites()
	if fixture.argo.AppProjectWrites() != 2 ||
		!bytes.Equal(fixture.argo.AppProject(), fixture.before) ||
		repositories != 1 || applications != 1 || fixture.argo.Posts() != 1 {
		t.Fatal(
			"AppProject conflict allowed another write or retried the update",
		)
	}
}

func TestArgoPackageOwnedAppProjectUpdateRecoversReadBackAPIE2E(t *testing.T) {
	fixture := newArgoOwnedProjectFixture(t)
	deployment := fixture.submit(t)
	fixture.argo.SetMode("drop-project-update")
	fixture.f.api(t, "POST", fmt.Sprintf("/api/v1/deployments/%d/approve",
		deployment.ID), nil, 200)
	settleArgoPackage(t, fixture.f, deployment, "succeeded")
	fixture.requireSharedPolicy(t)
}

func TestArgoPackageOwnedAppProjectUpdateWaitsForEffectivePolicyAPIE2E(
	t *testing.T,
) {
	fixture := newArgoOwnedProjectFixture(t)
	deployment := fixture.submit(t)
	fixture.argo.SetMode("stale-project-update-details")
	fixture.f.api(t, "POST", fmt.Sprintf("/api/v1/deployments/%d/approve",
		deployment.ID), nil, 200)
	settleArgoPackage(t, fixture.f, deployment, "succeeded")
	fixture.requireSharedPolicy(t)
}

func TestArgoPackageOwnedAppProjectUpdateWaitsForWriteOnCancelAPIE2E(
	t *testing.T,
) {
	fixture := newArgoOwnedProjectFixture(t)
	deployment := fixture.submit(t)
	started, resume := fixture.argo.PauseNextAppProjectUpdate(t)
	go fixture.f.h.runner.ServeQueue(t.Context())
	path := fmt.Sprintf("/api/v1/deployments/%d", deployment.ID)
	fixture.f.api(t, "POST", path+"/approve", nil, 200)
	select {
	case <-started:
	case <-time.After(12 * time.Second):
		t.Fatal("AppProject update was not dispatched")
	}
	fixture.f.api(t, "POST", path+"/cancel", nil, 200)
	var running db.Deployment
	decodeLifecycleTest(t, fixture.f.api(t, "GET", path, nil, 200), &running)
	if running.Status != "running" {
		t.Fatalf(
			"cancellation released the queue during the write: %s",
			running.Status,
		)
	}
	resume()
	settleArgoPackage(t, fixture.f, deployment, "cancelled")
	repositories, applications := fixture.argo.ManagedWrites()
	if fixture.argo.AppProjectWrites() != 2 || repositories != 1 ||
		applications != 1 || fixture.argo.Posts() != 1 {
		t.Fatal(
			"cancel must settle the approved AppProject update before stopping setup",
		)
	}
}

func TestArgoPackageOwnedAppProjectUpdateRejectsStalePlanAPIE2E(t *testing.T) {
	fixture := newArgoOwnedProjectFixture(t)
	deployment := fixture.submit(t)
	var modified map[string]any
	decodeLifecycleTest(t, fixture.argo.AppProject(), &modified)
	modified["metadata"].(map[string]any)["resourceVersion"] = "changed"
	fixture.argo.SetAppProject(modified)
	fixture.before = fixture.argo.AppProject()
	fixture.f.api(t, "POST", fmt.Sprintf("/api/v1/deployments/%d/approve",
		deployment.ID), nil, 200)
	settleArgoPackage(t, fixture.f, deployment, "failed")
	fixture.requireNoExtensionWrites(t)
}

func TestArgoPackageOwnedAppProjectUpdateRejectsCopiedOwnershipAPIE2E(
	t *testing.T,
) {
	fixture := newArgoOwnedProjectFixture(t)
	var replacement map[string]any
	decodeLifecycleTest(t, fixture.before, &replacement)
	replacement["metadata"].(map[string]any)["uid"] = "replacement-project-uid"
	fixture.argo.SetAppProject(replacement)
	fixture.before = fixture.argo.AppProject()
	fixture.f.api(t, "POST", fixture.f.base()+"/argocd/application-plan",
		map[string]int64{
			"release_id":     fixture.release.ID,
			"environment_id": fixture.second.Connection.EnvironmentID,
		}, 422)
	fixture.requireNoExtensionWrites(t)
}

func TestArgoPackageOwnedAppProjectUpdateSerializesAdmissionsAPIE2E(
	t *testing.T,
) {
	fixture := newArgoOwnedProjectFixture(t)
	deployment := fixture.submit(t)
	plan := prepareArgoPromotion(t, fixture.f, fixture.release.ID,
		fixture.second.Connection.EnvironmentID)
	fixture.f.api(t, "POST", fixture.f.base()+"/argocd/sync",
		argoPackageInput(plan), 409)
	fixture.requireNoExtensionWrites(t)
	fixture.f.api(t, "POST", fmt.Sprintf("/api/v1/deployments/%d/cancel",
		deployment.ID), nil, 200)
	deployment = fixture.submit(t)
	fixture.f.api(t, "POST", fmt.Sprintf("/api/v1/deployments/%d/approve",
		deployment.ID), nil, 200)
	settleArgoPackage(t, fixture.f, deployment, "succeeded")
	fixture.requireSharedPolicy(t)
}

func TestArgoPackageOwnedAppProjectUpdateRejectsLegacyApprovalAPIE2E(
	t *testing.T,
) {
	fixture := newArgoOwnedProjectFixture(t)
	deployment := fixture.submit(t)
	q := fixture.f.h.repo.Queries
	// A pre-upgrade API can record a generic approval for this deployment.
	_, err := q.CreateApproval(t.Context(), db.CreateApprovalParams{
		DeploymentID: deployment.ID, ApprovedBy: "admin", RequiredApproverRole: "admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := q.ApproveDeploymentStatus(t.Context(), deployment.ID); err != nil ||
		n != 1 {
		t.Fatalf("record pre-upgrade approval status: %d, %v", n, err)
	}
	settleArgoPackage(t, fixture.f, deployment, "failed")
	fixture.requireNoExtensionWrites(t)
}

func TestArgoPackageOwnedAppProjectUpdateRejectsForeignProjectAPIE2E(
	t *testing.T,
) {
	fixture := newArgoOwnedProjectFixture(t)
	other := *fixture.f
	other.project = seedProject(t, other.h.repo)
	other.api(t, "PUT", other.base()+"/package-repository", map[string]string{
		"url_template": other.upstream + "/{version}.zip",
		"auth_type":    "bearer",
		"credential":   "artifact-secret",
	}, 200)
	cfg := fixture.argo.Config
	cfg.Application = "foreign"
	other.api(t, "PUT", other.base()+"/argocd/application",
		repository.ArgoPackageInput{
			Config:        cfg,
			EnvironmentID: other.environment.ID,
			ManifestPath:  "manifests",
			Destination: argocd.Destination{
				Server:    "https://kubernetes.default.svc",
				Namespace: "foreign",
			},
		}, 200)
	release := verificationRelease(t, &other, "1.0.0")
	body := other.api(t, "POST", other.base()+"/argocd/application-plan",
		map[string]int64{"release_id": release.ID}, 422)
	if !bytes.Contains(body, []byte(argoSharedProjectDestinationMessage)) {
		t.Fatal("another DurpDeploy project's AppProject was not rejected")
	}
	fixture.requireNoExtensionWrites(t)
}

func argoExtraKindsZIP(t *testing.T) string {
	t.Helper()
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	file, err := writer.Create("manifests/app.yaml")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Join([]string{
		"apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: nexus\nspec:\n  replicas: 1\n  selector:\n    matchLabels: {app: nexus}\n  template:\n    metadata:\n      labels: {app: nexus}\n    spec:\n      containers:\n        - name: nexus\n          image: example.invalid/nexus:1.0.0\n",
		"apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata:\n  name: nexus-data\nspec:\n  accessModes: [ReadWriteOnce]\n",
		"apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata:\n  name: nexus\nspec: {}\n",
		"apiVersion: cert-manager.io/v1\nkind: Certificate\nmetadata:\n  name: nexus-tls\nspec:\n  secretName: nexus-tls\n  issuerRef:\n    name: letsencrypt\n    kind: ClusterIssuer\n",
		"apiVersion: traefik.io/v1alpha1\nkind: IngressRoute\nmetadata:\n  name: nexus\nspec: {routes: [{middlewares: [{name: limit-buffering}]}]}\n",
		"apiVersion: traefik.io/v1alpha1\nkind: Middleware\nmetadata: {name: limit-buffering}\nspec: {buffering: {maxRequestBodyBytes: 10000000000}}\n",
		"apiVersion: v1\nkind: List\nitems:\n- apiVersion: example.org/v1\n  kind: GlobalWidget\n  metadata: {name: example}\n",
		"apiVersion: external-secrets.io/v1\nkind: ExternalSecret\nmetadata:\n  name: nexus-secrets\nspec: {}\n",
	}, "---\n")
	if _, err := io.WriteString(file, body); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(t.TempDir(), "nexus.zip")
	if err := os.WriteFile(filename, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return filename
}

func TestArgoPackageOwnedAppProjectUpdateExtendsNamespaceWhitelistAPIE2E(
	t *testing.T,
) {
	fixture := newArgoOwnedProjectFixture(t)
	f, argo := fixture.f, fixture.argo

	var legacy map[string]any
	decodeLifecycleTest(t, fixture.before, &legacy)
	legacySpec := legacy["spec"].(map[string]any)
	legacySpec["namespaceResourceWhitelist"] = []map[string]string{
		{"group": "", "kind": "ConfigMap"},
		{"group": "", "kind": "Secret"},
		{"group": "", "kind": "Service"},
		{"group": "apps", "kind": "DaemonSet"},
		{"group": "apps", "kind": "Deployment"},
		{"group": "apps", "kind": "StatefulSet"},
	}
	argo.SetAppProject(legacy)
	before := argo.AppProject()

	// Whitelist-only policy updates must not demand repo or cluster updates.
	argo.DenyPermission(argocd.Permission{
		Resource: "repositories",
		Action:   "update",
		Object:   fixture.first.SourceURL,
	})
	argo.DenyPermission(argocd.Permission{
		Resource: "clusters", Action: "update",
		Object: "https://kubernetes.default.svc",
	})

	f.changePackage("file:" + argoExtraKindsZIP(t))
	release := verificationRelease(t, f, "1.1.0")
	plan := prepareArgoPromotion(
		t, f, release.ID, fixture.first.Connection.EnvironmentID,
	)
	if plan.AppProjectToUpdate != argo.Config.Project ||
		plan.AppProjectToCreate != "" || !plan.CreateNamespace ||
		len(plan.Warnings) != 0 {
		t.Fatalf(
			"expected whitelist-only AppProject update plan, got %+v",
			plan,
		)
	}
	wantAddedKinds := []string{
		"All namespaced and cluster-scoped resources (*/*)",
	}
	if !slices.Equal(plan.AppProjectResourceKinds, wantAddedKinds) {
		t.Fatalf(
			"plan resource kinds = %v, want %v",
			plan.AppProjectResourceKinds,
			wantAddedKinds,
		)
	}
	if len(plan.Resources) != 8 || plan.Resources[5].Kind != "Middleware" ||
		plan.Resources[6].Kind != "GlobalWidget" {
		t.Fatalf(
			"expected 8 resources in inventory, got %d",
			len(plan.Resources),
		)
	}

	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(plan), 201),
		&deployment,
	)
	if deployment.Status != "pending_approval" ||
		argo.AppProjectWrites() != 1 ||
		!bytes.Equal(argo.AppProject(), before) {
		t.Fatal("whitelist update skipped approval or wrote before approval")
	}
	approvalPage := string(
		f.web(
			t,
			"GET",
			fmt.Sprintf(
				"/projects/%d/argocd/syncs/%d",
				f.project.ID,
				deployment.ID,
			),
			nil,
			200,
		),
	)
	if !strings.Contains(
		approvalPage,
		"Update the resource permissions for AppProject",
	) ||
		strings.Contains(
			approvalPage,
			"additional namespaced resource kinds",
		) ||
		strings.Contains(approvalPage, "Helm source:") ||
		!strings.Contains(approvalPage, strings.Join(wantAddedKinds, ", ")) {
		t.Fatalf(
			"approval page misdescribed whitelist-only update: %q",
			approvalPage,
		)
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
			NamespaceResourceWhitelist []argocd.NamespaceResource
		}
	}
	decodeLifecycleTest(t, argo.AppProject(), &after)
	if len(after.Spec.NamespaceResourceWhitelist) != 7 ||
		!slices.Contains(
			after.Spec.NamespaceResourceWhitelist,
			argocd.NamespaceResource{Group: "*", Kind: "*"},
		) {
		t.Fatalf(
			"expected wildcard appended to existing grants: %+v",
			after.Spec,
		)
	}

	followUp := prepareArgoPromotion(
		t, f, release.ID, fixture.first.Connection.EnvironmentID,
	)
	if followUp.AppProjectToUpdate != "" {
		t.Fatalf("expected no further AppProject update, got %+v", followUp)
	}
}

func TestArgoWildcardCreationApprovalAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	upstream.RemoveAppProject()
	setupArgoPackage(t, f, upstream)
	plan := prepareArgoPackage(t, f, verificationRelease(t, f, "1.0.0").ID)
	if !slices.Contains(
		plan.AppProjectResourceKinds,
		"All namespaced and cluster-scoped resources (*/*)",
	) {
		t.Fatal("creation plan omitted cluster-wide permissions")
	}
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(plan), 201),
		&deployment,
	)
	checkArgoProjectApprovalScope(
		t,
		f,
		fmt.Sprintf("/deployments/%d/approve", deployment.ID),
	)
	approveArgoPackageBootstrap(t, f, upstream, deployment)
	settleArgoPackage(t, f, deployment, "succeeded")
}
