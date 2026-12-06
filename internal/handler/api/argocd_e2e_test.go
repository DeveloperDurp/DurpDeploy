//go:build e2e

package api_test

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/repository"
)

func saveArgoFixture(
	t *testing.T,
	f *artifactE2E,
	upstream *argocdtest.Fixture,
) repository.ArgoConnection {
	t.Helper()
	var connection repository.ArgoConnection
	input := struct {
		argocd.Config
		EnvironmentID int64 `json:"environment_id"`
	}{upstream.Config, f.environment.ID}
	decodeLifecycleTest(
		t,
		f.api(t, "PUT", f.base()+"/argocd/connection", input, 200),
		&connection,
	)
	return connection
}

func argoRelease(t *testing.T, f *artifactE2E) db.Release {
	t.Helper()
	f.api(t, "POST", f.base()+"/steps", map[string]string{
		"name": "Release scripts must not run", "script_body": "echo ARGO_RELEASE_SCRIPT_MUST_NOT_RUN; exit 97",
		"container_image": "harbor.durp.info/dockerhub/library/bash:5.2", "interpreter": "bash",
	}, 201)
	return verificationRelease(t, f, "argocd-1")
}

func argoInput(
	t *testing.T,
	f *artifactE2E,
	release db.Release,
) repository.ArgoSyncInput {
	t.Helper()
	var plan repository.ArgoSyncPlan
	decodeLifecycleTest(
		t,
		f.api(t, "GET", f.base()+"/argocd/sync-plan", nil, 200),
		&plan,
	)
	return repository.ArgoSyncInput{
		ReleaseID:          release.ID,
		EnvironmentID:      f.environment.ID,
		ConnectionRevision: plan.ConnectionRevision,
		Fingerprint:        plan.Fingerprint,
		Revisions:          plan.Snapshot.Revisions,
	}
}

func TestArgoConnectionAPIWebE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	upstream.Edit(func(app map[string]any) {
		spec := app["spec"].(map[string]any)
		sources := []any{spec["source"]}
		delete(spec, "source")
		spec["sources"] = sources
		status := app["status"].(map[string]any)
		sync := status["sync"].(map[string]any)
		sync["revisions"] = []string{argocdtest.Revision}
		sync["comparedTo"] = map[string]any{
			"source":  map[string]any{"repoURL": ""},
			"sources": sources, "destination": spec["destination"],
		}
		for _, kind := range []string{"Role", "RoleBinding"} {
			status["resources"] = append(
				status["resources"].([]any),
				map[string]any{
					"group": "rbac.authorization.k8s.io", "kind": kind,
					"name": "app:READER_role", "namespace": "application-dev", "status": "Synced",
				},
			)
		}
	})
	base := f.base() + "/argocd"
	web := fmt.Sprintf("/projects/%d/argocd", f.project.ID)
	f.api(t, "GET", base, nil, 200)
	f.api(t, "GET", base+"/connection", nil, 200)
	f.api(t, "POST", base+"/applications", upstream.Config, 200)
	connection := saveArgoFixture(t, f, upstream)
	f.api(
		t,
		"DELETE",
		fmt.Sprintf("/api/v1/environments/%d", f.environment.ID),
		nil,
		409,
	)
	assertArgoConnectionViews(t, f, connection)
	f.web(t, "POST", web+"/connection", url.Values{
		"environment_id": {fmt.Sprint(f.environment.ID)},
		"url": {
			upstream.Config.URL,
		}, "argo_project": {upstream.Config.Project}, "app_namespace": {"argocd"},
		"application": {
			"application",
		}, "ca": {strings.ReplaceAll(upstream.Config.CA, "\n", "\r\n")}, "revision": {"1"},
	}, 303)
	stale := map[string]any{
		"environment_id": f.environment.ID,
		"url":            upstream.Config.URL,
		"project":        upstream.Config.Project,
		"app_namespace":  "argocd",
		"application":    "application",
		"ca":             upstream.Config.CA,
		"token":          argocdtest.Token,
		"revision":       1,
	}
	f.api(t, "PUT", base+"/connection", stale, 409)
	release := argoRelease(t, f)
	f.web(t, "GET", web+"/sync", nil, 200)
	input := argoInput(t, f, release)
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", base+"/sync", input, 201),
		&deployment,
	)
	f.completion(t, deployment.ID, events.DeploymentSucceeded)
	if deployment.Operation != repository.ArgoSyncOperation ||
		upstream.Posts() != 1 {
		t.Fatal("wrong synchronization execution path")
	}
	logs := f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/deployments/%d/logs", deployment.ID),
		nil,
		200,
	)
	if strings.Contains(string(logs), "ARGO_RELEASE_SCRIPT_MUST_NOT_RUN") {
		t.Fatal("ArgoCD sync executed release scripts")
	}
	recordPath := fmt.Sprintf("%s/syncs/%d", base, deployment.ID)
	var record repository.ArgoSyncRecord
	decodeLifecycleTest(t, f.api(t, "GET", recordPath, nil, 200), &record)
	if record.State != "finished" || record.Phase != "Succeeded" ||
		record.Snapshot.Destination.Namespace != "application-dev" {
		t.Fatal("sync record lost its frozen destination or acknowledgement")
	}
	f.web(t, "GET", fmt.Sprintf("%s/syncs/%d", web, deployment.ID), nil, 200)
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/redeploy", deployment.ID),
		nil,
		409,
	)
	f.api(
		t,
		"DELETE",
		fmt.Sprintf("%s/releases/%d", f.base(), release.ID),
		nil,
		409,
	)
	f.api(t, "DELETE", f.base(), nil, 409)
	f.api(t, "DELETE", base+"/connection?revision=2", nil, 204)
	f.api(t, "GET", recordPath, nil, 200)
	if upstream.Posts() != 1 {
		t.Fatal("unlinking or reading a connection changed workloads")
	}
}

