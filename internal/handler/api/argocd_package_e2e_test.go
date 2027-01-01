//go:build e2e

package api_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
)

func argoWorkloadZIP(
	t *testing.T,
	value string,
	alternateYAML ...string,
) string {
	t.Helper()
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	file, err := writer.Create("manifests/app.yaml")
	if err != nil {
		t.Fatal(err)
	}
	body := "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: package-app\nspec:\n  replicas: 2\n  selector:\n    matchLabels: {app: package-app}\n  template:\n    metadata:\n      labels: {app: package-app}\n    spec:\n      containers:\n        - name: app\n          image: example.invalid/app:1.0.0\n---\napiVersion: v1\nkind: Secret\nmetadata:\n  name: package-secret\nstringData:\n  password: " + value + "\n"
	if _, err := io.WriteString(file, body); err != nil {
		t.Fatal(err)
	}
	for _, name := range alternateYAML {
		file, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(file, "retries: 3\n"); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(t.TempDir(), "workload.zip")
	if err := os.WriteFile(filename, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return filename
}

func setupArgoPackage(
	t *testing.T,
	f *artifactE2E,
	upstream *argocdtest.Fixture,
) repository.ArgoPackageSettings {
	t.Helper()
	f.changePackage("file:" + argoWorkloadZIP(t, "private-workload-value"))
	f.api(
		t,
		"PUT",
		f.base()+"/package-repository",
		map[string]string{
			"url_template": f.upstream + "/{version}.zip",
			"auth_type":    "bearer",
			"credential":   "artifact-secret",
		},
		200,
	)
	input := repository.ArgoPackageInput{
		Config:        upstream.Config,
		EnvironmentID: f.environment.ID,
		ManifestPath:  "manifests",
		Destination: argocd.Destination{
			Server:    "https://kubernetes.default.svc",
			Namespace: "application-dev",
		},
	}
	var settings repository.ArgoPackageSettings
	decodeLifecycleTest(
		t,
		f.api(t, "PUT", f.base()+"/argocd/application", input, 200),
		&settings,
	)
	return settings
}

func argoPackageInput(
	plan repository.ArgoPackagePlan,
) repository.ArgoSyncInput {
	return repository.ArgoSyncInput{
		PlanID:             plan.ID,
		ReleaseID:          plan.ReleaseID,
		EnvironmentID:      plan.EnvironmentID,
		ConnectionRevision: plan.ConnectionRevision,
		Fingerprint:        plan.Fingerprint,
	}
}

const argoMissingNamespaceMessage = `ArgoCD could not apply workload namespace "application-dev".`

func argoPackageMissingNamespace(t *testing.T) (*artifactE2E, db.Deployment) {
	t.Helper()
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	upstream.RemoveAppProject()
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "1.0.0")
	plan := prepareArgoPackage(t, f, release.ID)
	upstream.SetMode("namespace-create-denied")
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	approveArgoPackageBootstrap(t, f, upstream, deployment)
	settleArgoPackage(t, f, deployment, "failed")
	return f, deployment
}

func TestArgoPackageReportsMissingNamespaceAPIE2E(t *testing.T) {
	f, deployment := argoPackageMissingNamespace(t)
	path := fmt.Sprintf("/api/v1/deployments/%d/logs", deployment.ID)
	var logs []db.DeploymentLog
	decodeLifecycleTest(t, f.api(t, "GET", path, nil, 200), &logs)
	count := 0
	for _, log := range logs {
		if strings.Contains(log.Line, argocdtest.PrivateValue) {
			t.Fatal("the remote message exposed a private workload value")
		}
		if strings.Contains(log.Line, argoMissingNamespaceMessage) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected one missing namespace diagnostic, got %d", count)
	}
}

func settleArgoPackage(
	t *testing.T,
	f *artifactE2E,
	deployment db.Deployment,
	want string,
	resumed ...*runner.DeploymentRunner,
) {
	t.Helper()
	rnr := f.h.runner
	if len(resumed) != 0 {
		rnr = resumed[0]
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pollArgoNow(t, f, deployment, rnr)
		row, err := f.h.repo.Queries.GetDeployment(t.Context(), deployment.ID)
		if err != nil {
			t.Fatal(err)
		}
		if row.Status == want {
			return
		}
		if row.Status == "failed" && want != "failed" {
			t.Fatalf("package deployment failed: %+v", row)
		}
		time.Sleep(20 * time.Millisecond)
	}
	request, _ := f.h.repo.Queries.GetArgoSyncRequest(
		t.Context(),
		deployment.ID,
	)
	op, _ := f.h.repo.Queries.GetArgoPackageOperation(
		t.Context(),
		deployment.ID,
	)
	t.Fatalf(
		"package did not settle as %s: phase=%s state=%s observation=%s",
		want,
		op.Phase,
		request.State,
		request.Phase,
	)
}

func argoSourceRequest(
	t *testing.T,
	f *artifactE2E,
	source db.ArgocdPackageSource,
	path, password string,
	want int,
) []byte {
	t.Helper()
	request, err := http.NewRequestWithContext(
		t.Context(),
		"GET",
		f.baseURL+"/argocd/sources/"+source.SourceKey+path,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	request.SetBasicAuth("dd-"+source.SourceKey, password)
	response, err := f.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != want {
		t.Fatalf("source request: got %d want %d", response.StatusCode, want)
	}
	if want == http.StatusOK && strings.HasSuffix(path, ".tgz") {
		if response.Header.Get("Content-Type") != "application/gzip" ||
			response.Header.Get(
				"Content-Disposition",
			) != `attachment; filename="workloads.tgz"` ||
			response.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatal(
				"chart response must be a gzip attachment with sniffing disabled",
			)
		}
	}
	return body
}

func TestArgoPackageReviewRejectsRelinkedApplicationAPIWebE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	settings := setupArgoPackage(t, f, upstream)
	oldView, err := f.h.repo.ArgoPackageSettings(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	var release db.Release
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/releases",
			map[string]string{"version": "1.0.0"},
			201,
		),
		&release,
	)
	plan := prepareArgoPackage(t, f, release.ID)
	path := fmt.Sprintf(
		"/projects/%d/argocd/sync?release_id=%d&plan_id=%s",
		f.project.ID,
		release.ID,
		plan.ID,
	)
	if page := f.web(t, "GET", path, nil, 200); !strings.Contains(
		page,
		"data-argocd-package-review",
	) {
		t.Fatal("current plan could not be reopened")
	}
	f.api(
		t,
		"DELETE",
		fmt.Sprintf(
			"%s/argocd/connection?revision=%d",
			f.base(),
			settings.Connection.Revision,
		),
		nil,
		204,
	)
	var relinked repository.ArgoPackageSettings
	replacement := argocdtest.NewManaged(t)
	replacement.RemoveAppProject()
	replacement.RemoveWorkloadNamespace()
	replacement.SetMode("drop-project")
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"PUT",
			f.base()+"/argocd/application",
			repository.ArgoPackageInput{
				Config:        replacement.Config,
				EnvironmentID: settings.Connection.EnvironmentID,
				ManifestPath:  settings.ManifestPath,
				Destination:   settings.Connection.Application.Destination,
			},
			200,
		),
		&relinked,
	)
	if relinked.Connection.Revision != plan.ConnectionRevision {
		t.Fatal("fixture must recreate the same numeric revision")
	}
	folderPath := fmt.Sprintf(
		"/projects/%d/argocd/application?release_id=%d",
		f.project.ID,
		release.ID,
	)
	for _, draft := range []struct {
		folder string
		status int
	}{
		{"outdated-folder", 409},
		{"../outdated-folder", 422},
	} {
		page := f.web(t, "POST", folderPath, url.Values{
			"revision":      {fmt.Sprint(plan.ConnectionRevision)},
			"settings_key":  {oldView.SettingsKey},
			"manifest_path": {draft.folder},
		}, draft.status)
		if strings.Contains(page, "outdated-folder") ||
			strings.Contains(page, "data-argocd-package-form") ||
			!strings.Contains(page, "Prepare the package again") {
			t.Fatalf(
				"recovery reused the stale folder draft after relink (%d)",
				draft.status,
			)
		}
	}
	if active, err := f.h.repo.ArgoPackageSettings(t.Context(), f.project.ID); err != nil ||
		active.ManifestPath != settings.ManifestPath {
		t.Fatalf(
			"stale folder form changed the replacement connection: %v",
			err,
		)
	}
	page := f.web(t, "GET", path, nil, 200)
	if strings.Contains(page, "data-argocd-package-review") ||
		!strings.Contains(page, "Prepare the package again") {
		t.Fatal("recreating the connection reopened a stale review")
	}
	current := prepareArgoPackage(t, f, release.ID)
	if _, err := f.h.repo.ArgoPackageReview(t.Context(), oldView, release.ID, current.ID); !errors.Is(
		err,
		argocd.ErrChanged,
	) {
		t.Fatalf("pre-relink view accepted post-relink plan: %v", err)
	}
	if current.AppProjectToCreate != replacement.Config.Project ||
		!current.CreateNamespace || replacement.AppProjectWrites() != 0 || replacement.WorkloadNamespaceExists() {
		t.Fatal(
			"the new plan must show the missing AppProject without creating it",
		)
	}
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(current), 201,
	), &deployment)
	approveArgoPackageBootstrap(t, f, replacement, deployment)
	settleArgoPackage(t, f, deployment, "succeeded")
	if replacement.AppProjectWrites() != 1 || upstream.AppProjectWrites() != 0 {
		t.Fatal(
			"AppProject creation must occur once on the replacement instance",
		)
	}
	if repos, apps := replacement.ManagedWrites(); repos != 1 || apps != 1 ||
		replacement.Posts() != 1 || !replacement.WorkloadNamespaceExists() {
		t.Fatal("the replacement instance did not complete a first deployment")
	}
	checkArgoAppProjectScope(t, replacement, relinked.SourceURL, current)
}

