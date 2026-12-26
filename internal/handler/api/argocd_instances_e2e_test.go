//go:build e2e

package api_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/repository"
)

const argoInstancesAPI = "/api/v1/admin/argocd/instances"

func TestArgoTokenGuideHTTPE2E(t *testing.T) {
	f := newArtifactE2E(t)
	withoutSession := func(r *http.Request) {
		r.Header.Del("Cookie")
		r.Header.Del("X-CSRF-Token")
	}
	const guidePath = "/docs/argocd/api-token"
	index := f.web(t, "GET", "/docs", nil, http.StatusOK, withoutSession)
	if !strings.Contains(index, `href="`+guidePath+`"`) ||
		strings.Contains(index, "accounts.durpdeploy: apiKey") {
		t.Fatal("the public documentation index must link to the guide")
	}
	page := f.web(t, "GET", guidePath, nil, http.StatusOK, withoutSession)
	for _, marker := range []string{
		`id="argocd-api-token-title"`, "accounts.durpdeploy: apiKey",
		"argocd account generate-token --account durpdeploy",
	} {
		if !strings.Contains(page, marker) {
			t.Errorf("public ArgoCD guide is missing %q", marker)
		}
	}
}

func argoTargetMaintainerSession(t *testing.T, f *artifactE2E) string {
	t.Helper()
	maintainer := seedAPIUser(
		t,
		f.h.repo,
		"argo-target@project.test",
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
	return memberRoleSession(t, f.h, maintainer.ID)
}

func registerTestArgoInstance(
	t *testing.T, f *artifactE2E, config argocd.Config, name string,
) (instanceID, credentialID string) {
	t.Helper()
	return registerTestArgoInstanceWithTrust(
		t,
		f,
		repository.ArgoInstanceInput{
			Name: name, URL: config.URL, CA: config.CA, Token: config.Token,
		},
	)
}

func registerTestArgoInstanceWithTrust(
	t *testing.T,
	f *artifactE2E,
	input repository.ArgoInstanceInput,
) (instanceID, credentialID string) {
	t.Helper()
	var instance db.ArgocdInstance
	created := f.api(
		t,
		"POST",
		argoInstancesAPI,
		input,
		201,
	)
	if strings.Contains(string(created), input.Token) {
		t.Fatal("instance registration returned the credential")
	}
	decodeLifecycleTest(t, created, &instance)
	if input.TrustInvalidCert &&
		(instance.CertificatePin == "" || instance.Ca != "") {
		t.Fatal("instance did not enroll the presented certificate")
	}
	var detail repository.ArgoInstanceDetail
	body := f.api(t, "GET", argoInstancesAPI+"/"+instance.ID, nil, 200)
	if strings.Contains(string(body), input.Token) ||
		strings.Contains(string(body), "ciphertext") {
		t.Fatal("instance detail returned secret material")
	}
	decodeLifecycleTest(t, body, &detail)
	if len(detail.Credentials) != 1 {
		t.Fatal("instance registration did not save exactly one credential")
	}
	return instance.ID, detail.Credentials[0].ID
}

func testArgoInstanceIdentity(
	config argocd.Config, namespace string,
) argocd.Identity {
	return argocd.Identity{
		Project: config.Project, Namespace: config.AppNamespace,
		Name: config.Application,
		Destination: argocd.Destination{
			Server: "https://kubernetes.default.svc", Namespace: namespace,
		},
	}
}

func grantTestArgoInstance(
	t *testing.T, f *artifactE2E,
	instanceID, credentialID string, projectID, environmentID int64,
	identity argocd.Identity,
) repository.ArgoInstanceGrant {
	t.Helper()
	var grant repository.ArgoInstanceGrant
	decodeLifecycleTest(t, f.api(t, "POST",
		argoInstancesAPI+"/"+instanceID+"/grants",
		testArgoGrantBody(credentialID, projectID, environmentID, identity),
		201,
	), &grant)
	return grant
}

func testArgoGrantBody(
	credentialID string,
	projectID, environmentID int64,
	identity argocd.Identity,
) map[string]any {
	application := map[string]any{
		"project": identity.Project, "name": identity.Name,
		"destination": identity.Destination,
	}
	if identity.Namespace != "" {
		application["namespace"] = identity.Namespace
	}
	return map[string]any{
		"project_id": projectID, "environment_id": environmentID,
		"credential_id": credentialID,
		"application":   application,
	}
}

type argoTestSelection struct {
	EnvironmentID int64  `json:"environment_id"`
	GrantID       string `json:"instance_target_id"`
	Revision      int64  `json:"revision"`
}

func TestArgoProjectTargetAuthorizationAPIE2E(t *testing.T) {
	for _, mode := range []string{"existing_source", "package"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
			f := newArtifactE2E(t)
			upstream := argocdtest.NewManagedCollision(t)
			path := f.base() + "/argocd/connection"
			if mode == "package" {
				path = f.base() + "/argocd/application"
				configureArgoInstancePackage(t, f)
			}
			target := projectArgoTestTarget(t, f, upstream)
			legacyRevision := checkArgoLegacyTargetSetup(
				t,
				f,
				path,
				mode,
				upstream,
			)
			testArgoProjectTargetAuthorization(
				t,
				f,
				path,
				mode,
				target,
				legacyRevision,
			)
			repositories, applications := upstream.ManagedWrites()
			if repositories != 0 || applications != 0 || upstream.Posts() != 0 {
				t.Fatal("saving a project target wrote to ArgoCD")
			}
		})
	}
}