func assertArgoConnectionViews(
	t *testing.T,
	f *artifactE2E,
	connection repository.ArgoConnection,
) {
	t.Helper()
	base := f.base() + "/argocd"
	web := fmt.Sprintf("/projects/%d/argocd", f.project.ID)
	if connection.Application.Destination.Namespace != "application-dev" ||
		connection.Application.Namespace != "argocd" {
		t.Fatal("project did not link to the Application destination namespace")
	}
	for _, path := range []string{base, base + "/connection"} {
		body := f.api(t, "GET", path, nil, 200)
		if path == base && !strings.Contains(string(body), "app:READER_role") {
			t.Fatal("public API omitted valid RBAC resource names")
		}
		if strings.Contains(string(body), argocdtest.Token) ||
			strings.Contains(string(body), argocdtest.PrivateValue) {
			t.Fatal(
				"ArgoCD response disclosed credentials or private source values",
			)
		}
	}
	page := f.web(t, "GET", web, nil, 200)
	if !strings.Contains(page, "application-dev") ||
		!strings.Contains(page, "data-argo-destination") ||
		!strings.Contains(page, "app:READER_role") {
		t.Fatal("web destination is missing")
	}
	f.web(t, "GET", web+"/edit", nil, 200)
}

func TestArgoDestinationAndStaleStatusAPIWebE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	base := f.base() + "/argocd"
	upstream.Edit(func(app map[string]any) {
		app["status"].(map[string]any)["reconciledAt"] = time.Now().
			Add(-10 * time.Minute).
			UTC().
			Format(time.RFC3339)
	})
	var dashboard repository.ArgoDashboard
	decodeLifecycleTest(t, f.api(t, "GET", base, nil, 200), &dashboard)
	if !dashboard.Stale || dashboard.Application == nil ||
		dashboard.Application.Sync != "Unknown" ||
		dashboard.Application.Health != "Unknown" ||
		dashboard.CanSync {
		t.Fatal("stale observations appeared healthy")
	}
	upstream.Edit(func(app map[string]any) {
		app["spec"].(map[string]any)["destination"].(map[string]any)["namespace"] = "replacement"
	})
	f.api(t, "GET", base+"/sync-plan", nil, 409)
	decodeLifecycleTest(t, f.api(t, "GET", base, nil, 200), &dashboard)
	if dashboard.Connected || dashboard.CanSync ||
		dashboard.Application != nil {
		t.Fatal("changed destination remained usable")
	}
	if upstream.Posts() != 0 {
		t.Fatal("read requests synchronized resources")
	}
}