func TestArgoPackageBlocksChangedNamespaceScopeAPIE2E(t *testing.T) {
	for _, mode := range []string{
		"expanded-project-scope", "namespace-scoped-cluster", "unsupported-named-resources",
	} {
		t.Run(mode, func(t *testing.T) {
			checkArgoPackageBlocksNamespaceScope(t, mode)
		})
	}
}

func checkArgoPackageBlocksNamespaceScope(t *testing.T, mode string) {
	t.Helper()
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	upstream.RemoveAppProject()
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "1.0.0")
	plan := prepareArgoPackage(t, f, release.ID)
	if !plan.CreateNamespace {
		t.Fatal("expected namespace creation in the exact AppProject")
	}
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	upstream.SetMode(mode)
	approveArgoPackageBootstrap(t, f, upstream, deployment)
	settleArgoPackage(t, f, deployment, "failed")
	appProjectWrites := 0
	if mode == "expanded-project-scope" {
		appProjectWrites = 1 // The inherited policy appears after creation.
	}
	if upstream.AppProjectWrites() != appProjectWrites ||
		upstream.Posts() != 0 {
		t.Fatal("namespace scope drift must stop the next write")
	}
}

const argoSharedProjectDestinationMessage = "Allow this environment's cluster and workload namespace in the ArgoCD AppProject."

func sharedArgoPackageProject(
	upstream *argocdtest.Fixture, source string, includeTarget bool,
) map[string]any {
	destinations := []map[string]string{
		{
			"server":    "https://kubernetes.default.svc",
			"namespace": "application-tst",
		},
	}
	namespaces := []map[string]string{
		{"kind": "Namespace", "name": "application-tst"},
	}
	sources := []string{"https://durpdeploy.example/argocd/sources/sibling"}
	if includeTarget {
		destinations = append(destinations, map[string]string{
			"server": "https://kubernetes.default.svc", "namespace": "application-dev",
		})
		namespaces = append(namespaces, map[string]string{
			"kind": "Namespace", "name": "application-dev",
		})
		sources = append(sources, source)
	}
	return map[string]any{
		"metadata": map[string]any{
			"name": upstream.Config.Project, "namespace": "argocd",
			"annotations": map[string]string{
				"durpdeploy.io/create-workload-namespace": "shared",
			},
		},
		"spec": map[string]any{
			"destinations": destinations, "sourceRepos": sources,
			"clusterResourceWhitelist": namespaces,
		},
	}
}

func TestArgoPackageSharedAppProjectAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	settings := setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "1.0.0")
	path := f.base() + "/argocd/application-plan"
	payload := map[string]int64{"release_id": release.ID}
	upstream.SetAppProject(
		sharedArgoPackageProject(upstream, settings.SourceURL, false),
	)
	if body := f.api(t, "POST", path, payload, 422); !bytes.Contains(
		body,
		[]byte(argoSharedProjectDestinationMessage),
	) {
		t.Fatal("a missing destination must be reported before deployment")
	}
	upstream.SetAppProject(
		sharedArgoPackageProject(
			upstream,
			"https://durpdeploy.example/unrelated",
			true,
		),
	)
	if body := f.api(t, "POST", path, payload, 422); !bytes.Contains(
		body,
		[]byte("private chart source"),
	) {
		t.Fatal("a missing chart source must be reported before deployment")
	}
	policy := sharedArgoPackageProject(upstream, settings.SourceURL, true)
	upstream.SetAppProject(policy)
	upstream.SetMode("stale-appproject-mode")
	f.api(t, "POST", path, payload, 409)
	upstream.SetMode("")
	spec := policy["spec"].(map[string]any)
	spec["permitOnlyProjectScopedClusters"] = true
	upstream.SetAppProject(policy)
	if body := f.api(t, "POST", path, payload, 422); !bytes.Contains(
		body,
		[]byte("shared AppProject"),
	) {
		t.Fatal(
			"an AppProject limited to project-scoped clusters cannot enable shared namespace creation",
		)
	}
	delete(spec, "permitOnlyProjectScopedClusters")
	role := map[string]any{
		"name":      "deployer",
		"policies":  []string{},
		"jwtTokens": []map[string]string{{"id": "first"}},
	}
	spec["roles"] = []map[string]any{role}
	upstream.SetAppProject(policy)
	plan := prepareArgoPackage(t, f, release.ID)
	if !plan.CreateNamespace || plan.AppProjectToCreate != "" {
		t.Fatal(
			"the plan must use the shared policy to create its workload namespace",
		)
	}
	role["jwtTokens"] = []map[string]string{{"id": "second"}}
	upstream.SetAppProject(policy)
	upstream.RemoveWorkloadNamespace()
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	request, err := f.h.repo.Queries.GetArgoSyncRequest(
		t.Context(),
		deployment.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	config, _, err := f.h.repo.ArgoConfig(
		t.Context(),
		f.project.ID,
		f.environment.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := f.h.repo.Queries.GetArgoPackageBundle(t.Context(), plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.ConfigKey) != 64 || bundle.ConfigKey == config.Key() ||
		request.ConfigKey != bundle.ConfigKey {
		t.Fatal(
			"legacy servers must reject the shared AppProject plan and request",
		)
	}
	settleArgoPackage(t, f, deployment, "succeeded")
	if !upstream.WorkloadNamespaceExists() ||
		upstream.AppProjectWrites() != 0 ||
		upstream.Posts() != 1 {
		t.Fatal(
			"sync must create the namespace using the existing shared AppProject",
		)
	}
}

func TestArgoPackageSharedAppProjectDriftAPIE2E(t *testing.T) {
	for _, test := range []struct {
		name       string
		mode       string
		read       string
		repoWrites int
		appWrites  int
	}{
		{name: "before writes"},
		{name: "pre-created namespace", mode: "namespace-scoped-cluster"},
		{name: "during repository read", read: "expand-project-during-repository-read"},
		{name: "during Application read", read: "expand-project-during-application-read", repoWrites: 1},
		{name: "during refresh before synchronization", read: "expand-project-during-refresh", repoWrites: 1, appWrites: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			testSharedAppProjectDrift(
				t,
				test.mode,
				test.read,
				test.repoWrites,
				test.appWrites,
			)
		})
	}
}

func testSharedAppProjectDrift(
	t *testing.T,
	mode, read string,
	beforeRepos, beforeApps int,
) {
	t.Helper()
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	settings := setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "1.0.0")
	policy := sharedArgoPackageProject(upstream, settings.SourceURL, true)
	upstream.SetAppProject(policy)
	upstream.SetMode(mode)
	plan := prepareArgoPackage(t, f, release.ID)
	if plan.CreateNamespace != (mode == "") {
		t.Fatal("the plan must honor the cluster's Namespace permissions")
	}
	if read != "" {
		upstream.SetMode(read)
	} else {
		spec := policy["spec"].(map[string]any)
		spec["sourceRepos"] = append(
			spec["sourceRepos"].([]string),
			"https://durpdeploy.example/added",
		)
		upstream.SetAppProject(policy)
	}
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	settleArgoPackage(t, f, deployment, "failed")
	if repos, apps := upstream.ManagedWrites(); repos != beforeRepos ||
		apps != beforeApps ||
		upstream.Posts() != 0 {
		t.Fatal(
			"deployment wrote to ArgoCD after the shared AppProject policy changed",
		)
	}
}

func approveArgoPackageBootstrap(
	t *testing.T, f *artifactE2E, upstream *argocdtest.Fixture,
	deployment db.Deployment,
) {
	t.Helper()
	if deployment.Status != "pending_approval" ||
		upstream.AppProjectWrites() != 0 {
		t.Fatal("AppProject creation must wait for deployment approval")
	}
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/approve", deployment.ID),
		nil,
		200,
	)
}

func checkArgoAppProjectScope(
	t *testing.T, upstream *argocdtest.Fixture, sourceURL string,
	plan repository.ArgoPackagePlan,
) {
	t.Helper()
	var project struct {
		Spec struct {
			SourceRepos                []string
			Destinations               []argocd.Destination
			NamespaceResourceWhitelist []map[string]string
			ClusterResourceWhitelist   []map[string]string
			ClusterResourceBlacklist   []map[string]string
		}
	}
	decodeLifecycleTest(t, upstream.AppProject(), &project)
	if len(project.Spec.SourceRepos) != 1 ||
		project.Spec.SourceRepos[0] != sourceURL ||
		len(project.Spec.Destinations) != 1 ||
		project.Spec.Destinations[0] != plan.Destination {
		t.Fatal(
			"the AppProject policy must match the approved source and destination",
		)
	}
	allow := project.Spec.ClusterResourceWhitelist
	deny := project.Spec.ClusterResourceBlacklist
	ns := project.Spec.NamespaceResourceWhitelist
	if len(allow) != 2 || len(deny) != 0 || len(ns) != 1 ||
		ns[0]["group"] != "*" || ns[0]["kind"] != "*" ||
		allow[0]["group"] != "*" || allow[0]["kind"] != "*" ||
		allow[1]["kind"] != "Namespace" || allow[1]["name"] != plan.Destination.Namespace {
		t.Fatal(
			"expected wildcard permissions and the reviewed automatic namespace",
		)
	}
}

func TestArgoPackageDoesNotRepeatAppProjectCreateAPIE2E(t *testing.T) {
	for _, phase := range []string{"repository_ready", "configured"} {
		t.Run(phase, func(t *testing.T) {
			testArgoPackageAppProjectRemoved(t, phase)
		})
	}
}