func checkArgoLegacyTargetSetup(
	t *testing.T,
	f *artifactE2E,
	path, mode string,
	upstream *argocdtest.Fixture,
) int64 {
	t.Helper()
	web := strings.TrimPrefix(path, "/api/v1")
	var connection repository.ArgoConnection
	if mode == "package" {
		var settings repository.ArgoPackageSettings
		decodeLifecycleTest(
			t,
			f.api(t, "PUT", path, repository.ArgoPackageInput{
				Config: upstream.Config, EnvironmentID: f.environment.ID,
				ManifestPath: "manifests",
				Destination: testArgoInstanceIdentity(
					upstream.Config,
					"application-dev",
				).Destination,
			}, 200),
			&settings,
		)
		connection = settings.Connection
	} else {
		web = strings.TrimSuffix(web, "/connection") + "/edit"
		connection = saveArgoFixture(t, f, upstream)
	}
	web += "?environment_id=" + fmt.Sprint(f.environment.ID)
	editor := f.web(t, "GET", web, nil, 200)
	appField := regexp.MustCompile(
		`<input[^>]+name="app_name"[^>]+value="` +
			regexp.QuoteMeta(upstream.Config.Application) + `"`,
	)
	if !strings.Contains(editor, "data-argo-new-target") ||
		!appField.MatchString(editor) ||
		strings.Contains(editor, `name="url"`) ||
		strings.Contains(editor, "authorize_target=1") {
		t.Fatal("legacy target edit did not open the prefilled target editor")
	}
	return connection.Revision
}

func projectArgoTestTarget(
	t *testing.T, f *artifactE2E, upstream *argocdtest.Fixture,
) repository.ArgoNewTargetInput {
	t.Helper()
	instanceID, credentialID := registerTestArgoInstance(
		t, f, upstream.Config, "Project target instance",
	)
	return repository.ArgoNewTargetInput{
		InstanceID: instanceID, CredentialID: credentialID,
		Application: argocd.Identity{
			Project: upstream.Config.Project, Name: upstream.Config.Application,
			Destination: argocd.Destination{
				Name: argocdtest.ClusterName, Namespace: "application-dev",
			},
		},
	}
}

type argoProjectTargetRequest struct {
	argoTestSelection
	ManifestPath string                         `json:"manifest_path,omitempty"`
	NewTarget    *repository.ArgoNewTargetInput `json:"new_target,omitempty"`
}

func testArgoProjectTargetAuthorization(
	t *testing.T, f *artifactE2E, path, mode string,
	target repository.ArgoNewTargetInput,
	legacyRevision int64,
) {
	t.Helper()
	input := argoProjectTargetRequest{
		argoTestSelection: argoTestSelection{
			EnvironmentID: f.environment.ID, Revision: legacyRevision,
		},
		NewTarget: &target,
	}
	if mode == "package" {
		input.ManifestPath = "manifests"
	}
	saved := readSavedArgoProjectTarget(t, f, path, mode,
		f.api(t, "PUT", path, input, 200))
	assertProjectArgoGrant(t, f, target, saved)

	// Rejected saves must preserve the existing grant and binding.
	f.api(t, "PUT", path, input, 409)
	missingEnvironment := input
	missingEnvironment.EnvironmentID += 1_000_000
	f.api(t, "PUT", path, missingEnvironment, 422)
	input.Revision = saved.Revision
	input.GrantID = saved.GrantID
	f.api(t, "PUT", path, input, 422)
	input.GrantID = ""
	invalid := target
	invalid.Application.Name = "Invalid app"
	input.NewTarget = &invalid
	f.api(t, "PUT", path, input, 422)
	input.NewTarget = &target
	maintainer := rejectProjectArgoTargetAuthorization(t, f, path, input, saved)
	current := readSavedArgoProjectTarget(t, f, path, mode,
		f.api(t, "GET", path, nil, 200))
	if current != saved {
		t.Fatal("a rejected target authorization changed the project binding")
	}
	assertProjectArgoGrant(t, f, target, current)

	admin := f.token
	f.token = maintainer
	defer func() { f.token = admin }()
	input.NewTarget, input.GrantID = nil, saved.GrantID
	approved := readSavedArgoProjectTarget(t, f, path, mode,
		f.api(t, "PUT", path, input, 200))
	if approved.GrantID != saved.GrantID {
		t.Fatal("the approved target did not reuse its grant")
	}
}

func rejectProjectArgoTargetAuthorization(
	t *testing.T, f *artifactE2E, path string, input argoProjectTargetRequest,
	saved repository.ArgoConnection,
) string {
	t.Helper()
	admin := f.token
	defer func() { f.token = admin }()
	scoped := mintProjectToken(t, f, "admin", f.project.ID)
	var ceiling projectToken
	decodeLifecycleTest(t, f.api(t, "POST", "/api/v1/tokens", map[string]string{
		"name": "ArgoCD token ceiling", "scope": "global", "role": "maintainer",
	}, 201), &ceiling)
	maintainer := seedAPIUser(
		t,
		f.h.repo,
		"target-author@argo.test",
		"maintainer",
	)
	if err := f.h.repo.Queries.AddProjectMember(t.Context(),
		db.AddProjectMemberParams{
			ProjectID: f.project.ID, UserID: maintainer.ID, Role: "maintainer",
		},
	); err != nil {
		t.Fatal(err)
	}
	_, author := seedAPIToken(t, f.h.repo, maintainer.ID)
	for _, token := range []string{author, ceiling.ID, scoped.ID} {
		f.token = token
		f.api(t, "PUT", path, input, 403)
	}
	checkDeniedArgoTargetHTMX(
		t,
		f,
		path,
		input,
		memberRoleSession(t, f.h, maintainer.ID),
	)
	other := seedAPIUser(t, f.h.repo, "target-other@argo.test", "maintainer")
	otherSession := memberRoleSession(t, f.h, other.ID)
	checkDeniedArgoTargetHTMX(t, f, path, input, otherSession)
	if err := f.h.repo.Queries.AddProjectMember(t.Context(),
		db.AddProjectMemberParams{
			ProjectID: f.project.ID, UserID: other.ID, Role: "deployer",
		},
	); err != nil {
		t.Fatal(err)
	}
	checkDeniedArgoTargetHTMX(t, f, path, input, otherSession)
	checkArgoTargetAudit(t, f, saved, maintainer.ID, other.ID)
	return author
}