func TestArgoWebSyncIdempotencyE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	release := argoRelease(t, f)
	input := argoInput(t, f, release)
	form := url.Values{
		"release_id":     {fmt.Sprint(release.ID)},
		"environment_id": {fmt.Sprint(f.environment.ID)},
		"connection_revision": {
			fmt.Sprint(input.ConnectionRevision),
		},
		"fingerprint": {input.Fingerprint},
		"revisions": {
			strings.Join(input.Revisions, ","),
		},
		"request_key": {"d41c40db-3a3f-4a54-9c78-42308b25b232"},
	}
	path := fmt.Sprintf("/projects/%d/argocd/sync", f.project.ID)
	f.web(t, "POST", path, form, 303)
	f.web(t, "POST", path, form, 303)
	rows, err := f.h.repo.Queries.ListArgoSyncDeployments(
		t.Context(),
		db.ListArgoSyncDeploymentsParams{ProjectID: f.project.ID},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatal("web replay created another deployment")
	}
	f.completion(t, rows[0].ID, events.DeploymentSucceeded)
	if upstream.Posts() != 1 {
		t.Fatal("web replay submitted another ArgoCD operation")
	}
}

func TestArgoStalePlanAPIWebE2E(t *testing.T) {
	for _, change := range []string{"replacement-uid", "replacement-endpoint", "same-identity"} {
		t.Run(change, func(t *testing.T) {
			f := newArtifactE2E(t)
			upstream := argocdtest.New(t)
			saveArgoFixture(t, f, upstream)
			release := argoRelease(t, f)
			input := argoInput(t, f, release)
			f.api(
				t,
				"DELETE",
				f.base()+"/argocd/connection?revision=1",
				nil,
				204,
			)
			replacement := upstream
			if change == "replacement-uid" {
				upstream.Edit(func(app map[string]any) {
					app["metadata"].(map[string]any)["uid"] = "replacement-application"
				})
			} else if change == "replacement-endpoint" {
				replacement = argocdtest.New(t)
			}
			saveArgoFixture(t, f, replacement)
			f.api(t, "POST", f.base()+"/argocd/sync", input, 409)
			f.web(
				t,
				"POST",
				fmt.Sprintf("/projects/%d/argocd/sync", f.project.ID),
				url.Values{
					"release_id": {
						fmt.Sprint(input.ReleaseID),
					}, "environment_id": {fmt.Sprint(input.EnvironmentID)},
					"connection_revision": {
						fmt.Sprint(input.ConnectionRevision),
					}, "fingerprint": {input.Fingerprint},
					"revisions": {
						strings.Join(input.Revisions, ","),
					}, "request_key": {"2fca124b-59e3-4b37-ab17-ae2ec064c9d9"},
				},
				409,
			)
			rows, err := f.h.repo.Queries.ListArgoSyncDeployments(
				t.Context(),
				db.ListArgoSyncDeploymentsParams{ProjectID: f.project.ID},
			)
			if err != nil || len(rows) != 0 || upstream.Posts() != 0 ||
				replacement.Posts() != 0 {
				t.Fatal(
					"stale plan admitted or submitted a replacement Application",
				)
			}
			var deployment db.Deployment
			decodeLifecycleTest(
				t,
				f.api(
					t,
					"POST",
					f.base()+"/argocd/sync",
					argoInput(t, f, release),
					201,
				),
				&deployment,
			)
			f.completion(t, deployment.ID, events.DeploymentSucceeded)
			if replacement.Posts() != 1 {
				t.Fatal("fresh replacement plan could not synchronize")
			}
		})
	}
}