func testArgoPackageAppProjectRemoved(t *testing.T, stopAt string) {
	t.Helper()
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	upstream.RemoveAppProject()
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "1.0.0")
	plan := prepareArgoPackage(t, f, release.ID)
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201,
	), &deployment)
	approveArgoPackageBootstrap(t, f, upstream, deployment)
	// Approval launches the first runner pass asynchronously.
	waitArgoState(t, f, deployment.ID, "submitting")
	var phase string
	for attempts := 0; attempts < 10; attempts++ {
		pollArgoNow(t, f, deployment, f.h.runner)
		op, err := f.h.repo.Queries.GetArgoPackageOperation(
			t.Context(),
			deployment.ID,
		)
		if err != nil {
			t.Fatal(err)
		}
		phase = op.Phase
		if phase == stopAt {
			break
		}
	}
	if writes := upstream.AppProjectWrites(); phase != stopAt || writes != 1 {
		t.Fatalf(
			"AppProject writes: %d, phase: %s, want one write and phase %s",
			writes, phase, stopAt,
		)
	}
	upstream.RemoveAppProject()
	settleArgoPackage(t, f, deployment, "failed")
	if upstream.AppProjectWrites() != 1 || upstream.Posts() != 0 {
		t.Fatal(
			"a confirmed write must not be repeated after external deletion",
		)
	}
}

func TestArgoPackageRejectsControlPlaneAppProjectAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	upstream.RemoveAppProject()
	upstream.SetControllerNamespace("application-dev")
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "1.0.0")
	body := f.api(t, "POST", f.base()+"/argocd/application-plan",
		map[string]int64{"release_id": release.ID}, 422)
	if !bytes.Contains(body, []byte("Use an existing AppProject")) ||
		upstream.AppProjectWrites() != 0 {
		t.Fatal(
			"preparation must reject automatic setup into the controller namespace",
		)
	}
}

func TestArgoPackageDeploymentAPIWebE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	upstream.SetMode("namespace-get-forbidden")
	settings := setupArgoPackage(t, f, upstream)
	if settings.Connection.SourceMode != "package" {
		t.Fatal("package source not configured")
	}
	page := f.web(
		t,
		"GET",
		fmt.Sprintf("/projects/%d/argocd/application", f.project.ID),
		nil,
		200,
	)
	if !strings.Contains(page, "Package directory") ||
		strings.Contains(page, argocdtest.Token) {
		t.Fatal("configuration form missing or exposed credentials")
	}
	release := verificationRelease(t, f, "1.0.0")
	var plan repository.ArgoPackagePlan
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/argocd/application-plan",
			map[string]int64{"release_id": release.ID},
			200,
		),
		&plan,
	)
	if len(plan.Resources) != 2 || len(plan.PackageSHA256) != 64 ||
		plan.CreateNamespace ||
		strings.Contains(
			string(f.api(t, "GET", f.base()+"/argocd/application", nil, 200)),
			"private-workload-value",
		) {
		t.Fatal("invalid package preview")
	}
	if a, b := upstream.ManagedWrites(); a != 0 || b != 0 ||
		upstream.Posts() != 0 {
		t.Fatal("preparation wrote to ArgoCD")
	}
	source, err := f.h.repo.Queries.GetArgoPackageSource(
		t.Context(),
		f.project.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	password, err := f.h.repo.ArgoSourcePassword(source)
	if err != nil {
		t.Fatal(err)
	}
	peer := seedProject(t, f.h.repo)
	peerInput := repository.ArgoPackageInput{
		Config:        upstream.Config,
		EnvironmentID: f.environment.ID,
		ManifestPath:  "manifests",
		Destination:   plan.Destination,
	}
	f.api(
		t,
		"PUT",
		fmt.Sprintf("/api/v1/projects/%d/argocd/application", peer.ID),
		peerInput,
		200,
	)
	peerSource, err := f.h.repo.Queries.GetArgoPackageSource(
		t.Context(),
		peer.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	peerPassword, err := f.h.repo.ArgoSourcePassword(peerSource)
	if err != nil {
		t.Fatal(err)
	}
	argoSourceRequest(t, f, peerSource, "/index.yaml", peerPassword, 200)
	argoSourceRequest(t, f, source, "/index.yaml", peerPassword, 401)
	argoSourceRequest(t, f, peerSource, "/index.yaml", password, 401)
	argoSourceRequest(t, f, source, "/index.yaml", "wrong", 401)
	if index := argoSourceRequest(t, f, source, "/index.yaml", password, 200); bytes.Contains(
		index,
		[]byte(plan.SourceVersion),
	) {
		t.Fatal("unapproved package was published")
	}
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(plan), 201),
		&deployment,
	)
	settleArgoPackage(t, f, deployment, "succeeded")
	if a, b := upstream.ManagedWrites(); a != 1 || b != 1 ||
		upstream.Posts() != 1 {
		t.Fatalf(
			"unexpected write counts: repos=%d apps=%d syncs=%d",
			a,
			b,
			upstream.Posts(),
		)
	}
	row, err := f.h.repo.Queries.GetArgoPackageBundle(t.Context(), plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	chart := argoSourceRequest(
		t,
		f,
		source,
		"/charts/"+row.ChartName+"/"+row.ChartVersion+".tgz",
		password,
		200,
	)
	if argocd.Digest(chart) != plan.ChartSHA256 ||
		strings.Contains(row.ChartCiphertext, "private-workload-value") {
		t.Fatal("chart integrity or encryption failed")
	}
	f.changePackage("file:" + argoWorkloadZIP(t, "second-private-value"))
	second := verificationRelease(t, f, "2.0.0")
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/argocd/application-plan",
			map[string]int64{"release_id": second.ID},
			200,
		),
		&plan,
	)
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(plan), 201),
		&deployment,
	)
	settleArgoPackage(t, f, deployment, "succeeded")
	if a, b := upstream.ManagedWrites(); a != 1 || b != 2 ||
		upstream.Posts() != 2 {
		t.Fatalf(
			"update did not retain source ownership: %d %d %d",
			a,
			b,
			upstream.Posts(),
		)
	}
	if old := argoSourceRequest(t, f, source, "/charts/"+row.ChartName+"/"+row.ChartVersion+".tgz", password, 200); !bytes.Equal(
		old,
		chart,
	) {
		t.Fatal("old source revision changed")
	}
}

