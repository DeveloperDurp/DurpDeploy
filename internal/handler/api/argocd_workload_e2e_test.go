//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

const argoWorkloadPod = "application-5bb77df99-l478m"

func TestArgoDeploymentWorkloadAPIWebE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.NewWorkload(t)
	saveArgoFixture(t, f, upstream)
	app, web := argoWorkloadPaths(f)
	api := "/api/v1" + web
	body := f.api(t, "GET", api, nil, http.StatusOK)
	assertArgoWorkloadAPI(t, f, body)
	page := f.web(t, "GET", web, nil, http.StatusOK)
	assertArgoWorkloadRedacted(t, page)
	for _, want := range []string{
		"data-argo-workload", "example.test/web:1.2.3", argoWorkloadPod,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("Deployment page is missing %q", want)
		}
	}
	applicationPage := f.web(t, "GET", app, nil, http.StatusOK)
	if !strings.Contains(applicationPage, `href="`+web+`"`) ||
		strings.Contains(applicationPage, "/deployments/credentials") {
		t.Fatal("Application linked an incorrect resource")
	}
	assertArgoWorkloadScope(t, f, upstream, web)
	upstream.SetMode("many-ports")
	var manyPorts repository.ArgoDeploymentDetails
	decodeLifecycleTest(t, f.api(t, "GET", api, nil, http.StatusOK), &manyPorts)
	if len(manyPorts.Deployment.Containers) != 2 ||
		len(manyPorts.Deployment.Containers[0].Ports) != 32 ||
		manyPorts.Deployment.ReadyReplicas != 3 ||
		len(manyPorts.Deployment.Pods) != 1 {
		t.Fatal("large port list obscured the Deployment details")
	}

	assertPartialArgoWorkload(t, f, upstream, api)
	assertStaleArgoWorkload(t, f, upstream, api)
	upstream.SetMode("resource-missing")
	body = f.api(t, "GET", api, nil, http.StatusNotFound)
	assertArgoWorkloadRedacted(t, string(body))
	upstream.SetMode("tree-uid-changed")
	f.api(t, "GET", api, nil, http.StatusConflict)
	upstream.SetMode("inventory-changed")
	f.api(t, "GET", api, nil, http.StatusNotFound)
	if upstream.Posts() != 0 {
		t.Fatal("Deployment observations submitted a sync")
	}
}

func TestArgoOverviewTreeE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.NewWorkload(t)
	saveArgoFixture(t, f, upstream)
	app, _ := argoWorkloadPaths(f)
	read := func() repository.ArgoDashboard {
		t.Helper()
		body := f.api(t, "GET", "/api/v1"+app, nil, http.StatusOK)
		// Connection settings include the configured CA. Check the raw Application.
		var result struct {
			Application json.RawMessage `json:"application"`
		}
		decodeLifecycleTest(t, body, &result)
		assertArgoWorkloadRedacted(t, string(result.Application))
		var dashboard repository.ArgoDashboard
		decodeLifecycleTest(t, body, &dashboard)
		if !dashboard.Connected || dashboard.Application == nil {
			t.Fatal("lost Application status")
		}
		return dashboard
	}
	reads := upstream.WorkloadReads()
	assertArgoOverviewResources(t, read())
	if upstream.WorkloadReads() != reads+1 {
		t.Fatal("expected one tree read for the entire overview")
	}
	page := f.web(t, "GET", app, nil, http.StatusOK)
	assertArgoWorkloadRedacted(t, page)
	if !strings.Contains(page, argoWorkloadPod) ||
		!strings.Contains(page, "1/1 ready") ||
		strings.Contains(page, "name="+argoWorkloadPod) {
		t.Fatal("expected a read-only Pod in the overview")
	}
	reads = upstream.WorkloadReads()
	f.web(t, "GET", app+"&summary=1", nil, http.StatusOK)
	if upstream.WorkloadReads() != reads {
		t.Fatal("summary requested the resource tree")
	}

	upstream.Edit(func(app map[string]any) {
		app["status"].(map[string]any)["reconciledAt"] = time.Now().
			Add(-time.Hour).UTC().Format(time.RFC3339)
	})
	stale := read()
	pod := stale.Application.Resources[0].Children[0].Children[0]
	if !stale.Stale || pod.Health != "Unknown" || pod.Ready != "" ||
		pod.Status != "" {
		t.Fatal("stale overview reported live Pod state")
	}

	upstream.SetMode("tree-unavailable")
	partial := read()
	if !partial.Application.TreeIncomplete ||
		len(partial.Application.Resources) != 2 ||
		len(partial.Application.Resources[0].Children) != 0 {
		t.Fatal("tree failure obscured managed resources")
	}
	page = f.web(t, "GET", app, nil, http.StatusOK)
	if !strings.Contains(page, "child resources may be unavailable") ||
		!strings.Contains(page, "data-argo-workload-link") {
		t.Fatal("expected a partial tree notice and the Deployment link")
	}

	upstream.SetMode("inventory-changed")
	if len(read().Application.Resources) != 0 {
		t.Fatal("displayed a resource removed during the tree read")
	}
}

