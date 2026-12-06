//go:build e2e

package api_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/repository"
)

func argoOnboardingRedirect(
	t *testing.T,
	f *artifactE2E,
	path string,
	form url.Values,
) string {
	t.Helper()
	form.Set("csrf_token", f.csrf)
	req, err := http.NewRequestWithContext(
		t.Context(),
		"POST",
		f.baseURL+path,
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "session", Value: f.session})
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("onboarding redirect returned %d", response.StatusCode)
	}
	return response.Header.Get("Location")
}

func argoConnectionDraft(
	f *artifactE2E,
	upstream *argocdtest.Fixture,
) url.Values {
	return url.Values{
		"revision":       {"0"},
		"environment_id": {fmt.Sprint(f.environment.ID)},
		"url":            {upstream.Config.URL},
		"argo_project":   {upstream.Config.Project},
		"app_namespace":  {upstream.Config.AppNamespace},
		"application":    {upstream.Config.Application},
		"ca": {
			upstream.Config.CA,
		}, "token": {upstream.Config.Token},
	}
}

func TestArgoConnectionDraftRecoveryAPIWebE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	web := fmt.Sprintf("/projects/%d/argocd", f.project.ID)
	instance, credential := registerTestArgoInstance(
		t, f, upstream.Config, "Draft recovery",
	)
	identity := testArgoInstanceIdentity(upstream.Config, "application-dev")
	valid := grantTestArgoInstance(t, f, instance, credential, f.project.ID,
		f.environment.ID, identity)
	identity.Name = "misspelled-application"
	unavailable := grantTestArgoInstance(
		t,
		f,
		instance,
		credential,
		f.project.ID,
		f.environment.ID,
		identity,
	)
	draft := url.Values{
		"revision": {"0"}, "environment_id": {fmt.Sprint(f.environment.ID)},
		"instance_target_id": {unavailable.ID},
	}
	f.session = argoTargetMaintainerSession(t, f)
	f.csrf = "member-role-csrf"
	page := f.web(t, "POST", web+"/connection", draft, 422)
	selected := fmt.Sprintf(`value="%d" selected`, f.environment.ID)
	selectedGrant := fmt.Sprintf(`value="%s" selected`, unavailable.ID)
	if !strings.Contains(page, selected) ||
		!strings.Contains(page, selectedGrant) ||
		strings.Contains(page, argocdtest.Token) {
		t.Fatal("connection error lost the target selection or exposed a token")
	}
	if body := f.api(t, "GET", f.base()+"/argocd/connection", nil, 200); strings.TrimSpace(
		string(body),
	) != "null" {
		t.Fatal("rejected draft persisted a connection")
	}
	draft.Set("instance_target_id", valid.ID)
	f.web(t, "POST", web+"/connection", draft, 303)
	var connection repository.ArgoConnection
	decodeLifecycleTest(
		t,
		f.api(t, "GET", f.base()+"/argocd/connection", nil, 200),
		&connection,
	)
	if connection.GrantID != valid.ID ||
		connection.EnvironmentID != f.environment.ID ||
		connection.Application.Name != upstream.Config.Application {
		t.Fatal("corrected draft saved another binding")
	}
	draft.Set("revision", "0")
	stale := f.web(t, "POST", web+"/connection", draft, 409)
	if !strings.Contains(stale, `name="revision" value="0"`) {
		t.Fatal("recovery silently advanced the stale connection revision")
	}
}

func TestArgoOnboardingDeploymentAPIWebE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	web := fmt.Sprintf("/projects/%d", f.project.ID)
	list := f.web(t, "GET", web+"/releases", nil, 200)
	if !strings.Contains(list, `href="`+web+`/releases/new"`) ||
		!strings.Contains(list, web+"/argocd/release-context") {
		t.Fatal("linked-project releases lost creation or Application context")
	}
	form := f.web(t, "GET", web+"/releases/new", nil, 200)
	if strings.Contains(form, "Attached packages are pulled") ||
		!strings.Contains(form, "Create release label") {
		t.Fatal("linked-project release form used script package guidance")
	}
	page := f.web(t, "GET", web+"/argocd/sync", nil, 200)
	if !strings.Contains(page, "Create your first release label") ||
		strings.Contains(page, ">Request Sync<") {
		t.Fatal("empty project offered an unusable sync submission")
	}
	created := argoOnboardingRedirect(t, f, web+"/releases", url.Values{
		"version":   {"first-argocd"},
		"return_to": {repository.ArgoSyncOperation},
	})
	var catalogue struct {
		Items []db.Release `json:"items"`
	}
	decodeLifecycleTest(
		t,
		f.api(t, "GET", f.base()+"/releases", nil, 200),
		&catalogue,
	)
	if len(catalogue.Items) != 1 {
		t.Fatal("first release was not created")
	}
	release := catalogue.Items[0]
	target := fmt.Sprintf("%s/argocd/sync?release_id=%d", web, release.ID)
	if created != target {
		t.Fatal("first release did not return to Application confirmation")
	}
	selection := url.Values{
		"release_id":     {fmt.Sprint(release.ID)},
		"environment_id": {fmt.Sprint(f.environment.ID)},
	}
	review := fmt.Sprintf(
		"%s/deploy?operation=argocd&release_id=%d&environment_id=%d&review=1",
		web,
		release.ID,
		f.environment.ID,
	) + "#deployment-flow"
	if review != argoOnboardingRedirect(t, f, web+"/deploy", selection) {
		t.Fatal("default Deploy did not open review in the shared flow")
	}
	form = f.web(
		t,
		"GET",
		web+"/deploy?operation=argocd&release_id="+fmt.Sprint(release.ID),
		nil,
		200,
	)
	page = f.web(t, "GET", review, nil, 200)
	if !strings.Contains(form, `id="deploy-environment"`) ||
		!strings.Contains(form, "Run release scripts") ||
		!strings.Contains(page, argocdtest.Revision) || upstream.Posts() != 0 {
		t.Fatal("shared form did not review the source revision before syncing")
	}
	rows, err := f.h.repo.Queries.ListDeploymentsByRelease(
		t.Context(),
		release.ID,
	)
	if err != nil || len(rows) != 0 {
		t.Fatal("default Deploy created a substitute script deployment")
	}
	selection.Set("operation", "script")
	f.web(t, "POST", web+"/deploy", selection, 303)
	rows, err = f.h.repo.Queries.ListDeploymentsByRelease(
		t.Context(),
		release.ID,
	)
	if err != nil || len(rows) != 1 || rows[0].Operation != "script" {
		t.Fatal("explicit script operation is unavailable")
	}
	f.completion(t, rows[0].ID, events.DeploymentSucceeded)
	var scriptDeployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/deployments", map[string]int64{
			"release_id": release.ID, "environment_id": f.environment.ID,
		}, 201),
		&scriptDeployment,
	)
	if scriptDeployment.Operation != rows[0].Operation {
		t.Fatal("the generic deployment API changed its script operation")
	}
	f.completion(t, scriptDeployment.ID, events.DeploymentSucceeded)
	input := argoInput(t, f, release)
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", input, 201),
		&deployment,
	)
	f.completion(t, deployment.ID, events.DeploymentSucceeded)
	assertArgoOnboardingHistory(t, f, upstream, release, deployment)
	f.api(t, "DELETE", f.base()+"/argocd/connection?revision=1", nil, 204)
	page = f.web(t, "GET", review, nil, 409)
	if strings.Contains(page, `id="deploy-environment"`) {
		t.Fatal("stale ArgoCD review reopened the script deployment form")
	}
}