func TestArgoPackageRejectsInvalidServiceNamesAPIE2E(t *testing.T) {
	for _, name := range []string{"web.frontend", strings.Repeat("a", 64)} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
			f := newArtifactE2E(t)
			upstream := argocdtest.NewManaged(t)
			setupArgoPackage(t, f, upstream)
			filename := argoWorkloadZIP(
				t,
				"private-workload-value\n---\napiVersion: v1\nkind: Service\nmetadata:\n  name: "+name+"\n",
			)
			f.changePackage("file:" + filename)
			release := verificationRelease(t, f, "invalid-service")
			body := f.api(t, "POST", f.base()+"/argocd/application-plan",
				map[string]int64{"release_id": release.ID}, 422)
			if !bytes.Contains(body, []byte("Service names")) {
				t.Fatalf("unexpected validation error: %s", body)
			}
			if a, b := upstream.ManagedWrites(); a != 0 || b != 0 ||
				upstream.Posts() != 0 {
				t.Fatal("invalid Service caused an ArgoCD write")
			}
		})
	}
}

func TestArgoPackageUncertainWriteRecoveryAPIE2E(t *testing.T) {
	for _, test := range []struct {
		mode                     string
		cancel                   bool
		applicationWrites, syncs int
	}{
		{"drop-repository", false, 1, 1},
		{"drop-config", false, 1, 1},
		{"drop", false, 1, 1},
		{"drop-repository", true, 0, 0},
		{"drop-config", true, 1, 0},
		{"drop-config-legacy", true, 1, 0},
		{"drop-config-unwritten", true, 1, 0},
		{"drop", true, 1, 1},
	} {
		t.Run(
			fmt.Sprintf("%s/cancel=%t", test.mode, test.cancel),
			func(t *testing.T) {
				testArgoPackageUncertainWriteRecovery(
					t,
					test.mode,
					test.cancel,
					test.applicationWrites,
					test.syncs,
				)
			},
		)
	}
}

func testArgoPackageUncertainWriteRecovery(
	t *testing.T,
	mode string,
	cancel bool,
	applicationWrites, syncs int,
) {
	t.Helper()
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	setupArgoPackage(t, f, upstream)
	if mode == "drop-config-unwritten" {
		configureVerification(t, f, "bash", "exit 42", 10)
	}
	release := verificationRelease(t, f, "recovery")
	var plan repository.ArgoPackagePlan
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/argocd/application-plan",
			map[string]int64{"release_id": release.ID},
			200,
		),
		&plan,
	)
	upstream.SetMode(mode)
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/argocd/sync",
			argoPackageInput(plan),
			201,
		),
		&deployment,
	)
	waitArgoPackageUncertainWrite(t, f, deployment)
	if mode == "drop-config-legacy" {
		simulateLegacyApplicationCreate(t, f, upstream, deployment.ID)
	}
	want := "succeeded"
	if cancel {
		if mode == "drop-config" {
			assertUnconfirmedCreateRequiresProof(t, f, upstream, deployment)
		}
		if mode == "drop-config-unwritten" {
			// An earlier status read can finish after a newer write claim.
			_, err := f.h.repo.Queries.UpdateArgoSyncObservation(
				t.Context(), db.UpdateArgoSyncObservationParams{
					DeploymentID: deployment.ID, State: "uncertain",
					Phase: "Checking source registration",
				},
			)
			if err != nil {
				t.Fatal(err)
			}
		}
		status := cancelArgoDeploymentAPI(t, f, deployment.ID)
		if mode == "drop-config-unwritten" && status != "cancelled" {
			t.Fatalf(
				"expected the Cancel API to return cancelled, got %q",
				status,
			)
		}
		if mode == "drop-config-legacy" {
			assertArgoCancellationUnconfirmed(t, f, deployment.ID, status)
		}
		want = "cancelled"
	}
	resumed := runner.New(f.h.repo, runner.NewLogBroker())
	t.Cleanup(resumed.KillAll)
	settleArgoPackage(t, f, deployment, want, resumed)
	if a, b := upstream.ManagedWrites(); a != 1 ||
		b != applicationWrites || upstream.Posts() != syncs {
		t.Fatalf(
			"ambiguous write was repeated: %d %d %d",
			a,
			b,
			upstream.Posts(),
		)
	}
	if cancel && strings.HasPrefix(mode, "drop-config") {
		// A new approval can deploy even if the cancelled create reached ArgoCD.
		upstream.SetMode("")
		if mode == "drop-config" {
			assertCancelledCreateProof(t, f, upstream, deployment, release.ID)
		}
		if mode == "drop-config-unwritten" {
			check, err := f.h.repo.Queries.GetDeploymentVerification(
				t.Context(),
				deployment.ID,
			)
			if err != nil || check.Status != "cancelled" ||
				!check.FinishedAt.Valid {
				t.Fatalf(
					"verification did not finish with cancellation: %v",
					err,
				)
			}
			configureVerification(t, f, "", "", 10)
		}
		plan := prepareArgoPackage(t, f, release.ID)
		var retry db.Deployment
		decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
			argoPackageInput(plan), 201), &retry)
		settleArgoPackage(t, f, retry, "succeeded", resumed)
		if upstream.Posts() != 1 {
			t.Fatal("only the new deployment may sync")
		}
	}
}

func assertUnconfirmedCreateRequiresProof(
	t *testing.T, f *artifactE2E, upstream *argocdtest.Fixture,
	deployment db.Deployment,
) {
	t.Helper()
	const annotation = "durpdeploy.io/configuration"
	var proof any
	upstream.Edit(func(app map[string]any) {
		annotations := app["metadata"].(map[string]any)["annotations"].(map[string]any)
		proof = annotations[annotation]
		delete(annotations, annotation)
	})
	pollArgoNow(t, f, deployment, f.h.runner)
	op, err := f.h.repo.Queries.GetArgoPackageOperation(
		t.Context(),
		deployment.ID,
	)
	if err != nil || op.Phase != "application_writing" {
		t.Fatalf("unproven Application was accepted: %s (%v)", op.Phase, err)
	}
	upstream.Edit(func(app map[string]any) {
		app["metadata"].(map[string]any)["annotations"].(map[string]any)[annotation] = proof
	})
}

