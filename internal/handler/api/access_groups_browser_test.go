//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"durpdeploy/internal/db"
)

func TestAccessGroupsBrowserE2E(t *testing.T) {
	f := newProjectGroupsE2E(t)
	ctx := t.Context()

	teamUser := seedAPIUser(
		t, f.h.repo, "ag-browser-team@example.test", "maintainer",
	)
	viewerUser := seedAPIUser(
		t, f.h.repo, "ag-browser-viewer@example.test", "viewer",
	)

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
	if _, err := f.h.repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "Billing Secret",
	}); err != nil {
		t.Fatalf("create projC: %v", err)
	}

	// Keep a second group unassigned on projA so the assign form renders for admins.
	if _, err := f.h.repo.SaveAccessGroup(
		ctx, 0, "ops-review", "Secondary review group",
	); err != nil {
		t.Fatalf("create secondary access group: %v", err)
	}

	if err := f.h.repo.Queries.AddProjectMember(ctx, db.AddProjectMemberParams{
		ProjectID: projA.ID,
		UserID:    teamUser.ID,
		Role:      "viewer",
	}); err != nil {
		t.Fatalf("add direct viewer: %v", err)
	}

	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)

	groupID := createAccessGroupInBrowser(t, b, f.baseURL)
	manageAccessGroupDetailInBrowser(
		t, b, f.baseURL, groupID, teamUser, viewerUser,
	)
	verifyProjectAccessGroupUI(
		t, b, f.baseURL, groupID, projA.ID, projB.ID, teamUser, viewerUser,
	)
	verifyAccessGroupMemberPermissions(t, b, f, groupID, projA.ID, teamUser)
	verifyAccessGroupViewerPermissions(t, b, f, groupID, projA.ID, viewerUser)
}

func createAccessGroupInBrowser(
	t *testing.T,
	b *packageBrowser,
	baseURL string,
) int64 {
	t.Helper()
	b.navigateBackTest(t, baseURL+"/admin/access-groups")
	b.wait(t, `document.querySelector('#new-access-group-name')`)
	assertNoHorizontalOverflow(t, b, "access-groups list", 1280)
	if string(b.evaluate(
		t,
		`document.body.innerText.includes('Catalog Project Groups')`,
	)) != "true" {
		t.Fatal("access groups page omits catalog-group distinction notice")
	}
	b.evaluate(t, `(() => {
		const name = document.querySelector('#new-access-group-name');
		name.value = 'payments-team';
		const desc = document.querySelector('#new-access-group-description');
		desc.value = 'Payments engineering';
		name.form.querySelector('button[type="submit"]').click();
		return true;
	})()`)
	b.wait(t, `/^\/admin\/access-groups\/\d+$/.test(location.pathname)`)
	rawID := strings.Trim(
		string(b.evaluate(t, `location.pathname.split('/').pop()`)),
		`"`,
	)
	groupID, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || groupID <= 0 {
		t.Fatalf("unexpected access group ID %q: %v", rawID, err)
	}
	return groupID
}