func assertArgoOverviewResources(
	t *testing.T,
	dashboard repository.ArgoDashboard,
) {
	t.Helper()
	resources := dashboard.Application.Resources
	if dashboard.Application.TreeIncomplete || len(resources) != 2 ||
		resources[0].Kind != "Deployment" || len(resources[0].Children) != 1 ||
		len(resources[1].Children) != 0 {
		t.Fatal("expected two managed resources with one Deployment branch")
	}
	set := resources[0].Children[0]
	if set.Kind != "ReplicaSet" || set.Name != "application-5bb77df99" ||
		len(set.Children) != 1 {
		t.Fatal("expected the owned ReplicaSet with one Pod")
	}
	pod := set.Children[0]
	if pod.Kind != "Pod" || pod.Name != argoWorkloadPod ||
		pod.Health != "Healthy" || pod.Status != "Running" || pod.Ready != "1/1" {
		t.Fatal("missing Pod state in the overview")
	}
}

func TestArgoDeploymentWorkloadPackageActivationE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "1.0.0")
	plan := prepareArgoPackage(t, f, release.ID)
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), http.StatusCreated), &deployment)
	settleArgoPackage(t, f, deployment, "succeeded")
	successor := prepareArgoPackage(t, f, release.ID)
	settings, err := f.h.repo.Queries.GetArgoPackageConfig(t.Context(),
		db.GetArgoPackageConfigParams{
			ProjectID: f.project.ID, EnvironmentID: f.environment.ID,
		})
	if err != nil || settings.ActiveBundleID != plan.ID {
		t.Fatalf("load initial active bundle: %v", err)
	}
	upstream.EnableWorkload()
	_, web := argoWorkloadPaths(f)
	path := "/api/v1" + web
	f.api(t, "GET", path, nil, http.StatusOK)
	updated := make(chan error, 1)
	upstream.OnWorkloadRecheck(func(ctx context.Context) {
		updated <- f.h.repo.Queries.SetActiveArgoPackageBundle(
			ctx, db.SetActiveArgoPackageBundleParams{
				ProjectID: settings.ProjectID, EnvironmentID: settings.EnvironmentID,
				OwnerKey: settings.OwnerKey, ActiveBundleID: successor.ID,
			},
		)
	})
	f.api(t, "GET", path, nil, http.StatusConflict)
	select {
	case err := <-updated:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("package binding did not change during the final ArgoCD read")
	}
}

func assertPartialArgoWorkload(
	t *testing.T, f *artifactE2E, upstream *argocdtest.Fixture, api string,
) {
	t.Helper()
	for _, mode := range []string{
		"tree-unavailable", "tree-timeout", "tree-overflow", "tree-no-children",
	} {
		upstream.SetMode(mode)
		body := f.api(t, "GET", api, nil, http.StatusOK)
		assertArgoWorkloadRedacted(t, string(body))
		var partial repository.ArgoDeploymentDetails
		decodeLifecycleTest(t, body, &partial)
		if !partial.Deployment.PodsUnavailable ||
			len(partial.Deployment.Pods) != 0 ||
			partial.Deployment.Resource.Name != "application" ||
			partial.Deployment.ReadyReplicas != 3 {
			t.Fatalf("%s obscured the Deployment summary", mode)
		}
	}
}

func assertStaleArgoWorkload(
	t *testing.T, f *artifactE2E, upstream *argocdtest.Fixture, api string,
) {
	t.Helper()
	upstream.SetMode("succeed")
	upstream.Edit(func(app map[string]any) {
		status := app["status"].(map[string]any)
		status["reconciledAt"] = time.Now().
			Add(-time.Hour).
			UTC().
			Format(time.RFC3339)
	})
	var data repository.ArgoDeploymentDetails
	decodeLifecycleTest(t, f.api(t, "GET", api, nil, http.StatusOK), &data)
	if data.Deployment.Resource.Sync != "Unknown" ||
		data.Deployment.Resource.Health != "Unknown" ||
		data.Deployment.ReadyReplicas != 3 || data.ReconciledAt.IsZero() {
		t.Fatal("stale ArgoCD status obscured live rollout data")
	}
}

func argoWorkloadPaths(f *artifactE2E) (app, deployment string) {
	base := fmt.Sprintf("/projects/%d/argocd", f.project.ID)
	query := fmt.Sprintf("?environment_id=%d", f.environment.ID)
	return base + query, base + "/deployments/application" + query
}