func simulateLegacyApplicationCreate(
	t *testing.T, f *artifactE2E, upstream *argocdtest.Fixture, id int64,
) {
	t.Helper()
	request, err := f.h.repo.Queries.GetArgoSyncRequest(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.h.repo.DB.ExecContext(
		t.Context(),
		"UPDATE argocd_package_operations SET write_uid = '' WHERE deployment_id = ?",
		id,
	)
	if err != nil {
		t.Fatal(err)
	}
	upstream.Edit(func(app map[string]any) {
		app["metadata"].(map[string]any)["annotations"].(map[string]any)["durpdeploy.io/configuration"] = request.OperationKey
	})
}

func assertCancelledCreateProof(
	t *testing.T, f *artifactE2E, upstream *argocdtest.Fixture,
	deployment db.Deployment, releaseID int64,
) {
	t.Helper()
	request, err := f.h.repo.Queries.GetArgoSyncRequest(
		t.Context(),
		deployment.ID,
	)
	if err != nil || request.Phase != "Application creation cancelled" {
		t.Fatalf(
			"missing durable cancellation of the Application create: %v",
			err,
		)
	}
	const annotation = "durpdeploy.io/configuration"
	var original any
	upstream.Edit(func(app map[string]any) {
		annotations := app["metadata"].(map[string]any)["annotations"].(map[string]any)
		original = annotations[annotation]
		annotations[annotation] = request.OperationKey
	})
	f.api(t, "POST", f.base()+"/argocd/application-plan",
		map[string]int64{"release_id": releaseID}, 409)
	upstream.Edit(func(app map[string]any) {
		app["metadata"].(map[string]any)["annotations"].(map[string]any)[annotation] = original
	})
	f.changePackage("file:" + argoWorkloadZIP(t, "another-package"))
	other := verificationRelease(t, f, "another-package")
	response := f.api(t, "POST", f.base()+"/argocd/application-plan",
		map[string]int64{"release_id": other.ID}, 409)
	if !strings.Contains(string(response), "Deploy the original package") {
		t.Fatal(
			"a different package did not report how to reconnect the Application",
		)
	}
	f.changePackage("file:" + argoWorkloadZIP(t, "private-workload-value"))
}

func waitArgoPackageUncertainWrite(
	t *testing.T,
	f *artifactE2E,
	deployment db.Deployment,
) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pollArgoNow(t, f, deployment, f.h.runner)
		request, err := f.h.repo.Queries.GetArgoSyncRequest(
			t.Context(),
			deployment.ID,
		)
		if err != nil {
			t.Fatal(err)
		}
		if request.State == "uncertain" &&
			!f.h.runner.Broker().DeploymentActive(deployment.ID) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("fixture did not reach an uncertain write")
}

func cancelArgoDeploymentAPI(t *testing.T, f *artifactE2E, id int64) string {
	t.Helper()
	var result struct {
		Status string `json:"status"`
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			fmt.Sprintf("/api/v1/deployments/%d/cancel", id),
			nil,
			200,
		),
		&result,
	)
	return result.Status
}

func assertArgoCancellationUnconfirmed(
	t *testing.T, f *artifactE2E, id int64, cancelStatus string,
) {
	t.Helper()
	var record repository.ArgoSyncRecord
	path := fmt.Sprintf("%s/argocd/syncs/%d", f.base(), id)
	decodeLifecycleTest(t, f.api(t, "GET", path, nil, 200), &record)
	if cancelStatus != "running" || record.Status != "running" ||
		record.State != "uncertain" || !record.CancellationRequested {
		t.Fatal("unconfirmed Application write lost its queue hold")
	}
}

func TestArgoPackageCancelWaitsForApplicationUpdateAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "initial-package")
	plan := prepareArgoPackage(t, f, release.ID)
	var first db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &first)
	settleArgoPackage(t, f, first, "succeeded")

	f.changePackage("file:" + argoWorkloadZIP(t, "cancelled-update"))
	release = verificationRelease(t, f, "updated-package")
	plan = prepareArgoPackage(t, f, release.ID)
	upstream.SetMode("drop-config")
	var update db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &update)
	waitArgoPackageUncertainWrite(t, f, update)
	status := cancelArgoDeploymentAPI(t, f, update.ID)
	assertArgoCancellationUnconfirmed(t, f, update.ID, status)
	settleArgoPackage(t, f, update, "cancelled")
	if upstream.Posts() != 1 {
		t.Fatal("the cancelled update started synchronization")
	}
}

func prepareArgoPackage(
	t *testing.T,
	f *artifactE2E,
	releaseID int64,
) repository.ArgoPackagePlan {
	t.Helper()
	var plan repository.ArgoPackagePlan
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/argocd/application-plan",
			map[string]int64{"release_id": releaseID},
			200,
		),
		&plan,
	)
	return plan
}

func requireArgoPackageApproval(t *testing.T, f *artifactE2E) {
	t.Helper()
	var lifecycle struct {
		ID int64 `json:"id"`
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			"/api/v1/lifecycles",
			map[string]string{"name": "Package approval"},
			201,
		),
		&lifecycle,
	)
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/lifecycles/%d/stages", lifecycle.ID),
		map[string]any{
			"environment_id":    f.environment.ID,
			"requires_approval": true,
		},
		201,
	)
	f.api(
		t,
		"PUT",
		f.base(),
		map[string]any{"name": f.project.Name, "lifecycle_id": lifecycle.ID},
		200,
	)
}

func TestArgoPackageRecoversCreateThatAppearsDuringRetryAPIE2E(t *testing.T) {
	for _, rejected := range []bool{false, true} {
		t.Run(fmt.Sprintf("rejected=%t", rejected), func(t *testing.T) {
			testArgoPackageRecoversLateCreate(t, rejected)
		})
	}
}

func testArgoPackageRecoversLateCreate(t *testing.T, rejected bool) {
	t.Helper()
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "1.0.0")
	plan := prepareArgoPackage(t, f, release.ID)
	upstream.SetMode("drop-config")
	var first, retry db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &first)
	waitArgoPackageUncertainWrite(t, f, first)
	if cancelArgoDeploymentAPI(t, f, first.ID) != "cancelled" {
		t.Fatal("the initial deployment did not cancel")
	}
	var late map[string]any
	upstream.Edit(func(app map[string]any) { late = app })
	upstream.SetApplication(nil)
	plan = prepareArgoPackage(t, f, release.ID)
	upstream.SetMode("drop-config-unwritten")
	if rejected {
		upstream.SetLateApplication(late)
	}
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &retry)
	if !rejected {
		waitArgoPackageUncertainWrite(t, f, retry)
		upstream.SetApplication(late)
	}
	settleArgoPackage(t, f, retry, "succeeded")
	if _, writes := upstream.ManagedWrites(); writes != 2 ||
		upstream.Posts() != 1 {
		t.Fatal("the late create was rewritten or synchronized twice")
	}
}

func TestArgoPackageApprovalQueueAndImmutabilityAPIE2E(t *testing.T) {
	t.Run("advance the managed Application", func(t *testing.T) {
		testArgoPackageApprovalQueue(t, false)
	})
	t.Run(
		"require a fresh review to replace a deleted Application",
		func(t *testing.T) {
			testArgoPackageApprovalQueue(t, true)
		},
	)
}