func manageAccessGroupDetailInBrowser(
	t *testing.T,
	b *packageBrowser,
	baseURL string,
	groupID int64,
	teamUser, viewerUser *db.User,
) {
	t.Helper()
	if string(b.evaluate(
		t,
		`document.body.innerText.includes('not immediate between logins')`,
	)) != "true" {
		t.Fatal("detail page omits OIDC login-sync notice")
	}
	for _, user := range []*db.User{teamUser, viewerUser} {
		b.evaluate(t, fmt.Sprintf(`(() => {
			const sel = document.querySelector('#add-group-member-user');
			sel.value = %q;
			sel.form.querySelector('button[type="submit"]').click();
			return true;
		})()`, fmt.Sprint(user.ID)))
		b.wait(t, fmt.Sprintf(`(() => {
			const section = [...document.querySelectorAll('section')]
				.find(el => el.querySelector('h2')?.textContent.trim() === 'Members');
			if (!section) return false;
			return [...section.querySelectorAll('tbody tr')].some(row => {
				const cells = row.querySelectorAll('td');
				return cells.length >= 3 &&
					cells[1].textContent.trim() === %q &&
					cells[2].querySelector('.badge')?.textContent.trim() === 'Local';
			});
		})()`, user.Email))
	}
	b.evaluate(t, `(() => {
		const issuer = document.querySelector('#new-mapping-issuer');
		const group = document.querySelector('#new-mapping-group');
		issuer.value = 'https://idp.example.test/';
		group.value = 'Payments-Exact';
		issuer.form.querySelector('button[type="submit"]').click();
		return true;
	})()`)
	b.wait(t, `(() => {
		const txt = document.body.innerText;
		return txt.includes('Payments-Exact') && txt.includes('Enabled');
	})()`)
	b.evaluate(t, `(() => {
		const btn = [...document.querySelectorAll('button')]
			.find(el => el.textContent.trim() === 'Disable');
		btn.click();
		return true;
	})()`)
	b.wait(t, `document.body.innerText.includes('Disabled')`)
	for _, width := range []int{375, 1280} {
		assertNoHorizontalOverflow(t, b, "access-group detail", width)
		b.screenshot(t, fmt.Sprintf("access-groups-detail-%d", width))
	}
	b.navigateBackTest(t, baseURL+"/admin/access-groups")
	b.wait(t, `document.body.innerText.includes('payments-team')`)
	assertNoHorizontalOverflow(t, b, "access-groups list populated", 375)
	assertNoHorizontalOverflow(t, b, "access-groups list populated", 1280)
	b.screenshot(t, "access-groups-list-1280")
}

