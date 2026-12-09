package api_test

import (
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"github.com/stretchr/testify/require"
)

func TestForeignProjectResourcesAPIWebE2E(t *testing.T) {
	f := newPermissionFixture(t)
	f.server.Client().Timeout = 5 * time.Second
	repo := f.h.repo
	project, foreign := seedProject(t, repo), seedProject(t, repo)
	member := seedAPIUser(t, repo, "member@boundary.test", "maintainer")
	owner := seedAPIUser(t, repo, "owner@boundary.test", "maintainer")
	for _, membership := range []db.AddProjectMemberParams{
		{ProjectID: project.ID, UserID: member.ID, Role: "maintainer"},
		{ProjectID: foreign.ID, UserID: owner.ID, Role: "maintainer"},
	} {
		require.NoError(
			t,
			repo.Queries.AddProjectMember(t.Context(), membership),
		)
	}
	_, memberToken := seedAPIToken(t, repo, member.ID)
	_, ownerToken := seedAPIToken(t, repo, owner.ID)
	memberAPI := permissionCredentials{token: memberToken}
	ownerAPI := permissionCredentials{token: ownerToken}
	memberWeb := permissionCredentials{
		session: memberRoleSession(t, f.h, member.ID),
	}
	ownerWeb := permissionCredentials{
		session: memberRoleSession(t, f.h, owner.ID),
	}
	release := seedRelease(t, repo, foreign.ID)
	pin := seedForeignArtifactPin(t, f, release)
	env := seedEnv(t, repo)
	deployment := seedDeployment(t, repo, release.ID, env.ID, "succeeded")
	ownRelease := seedRelease(t, repo, project.ID)
	ownDeployment := seedDeployment(t, repo, ownRelease.ID, env.ID, "succeeded")
	const marker = "foreign-project-log"
	entry, err := repo.Queries.CreateDeploymentLog(t.Context(),
		db.CreateDeploymentLogParams{DeploymentID: deployment.ID, Line: marker})
	require.NoError(t, err)
	variable, err := repo.Queries.CreateVariable(t.Context(),
		db.CreateVariableParams{
			ProjectID: foreign.ID, Name: "BOUNDARY_VALUE",
			Value: sql.NullString{String: "foreign-value", Valid: true},
		})
	if err != nil {
		t.Fatal(err)
	}

	projectPath := fmt.Sprintf("/api/v1/projects/%d", project.ID)
	foreignPath := fmt.Sprintf("/api/v1/projects/%d", foreign.ID)
	releasePath := fmt.Sprintf("/releases/%d", release.ID)
	variablePath := fmt.Sprintf("/variables/%d", variable.ID)
	for _, test := range []struct{ path, marker string }{
		{releasePath, release.Version},
		{releasePath + "/artifact", pin.Url},
		{variablePath, variable.Value.String},
	} {
		body := f.request(
			t,
			"GET",
			foreignPath+test.path,
			"",
			ownerAPI,
			false,
			200,
		)
		if !strings.Contains(string(body), test.marker) {
			t.Fatalf("allowed %s response missed the fixture record", test.path)
		}
		for _, request := range []struct {
			path string
			want int
		}{
			{foreignPath + test.path, 403},
			{projectPath + test.path, 404},
		} {
			body := f.request(
				t,
				"GET",
				request.path,
				"",
				memberAPI,
				false,
				request.want,
			)
			if strings.Contains(string(body), test.marker) {
				t.Fatalf(
					"denied %s response included the fixture record",
					test.path,
				)
			}
		}
	}
	f.request(t, "DELETE", projectPath+releasePath, "", memberAPI, false, 404)
	f.request(t, "DELETE", foreignPath+releasePath, "", memberAPI, false, 403)
	const variableUpdate = `{"name":"BOUNDARY_VALUE","value":"updated"}`
	f.request(
		t,
		"PUT",
		projectPath+variablePath,
		variableUpdate,
		memberAPI,
		false,
		404,
	)
	f.request(
		t,
		"PUT",
		foreignPath+variablePath,
		variableUpdate,
		memberAPI,
		false,
		403,
	)
	deploymentPath := fmt.Sprintf("/deployments/%d", deployment.ID)
	entryPath := fmt.Sprintf("/logs/%d", entry.ID)
	f.request(t, "GET", "/api/v1"+deploymentPath, "", ownerAPI, false, 200)
	f.request(t, "GET", "/api/v1"+deploymentPath, "", memberAPI, false, 403)
	assertForeignLogRoutes(t, f, "/api/v1"+deploymentPath,
		memberAPI, ownerAPI, marker,
		[]string{"/logs", "/logs/page", "/logs.txt", "/logs/stream", entryPath})
	assertForeignLogRoutes(t, f, deploymentPath, memberWeb, ownerWeb, marker,
		[]string{"/logs.txt", "/logs/stream"})
	ownPath := fmt.Sprintf("/api/v1/deployments/%d", ownDeployment.ID)
	f.request(t, "GET", ownPath, "", memberAPI, false, 200)
	body := f.request(t, "GET", ownPath+entryPath, "", memberAPI, false, 404)
	require.False(t, strings.Contains(string(body), marker))

	savedRelease, err := repo.Queries.GetRelease(t.Context(), release.ID)
	if err != nil || savedRelease != release {
		t.Fatalf("foreign release changed: %v", err)
	}
	savedVariable, err := repo.Queries.GetVariable(t.Context(), variable.ID)
	if err != nil || savedVariable != variable {
		t.Fatalf("foreign variable changed: %v", err)
	}
	savedPin, err := repo.Queries.GetReleaseArtifact(t.Context(), release.ID)
	require.NoError(t, err)
	require.Equal(t, pin, savedPin)
	assertSecurityAuditCount(t, f, 0)

	f.request(
		t,
		"PUT",
		foreignPath+variablePath,
		variableUpdate,
		ownerAPI,
		false,
		200,
	)
	updated, err := repo.Queries.GetVariable(t.Context(), variable.ID)
	require.NoError(t, err)
	require.Equal(
		t,
		sql.NullString{String: "updated", Valid: true},
		updated.Value,
	)
	f.request(t, "DELETE", foreignPath+releasePath, "", ownerAPI, false, 204)
	_, err = repo.Queries.GetRelease(t.Context(), release.ID)
	require.ErrorIs(t, err, sql.ErrNoRows)
	assertSecurityAuditCount(t, f, 2)
	for _, event := range []struct {
		action   string
		entityID int64
	}{
		{action: "update_variable", entityID: foreign.ID},
		{action: "delete_release", entityID: release.ID},
	} {
		var matches int
		require.NoError(t, repo.DB.QueryRowContext(t.Context(),
			`SELECT COUNT(*) FROM audit_log
			WHERE action = ? AND user_id = ? AND entity_id = ?
			AND json_extract(details, '$.project_id') = ?`,
			event.action, owner.ID, event.entityID, foreign.ID,
		).Scan(&matches))
		require.Equal(t, 1, matches, "audit action %s", event.action)
	}
}

