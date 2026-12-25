//go:build e2e

package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

func TestAccessGroupsAPIWebE2E(t *testing.T) {
	f := newProjectGroupsE2E(t)
	ctx := t.Context()

	// Seed users: maintainer (member of team), project admin (global maintainer + direct project admin), viewer (global viewer).
	teamUser := seedAPIUser(t, f.h.repo, "team-user@example.test", "maintainer")
	_, teamToken := seedAPIToken(t, f.h.repo, teamUser.ID)

	projAdmin := seedAPIUser(
		t,
		f.h.repo,
		"proj-admin@example.test",
		"maintainer",
	)
	_, projAdminToken := seedAPIToken(t, f.h.repo, projAdmin.ID)

	viewer := seedAPIUser(t, f.h.repo, "viewer-ag@example.test", "viewer")
	_, viewerToken := seedAPIToken(t, f.h.repo, viewer.ID)
	viewerSess := memberRoleSession(t, f.h, viewer.ID)

	// Seed three projects; only first two will get team access.
	projA, err := f.h.repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "Payments API",
	})
	if err != nil {
		t.Fatalf("create projA: %v", err)
	}
	projB, err := f.h.repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "Payments Worker",
	})
	if err != nil {
		t.Fatalf("create projB: %v", err)
	}
	projC, err := f.h.repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "Billing Secret",
	})
	if err != nil {
		t.Fatalf("create projC: %v", err)
	}

	// Make projAdmin a direct project admin of projA only.
	if err := f.h.repo.Queries.AddProjectMember(ctx, db.AddProjectMemberParams{
		ProjectID: projA.ID, UserID: projAdmin.ID, Role: "admin",
	}); err != nil {
		t.Fatalf("add projAdmin: %v", err)
	}

	// Global admin creates access group via API.
	var createdGroup db.AccessGroup
	decodeLifecycleTest(
		t,
		f.api(t, "POST", "/api/v1/access-groups", map[string]any{
			"name":        "payments-team",
			"description": "Payments engineering",
		}, http.StatusCreated),
		&createdGroup,
	)

	// Non-admin cannot access global /api/v1/access-groups.
	apiDoWithToken(
		t,
		f.baseURL,
		projAdminToken,
		"GET",
		"/api/v1/access-groups",
		nil,
		http.StatusForbidden,
	)
	apiDoWithToken(
		t,
		f.baseURL,
		teamToken,
		"POST",
		"/api/v1/access-groups",
		map[string]any{"name": "nope"},
		http.StatusForbidden,
	)
	apiDoWithToken(
		t,
		f.baseURL,
		viewerToken,
		"GET",
		"/api/v1/access-groups",
		nil,
		http.StatusForbidden,
	)

	// Add teamUser and viewer to payments-team as local members.
	f.api(
		t, "POST",
		fmt.Sprintf("/api/v1/access-groups/%d/members", createdGroup.ID),
		map[string]any{"user_id": teamUser.ID},
		http.StatusCreated,
	)
	f.api(
		t, "POST",
		fmt.Sprintf("/api/v1/access-groups/%d/members", createdGroup.ID),
		map[string]any{"user_id": viewer.ID},
		http.StatusCreated,
	)

	// Project admin (not global admin) can assign existing access group to projA.
	apiDoWithToken(
		t, f.baseURL, projAdminToken, "POST",
		fmt.Sprintf("/api/v1/projects/%d/access-groups", projA.ID),
		map[string]any{"access_group_id": createdGroup.ID, "role": "deployer"},
		http.StatusCreated,
	)
	// Project admin cannot assign to projC (unrelated project).
	apiDoWithToken(
		t, f.baseURL, projAdminToken, "POST",
		fmt.Sprintf("/api/v1/projects/%d/access-groups", projC.ID),
		map[string]any{"access_group_id": createdGroup.ID, "role": "viewer"},
		http.StatusForbidden,
	)

	// Global admin assigns same group to projB with maintainer role.
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/projects/%d/access-groups", projB.ID),
		map[string]any{
			"access_group_id": createdGroup.ID,
			"role":            "maintainer",
		},
		http.StatusCreated,
	)

	// Add direct viewer membership for teamUser on projA (coexists with group deployer grant).
	f.api(
		t, "POST",
		fmt.Sprintf("/api/v1/projects/%d/members", projA.ID),
		map[string]any{"user_id": teamUser.ID, "role": "viewer"},
		http.StatusCreated,
	)

	// Project list for teamUser returns projA and projB only, no projC.
	listResp := apiDoWithToken(
		t,
		f.baseURL,
		teamToken,
		"GET",
		"/api/v1/projects",
		nil,
		http.StatusOK,
	)
	var projectsPage struct {
		Items []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"items"`
	}
	decodeLifecycleTest(t, listResp, &projectsPage)
	if len(projectsPage.Items) != 2 {
		t.Fatalf(
			"expected 2 accessible projects for teamUser, got %d",
			len(projectsPage.Items),
		)
	}
	apiDoWithToken(
		t,
		f.baseURL,
		teamToken,
		"GET",
		fmt.Sprintf("/api/v1/projects/%d", projC.ID),
		nil,
		http.StatusForbidden,
	)

	// Direct /members endpoint still lists only direct members (projAdmin and teamUser).
	directResp := f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/projects/%d/members", projA.ID),
		nil,
		http.StatusOK,
	)
	var directPage struct {
		Items []map[string]any `json:"items"`
	}
	decodeLifecycleTest(t, directResp, &directPage)
	if len(directPage.Items) != 2 {
		t.Fatalf(
			"expected 2 direct members on projA, got %d",
			len(directPage.Items),
		)
	}

	// Effective-members endpoint shows teamUser as deployer with direct + local_group sources.
	effResp := apiDoWithToken(
		t, f.baseURL, teamToken, "GET",
		fmt.Sprintf("/api/v1/projects/%d/effective-members", projA.ID),
		nil, http.StatusOK,
	)
	var effective []repository.EffectiveProjectMemberView
	decodeLifecycleTest(t, effResp, &effective)
	var foundTeamUser *repository.EffectiveProjectMemberView
	for i := range effective {
		if effective[i].UserID == teamUser.ID {
			foundTeamUser = &effective[i]
		}
	}
	if foundTeamUser == nil || foundTeamUser.Role != "deployer" ||
		foundTeamUser.ProjectRole != "deployer" ||
		len(foundTeamUser.Sources) != 2 {
		t.Fatalf("unexpected effective entry for teamUser: %#v", foundTeamUser)
	}

	// Global viewer remains read-only even when assigned to a group with admin role on projA.
	apiDoWithToken(
		t,
		f.baseURL,
		viewerToken,
		"PUT",
		fmt.Sprintf(
			"/api/v1/projects/%d/access-groups/%d",
			projA.ID,
			createdGroup.ID,
		),
		map[string]any{"role": "admin"},
		http.StatusForbidden,
	)
	f.api(
		t,
		"PUT",
		fmt.Sprintf(
			"/api/v1/projects/%d/access-groups/%d",
			projA.ID,
			createdGroup.ID,
		),
		map[string]any{"role": "admin"},
		http.StatusOK,
	)
	apiDoWithToken(
		t, f.baseURL, viewerToken, "POST",
		fmt.Sprintf("/api/v1/projects/%d/releases", projA.ID),
		map[string]any{"version": "1.0.0"},
		http.StatusForbidden,
	)

	// Web UI: admin page lists the group; project edit page shows assigned group and effective access.
	adminPage := webGetWithSession(
		t,
		f.baseURL,
		f.session,
		"/admin/access-groups",
		http.StatusOK,
	)
	if !strings.Contains(adminPage, "payments-team") {
		t.Fatalf("expected payments-team on /admin/access-groups")
	}
	editPage := webGetWithSession(
		t, f.baseURL, f.session,
		fmt.Sprintf("/projects/%d/edit", projA.ID),
		http.StatusOK,
	)
	if !strings.Contains(editPage, "Assigned Access Groups") ||
		!strings.Contains(editPage, "Effective Access") ||
		!strings.Contains(editPage, "payments-team") {
		t.Fatalf("expected access group sections on project edit page")
	}

	// Web UI: viewer is blocked from posting project access group changes (CSRF + viewer guard).
	form := url.Values{
		"access_group_id": {fmt.Sprint(createdGroup.ID)},
		"role":            {"admin"},
		"csrf_token":      {f.csrf},
	}
	req, err := http.NewRequest(
		http.MethodPost,
		f.baseURL+fmt.Sprintf("/projects/%d/access-groups", projA.ID),
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		t.Fatalf("build viewer post request: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "session", Value: viewerSess})
	viewerPostResp, err := f.client.Do(req)
	if err != nil {
		t.Fatalf("viewer post: %v", err)
	}
	_ = viewerPostResp.Body.Close()
	if viewerPostResp.StatusCode != http.StatusForbidden {
		t.Fatalf(
			"expected 403 for viewer web POST, got %d",
			viewerPostResp.StatusCode,
		)
	}

	// Verify global-admin missing-project lookups return 404 (not empty 200).
	f.api(
		t,
		"GET",
		"/api/v1/projects/999999/access-groups",
		nil,
		http.StatusNotFound,
	)
	f.api(
		t,
		"GET",
		"/api/v1/projects/999999/effective-members",
		nil,
		http.StatusNotFound,
	)

	// Empty mappings and unassigned project groups return JSON [] (not null).
	emptyMappings := f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/access-groups/%d/oidc-mappings", createdGroup.ID),
		nil,
		http.StatusOK,
	)
	if strings.TrimSpace(string(emptyMappings)) != "[]" {
		t.Fatalf("expected [] for empty oidc-mappings, got %s", emptyMappings)
	}
	emptyProjGroups := f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/projects/%d/access-groups", projC.ID),
		nil,
		http.StatusOK,
	)
	if strings.TrimSpace(string(emptyProjGroups)) != "[]" {
		t.Fatalf(
			"expected [] for empty project access-groups, got %s",
			emptyProjGroups,
		)
	}

	// Verify OIDC mapping CRUD via API and clean member DTO serialization.
	var mappingResp db.OidcAccessGroupMapping
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			fmt.Sprintf(
				"/api/v1/access-groups/%d/oidc-mappings",
				createdGroup.ID,
			),
			map[string]any{
				"issuer":         "https://idp.example.test/",
				"provider_group": "Payments-Exact",
				"enabled":        true,
			},
			http.StatusCreated,
		),
		&mappingResp,
	)
	f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/access-groups/%d/oidc-mappings", createdGroup.ID),
		nil,
		http.StatusOK,
	)
	f.api(
		t,
		"PUT",
		fmt.Sprintf(
			"/api/v1/access-groups/%d/oidc-mappings/%d",
			createdGroup.ID,
			mappingResp.ID,
		),
		map[string]any{
			"issuer":         "https://idp.example.test/",
			"provider_group": "Payments-Retargeted",
			"enabled":        false,
		},
		http.StatusOK,
	)
	// Stale web toggle form carrying old provider_group returns 409 and preserves retargeted mapping.
	staleToggle := url.Values{
		"toggle":         {"1"},
		"issuer":         {"https://idp.example.test/"},
		"provider_group": {"Payments-Exact"},
		"enabled":        {"1"},
		"csrf_token":     {f.csrf},
	}
	staleReq, _ := http.NewRequest(
		http.MethodPost,
		f.baseURL+fmt.Sprintf(
			"/admin/access-groups/%d/oidc-mappings/%d",
			createdGroup.ID,
			mappingResp.ID,
		),
		strings.NewReader(staleToggle.Encode()),
	)
	staleReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	staleReq.AddCookie(&http.Cookie{Name: "session", Value: f.session})
	staleResp, err := f.client.Do(staleReq)
	if err != nil {
		t.Fatalf("stale toggle post: %v", err)
	}
	_ = staleResp.Body.Close()
	if staleResp.StatusCode != http.StatusConflict {
		t.Fatalf(
			"expected 409 for stale mapping toggle, got %d",
			staleResp.StatusCode,
		)
	}
	keptMapping, err := f.h.repo.Queries.GetOIDCAccessGroupMapping(
		ctx,
		db.GetOIDCAccessGroupMappingParams{
			AccessGroupID: createdGroup.ID,
			ID:            mappingResp.ID,
		},
	)
	if err != nil || keptMapping.ProviderGroup != "Payments-Retargeted" ||
		keptMapping.Enabled != 0 {
		t.Fatalf("stale toggle modified mapping: %#v err=%v", keptMapping, err)
	}

	membersBody := f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/access-groups/%d/members", createdGroup.ID),
		nil,
		http.StatusOK,
	)
	if strings.Contains(string(membersBody), `"Int64"`) {
		t.Fatalf("member list leaked raw sql.NullInt64 JSON: %s", membersBody)
	}
	f.api(
		t,
		"DELETE",
		fmt.Sprintf(
			"/api/v1/access-groups/%d/oidc-mappings/%d",
			createdGroup.ID,
			mappingResp.ID,
		),
		nil,
		http.StatusNoContent,
	)

	// Verify scoped admin token is rejected on global /api/v1/access-groups.
	scopedTokenID, scopedTokenSecret := seedAPIToken(t, f.h.repo, 1)
	if err := repository.SaveTokenScope(
		ctx,
		f.h.repo.Queries,
		scopedTokenID,
		repository.TokenScope{
			Scope:      repository.TokenScopeScoped,
			Role:       "admin",
			ProjectIDs: []int64{projA.ID},
		},
	); err != nil {
		t.Fatalf("scope token: %v", err)
	}
	apiDoWithToken(
		t,
		f.baseURL,
		scopedTokenSecret,
		"GET",
		"/api/v1/access-groups",
		nil,
		http.StatusForbidden,
	)

	// Verify global admin-ceiling token is rejected on global /api/v1/access-groups.
	ceilingTokenID, ceilingTokenSecret := seedAPIToken(t, f.h.repo, 1)
	if err := repository.SaveTokenScope(
		ctx,
		f.h.repo.Queries,
		ceilingTokenID,
		repository.TokenScope{
			Scope: repository.TokenScopeGlobal,
			Role:  "admin",
		},
	); err != nil {
		t.Fatalf("set global admin ceiling token: %v", err)
	}
	apiDoWithToken(
		t,
		f.baseURL,
		ceilingTokenSecret,
		"GET",
		"/api/v1/access-groups",
		nil,
		http.StatusForbidden,
	)

	// Web UI: read-only viewer sees Assigned Access Groups and Effective Access without write controls.
	viewerEditPage := webGetWithSession(
		t,
		f.baseURL,
		viewerSess,
		fmt.Sprintf("/projects/%d/edit", projA.ID),
		http.StatusOK,
	)
	if !strings.Contains(viewerEditPage, "Assigned Access Groups") ||
		!strings.Contains(viewerEditPage, "Effective Access") ||
		strings.Contains(viewerEditPage, "Assign group") {
		t.Fatalf("unexpected read-only viewer edit page for access groups")
	}

	// Web UI: denied HTMX write by a non-admin member returns 200 toast and creates ZERO audit entries.
	deniedUser := seedAPIUser(
		t,
		f.h.repo,
		"non-admin-ag@example.test",
		"maintainer",
	)
	if err := f.h.repo.Queries.AddProjectMember(ctx, db.AddProjectMemberParams{
		ProjectID: projA.ID, UserID: deniedUser.ID, Role: "viewer",
	}); err != nil {
		t.Fatalf("add deniedUser: %v", err)
	}
	deniedSess := memberRoleSession(t, f.h, deniedUser.ID)
	beforeAudits, err := f.h.repo.Queries.ListAuditLogs(ctx, 200)
	if err != nil {
		t.Fatalf("list audits before denied HTMX: %v", err)
	}
	deniedForm := url.Values{
		"access_group_id": {fmt.Sprint(createdGroup.ID)},
		"role":            {"admin"},
		"csrf_token":      {f.csrf},
	}
	deniedReq, _ := http.NewRequest(
		http.MethodPost,
		f.baseURL+fmt.Sprintf("/projects/%d/access-groups", projA.ID),
		strings.NewReader(deniedForm.Encode()),
	)
	deniedReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	deniedReq.Header.Set("HX-Request", "true")
	deniedReq.AddCookie(&http.Cookie{Name: "session", Value: deniedSess})
	deniedResp, err := f.client.Do(deniedReq)
	if err != nil {
		t.Fatalf("denied HTMX post: %v", err)
	}
	_ = deniedResp.Body.Close()
	if deniedResp.StatusCode != http.StatusOK {
		t.Fatalf(
			"expected 200 toast on denied HTMX write, got %d",
			deniedResp.StatusCode,
		)
	}
	afterAudits, err := f.h.repo.Queries.ListAuditLogs(ctx, 200)
	if err != nil {
		t.Fatalf("list audits after denied HTMX: %v", err)
	}
	if len(afterAudits) != len(beforeAudits) {
		t.Fatalf(
			"denied HTMX write emitted audit log: before=%d after=%d",
			len(beforeAudits),
			len(afterAudits),
		)
	}

	// Web UI: direct-role HTMX PUT refreshes both #project-members and OOB #project-access-groups.
	roleForm := url.Values{"role": {"maintainer"}, "csrf_token": {f.csrf}}
	roleReq, _ := http.NewRequest(
		http.MethodPut,
		f.baseURL+fmt.Sprintf("/projects/%d/members/%d", projA.ID, teamUser.ID),
		strings.NewReader(roleForm.Encode()),
	)
	roleReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	roleReq.Header.Set("HX-Request", "true")
	roleReq.AddCookie(&http.Cookie{Name: "session", Value: f.session})
	roleResp, err := f.client.Do(roleReq)
	if err != nil {
		t.Fatalf("HTMX role update: %v", err)
	}
	roleBody, _ := io.ReadAll(roleResp.Body)
	_ = roleResp.Body.Close()
	if roleResp.StatusCode != http.StatusOK ||
		!strings.Contains(string(roleBody), `id="project-members"`) ||
		!strings.Contains(string(roleBody), `hx-swap-oob="outerHTML"`) {
		t.Fatalf(
			"expected OOB access-groups refresh on direct member update, status=%d",
			roleResp.StatusCode,
		)
	}

	// Verify audit records were created for access group operations.
	audits, err := f.h.repo.Queries.ListAuditLogs(ctx, 50)
	if err != nil {
		t.Fatalf("list audit log: %v", err)
	}
	seenActions := map[string]bool{}
	for _, a := range audits {
		seenActions[a.Action] = true
	}
	for _, want := range []string{
		"create_access_group",
		"add_access_group_member",
		"assign_project_access_group",
		"update_project_access_group",
	} {
		if !seenActions[want] {
			t.Fatalf(
				"missing expected audit action %q in %v",
				want,
				seenActions,
			)
		}
	}

	// Verify CanStreamDeployment immediately revokes stream when last group source is removed.
	rel, err := f.h.repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: projB.ID, Version: "v1", StepsJson: "[]",
	})
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	env, err := f.h.repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{
			Name: "prod-ag",
		},
	)
	if err != nil {
		t.Fatalf("create env: %v", err)
	}
	dep, err := f.h.repo.Queries.CreateDeployment(
		ctx,
		db.CreateDeploymentParams{
			ReleaseID: rel.ID, EnvironmentID: env.ID, Status: "running",
		},
	)
	if err != nil {
		t.Fatalf("create deployment: %v", err)
	}
	streamReq, _ := http.NewRequest(http.MethodGet, f.baseURL, nil)
	streamReq.Header.Set("Authorization", "Bearer "+teamToken)
	streamReq = auth.SetUser(streamReq, teamUser)
	if !auth.CanStreamDeployment(streamReq, f.h.repo, dep.ID) {
		t.Fatal(
			"expected teamUser to stream projB deployment while in payments-team",
		)
	}
	f.api(
		t,
		"DELETE",
		fmt.Sprintf(
			"/api/v1/projects/%d/access-groups/%d",
			projB.ID,
			createdGroup.ID,
		),
		nil,
		http.StatusNoContent,
	)
	if auth.CanStreamDeployment(streamReq, f.h.repo, dep.ID) {
		t.Fatal(
			"expected stream access revoked immediately after removing last access group",
		)
	}

	// Verify group CRUD update/delete via API.
	f.api(
		t,
		"PUT",
		fmt.Sprintf("/api/v1/access-groups/%d", createdGroup.ID),
		map[string]any{"name": "payments-team-v2", "description": "Updated"},
		http.StatusOK,
	)
	f.api(
		t,
		"DELETE",
		fmt.Sprintf("/api/v1/access-groups/%d", createdGroup.ID),
		nil,
		http.StatusNoContent,
	)
}

func apiDoWithToken(
	t *testing.T,
	baseURL, token, method, path string,
	body any,
	wantStatus int,
) []byte {
	t.Helper()
	var r io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		r = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, baseURL+path, r)
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request %s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantStatus {
		t.Fatalf(
			"%s %s status=%d want=%d body=%s",
			method,
			path,
			resp.StatusCode,
			wantStatus,
			b,
		)
	}
	return b
}

func webGetWithSession(
	t *testing.T,
	baseURL, session, path string,
	wantStatus int,
) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+path, nil)
	if err != nil {
		t.Fatalf("new request GET %s: %v", path, err)
	}
	req.AddCookie(&http.Cookie{Name: "session", Value: session})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantStatus {
		t.Fatalf(
			"GET %s status=%d want=%d body=%s",
			path,
			resp.StatusCode,
			wantStatus,
			b,
		)
	}
	return string(b)
}