func assertArgoWorkloadAPI(t *testing.T, f *artifactE2E, body []byte) {
	t.Helper()
	assertArgoWorkloadRedacted(t, string(body))
	var response repository.ArgoDeploymentDetails
	decodeLifecycleTest(t, body, &response)
	if response.EnvironmentID != f.environment.ID ||
		response.EnvironmentName != f.environment.Name ||
		response.Application != "application" {
		t.Fatal("Deployment observations lost the connected target")
	}
	deployment := response.Deployment
	wantResource := argocd.Resource{
		Name: "application", Group: "apps", Kind: "Deployment",
		Namespace: "application-dev", Sync: "Synced", Health: "Healthy",
	}
	if !reflect.DeepEqual(deployment.Resource, wantResource) ||
		deployment.Strategy != "RollingUpdate" ||
		deployment.CreatedAt.Format(time.RFC3339) != "2026-11-29T11:59:00Z" ||
		deployment.DesiredReplicas != 4 || deployment.Replicas != 5 ||
		deployment.ReadyReplicas != 3 ||
		deployment.UpdatedReplicas != 1 ||
		deployment.AvailableReplicas != 2 {
		t.Fatal("Deployment observations lost the resource or replica counts")
	}
	images := map[string]string{}
	for _, container := range deployment.Containers {
		images[container.Name] = container.Image
		if container.Init != (container.Name == "init-schema") {
			t.Fatal("Deployment observations misidentified an init container")
		}
		if container.Name == "web" &&
			(len(container.Ports) != 1 || container.Ports[0] != 8080) {
			t.Fatal("Deployment observations lost the named container's port")
		}
	}
	if len(deployment.Containers) != 2 ||
		images["web"] != "example.test/web:1.2.3" ||
		images["init-schema"] != "example.test/schema:1" {
		t.Fatal("Deployment observations lost container images")
	}
	if len(deployment.Conditions) != 1 {
		t.Fatal("Deployment observations lost the Available condition")
	}
	condition := deployment.Conditions[0]
	if condition.Type != "Available" || condition.Status != "True" ||
		condition.Reason != "MinimumReplicasAvailable" ||
		condition.ChangedAt.Format(time.RFC3339) != "2026-11-29T12:00:00Z" {
		t.Fatal("Deployment observations lost condition status or transition")
	}
	if deployment.PodsUnavailable || deployment.PodsTruncated ||
		len(deployment.Pods) != 1 {
		t.Fatal(
			"Deployment observations returned an incorrect set of owned Pods",
		)
	}
	pod := deployment.Pods[0]
	if pod.Name != argoWorkloadPod ||
		pod.ReplicaSet != "application-5bb77df99" ||
		pod.Status != "Running" || pod.Health != "Healthy" || pod.Ready != "1/1" ||
		pod.Restarts == nil || *pod.Restarts != 2 ||
		pod.CreatedAt.Format(time.RFC3339) != "2026-11-29T12:02:00Z" {
		t.Fatal("Deployment observations lost the owned Pod state")
	}
}

func assertArgoWorkloadScope(
	t *testing.T, f *artifactE2E, upstream *argocdtest.Fixture, web string,
) {
	t.Helper()
	reads := upstream.WorkloadReads()
	wrongEnvironment := seedEnv(t, f.h.repo)
	base := fmt.Sprintf("/projects/%d/argocd/deployments", f.project.ID)
	for _, path := range []string{
		fmt.Sprintf("%s/credentials?environment_id=%d", base, f.environment.ID),
		fmt.Sprintf("%s/application?environment_id=%d", base, wrongEnvironment.ID),
	} {
		body := f.api(t, "GET", "/api/v1"+path, nil, http.StatusNotFound)
		assertArgoWorkloadRedacted(t, string(body))
		assertArgoWorkloadRedacted(
			t,
			f.web(t, "GET", path, nil, http.StatusNotFound),
		)
	}
	outsider := *f
	user := seedAPIUser(t, f.h.repo, "workload-outsider@example.test", "viewer")
	_, outsider.token = seedAPIToken(t, f.h.repo, user.ID)
	outsider.session = memberRoleSession(t, f.h, user.ID)
	outsider.api(t, "GET", "/api/v1"+web, nil, http.StatusForbidden)
	outsider.web(t, "GET", web, nil, http.StatusForbidden)
	if upstream.WorkloadReads() != reads {
		t.Fatal("out-of-scope observations accessed upstream workload detail")
	}
}

func assertArgoWorkloadRedacted(t *testing.T, body string) {
	t.Helper()
	for _, value := range []string{
		argocdtest.Token, argocdtest.PrivateValue, "PRIVATE_DEPLOYMENT_ENV",
		"private-annotation", "old-deployment-pod", "old-replicaset-pod",
		"foreign-pod", "standalone-pod", "BEGIN CERTIFICATE",
	} {
		if strings.Contains(body, value) {
			t.Fatal(
				"Deployment observations disclosed private or unrelated data",
			)
		}
	}
}