func checkDeniedArgoTargetHTMX(
	t *testing.T, f *artifactE2E, path string, input argoProjectTargetRequest,
	sessionID string,
) {
	t.Helper()
	session, csrf := f.session, f.csrf
	defer func() { f.session, f.csrf = session, csrf }()
	f.session = sessionID
	f.csrf = "member-role-csrf"
	target := input.NewTarget
	f.web(t, "POST", strings.TrimPrefix(path, "/api/v1"), url.Values{
		"target_mode":           {"new"},
		"environment_id":        {fmt.Sprint(input.EnvironmentID)},
		"revision":              {fmt.Sprint(input.Revision)},
		"instance_id":           {target.InstanceID},
		"credential_id":         {target.CredentialID},
		"app_project":           {target.Application.Project},
		"app_name":              {target.Application.Name},
		"destination_name":      {target.Application.Destination.Name},
		"destination_namespace": {target.Application.Destination.Namespace},
		"manifest_path":         {input.ManifestPath},
	}, 200, func(r *http.Request) { r.Header.Set("HX-Request", "true") })
}

func checkArgoTargetAudit(
	t *testing.T,
	f *artifactE2E,
	saved repository.ArgoConnection,
	deniedUserIDs ...int64,
) {
	t.Helper()
	entries, err := f.h.repo.Queries.ListAuditLogs(t.Context(), 100)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	for _, entry := range entries {
		if entry.UserID.Valid &&
			slices.Contains(deniedUserIDs, entry.UserID.Int64) {
			t.Fatal("a denied HTMX save produced a success audit")
		}
		if entry.Action != "authorize_argocd_target" {
			continue
		}
		count++
		var detail struct {
			GrantID       string `json:"grant_id"`
			EnvironmentID int64  `json:"environment_id"`
		}
		decodeLifecycleTest(t, []byte(entry.Details.String), &detail)
		if detail.GrantID != saved.GrantID ||
			detail.EnvironmentID != saved.EnvironmentID {
			t.Fatal("authorization audit did not identify the saved grant")
		}
	}
	if count != 1 {
		t.Fatalf("want one authorization audit, got %d", count)
	}
}

func readSavedArgoProjectTarget(
	t *testing.T, f *artifactE2E, path, mode string, body []byte,
) repository.ArgoConnection {
	t.Helper()
	var connection repository.ArgoConnection
	if mode == "package" {
		var settings repository.ArgoPackageSettings
		decodeLifecycleTest(t, body, &settings)
		if settings.ManifestPath != "manifests" {
			t.Fatal("target save did not preserve the package directory")
		}
		connection = settings.Connection
	} else {
		decodeLifecycleTest(t, body, &connection)
	}
	if connection.SourceMode != mode ||
		connection.EnvironmentID != f.environment.ID ||
		connection.GrantID == "" ||
		connection.Revision < 1 {
		t.Fatalf(
			"%s returned an incomplete target binding: %+v",
			path,
			connection,
		)
	}
	return connection
}

func assertProjectArgoGrant(
	t *testing.T, f *artifactE2E, target repository.ArgoNewTargetInput,
	connection repository.ArgoConnection,
) {
	t.Helper()
	var detail repository.ArgoInstanceDetail
	decodeLifecycleTest(
		t,
		f.api(t, "GET", argoInstancesAPI+"/"+target.InstanceID,
			nil, 200),
		&detail,
	)
	if len(detail.Grants) != 1 {
		t.Fatalf(
			"expected one grant after saving the target, got %d",
			len(detail.Grants),
		)
	}
	grant := detail.Grants[0]
	if grant.ID != connection.GrantID || grant.ProjectID != f.project.ID ||
		grant.InstanceID != target.InstanceID ||
		grant.EnvironmentID != f.environment.ID ||
		grant.CredentialID != target.CredentialID ||
		grant.ClusterName != argocdtest.ClusterName ||
		grant.Application.Project != target.Application.Project ||
		grant.Application.Name != target.Application.Name ||
		grant.Application.Namespace != argocd.DefaultApplicationNamespace ||
		grant.Application.Destination.Namespace != target.Application.Destination.Namespace ||
		grant.Application.Destination.Server != "https://kubernetes.default.svc" {
		t.Fatalf("target save granted unexpected access: %+v", grant)
	}
}