func seedForeignArtifactPin(
	t *testing.T, f permissionFixture, release db.Release,
) db.ReleaseArtifact {
	t.Helper()
	repo := f.h.repo
	source, err := repo.CreatePackageRepository(t.Context(),
		db.CreatePackageRepositoryParams{
			ProjectID:   release.ProjectID,
			Name:        "Foreign packages",
			UrlTemplate: "https://repo.example/foreign-package-{version}.zip",
			AuthType:    "noauth",
		})
	require.NoError(t, err)
	require.NoError(t, repo.Queries.CreateReleaseArtifact(t.Context(),
		db.CreateReleaseArtifactParams{
			ReleaseID:    release.ID,
			RepositoryID: source.ID,
			Url:          "https://repo.example/foreign-package.zip",
			Version:      release.Version,
			Sha256:       strings.Repeat("a", 64),
			Size:         123,
		}))
	pin, err := repo.Queries.GetReleaseArtifact(t.Context(), release.ID)
	require.NoError(t, err)
	return pin
}

func assertForeignLogRoutes(
	t *testing.T, f permissionFixture, base string,
	member, owner permissionCredentials, marker string, paths []string,
) {
	t.Helper()
	for _, path := range paths {
		body := f.request(t, "GET", base+path, "", owner, false, 200)
		if !strings.Contains(string(body), marker) {
			t.Fatalf("allowed log response for %s omitted fixture line", path)
		}
		body = f.request(t, "GET", base+path, "", member, false, 403)
		if strings.Contains(string(body), marker) {
			t.Fatalf("denied log response for %s included fixture line", path)
		}
	}
}