func TestArgoApprovalAndVerificationAPIWebE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	release := argoRelease(t, f)
	var lifecycle struct {
		ID int64 `json:"id"`
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			"/api/v1/lifecycles",
			map[string]string{"name": "ArgoCD approval"},
			201,
		),
		&lifecycle,
	)
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/lifecycles/%d/stages", lifecycle.ID),
		map[string]any{
			"environment_id": f.environment.ID, "requires_approval": true},
		201,
	)
	f.api(
		t,
		"PUT",
		f.base(),
		map[string]any{"name": f.project.Name, "lifecycle_id": lifecycle.ID},
		200,
	)
	f.api(
		t,
		"PUT",
		fmt.Sprintf("/api/v1/environments/%d", f.environment.ID),
		map[string]any{
			"name": f.environment.Name, "verification_type": "bash", "verification_target": "echo ARGO_ENVIRONMENT_VERIFIED",
			"verification_timeout_seconds": 30},
		200,
	)
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/argocd/sync",
			argoInput(t, f, release),
			201,
		),
		&deployment,
	)
	if deployment.Status != "pending_approval" || upstream.Posts() != 0 {
		t.Fatal("ArgoCD sync bypassed approval")
	}
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/approve", deployment.ID),
		nil,
		200,
	)
	f.completion(t, deployment.ID, events.DeploymentSucceeded)
	logs := string(
		f.api(
			t,
			"GET",
			fmt.Sprintf("/api/v1/deployments/%d/logs", deployment.ID),
			nil,
			200,
		),
	)
	if !strings.Contains(logs, "ARGO_ENVIRONMENT_VERIFIED") ||
		strings.Contains(logs, "ARGO_RELEASE_SCRIPT_MUST_NOT_RUN") ||
		upstream.Posts() != 1 {
		t.Fatal("sync did not run only the approved operation and verification")
	}
}

func TestArgoPermissionsAPIWebE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	release := argoRelease(t, f)
	input := argoInput(t, f, release)
	adminToken := f.token
	for _, role := range []string{"viewer", "deployer", "maintainer"} {
		t.Run(role, func(t *testing.T) {
			testArgoPermissionsRole(t, f, upstream, release, input, role)
		})
	}
	f.token = adminToken
	owner := seedAPIUser(t, f.h.repo, "argocd-ceiling@roles.test", "admin")
	tokenID, token := seedAPIToken(t, f.h.repo, owner.ID)
	if _, err := f.h.repo.ReplaceTokenScope(t.Context(), tokenID, repository.TokenScope{Scope: "scoped", Role: "viewer", ProjectIDs: []int64{f.project.ID}}); err != nil {
		t.Fatal(err)
	}
	f.token = token
	f.api(t, "GET", f.base()+"/argocd", nil, 200)
	f.api(t, "POST", f.base()+"/argocd/sync", input, 403)
	f.api(t, "PUT", f.base()+"/argocd/connection", upstream.Config, 403)
	f.api(t, "PUT", f.base()+"/argocd/application", upstream.Config, 403)
	f.api(
		t,
		"POST",
		f.base()+"/argocd/application-plan",
		map[string]int64{"release_id": release.ID},
		403,
	)
	other := seedProject(t, f.h.repo)
	f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/projects/%d/argocd", other.ID),
		nil,
		403,
	)
	f.token = adminToken
	rows, err := f.h.repo.Queries.ListArgoSyncDeployments(
		t.Context(),
		db.ListArgoSyncDeploymentsParams{ProjectID: f.project.ID},
	)
	if err != nil || len(rows) == 0 {
		t.Fatal("missing sync history")
	}
	f.api(
		t,
		"GET",
		fmt.Sprintf(
			"/api/v1/projects/%d/argocd/syncs/%d",
			other.ID,
			rows[0].ID,
		),
		nil,
		404,
	)
	if upstream.Posts() != 2 {
		t.Fatal("denied requests reached ArgoCD synchronization")
	}
}