func TestArgoNamedClusterGrantAPIE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	instance, credential := registerTestArgoInstance(
		t, f, upstream.Config, "Named cluster",
	)
	clusters := argoInstancesAPI + "/" + instance + "/clusters"
	var names []string
	decodeLifecycleTest(
		t,
		f.api(t, "GET", clusters+"?credential_id="+credential,
			nil, 200,
		),
		&names,
	)
	if len(names) != 1 || names[0] != argocdtest.ClusterName {
		t.Fatalf("unexpected ArgoCD cluster choices: %v", names)
	}
	identity := testArgoInstanceIdentity(upstream.Config, "application-dev")
	destination := identity.Destination
	identity.Destination = argocd.Destination{
		Name: "unregistered", Namespace: destination.Namespace,
	}
	grants := argoInstancesAPI + "/" + instance + "/grants"
	badApp := identity
	badApp.Name = "INVALID APP"
	response := f.api(t, "POST", grants,
		testArgoGrantBody(credential, f.project.ID, f.environment.ID, badApp),
		422,
	)
	if !strings.Contains(
		string(response),
		"Enter a lowercase Application name",
	) {
		t.Fatal("grant validation did not identify the Application name")
	}
	f.api(t, "POST", grants,
		testArgoGrantBody(credential, f.project.ID, f.environment.ID, identity),
		422,
	)
	identity.Destination.Name = argocdtest.ClusterName
	upstream.SetClusterServers(
		destination.Server,
		"https://other.kubernetes.example",
	)
	f.api(t, "POST", grants,
		testArgoGrantBody(credential, f.project.ID, f.environment.ID, identity),
		422,
	)
	upstream.SetClusterServers(destination.Server)
	identity.Namespace = ""
	grant := grantTestArgoInstance(
		t, f, instance, credential, f.project.ID, f.environment.ID, identity,
	)
	if grant.ClusterName != argocdtest.ClusterName ||
		grant.Application.Namespace != upstream.Config.AppNamespace ||
		grant.Application.Destination != destination {
		t.Fatalf("grant did not resolve the registered name: %+v", grant)
	}
	selection := argoTestSelection{
		EnvironmentID: f.environment.ID, GrantID: grant.ID,
	}
	discover := fmt.Sprintf(
		"%s/argocd/applications?environment_id=%d", f.base(), f.environment.ID,
	)
	connection := f.base() + "/argocd/connection"
	serverDestination := destination
	serverDestination.Server += "/"
	upstream.Edit(func(app map[string]any) {
		app["spec"].(map[string]any)["destination"] = serverDestination
	})
	f.api(t, "POST", discover, selection, 200)
	f.api(t, "PUT", connection, selection, 200)

	upstream.Edit(func(app map[string]any) {
		app["spec"].(map[string]any)["destination"] = identity.Destination
		status := app["status"].(map[string]any)
		sync := status["sync"].(map[string]any)
		sync["comparedTo"].(map[string]any)["destination"] = identity.Destination
	})
	f.api(t, "POST", discover, selection, 200)
	requireArgoGrantApproval(t, f)
	release := argoRelease(t, f)
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoInput(t, f, release), 201,
	), &deployment)
	if deployment.Status != "pending_approval" {
		t.Fatal("sync did not wait for approval")
	}
	upstream.SetClusterServers("https://other.kubernetes.example")
	f.api(t, "POST", discover, selection, 403)
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/approve", deployment.ID),
		nil,
		200,
	)
	f.completion(t, deployment.ID, events.DeploymentFailed)
	if upstream.Posts() != 0 {
		t.Fatal("changed cluster destination reached the sync endpoint")
	}
}

func TestArgoSharedInstanceAPIE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	release := argoRelease(t, f)
	instanceID, credentialID := registerTestArgoInstance(
		t, f, upstream.Config, "Shared instance",
	)
	path := argoInstancesAPI + "/" + instanceID
	identity := testArgoInstanceIdentity(upstream.Config, "application-dev")
	grant := grantTestArgoInstance(
		t,
		f,
		instanceID,
		credentialID,
		f.project.ID,
		f.environment.ID,
		identity,
	)
	var peer struct{ ID int64 }
	decodeLifecycleTest(t, f.api(t, "POST", "/api/v1/projects",
		map[string]string{"name": "Other Argo project"},
		201,
	), &peer)
	identity.Name = "peer-application"
	identity.Destination.Namespace = "peer-dev"
	peerGrant := grantTestArgoInstance(
		t, f, instanceID, credentialID, peer.ID, f.environment.ID, identity,
	)

	connection := bindAsArgoMaintainer(t, f, grant, peerGrant)
	connection = verifyLegacyArgoGrantReuse(t, f, upstream.Config, connection)
	if connection.InstanceID != instanceID ||
		connection.Application.Destination.Namespace != "application-dev" {
		t.Fatalf(
			"unexpected connected instance or destination: %+v",
			connection,
		)
	}
	f.api(t, "DELETE", path+"/grants/"+grant.ID, nil, 409)
	f.api(t, "DELETE", path, nil, 409)
	f.api(
		t,
		"DELETE",
		fmt.Sprintf("/api/v1/environments/%d", f.environment.ID),
		nil,
		409,
	)
	checkUnusedArgoEnvironmentDeletion(t, f, peerGrant)
	f.api(t, "PUT", f.base()+"/argocd/connection", map[string]any{
		"environment_id": f.environment.ID, "revision": connection.Revision,
		"url": upstream.Config.URL, "token": upstream.Config.Token,
	}, 403)
	f.api(t, "PUT", path, map[string]string{"name": "Deployment platform"}, 204)
	f.api(t, "PUT", path+"/credentials/"+credentialID,
		map[string]string{"token": upstream.Config.Token}, 204,
	)
	var detail repository.ArgoInstanceDetail
	decodeLifecycleTest(t, f.api(t, "GET", path, nil, 200), &detail)
	if detail.Name != "Deployment platform" || len(detail.Grants) != 2 ||
		len(
			detail.Credentials,
		) != 1 || detail.Credentials[0].TokenCiphertext != "" {
		t.Fatal("shared instance did not reuse a single credential safely")
	}

	submit := argoInput(t, f, release)
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		submit, 201,
	), &deployment)
	f.completion(t, deployment.ID, events.DeploymentSucceeded)
	if upstream.Posts() != 1 {
		t.Fatal("shared credential did not reach the approved Application")
	}
	f.api(t, "DELETE", fmt.Sprintf("%s/argocd/connection?revision=%d",
		f.base(), connection.Revision,
	), nil, 204)
	f.api(t, "DELETE", path+"/grants/"+grant.ID, nil, 204)
	f.api(t, "DELETE", path, nil, 204)
	var remaining []repository.ArgoInstanceGrant
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"GET",
			fmt.Sprintf("/api/v1/projects/%d/argocd/instances", peer.ID),
			nil,
			200,
		),
		&remaining,
	)
	if len(remaining) != 0 {
		t.Fatal("deleting the instance left unused grants")
	}
	f.api(t, "GET", fmt.Sprintf("%s/argocd/syncs/%d", f.base(), deployment.ID),
		nil, 200,
	)
	// Unlinked environment with finished ArgoCD sync history must return 409.
	envPath := fmt.Sprintf("/api/v1/environments/%d", f.environment.ID)
	delBody := f.api(t, "DELETE", envPath, nil, 409)
	if !strings.Contains(
		string(delBody),
		"environment cannot be deleted while ArgoCD sync history exists",
	) {
		t.Fatalf("unexpected 409 body: %s", delBody)
	}
	f.api(t, "GET", envPath, nil, 200)
	f.api(t, "GET", fmt.Sprintf("%s/argocd/syncs/%d", f.base(), deployment.ID),
		nil, 200,
	)
}