func TestProjectMutationBindsCSRFToSessionAPIWebE2E(t *testing.T) {
	f := newPermissionFixture(t)
	repo := f.h.repo
	project := seedProject(t, repo)
	user := seedAPIUser(t, repo, "author@boundary.test", "admin")
	issue := func() db.Session {
		t.Helper()
		session, err := auth.IssueBrowserSession(
			t.Context(),
			repo,
			auth.BrowserSessionIssue{
				UserID: user.ID,
				Audit:  func(db.Session) {},
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	first, other := issue(), issue()
	path := fmt.Sprintf("/projects/%d", project.ID)
	savedName, auditCount := project.Name, 0
	for _, hx := range []bool{false, true} {
		for _, test := range []struct {
			name, csrf string
		}{
			{"missing", ""}, {"invalid", "invalid-csrf"},
			{"other-session", other.CsrfToken}, {"valid", first.CsrfToken},
		} {
			t.Run(fmt.Sprintf("htmx=%t/%s", hx, test.name), func(t *testing.T) {
				want, name := http.StatusForbidden, "forged"
				if test.name == "valid" {
					want, name = http.StatusOK, fmt.Sprintf(
						"csrf-control-%t",
						hx,
					)
					savedName = name
					auditCount++
				}
				status := submitProjectCSRFMutation(t, f, path, first.ID, name,
					test.csrf, hx)
				require.Equal(t, want, status, "CSRF mutation status")
				assertSecurityProjectState(t, f, project.ID, savedName,
					auditCount)
			})
		}
	}

	_, token := seedAPIToken(t, repo, user.ID)
	f.request(t, "PUT", "/api/v1"+path, `{"name":"bearer-control"}`,
		permissionCredentials{token: token}, false, 200)
	assertSecurityProjectState(t, f, project.ID, "bearer-control", 3)
}

func submitProjectCSRFMutation(
	t *testing.T, f permissionFixture, path, sessionID, name, csrf string,
	hx bool,
) int {
	t.Helper()
	form := url.Values{"name": {name}}
	if csrf != "" && !hx {
		form.Set("csrf_token", csrf)
	}
	req, err := http.NewRequestWithContext(t.Context(), "PUT",
		f.server.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "session", Value: sessionID})
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if hx {
		req.Header.Set("HX-Request", "true")
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
	}
	response, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusForbidden {
		body, err := io.ReadAll(response.Body)
		if err != nil || !strings.Contains(string(body), "Invalid CSRF token") {
			t.Fatalf("missing CSRF rejection: %v", err)
		}
	}
	return response.StatusCode
}

func assertSecurityProjectState(
	t *testing.T, f permissionFixture, id int64, name string, auditCount int,
) {
	t.Helper()
	saved, err := f.h.repo.Queries.GetProject(t.Context(), id)
	if err != nil || saved.Name != name {
		t.Fatalf("project name=%q, want %q: %v", saved.Name, name, err)
	}
	assertSecurityAuditCount(t, f, auditCount)
}

func assertSecurityAuditCount(t *testing.T, f permissionFixture, want int) {
	t.Helper()
	var got int
	if err := f.h.repo.DB.QueryRowContext(t.Context(),
		"SELECT COUNT(*) FROM audit_log").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("audit count=%d, want %d", got, want)
	}
}

func TestBrowserSessionRevocationAPIWebE2E(t *testing.T) {
	f := newPermissionFixture(t)
	f.server.Client().CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	repo := f.h.repo
	user := seedAPIUser(t, repo, "session@boundary.test", "admin")
	active := permissionCredentials{
		session: memberRoleSession(t, f.h, user.ID),
	}
	const expired = "expired-browser-session"
	const retained = "retained-browser-session"
	for _, item := range []struct {
		id     string
		expiry time.Duration
	}{{expired, -time.Hour}, {retained, time.Hour}} {
		_, err := repo.Queries.CreateSession(
			t.Context(),
			db.CreateSessionParams{
				ID: item.id, UserID: user.ID, CsrfToken: "session-fixture-csrf",
				ExpiresAt: time.Now().Add(item.expiry).Unix(),
			},
		)
		require.NoError(t, err)
	}
	_, token := seedAPIToken(t, repo, user.ID)
	f.request(t, "GET", "/projects", "", active, false, 200)
	f.request(t, "GET", "/projects", "",
		permissionCredentials{session: expired}, false, 303)
	f.request(t, "POST", "/logout", "", active, false, 303)
	f.request(t, "GET", "/projects", "", active, false, 303)
	f.request(t, "GET", "/projects", "",
		permissionCredentials{session: retained}, false, 200)
	f.request(t, "GET", "/api/v1/projects", "",
		permissionCredentials{session: retained}, false, 401)
	f.request(t, "GET", "/api/v1/projects", "",
		permissionCredentials{token: token}, false, 200)
	f.request(t, "GET", "/projects", "",
		permissionCredentials{token: token}, false, 303)
	_, err := repo.Queries.GetSession(t.Context(), db.GetSessionParams{
		ID: active.session, ExpiresAt: 0,
	})
	require.ErrorIs(t, err, sql.ErrNoRows)
	var actor, target int64
	require.NoError(t, repo.DB.QueryRowContext(t.Context(),
		"SELECT user_id, entity_id FROM audit_log WHERE action = 'logout'",
	).Scan(&actor, &target))
	require.Equal(t, user.ID, actor)
	require.Equal(t, user.ID, target)
	assertSecurityAuditCount(t, f, 1)
}
