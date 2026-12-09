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
	admin := seedAPIUser(t, repo, "admin@boundary.test", "admin")
	if err := repo.Queries.AddProjectMember(t.Context(),
		db.AddProjectMemberParams{
			ProjectID: project.ID, UserID: member.ID, Role: "maintainer",
		},
	); err != nil {
		t.Fatal(err)
	}
	_, memberToken := seedAPIToken(t, repo, member.ID)
	_, adminToken := seedAPIToken(t, repo, admin.ID)
	memberAPI := permissionCredentials{token: memberToken}
	adminAPI := permissionCredentials{token: adminToken}
	memberWeb := permissionCredentials{
		session: memberRoleSession(t, f.h, member.ID),
	}
	adminWeb := permissionCredentials{
		session: memberRoleSession(t, f.h, admin.ID),
	}
	release := seedRelease(t, repo, foreign.ID)
	deployment := seedDeployment(t, repo, release.ID, seedEnv(t, repo).ID,
		"succeeded")
	const marker = "foreign-project-log"
	if _, err := repo.Queries.CreateDeploymentLog(t.Context(),
		db.CreateDeploymentLogParams{DeploymentID: deployment.ID, Line: marker},
	); err != nil {
		t.Fatal(err)
	}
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
		{variablePath, variable.Value.String},
	} {
		body := f.request(
			t,
			"GET",
			foreignPath+test.path,
			"",
			adminAPI,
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
	f.request(t, "PUT", projectPath+variablePath,
		`{"name":"BOUNDARY_VALUE","value":"forged"}`, memberAPI, false, 404)
	deploymentPath := fmt.Sprintf("/deployments/%d", deployment.ID)
	f.request(t, "GET", "/api/v1"+deploymentPath, "", adminAPI, false, 200)
	f.request(t, "GET", "/api/v1"+deploymentPath, "", memberAPI, false, 403)
	assertForeignLogRoutes(t, f, "/api/v1"+deploymentPath,
		memberAPI, adminAPI, marker,
		[]string{"/logs", "/logs/page", "/logs.txt", "/logs/stream"})
	assertForeignLogRoutes(t, f, deploymentPath, memberWeb, adminWeb, marker,
		[]string{"/logs.txt", "/logs/stream"})

	savedRelease, err := repo.Queries.GetRelease(t.Context(), release.ID)
	if err != nil || savedRelease != release {
		t.Fatalf("foreign release changed: %v", err)
	}
	savedVariable, err := repo.Queries.GetVariable(t.Context(), variable.ID)
	if err != nil || savedVariable != variable {
		t.Fatalf("foreign variable changed: %v", err)
	}
	assertSecurityAuditCount(t, f, 0)
}

func assertForeignLogRoutes(
	t *testing.T, f permissionFixture, base string,
	member, admin permissionCredentials, marker string, paths []string,
) {
	t.Helper()
	for _, path := range paths {
		body := f.request(t, "GET", base+path, "", admin, false, 200)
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