func checkUnusedArgoEnvironmentDeletion(
	t *testing.T, f *artifactE2E, grant repository.ArgoInstanceGrant,
) {
	t.Helper()
	unused := createUnusedArgoEnvironment(t, f, grant)
	path := fmt.Sprintf("/api/v1/environments/%d", unused.ID)
	f.api(t, "DELETE", path, nil, 204)
	f.api(t, "GET", path, nil, 404)
}

func createUnusedArgoEnvironment(
	t *testing.T, f *artifactE2E, grant repository.ArgoInstanceGrant,
) db.Environment {
	t.Helper()
	var unused db.Environment
	decodeLifecycleTest(t, f.api(t, "POST", "/api/v1/environments",
		map[string]string{"name": "unused-argo"}, 201), &unused)
	grantTestArgoInstance(t, f, grant.InstanceID, grant.CredentialID,
		grant.ProjectID, unused.ID, grant.Application)
	return unused
}

func verifyLegacyArgoGrantReuse(
	t *testing.T, f *artifactE2E, config argocd.Config,
	connection repository.ArgoConnection,
) repository.ArgoConnection {
	t.Helper()
	config.Token = ""
	path := fmt.Sprintf(
		"%s/argocd/applications?environment_id=%d", f.base(), f.environment.ID,
	)
	var apps []argocd.Application
	decodeLifecycleTest(t, f.api(t, "POST", path, config, 200), &apps)
	if len(apps) != 1 || apps[0].Name != config.Application {
		t.Fatal("legacy discovery escaped the bound Application")
	}
	input := struct {
		argocd.Config
		EnvironmentID int64 `json:"environment_id"`
		Revision      int64 `json:"revision"`
	}{config, f.environment.ID, connection.Revision}
	var saved repository.ArgoConnection
	decodeLifecycleTest(t, f.api(t, "PUT", f.base()+"/argocd/connection",
		input, 200,
	), &saved)
	if saved.GrantID != connection.GrantID {
		t.Fatal("legacy settings selected another grant")
	}
	return saved
}

func bindAsArgoMaintainer(
	t *testing.T, f *artifactE2E, grant, peer repository.ArgoInstanceGrant,
) repository.ArgoConnection {
	t.Helper()
	admin := f.token
	defer func() { f.token = admin }()
	author := seedAPIUser(t, f.h.repo, "grant-author@argo.test", "maintainer")
	if err := f.h.repo.Queries.AddProjectMember(t.Context(),
		db.AddProjectMemberParams{
			ProjectID: f.project.ID, UserID: author.ID, Role: "maintainer",
		},
	); err != nil {
		t.Fatal(err)
	}
	_, f.token = seedAPIToken(t, f.h.repo, author.ID)
	f.api(t, "GET", argoInstancesAPI, nil, 403)
	f.api(t, "GET", argoInstancesAPI+"/"+grant.InstanceID+
		"/clusters?credential_id="+grant.CredentialID, nil, 403)
	var choices []repository.ArgoInstanceGrant
	decodeLifecycleTest(t, f.api(t, "GET", f.base()+"/argocd/instances",
		nil, 200,
	), &choices)
	if len(choices) != 1 || choices[0].ID != grant.ID {
		t.Fatal("instance picker exposed another project's grant")
	}
	body := argoTestSelection{EnvironmentID: f.environment.ID, GrantID: peer.ID}
	f.api(t, "PUT", f.base()+"/argocd/connection", body, 403)
	body.GrantID = grant.ID
	body.EnvironmentID++
	f.api(t, "PUT", f.base()+"/argocd/connection", body, 403)
	body.EnvironmentID = f.environment.ID
	discover := fmt.Sprintf(
		"%s/argocd/applications?environment_id=%d", f.base(), f.environment.ID,
	)
	var apps []argocd.Application
	decodeLifecycleTest(t, f.api(t, "POST", discover, body, 200), &apps)
	if len(apps) != 1 || apps[0].Name != grant.Application.Name {
		t.Fatal("discovery returned an Application outside the grant")
	}
	// Body-only environment_id discovery must succeed without query param.
	var bodyApps []argocd.Application
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/applications", body, 200),
		&bodyApps,
	)
	if len(bodyApps) != 1 || bodyApps[0].Name != grant.Application.Name {
		t.Fatal("body-only discovery returned unexpected Applications")
	}
	var connection repository.ArgoConnection
	decodeLifecycleTest(t, f.api(t, "PUT", f.base()+"/argocd/connection",
		body, 200,
	), &connection)
	return connection
}

func TestArgoSharedInstancePackageAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	f.api(t, "POST", argoInstancesAPI, repository.ArgoInstanceInput{
		Name:  "Require a valid certificate",
		URL:   upstream.Config.URL,
		Token: upstream.Config.Token,
	}, 422)
	setup := repository.ArgoInstanceInput{
		Name: "Package instance", URL: upstream.Config.URL,
		TrustInvalidCert: true,
	}
	f.api(t, "POST", argoInstancesAPI, setup, 422)
	setup.Token = upstream.Config.Token
	instanceID, credentialID := registerTestArgoInstanceWithTrust(t, f, setup)
	stored, err := f.h.repo.Queries.GetArgoInstance(t.Context(), instanceID)
	if err != nil {
		t.Fatal(err)
	}
	legacyTLS := upstream.Config
	legacyTLS.CA = stored.Ca
	if _, err := argocd.NewClient(legacyTLS); !errors.Is(
		err,
		argocd.ErrInvalid,
	) {
		t.Fatal("a reader without pin support could use the catalog token")
	}
	identity := testArgoInstanceIdentity(upstream.Config, "application-dev")
	identity.Destination.Name, identity.Destination.Server = argocdtest.ClusterName, ""
	upstream.SetClusterServers(
		"https://kubernetes.example/api/clusters/fixture/",
	)
	grant := grantTestArgoInstance(
		t,
		f,
		instanceID,
		credentialID,
		f.project.ID,
		f.environment.ID,
		identity,
	)
	configureArgoInstancePackage(t, f)
	input := repository.ArgoPackageInput{
		EnvironmentID: f.environment.ID, GrantID: grant.ID,
		ManifestPath: "manifests",
	}
	f.api(t, "PUT", f.base()+"/argocd/application", input, 200)
	legacy := input
	legacy.GrantID, legacy.Revision = "", 1
	legacy.Config = upstream.Config
	legacy.Token, legacy.CA = "", ""
	legacy.Destination = grant.Application.Destination
	f.api(t, "PUT", f.base()+"/argocd/application", legacy, 200)
	legacy.Revision = 2
	legacy.CertificatePin = strings.Repeat("0", 64)
	f.api(t, "PUT", f.base()+"/argocd/application", legacy, 422)
	legacy.CertificatePin = ""
	legacy.Destination.Namespace = "outside-grant"
	f.api(t, "PUT", f.base()+"/argocd/application", legacy, 422)
	var release db.Release
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/releases",
		map[string]string{"version": "1.0.0"}, 201,
	), &release)
	plan := prepareArgoPackage(t, f, release.ID)
	review := fmt.Sprintf(
		"/projects/%d/deploy?operation=argocd&release_id=%d&environment_id=%d&plan_id=%s",
		f.project.ID,
		release.ID,
		f.environment.ID,
		plan.ID,
	)
	if page := f.web(t, "GET", review, nil, 200); !strings.Contains(
		page,
		"data-argocd-package-review",
	) ||
		!strings.Contains(page, plan.Fingerprint) {
		t.Fatal("the pinned target's package plan did not open for review")
	}
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201,
	), &deployment)
	settleArgoPackage(t, f, deployment, "succeeded")
	assertOldArgoDestinationIsHidden(t, f, input, grant)
}