func TestArgoPackageRecreatesDeletedReconnectAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	setupArgoPackage(t, f, upstream)
	requireArgoPackageApproval(t, f)
	release := verificationRelease(t, f, "cancelled-create")
	plan := prepareArgoPackage(t, f, release.ID)
	var first, reconnect, replacement db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &first)
	upstream.SetMode("drop-config")
	f.api(t, "POST", fmt.Sprintf("/api/v1/deployments/%d/approve", first.ID),
		nil, 200)
	waitArgoPackageUncertainWrite(t, f, first)
	if status := cancelArgoDeploymentAPI(t, f, first.ID); status != "cancelled" {
		t.Fatalf("expected cancelled first deployment, got %q", status)
	}

	upstream.SetMode("")
	plan = prepareArgoPackage(t, f, release.ID)
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &reconnect)
	if reconnect.Status != "pending_approval" || plan.Action != "update" {
		t.Fatal(
			"the reconnect must bind the existing Application before approval",
		)
	}
	upstream.SetApplication(nil)
	plan = prepareArgoPackage(t, f, release.ID)
	if plan.Action != "create" {
		t.Fatal("a deleted Application with a pinned UID must be recreated")
	}
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &replacement)
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/approve", replacement.ID),
		nil,
		200,
	)
	settleArgoPackage(t, f, replacement, "succeeded")
	if _, writes := upstream.ManagedWrites(); writes != 2 ||
		upstream.Posts() != 1 {
		t.Fatal("the replacement must create and sync once")
	}
}

func testArgoPackageApprovalQueue(t *testing.T, removeApplication bool) {
	t.Helper()
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	settings := setupArgoPackage(t, f, upstream)
	requireArgoPackageApproval(t, f)
	firstRelease := verificationRelease(t, f, "first")
	first := prepareArgoPackage(t, f, firstRelease.ID)
	var a, b db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(first), 201),
		&a,
	)
	f.changePackage("file:" + argoWorkloadZIP(t, "changed-package-value"))
	secondRelease := verificationRelease(t, f, "second")
	second := prepareArgoPackage(t, f, secondRelease.ID)
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/argocd/sync",
			argoPackageInput(second),
			201,
		),
		&b,
	)
	if a.Status != "pending_approval" || b.Status != "pending_approval" {
		t.Fatal("package requests bypassed approval")
	}
	var stale db.Deployment
	if removeApplication {
		stalePlan := prepareArgoPackage(t, f, secondRelease.ID)
		decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
			argoPackageInput(stalePlan), 201), &stale)
	}
	if x, y := upstream.ManagedWrites(); x != 0 || y != 0 ||
		upstream.Posts() != 0 {
		t.Fatal("unapproved package caused external writes")
	}
	row, err := f.h.repo.Queries.GetArgoPackageBundle(t.Context(), first.ID)
	if err != nil || row.Published != 0 {
		t.Fatal("unapproved source was published")
	}
	// Credential-only saves invalidate unsubmitted plans, while admitted inputs stay frozen.
	f.api(
		t,
		"PUT",
		f.base()+"/argocd/application",
		repository.ArgoPackageInput{
			Config:        upstream.Config,
			Revision:      settings.Connection.Revision,
			EnvironmentID: f.environment.ID,
			ManifestPath:  "manifests",
			Destination:   first.Destination,
		},
		200,
	)
	f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(second), 409)
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/approve", a.ID),
		nil,
		200,
	)
	settleArgoPackage(t, f, a, "succeeded")
	// An unsubmitted absence checkpoint cannot adopt the Application created by a prior request.
	f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(first), 409)
	var original map[string]any
	if removeApplication {
		upstream.Edit(func(app map[string]any) { original = app })
		upstream.SetApplication(nil)
	}
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/approve", b.ID),
		nil,
		200,
	)
	if removeApplication {
		settleArgoPackage(t, f, b, "failed")
		if _, writes := upstream.ManagedWrites(); writes != 1 ||
			upstream.Posts() != 1 {
			t.Fatal("queued deployment tried to replace the bound Application")
		}
		verifyArgoPackageRecreation(t, f, upstream, secondRelease.ID, original)
		f.api(
			t,
			"POST",
			fmt.Sprintf("/api/v1/deployments/%d/approve", stale.ID),
			nil,
			200,
		)
		settleArgoPackage(t, f, stale, "failed")
		if _, writes := upstream.ManagedWrites(); writes != 2 ||
			upstream.Posts() != 2 {
			t.Fatal(
				"an older pending approval was applied to the replacement UID",
			)
		}
		return
	}
	settleArgoPackage(t, f, b, "succeeded")
	if x, y := upstream.ManagedWrites(); x != 1 || y != 2 ||
		upstream.Posts() != 2 {
		t.Fatalf(
			"queued deployment writes: repositories=%d applications=%d syncs=%d",
			x,
			y,
			upstream.Posts(),
		)
	}
	source, err := f.h.repo.Queries.GetArgoPackageSource(
		t.Context(),
		f.project.ID,
	)
	if err != nil {
		t.Fatalf("get Argo package source: %v", err)
	}
	chart, err := f.h.repo.ArgoSourceChart(
		t.Context(),
		source,
		row.ChartName,
		row.ChartVersion,
	)
	if err != nil || argocd.Digest(chart) != first.ChartSHA256 {
		t.Fatal("accepted package changed with upstream ZIP")
	}
}