func testArgoPermissionsRole(
	t *testing.T,
	f *artifactE2E,
	upstream *argocdtest.Fixture,
	release db.Release,
	input repository.ArgoSyncInput,
	role string,
) {
	t.Helper()
	user := seedAPIUser(t, f.h.repo, "argocd-"+role+"@roles.test", role)
	if err := f.h.repo.Queries.AddProjectMember(t.Context(), db.AddProjectMemberParams{ProjectID: f.project.ID, UserID: user.ID, Role: role}); err != nil {
		t.Fatal(err)
	}
	_, f.token = seedAPIToken(t, f.h.repo, user.ID)
	f.session = memberRoleSession(t, f.h, user.ID)
	f.csrf = "member-role-csrf"
	f.api(t, "GET", f.base()+"/argocd", nil, 200)
	if role != "maintainer" {
		f.api(
			t,
			"PUT",
			f.base()+"/argocd/application",
			upstream.Config,
			403,
		)
		packagePage := f.web(
			t,
			"GET",
			fmt.Sprintf(
				"/projects/%d/argocd/application",
				f.project.ID,
			),
			nil,
			200,
		)
		if strings.Contains(packagePage, `name="token"`) {
			t.Fatal("read-only package form rendered credential inputs")
		}
		f.api(
			t,
			"PUT",
			f.base()+"/argocd/connection",
			upstream.Config,
			403,
		)
		f.api(
			t,
			"POST",
			f.base()+"/argocd/applications",
			upstream.Config,
			403,
		)
		page := f.web(
			t,
			"GET",
			fmt.Sprintf("/projects/%d/argocd/edit", f.project.ID),
			nil,
			200,
		)
		if strings.Contains(page, `name="token"`) {
			t.Fatal("read-only form rendered credential inputs")
		}
	}
	if role == "viewer" {
		f.api(
			t,
			"POST",
			f.base()+"/argocd/application-plan",
			map[string]int64{"release_id": release.ID},
			403,
		)
		f.web(
			t,
			"POST",
			fmt.Sprintf(
				"/projects/%d/argocd/application",
				f.project.ID,
			),
			nil,
			403,
		)
		f.api(t, "GET", f.base()+"/argocd/sync-plan", nil, 403)
		f.api(t, "POST", f.base()+"/argocd/sync", input, 403)
		f.web(
			t,
			"POST",
			fmt.Sprintf("/projects/%d/argocd/connection", f.project.ID),
			nil,
			403,
		)
		permissions := permissionFixture{h: f.h, server: f.server}
		permissions.request(
			t,
			"POST",
			fmt.Sprintf("/projects/%d/argocd/connection", f.project.ID),
			"csrf_token=member-role-csrf",
			permissionCredentials{session: f.session},
			true,
			200,
		)
	} else {
		var deployment db.Deployment
		decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync", input, 201), &deployment)
		f.completion(t, deployment.ID, events.DeploymentSucceeded)
	}
}

func TestArgoApprovalRejectsChangedApplicationAPIE2E(t *testing.T) {
	for _, change := range []string{
		"uid", "destination", "source", "binding", "binding-return",
		"unlink-return", "credential",
	} {
		t.Run(change, func(t *testing.T) {
			testArgoApprovalRejectsChangedApplication(t, change)
		})
	}
}

func testArgoApprovalRejectsChangedApplication(t *testing.T, change string) {
	t.Helper()
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	release := argoRelease(t, f)
	var lifecycle struct {
		ID int64 `json:"id"`
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			"/api/v1/lifecycles",
			map[string]string{"name": "Revalidation"},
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
		map[string]any{
			"name":         f.project.Name,
			"lifecycle_id": lifecycle.ID,
		},
		200,
	)
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/argocd/sync",
			argoInput(t, f, release),
			201,
		),
		&deployment,
	)
	if deployment.Status != "pending_approval" {
		t.Fatal("sync did not wait for approval")
	}
	changeArgoApprovalFixture(t, f, upstream, change)
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/approve", deployment.ID),
		nil,
		200,
	)
	if change == "credential" {
		f.completion(t, deployment.ID, events.DeploymentSucceeded)
		if upstream.Posts() != 1 {
			t.Fatal("credential-only edit invalidated the approved binding")
		}
		return
	}
	f.completion(t, deployment.ID, events.DeploymentFailed)
	if upstream.Posts() != 0 {
		t.Fatal("changed Application reached the sync endpoint")
	}
	if change == "binding-return" || change == "unlink-return" {
		assertArgoQueueAfterInvalidation(t, f, upstream, release, deployment)
	}
}