func assertArgoOnboardingHistory(
	t *testing.T,
	f *artifactE2E,
	upstream *argocdtest.Fixture,
	release db.Release,
	deployment db.Deployment,
) {
	t.Helper()
	var dashboard repository.ArgoDashboard
	decodeLifecycleTest(
		t,
		f.api(t, "GET", f.base()+"/argocd", nil, 200),
		&dashboard,
	)
	if upstream.Posts() != 1 || len(dashboard.History) != 1 ||
		dashboard.History[0].ReleaseVersion != release.Version ||
		dashboard.History[0].EnvironmentName != f.environment.Name {
		t.Fatal("sync history omitted its labels or included script work")
	}
	web := fmt.Sprintf("/projects/%d", f.project.ID)
	page := f.web(
		t,
		"GET",
		fmt.Sprintf("%s/argocd/release-context?release_id=%d", web, release.ID),
		nil,
		200,
	)
	for _, expected := range []string{
		"Latest Application sync for this release", "existing source", argocdtest.Revision,
		fmt.Sprintf("/deployments/%d", deployment.ID),
	} {
		if !strings.Contains(page, expected) {
			t.Fatalf("release context omitted %s", expected)
		}
	}
	if strings.Contains(page, "data-argo-no-sync") {
		t.Fatal("completed sync still displayed the unused-label state")
	}
}

func TestArgoUnusedReleaseContextAPIWebE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	var release db.Release
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/releases", map[string]string{
			"version": "label-without-sync",
		}, 201),
		&release,
	)
	path := fmt.Sprintf("/projects/%d/argocd/release-context", f.project.ID)
	page := f.web(t, "GET", fmt.Sprintf(
		"%s?release_id=%d", path, release.ID,
	), nil, 200)
	if !strings.Contains(page, "data-argo-no-sync") {
		t.Fatal("unused label omitted its explicit synchronization state")
	}
	list := f.web(t, "GET", path, nil, 200)
	if strings.Contains(list, "data-argo-no-sync") {
		t.Fatal("release list claimed a selected label had no sync")
	}
	var dashboard repository.ArgoDashboard
	decodeLifecycleTest(
		t,
		f.api(t, "GET", f.base()+"/argocd", nil, 200),
		&dashboard,
	)
	if len(dashboard.History) != 0 || upstream.Posts() != 0 {
		t.Fatal("creating or reading a label submitted synchronization")
	}
}

func TestArgoReleaseReturnTargetIsFixedAPIWebE2E(t *testing.T) {
	f := newArtifactE2E(t)
	web := fmt.Sprintf("/projects/%d", f.project.ID)
	location := argoOnboardingRedirect(t, f, web+"/releases", url.Values{
		"version": {
			"safe-return",
		}, "return_to": {"https://outside.example.test/"},
	})
	if location != web+"/releases" {
		t.Fatal("release return target accepted an arbitrary URL")
	}
	form := url.Values{
		"version":        {"invalid-return"},
		"return_to":      {repository.ArgoSyncOperation},
		"environment_id": {fmt.Sprint(f.environment.ID)},
	}
	path := web + "/releases"
	f.web(t, "POST", path, form, 404)
	f.web(t, "POST", path+"?environment_id="+fmt.Sprint(f.environment.ID+1),
		form, 409)
	if body := f.api(t, "GET", f.base()+"/releases", nil, 200); strings.Contains(
		string(body),
		"invalid-return",
	) {
		t.Fatal("release creation persisted an invalid Application target")
	}
}