func verifyArgoPackageRecreation(
	t *testing.T, f *artifactE2E, upstream *argocdtest.Fixture, releaseID int64,
	original map[string]any,
) {
	t.Helper()
	upstream.SetMode("application-get-forbidden")
	f.api(t, "POST", f.base()+"/argocd/application-plan",
		map[string]int64{"release_id": releaseID}, 422)
	upstream.SetMode("")
	plan := prepareArgoPackage(t, f, releaseID)
	if plan.Action != "create" {
		t.Fatalf("expected a new Application, got %q", plan.Action)
	}
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	if _, writes := upstream.ManagedWrites(); deployment.Status != "pending_approval" ||
		writes != 1 {
		t.Fatal("replacement bypassed deployment approval")
	}
	upstream.SetApplication(original)
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/approve", deployment.ID),
		nil,
		200,
	)
	settleArgoPackage(t, f, deployment, "failed")
	if _, writes := upstream.ManagedWrites(); writes != 1 ||
		upstream.Posts() != 1 {
		t.Fatal("replacement deployment wrote to the restored Application")
	}
	upstream.SetApplication(nil)
	plan = prepareArgoPackage(t, f, releaseID)
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	upstream.SetMode("drop-config")
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/approve", deployment.ID),
		nil,
		200,
	)
	waitArgoPackageUncertainWrite(t, f, deployment)
	if status := cancelArgoDeploymentAPI(t, f, deployment.ID); status != "cancelled" {
		t.Fatalf(
			"expected cancellation after a lost create response, got %q",
			status,
		)
	}
	if _, writes := upstream.ManagedWrites(); writes != 2 ||
		upstream.Posts() != 1 {
		t.Fatal("a cancelled recreation was retried or allowed to sync")
	}
	upstream.SetMode("")
	plan = prepareArgoPackage(t, f, releaseID)
	if plan.Action != "update" {
		t.Fatal(
			"fresh review did not use the proven result of the cancelled create",
		)
	}
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	const proofAnnotation = "durpdeploy.io/configuration"
	var proof any
	upstream.Edit(func(app map[string]any) {
		annotations := app["metadata"].(map[string]any)["annotations"].(map[string]any)
		proof = annotations[proofAnnotation]
		delete(annotations, proofAnnotation)
	})
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/approve", deployment.ID),
		nil,
		200,
	)
	settleArgoPackage(t, f, deployment, "failed")
	if _, writes := upstream.ManagedWrites(); writes != 2 ||
		upstream.Posts() != 1 {
		t.Fatal("recovery wrote to an Application with changed creation proof")
	}
	upstream.Edit(func(app map[string]any) {
		app["metadata"].(map[string]any)["annotations"].(map[string]any)[proofAnnotation] = proof
	})
	plan = prepareArgoPackage(t, f, releaseID)
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/approve", deployment.ID),
		nil,
		200,
	)
	settleArgoPackage(t, f, deployment, "succeeded")
	if _, writes := upstream.ManagedWrites(); writes != 2 ||
		upstream.Posts() != 2 {
		t.Fatal("expected exactly one replacement create and sync")
	}
	if plan := prepareArgoPackage(t, f, releaseID); plan.Action != "update" {
		t.Fatal("the replacement UID is not bound for subsequent deployments")
	}
}

func TestArgoPackageRejectsChangedApplicationAPIE2E(t *testing.T) {
	for _, change := range []string{"owner", "uid", "source", "automation"} {
		t.Run(change, func(t *testing.T) {
			t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
			f := newArtifactE2E(t)
			upstream := argocdtest.NewManaged(t)
			setupArgoPackage(t, f, upstream)
			firstRelease := verificationRelease(t, f, "initial")
			first := prepareArgoPackage(t, f, firstRelease.ID)
			var deployment db.Deployment
			decodeLifecycleTest(
				t,
				f.api(
					t,
					"POST",
					f.base()+"/argocd/sync",
					argoPackageInput(first),
					201,
				),
				&deployment,
			)
			settleArgoPackage(t, f, deployment, "succeeded")
			requireArgoPackageApproval(t, f)
			second := prepareArgoPackage(t, f, firstRelease.ID)
			decodeLifecycleTest(
				t,
				f.api(
					t,
					"POST",
					f.base()+"/argocd/sync",
					argoPackageInput(second),
					201,
				),
				&deployment,
			)
			upstream.Edit(func(app map[string]any) {
				metadata := app["metadata"].(map[string]any)
				spec := app["spec"].(map[string]any)
				switch change {
				case "owner":
					metadata["annotations"].(map[string]any)["durpdeploy.io/owner"] = "foreign"
				case "uid":
					metadata["uid"] = "recreated"
				case "source":
					spec["source"].(map[string]any)["targetRevision"] = "unapproved"
				case "automation":
					spec["syncPolicy"].(map[string]any)["automated"] = map[string]any{
						"enabled": true,
					}
				}
			})
			f.api(
				t,
				"POST",
				fmt.Sprintf("/api/v1/deployments/%d/approve", deployment.ID),
				nil,
				200,
			)
			settleArgoPackage(t, f, deployment, "failed")
			if x, y := upstream.ManagedWrites(); x != 1 || y != 1 ||
				upstream.Posts() != 1 {
				t.Fatal("changed Application was overwritten or synchronized")
			}
		})
	}
}

func TestArgoPackageCancelAndRejectionAPIE2E(t *testing.T) {
	for _, mode := range []string{
		"cancel", "reject-project", "project-present",
		"controller-namespace-changed", "reject-repository", "reject-config",
	} {
		t.Run(mode, func(t *testing.T) {
			testArgoPackageCancelAndRejection(t, mode)
		})
	}
}

func testArgoPackageCancelAndRejection(t *testing.T, mode string) {
	t.Helper()
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	missingAppProject := mode == "cancel" || mode == "reject-project" ||
		mode == "project-present" || mode == "controller-namespace-changed"
	if missingAppProject {
		upstream.RemoveAppProject()
	}
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "rejection")
	plan := prepareArgoPackage(t, f, release.ID)
	input := argoPackageInput(plan)
	input.EnvironmentID++
	f.api(t, "POST", f.base()+"/argocd/sync", input, 409)
	upstream.SetMode(mode)
	if mode == "controller-namespace-changed" {
		upstream.SetControllerNamespace("moved-controller")
	}
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/argocd/sync",
			argoPackageInput(plan),
			201,
		),
		&deployment,
	)
	want := "failed"
	if mode == "cancel" {
		f.api(
			t,
			"POST",
			fmt.Sprintf("/api/v1/deployments/%d/cancel", deployment.ID),
			nil,
			200,
		)
		want = "cancelled"
	} else if missingAppProject {
		approveArgoPackageBootstrap(t, f, upstream, deployment)
	}
	settleArgoPackage(t, f, deployment, want)
	if mode == "cancel" {
		request, err := f.h.repo.Queries.GetArgoSyncRequest(
			t.Context(),
			deployment.ID,
		)
		if err != nil || request.State != "ready" {
			t.Fatalf(
				"cancelled before approval must leave an unstarted request: %v",
				err,
			)
		}
	}
	if upstream.Posts() != 0 {
		t.Fatal("rejected or cancelled request reached sync")
	}
	if missingAppProject {
		if x, y := upstream.ManagedWrites(); x != 0 || y != 0 {
			t.Fatal(
				"cancelled or rejected AppProject setup reached later writes",
			)
		}
		expectedProjectWrites := 0
		if mode == "reject-project" {
			expectedProjectWrites = 1
		}
		if upstream.AppProjectWrites() != expectedProjectWrites {
			t.Fatal("unexpected AppProject creation attempts")
		}
	}
}