func TestArgoGrantReadRechecksBindingAPIE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	id, credential := registerTestArgoInstance(
		t,
		f,
		upstream.Config,
		"Read instance",
	)
	identity := testArgoInstanceIdentity(upstream.Config, "application-dev")
	first := grantTestArgoInstance(t, f, id, credential, f.project.ID,
		f.environment.ID, identity)
	next := grantTestArgoInstance(t, f, id, credential, f.project.ID,
		f.environment.ID, identity)
	path := f.base() + "/argocd/connection"
	input := argoTestSelection{
		EnvironmentID: f.environment.ID,
		GrantID:       first.ID,
	}
	f.api(t, "PUT", path, input, 200)
	started, resume := upstream.PauseNextGet(t)
	read := make(chan error, 1)
	go func() {
		_, err := f.h.repo.ReadArgoApplication(
			t.Context(), f.project.ID, false, f.environment.ID,
		)
		read <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the original Application read did not start")
	}
	input.GrantID, input.Revision = next.ID, 1
	f.api(t, "PUT", path, input, 200)
	f.api(t, "DELETE", argoInstancesAPI+"/"+id+"/grants/"+first.ID, nil, 204)
	resume()
	select {
	case err := <-read:
		if !errors.Is(err, argocd.ErrChanged) {
			t.Fatal("the in-flight read accepted the old binding", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the in-flight read did not finish")
	}
}

func TestArgoLegacyGrantSaveRejectsReplacementAPIE2E(t *testing.T) {
	for _, mode := range []string{
		"legacy_api", "project_form", "project_form_stale", "package_form_stale",
	} {
		t.Run(mode, func(t *testing.T) {
			checkArgoGrantSaveRejectsReplacement(t, mode)
		})
	}
}

func checkArgoGrantSaveRejectsReplacement(t *testing.T, mode string) {
	t.Helper()
	if mode == "package_form_stale" {
		t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	}
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	if mode == "package_form_stale" {
		configureArgoInstancePackage(t, f)
	}
	id, credential := registerTestArgoInstance(t, f, upstream.Config, "Shared")
	identity := testArgoInstanceIdentity(upstream.Config, "application-dev")
	firstIdentity := identity
	if mode != "legacy_api" {
		firstIdentity.Destination.Name = argocdtest.ClusterName
		firstIdentity.Destination.Server = ""
	}
	first := grantTestArgoInstance(t, f, id, credential, f.project.ID,
		f.environment.ID, firstIdentity)
	next := grantTestArgoInstance(t, f, id, credential, f.project.ID,
		f.environment.ID, identity)
	path := f.base() + "/argocd/connection"
	input := argoTestSelection{
		EnvironmentID: f.environment.ID,
		GrantID:       first.ID,
	}
	f.api(t, "PUT", path, input, 200)
	request, editKey := staleArgoGrantSaveRequest(t, f, upstream,
		path, mode, first.TargetInput())
	stale := strings.HasSuffix(mode, "_stale")
	replace := func() {
		f.api(t, "DELETE", path+"?revision=1", nil, 204)
		input.GrantID = next.ID
		f.api(t, "PUT", path, input, 200)
	}
	var started <-chan struct{}
	var resume func()
	if stale {
		replace()
		f.api(
			t,
			"DELETE",
			argoInstancesAPI+"/"+id+"/grants/"+first.ID,
			nil,
			204,
		)
	} else {
		started, resume = upstream.PauseNextGet(t)
	}
	result := make(chan error, 1)
	go func() {
		response, err := f.client.Do(request)
		if err != nil {
			result <- err
			return
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusConflict {
			result <- fmt.Errorf("stale save returned HTTP %d", response.StatusCode)
			return
		}
		if editKey != "" {
			body, err := io.ReadAll(response.Body)
			if err != nil {
				result <- err
				return
			}
			if !strings.Contains(
				string(body),
				`name="connection_key" value="`+editKey+`"`,
			) {
				result <- errors.New("the rejected draft lost its original connection key")
				return
			}
		}
		result <- nil
	}()
	if !stale {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("the original save did not reach ArgoCD")
		}
		replace()
		resume()
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the original save did not finish")
	}
	if stale {
		f.web(
			t,
			"POST",
			strings.TrimPrefix(path, "/api/v1")+"/delete",
			url.Values{
				"environment_id": {fmt.Sprint(f.environment.ID)},
				"revision":       {"1"}, "connection_key": {editKey},
			},
			409,
		)
	}
	var saved repository.ArgoConnection
	decodeLifecycleTest(t, f.api(t, "GET", path, nil, 200), &saved)
	if saved.GrantID != next.ID || saved.Revision != 1 {
		t.Fatal("the replacement target changed")
	}
}

func staleArgoGrantSaveRequest(
	t *testing.T,
	f *artifactE2E,
	upstream *argocdtest.Fixture,
	path, mode string,
	target repository.ArgoNewTargetInput,
) (*http.Request, string) {
	t.Helper()
	if mode != "legacy_api" {
		base := strings.TrimSuffix(
			strings.TrimPrefix(path, "/api/v1"),
			"/connection",
		)
		edit, save := base+"/edit", base+"/connection"
		if mode == "package_form_stale" {
			edit, save = base+"/application", base+"/application"
		}
		editor := f.web(
			t,
			"GET",
			edit+"?environment_id="+fmt.Sprint(f.environment.ID),
			nil,
			200,
		)
		key := argoBrowserEditKey(t, editor)
		form := url.Values{
			"csrf_token": {f.csrf}, "target_mode": {"new"}, "revision": {"1"},
			"connection_key": {key}, "manifest_path": {"manifests"},
			"environment_id": {fmt.Sprint(f.environment.ID)},
			"instance_id": {
				target.InstanceID,
			}, "credential_id": {target.CredentialID},
			"app_project": {
				target.Application.Project,
			}, "app_name": {target.Application.Name},
			"app_namespace":         {target.Application.Namespace},
			"destination_name":      {target.Application.Destination.Name},
			"destination_namespace": {target.Application.Destination.Namespace},
		}
		request, err := http.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			f.baseURL+save,
			strings.NewReader(form.Encode()),
		)
		if err != nil {
			t.Fatal(err)
		}
		request.AddCookie(&http.Cookie{Name: "session", Value: f.session})
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return request, key
	}
	legacy := upstream.Config
	legacy.Token = ""
	payload, err := json.Marshal(struct {
		argocd.Config
		EnvironmentID int64 `json:"environment_id"`
		Revision      int64 `json:"revision"`
	}{legacy, f.environment.ID, 1})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(
		t.Context(), http.MethodPut, f.baseURL+path, bytes.NewReader(payload),
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+f.token)
	request.Header.Set("Content-Type", "application/json")
	return request, ""
}