func changeArgoApprovalFixture(
	t *testing.T,
	f *artifactE2E,
	upstream *argocdtest.Fixture,
	change string,
) {
	t.Helper()
	upstream.Edit(func(app map[string]any) {
		spec := app["spec"].(map[string]any)
		switch change {
		case "uid":
			app["metadata"].(map[string]any)["uid"] = "replacement"
		case "destination":
			spec["destination"].(map[string]any)["namespace"] = "replacement"
		case "source":
			spec["source"].(map[string]any)["path"] = "replacement"
		}
	})
	if change == "binding" || change == "binding-return" {
		var other db.Environment
		decodeLifecycleTest(
			t,
			f.api(
				t,
				"POST",
				"/api/v1/environments",
				map[string]string{"name": "changed-binding"},
				201,
			),
			&other,
		)
		input := struct {
			argocd.Config
			Revision      int64 `json:"revision"`
			EnvironmentID int64 `json:"environment_id"`
		}{upstream.Config, 0, other.ID}
		f.api(t, "DELETE", f.base()+"/argocd/connection?revision=1", nil, 204)
		f.api(t, "PUT", f.base()+"/argocd/connection", input, 200)
		if change == "binding-return" {
			f.api(
				t,
				"DELETE",
				f.base()+"/argocd/connection?revision=1",
				nil,
				204,
			)
			saveArgoFixture(t, f, upstream)
		}
	}
	if change == "credential" {
		f.web(
			t,
			"POST",
			fmt.Sprintf("/projects/%d/argocd/connection", f.project.ID),
			url.Values{
				"environment_id": {
					fmt.Sprint(f.environment.ID),
				}, "revision": {"1"},
				"url": {
					upstream.Config.URL,
				}, "argo_project": {upstream.Config.Project},
				"app_namespace": {
					upstream.Config.AppNamespace,
				}, "application": {upstream.Config.Application},
				"ca": {upstream.Config.CA},
			},
			303,
		)
	}
	if change == "unlink-return" {
		editor := f.web(
			t,
			"GET",
			fmt.Sprintf("/projects/%d/argocd/edit", f.project.ID),
			nil,
			200,
		)
		f.web(
			t,
			"POST",
			fmt.Sprintf(
				"/projects/%d/argocd/connection/delete",
				f.project.ID,
			),
			url.Values{
				"revision":       {"1"},
				"connection_key": {argoBrowserEditKey(t, editor)},
			},
			303,
		)
		saveArgoFixture(t, f, upstream)
	}
}

func assertArgoQueueAfterInvalidation(
	t *testing.T,
	f *artifactE2E,
	upstream *argocdtest.Fixture,
	release db.Release,
	deployment db.Deployment,
) {
	t.Helper()
	request, err := f.h.repo.Queries.GetArgoSyncRequest(
		t.Context(),
		deployment.ID,
	)
	if err != nil || request.State != "finished" {
		t.Fatal(
			"invalidated request did not reach its terminal state",
		)
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/argocd/sync",
			argoInput(t, f, release),
			201,
		),
		&deployment,
	)
	f.api(
		t,
		"POST",
		fmt.Sprintf(
			"/api/v1/deployments/%d/approve",
			deployment.ID,
		),
		nil,
		200,
	)
	f.completion(t, deployment.ID, events.DeploymentSucceeded)
	if upstream.Posts() != 1 {
		t.Fatal(
			"invalidated request kept the environment queue blocked",
		)
	}
}

func TestArgoEnvironmentBindingAPIWebE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	release := argoRelease(t, f)
	var weaker db.Environment
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			"/api/v1/environments",
			map[string]string{"name": "unapproved-stage"},
			201,
		),
		&weaker,
	)
	var lifecycle struct {
		ID int64 `json:"id"`
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			"/api/v1/lifecycles",
			map[string]string{"name": "Bound ArgoCD destination"},
			201,
		),
		&lifecycle,
	)
	stages := fmt.Sprintf("/api/v1/lifecycles/%d/stages", lifecycle.ID)
	f.api(
		t,
		"POST",
		stages,
		map[string]any{"environment_id": weaker.ID, "requires_approval": false},
		201,
	)
	f.api(
		t,
		"POST",
		stages,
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
	input := argoInput(t, f, release)
	input.EnvironmentID = weaker.ID
	f.api(t, "POST", f.base()+"/argocd/sync", input, 422)
	web := fmt.Sprintf("/projects/%d/argocd/sync", f.project.ID)
	form := url.Values{
		"release_id":     {fmt.Sprint(release.ID)},
		"environment_id": {fmt.Sprint(weaker.ID)},
		"connection_revision": {
			fmt.Sprint(input.ConnectionRevision),
		},
		"fingerprint": {input.Fingerprint},
		"revisions": {
			strings.Join(input.Revisions, ","),
		},
		"request_key": {"64e4074e-c9d6-48e0-a924-aee8970c2bfc"},
	}
	f.web(t, "POST", web, form, 422)
	page := f.web(t, "GET", web, nil, 200)
	if strings.Contains(page, `<select name="environment_id"`) ||
		!strings.Contains(page, `data-argo-environment`) {
		t.Fatal("sync form did not retain its fixed approval environment")
	}
	if upstream.Posts() != 0 {
		t.Fatal("a weaker environment synchronized the protected Application")
	}
}