func verifyProjectAccessGroupUI(
	t *testing.T,
	b *packageBrowser,
	baseURL string,
	groupID, projAID, projBID int64,
	teamUser, viewerUser *db.User,
) {
	t.Helper()
	assignGroupOnProjectEdit(t, b, baseURL, projAID, groupID, "deployer")
	if string(b.evaluate(t, fmt.Sprintf(`(() => {
		const section = document.querySelector('#project-access-groups');
		const row = section.querySelector('tr[data-access-group-id="%d"]');
		return !!section.querySelector('#assign-access-group-%d') &&
			!!row &&
			!!row.querySelector('form[hx-put]') &&
			!!row.querySelector('select[name="role"]') &&
			!!row.querySelector('button[hx-delete]');
	})()`, groupID, projAID))) != "true" {
		t.Fatal("admin does not see all project access group controls")
	}
	assertEffectiveRow(
		t, b, teamUser.ID, "deployer", "deployer",
		[]string{"Direct (viewer)", "Group: payments-team (local, deployer)"},
	)
	assertEffectiveRow(
		t, b, viewerUser.ID, "viewer", "deployer",
		[]string{"Group: payments-team (local, deployer)"},
	)

	// Update group role from deployer to maintainer via the UI.
	b.evaluate(t, fmt.Sprintf(`(() => {
		const row = document.querySelector('tr[data-access-group-id="%d"]');
		const sel = row.querySelector('select[name="role"]');
		sel.value = 'maintainer';
		row.querySelector('button[type="submit"]').click();
		return true;
	})()`, groupID))
	assertEffectiveRow(
		t, b, teamUser.ID, "maintainer", "maintainer",
		[]string{
			"Direct (viewer)",
			"Group: payments-team (local, maintainer)",
		},
	)
	assertEffectiveRow(
		t, b, viewerUser.ID, "viewer", "maintainer",
		[]string{"Group: payments-team (local, maintainer)"},
	)
	for _, width := range []int{375, 1280} {
		assertNoHorizontalOverflow(t, b, "project edit access groups", width)
		b.screenshot(t, fmt.Sprintf("access-groups-project-edit-%d", width))
	}

	// Assign same group to projB, verify detail page lists both, then unassign.
	assignGroupOnProjectEdit(t, b, baseURL, projBID, groupID, "deployer")
	b.navigateBackTest(
		t,
		fmt.Sprintf("%s/admin/access-groups/%d", baseURL, groupID),
	)
	b.wait(t, `(() => {
		const txt = document.body.innerText;
		return txt.includes('Payments API') && txt.includes('Payments Worker');
	})()`)
	b.navigateBackTest(t, fmt.Sprintf("%s/projects/%d/edit", baseURL, projBID))
	b.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('tr[data-access-group-id="%d"]')`,
			groupID,
		),
	)
	b.wire.events = nil
	b.evaluate(t, fmt.Sprintf(`setTimeout(() => {
		const row = document.querySelector('tr[data-access-group-id="%d"]');
		row.querySelector('button[hx-delete]').click();
	}, 0); true`, groupID))
	if err := b.wire.waitEvent(
		"Page.javascriptDialogOpening",
		b.session,
	); err != nil {
		t.Fatal(err)
	}
	b.call(
		t,
		"Page.handleJavaScriptDialog",
		map[string]bool{"accept": true},
		&struct{}{},
	)
	b.wait(t, fmt.Sprintf(
		`!document.querySelector('tr[data-access-group-id="%d"]')`,
		groupID,
	))
}

func assignGroupOnProjectEdit(
	t *testing.T,
	b *packageBrowser,
	baseURL string,
	projectID, groupID int64,
	role string,
) {
	t.Helper()
	b.navigateBackTest(
		t,
		fmt.Sprintf("%s/projects/%d/edit", baseURL, projectID),
	)
	selID := fmt.Sprintf("#assign-access-group-%d", projectID)
	roleID := fmt.Sprintf("#assign-access-group-role-%d", projectID)
	b.wait(t, fmt.Sprintf(`document.querySelector(%q)`, selID))
	b.evaluate(t, fmt.Sprintf(`(() => {
		const group = document.querySelector(%q);
		const role = document.querySelector(%q);
		group.value = %q;
		role.value = %q;
		group.form.querySelector('button[type="submit"]').click();
		return true;
	})()`, selID, roleID, fmt.Sprint(groupID), role))
	b.wait(t, fmt.Sprintf(
		`document.querySelector('tr[data-access-group-id="%d"]')`,
		groupID,
	))
}

func verifyAccessGroupMemberPermissions(
	t *testing.T,
	b *packageBrowser,
	f *artifactE2E,
	groupID, projAID int64,
	teamUser *db.User,
) {
	t.Helper()
	b.setBackTestSession(t, f.baseURL, memberRoleSession(t, f.h, teamUser.ID))
	b.navigateBackTest(t, f.baseURL+"/projects")
	b.wait(t, `document.body.innerText.includes('Payments API')`)
	if string(b.evaluate(t, `(() => {
		const txt = document.body.innerText;
		return !txt.includes('Payments Worker') && !txt.includes('Billing Secret');
	})()`)) != "true" {
		t.Fatal("group member sees unassigned projects in /projects")
	}
	b.navigateBackTest(
		t,
		fmt.Sprintf("%s/projects/%d/edit", f.baseURL, projAID),
	)
	b.wait(t, `document.querySelector('#project-access-groups')`)
	if string(b.evaluate(t, fmt.Sprintf(`(() => {
		const section = document.querySelector('#project-access-groups');
		return section.innerText.includes('payments-team') &&
			!section.querySelector('#assign-access-group-%d') &&
			!section.querySelector('form[hx-put]') &&
			!section.querySelector('select[name="role"]') &&
			!section.querySelector('button[hx-delete]');
	})()`, projAID))) != "true" {
		t.Fatal(
			"non-admin group member sees project access group write controls",
		)
	}
	b.call(t, "Page.navigate", map[string]string{
		"url": f.baseURL + "/admin/access-groups",
	}, &struct{}{})
	b.wait(t, `document.readyState === 'complete'`)
	if string(b.evaluate(t, `(async () => {
		const resp = await fetch('/admin/access-groups');
		return resp.status === 403 && !document.querySelector('#new-access-group-name');
	})()`)) != "true" {
		t.Fatal("non-admin user was not denied /admin/access-groups")
	}
}

func verifyAccessGroupViewerPermissions(
	t *testing.T,
	b *packageBrowser,
	f *artifactE2E,
	groupID, projAID int64,
	viewerUser *db.User,
) {
	t.Helper()
	f.api(
		t,
		"PUT",
		fmt.Sprintf("/api/v1/projects/%d/access-groups/%d", projAID, groupID),
		map[string]any{"role": "admin"},
		200,
	)
	b.setBackTestSession(t, f.baseURL, memberRoleSession(t, f.h, viewerUser.ID))
	b.navigateBackTest(t, fmt.Sprintf("%s/projects/%d", f.baseURL, projAID))
	b.wait(t, `document.querySelector('#project-detail')`)
	if string(b.evaluate(t, `(() => {
		const main = document.querySelector('#project-detail');
		return !main.querySelector('a[href$="/deploy"]') &&
			!main.querySelector('a[href$="/edit"]');
	})()`)) != "true" {
		t.Fatal("global viewer with admin group grant sees write controls")
	}
	b.navigateBackTest(
		t,
		fmt.Sprintf("%s/projects/%d/edit", f.baseURL, projAID),
	)
	b.wait(t, `document.querySelector('#project-access-groups')`)
	if string(b.evaluate(t, fmt.Sprintf(`(() => {
		const section = document.querySelector('#project-access-groups');
		return section.innerText.includes('payments-team') &&
			!section.querySelector('#assign-access-group-%d') &&
			!section.querySelector('form[hx-put]') &&
			!section.querySelector('select[name="role"]') &&
			!section.querySelector('button[hx-delete]');
	})()`, projAID))) != "true" {
		t.Fatal("global viewer sees project access group write controls")
	}
	if string(b.evaluate(t, fmt.Sprintf(`(async () => {
		const response = await fetch(%q, {
			method: 'POST',
			headers: {
				'Content-Type': 'application/x-www-form-urlencoded',
				'X-CSRF-Token': 'member-role-csrf',
				'HX-Request': 'true',
			},
			body: 'access_group_id=%d&role=admin',
		});
		if (response.status !== 200) return false;
		const payload = JSON.parse(response.headers.get('HX-Trigger') || '{}');
		return payload.makeToast?.message === 'Viewers cannot perform write operations';
	})()`, fmt.Sprintf("/projects/%d/access-groups", projAID), groupID))) != "true" {
		t.Fatal("forged viewer access group write was not blocked as viewer")
	}
}

func assertEffectiveRow(
	t *testing.T,
	b *packageBrowser,
	userID int64,
	wantEffective, wantProjectGrant string,
	wantBadges []string,
) {
	t.Helper()
	checks := make([]string, 0, len(wantBadges))
	for _, badge := range wantBadges {
		checks = append(checks, fmt.Sprintf(`badges.includes(%q)`, badge))
	}
	b.wait(t, fmt.Sprintf(`(() => {
		const row = document.querySelector('tr[data-effective-user-id="%d"]');
		if (!row) return false;
		const cells = row.querySelectorAll('td');
		if (cells.length < 5) return false;
		const badges = [...cells[4].querySelectorAll('.badge')]
			.map(el => el.textContent.trim());
		return cells[2].textContent.trim() === %q &&
			cells[3].textContent.trim() === %q &&
			%s;
	})()`, userID, wantEffective, wantProjectGrant, strings.Join(checks, " && ")))
}

func assertNoHorizontalOverflow(
	t *testing.T,
	b *packageBrowser,
	page string,
	width int,
) {
	t.Helper()
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": width, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	}, &struct{}{})
	if string(b.evaluate(
		t,
		`document.documentElement.scrollWidth <= innerWidth`,
	)) != "true" {
		t.Fatalf("%s overflows horizontally at %dpx", page, width)
	}
}