func argoBrowserEditKey(t *testing.T, editor string) string {
	t.Helper()
	key := regexp.MustCompile(`name="connection_key" value="([a-f0-9]{64})"`).
		FindStringSubmatch(editor)
	if len(key) != 2 {
		t.Fatal("the target editor did not carry its connection key")
	}
	return key[1]
}

func configureArgoInstancePackage(t *testing.T, f *artifactE2E) {
	t.Helper()
	f.changePackage("file:" + argoWorkloadZIP(t, "private-workload-value"))
	f.api(t, "PUT", f.base()+"/package-repository", map[string]string{
		"url_template": f.upstream + "/{version}.zip",
		"auth_type":    "bearer", "credential": "artifact-secret",
	}, 200)
}

func TestArgoGrantRebindInvalidatesAPIE2E(t *testing.T) {
	for _, mode := range []string{"existing", "package"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
			f := newArtifactE2E(t)
			requireArgoGrantApproval(t, f)
			testArgoGrantRebind(t, f, mode == "package")
		})
	}
}

func requireArgoGrantApproval(t *testing.T, f *artifactE2E) {
	t.Helper()
	var lifecycle struct{ ID int64 }
	decodeLifecycleTest(t, f.api(t, "POST", "/api/v1/lifecycles",
		map[string]string{"name": "Require ArgoCD approval"}, 201,
	), &lifecycle)
	f.api(t, "POST", fmt.Sprintf("/api/v1/lifecycles/%d/stages", lifecycle.ID),
		map[string]any{
			"environment_id": f.environment.ID, "requires_approval": true,
		}, 201,
	)
	f.api(t, "PUT", f.base(),
		map[string]any{"name": f.project.Name, "lifecycle_id": lifecycle.ID},
		200,
	)
}

func testArgoGrantRebind(t *testing.T, f *artifactE2E, packageMode bool) {
	t.Helper()
	upstream := argocdtest.New(t)
	path := f.base() + "/argocd/connection"
	if packageMode {
		upstream = argocdtest.NewManaged(t)
		path = f.base() + "/argocd/application"
		configureArgoInstancePackage(t, f)
	}
	instance, credential := registerTestArgoInstance(
		t, f, upstream.Config, "Shared instance",
	)
	identity := testArgoInstanceIdentity(upstream.Config, "application-dev")
	grant := grantTestArgoInstance(
		t, f, instance, credential, f.project.ID, f.environment.ID, identity,
	)
	fields := map[string]any{
		"environment_id": f.environment.ID, "instance_target_id": grant.ID,
	}
	if packageMode {
		fields["manifest_path"] = "manifests"
	}
	f.api(t, "PUT", path, fields, 200)
	release := verificationRelease(t, f, "1.0.0")
	var sync repository.ArgoSyncInput
	if packageMode {
		sync = argoPackageInput(prepareArgoPackage(t, f, release.ID))
	} else {
		sync = argoInput(t, f, release)
	}
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync", sync, 201),
		&deployment,
	)
	if deployment.Status != "pending_approval" {
		t.Fatal("request should be waiting for approval")
	}
	assertArgoGrantRebindInvalidation(t, f, grant, fields, path, deployment.ID)
}

func assertArgoGrantRebindInvalidation(
	t *testing.T, f *artifactE2E, grant repository.ArgoInstanceGrant,
	fields map[string]any, path string, deploymentID int64,
) {
	t.Helper()
	instancePath := argoInstancesAPI + "/" + grant.InstanceID
	replacement := grantTestArgoInstance(
		t,
		f,
		grant.InstanceID,
		grant.CredentialID,
		f.project.ID,
		f.environment.ID,
		grant.Application,
	)
	fields["revision"] = 1
	fields["instance_target_id"] = replacement.ID
	f.api(t, "PUT", path, fields, 200)
	f.api(t, "DELETE", instancePath+"/grants/"+grant.ID, nil, 204)
	request, err := f.h.repo.Queries.GetArgoSyncRequest(
		t.Context(),
		deploymentID,
	)
	if err != nil || request.State != "ready" || request.ConfigKey != "" {
		t.Fatal("a ready approval survived replacement of its grant")
	}
}

func assertOldArgoDestinationIsHidden(
	t *testing.T, f *artifactE2E, input repository.ArgoPackageInput,
	grant repository.ArgoInstanceGrant,
) {
	t.Helper()
	identity := grant.Application
	identity.Destination.Namespace = "application-tst"
	if grant.ClusterName != "" {
		identity.Destination.Name = grant.ClusterName
		identity.Destination.Server = ""
	}
	replacement := grantTestArgoInstance(
		t,
		f,
		grant.InstanceID,
		grant.CredentialID,
		f.project.ID,
		f.environment.ID,
		identity,
	)
	var settings repository.ArgoPackageSettings
	decodeLifecycleTest(t, f.api(t, "GET", f.base()+"/argocd/application",
		nil, 200,
	), &settings)
	input.Revision = settings.Connection.Revision
	input.GrantID = replacement.ID
	f.api(t, "PUT", f.base()+"/argocd/application", input, 200)
	f.api(
		t,
		"DELETE",
		argoInstancesAPI+"/"+grant.InstanceID+"/grants/"+grant.ID,
		nil,
		204,
	)
	for _, path := range []string{"/resources", "/resources/manifest"} {
		body := f.api(t, "GET", f.base()+"/argocd"+path+
			"?group=apps&kind=Deployment&name=package-app", nil, 409)
		if strings.Contains(
			string(body),
			grant.Application.Destination.Namespace,
		) {
			t.Fatal("resource read exposed the revoked destination")
		}
	}
}
