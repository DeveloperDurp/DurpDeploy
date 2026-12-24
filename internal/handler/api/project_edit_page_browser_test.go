//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"strings"
	"testing"
)

func TestProjectEditPageBrowserE2E(t *testing.T) {
	f := newPermissionFixture(t)
	original := seedProject(t, f.h.repo)
	admin := seedAPIUser(t, f.h.repo, "edit-page-admin@example.test", "admin")
	_, token := seedAPIToken(t, f.h.repo, admin.ID)
	apiRequest := func(method, path, body string, status int) []byte {
		t.Helper()
		return f.request(t, method, "/api/v1"+path, body,
			permissionCredentials{token: token}, false, status)
	}
	apiRequest("POST", "/projects", `{"name":"duplicate-project"}`, 201)
	var lifecycle struct{ ID int64 }
	decodeLifecycleTest(t, apiRequest("POST", "/lifecycles",
		`{"name":"edit page lifecycle"}`, 201), &lifecycle)
	member := seedAPIUser(
		t,
		f.h.repo,
		"edit-page-member@example.test",
		"deployer",
	)
	seedAPIUser(t, f.h.repo,
		strings.Repeat("edit-page-member-", 10)+"@example.test", "deployer")
	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.server.URL, memberRoleSession(t, f.h, admin.ID))
	path := fmt.Sprintf("/projects/%d", original.ID)
	b.navigateBackTest(t, f.server.URL+path)
	if string(b.evaluate(t, `!document.querySelector(
'#project-detail .page-header a[href$="/edit"], #project-edit-dialog')`)) != "true" {
		t.Fatal("project overview still shows the previous Edit control")
	}
	open := func() {
		openProjectEditor(t, b, f.server.URL+path)
	}
	open()
	b.captureNavigation(t, "project-edit-page", func() {
		b.wait(t, `(() => {
 const page = document.querySelector('#project-settings-panel');
 const sections = page.querySelectorAll(':scope > div > details');
 const name = document.querySelector('#project-name').getBoundingClientRect();
 const description = document.querySelector('#project-description').getBoundingClientRect();
 const title = page.querySelector('.page-header h1').getBoundingClientRect();
 const save = page.querySelector('.page-header button').getBoundingClientRect();
 return sections.length === 4 && [...sections].every(section =>
   section.matches('.collapse.collapse-arrow') &&
   section.firstElementChild.matches('summary.collapse-title')) &&
   document.documentElement.scrollWidth <= innerWidth &&
   (innerWidth >= 768 || save.top >= title.bottom) &&
   (innerWidth < 1024 ? name.left === description.left :
     page.clientWidth >= innerWidth * 0.9 && name.right < description.left);
})()`)
	})
	// Navigating to Overview discards the unsaved draft.
	b.evaluate(t, `document.querySelector('#project-name').value = 'discard';
 document.querySelector('[data-project-form] [data-project-subnav-tabs] a').click(); true`)
	b.waitBackTestURL(t, f.server.URL+path)
	b.wait(t, `document.querySelector('#project-detail')`)
	var project struct {
		Name, Description string
		LifecycleID       *int64 `json:"lifecycle_id"`
	}
	decodeStepLogTest(t, apiRequest("GET", path, "", 200), &project)
	if project.Name != original.Name {
		t.Fatal("Leaving edit page saved unsaved project fields")
	}
	open()
	// Server validation keeps the draft on the edit page.
	b.evaluate(
		t,
		`document.querySelector('#project-settings-panel input[name="name"]').value = 'duplicate-project'; document.querySelector('#project-settings-panel textarea').value = 'retain description'; document.querySelector('#project-settings-panel button[form]').click(); true`,
	)
	b.wait(
		t,
		`document.querySelector('#project-settings-panel .text-error')?.textContent.includes('already exists')`,
	)
	if string(
		b.evaluate(
			t,
			`document.querySelector('#project-settings-panel textarea').value === 'retain description' && document.querySelector('#project-name').value === 'duplicate-project'`,
		),
	) != "true" {
		t.Fatal("validation lost the submitted project fields")
	}
	// Membership changes return to the edit page and persist through the API.
	// After the redirect, the new row can appear before HTMX binds Remove.
	remove := fmt.Sprintf(
		`#project-settings-panel button[hx-delete="%s/members/%d"]`,
		path, member.ID,
	)
	b.call(t, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": fmt.Sprintf(
			`document.addEventListener('htmx:afterProcessNode', event => {
 if (event.target.matches?.(%q)) window.memberRemoveButton = event.target;
});`,
			remove,
		),
	}, &struct{}{})
	b.wait(t, `!document.querySelector('.htmx-settling, .htmx-request')`)
	b.evaluate(
		t,
		fmt.Sprintf(
			`document.querySelector('#project-settings-panel select[name="user_id"]').value = %q; document.querySelector('#project-settings-panel form[hx-post] button[type="submit"]').click(); true`,
			fmt.Sprint(member.ID),
		),
	)
	b.wait(
		t,
		`document.querySelector('#project-settings-panel tbody').textContent.includes('edit-page-member@example.test')`,
	)
	var members struct {
		Items []struct {
			UserID int64 `json:"user_id"`
		}
	}
	decodeStepLogTest(t, apiRequest("GET", path+"/members", "", 200), &members)
	if len(members.Items) != 1 || members.Items[0].UserID != member.ID {
		t.Fatal("membership change did not persist")
	}
	b.wait(
		t,
		fmt.Sprintf(`window.memberRemoveButton === document.querySelector(%q) &&
 !document.querySelector('.htmx-settling, .htmx-request')`, remove),
	)
	b.evaluate(t, `window.memberHistoryLength = history.length;
window.confirm = () => true;
window.memberRemoveButton.click(); true`)
	b.wait(
		t,
		`!document.querySelector('#project-settings-panel tbody').textContent.includes('edit-page-member@example.test')`,
	)
	b.wait(t, `(() => {
const toast = Alpine.$data(document.querySelector('[x-data="toast"]'));
return history.length === window.memberHistoryLength &&
 toast.visible && toast.type === 'success' &&
 toast.message === 'Member removed';
})()`)
	// A lifecycle-write failure must roll back the submitted metadata.
	if _, err := f.h.repo.DB.ExecContext(t.Context(), `
CREATE TRIGGER reject_edit_lifecycle BEFORE UPDATE OF lifecycle_id ON projects
BEGIN SELECT RAISE(ABORT, 'injected lifecycle write failure'); END`); err != nil {
		t.Fatal(err)
	}
	b.wait(t, `!document.querySelector('.htmx-settling, .htmx-request')`)
	b.evaluate(t, fmt.Sprintf(`
document.body.addEventListener('htmx:afterRequest', event => {
 window.projectUpdateStatus = event.detail.xhr.status;
}, {once: true});
document.querySelector('#project-settings-panel input[name="name"]').value = 'failed-project-edit';
document.querySelector('#project-settings-panel textarea').value = 'failed description';
document.querySelector('#project-settings-panel select[name="lifecycle_id"]').value = %q;
document.querySelector('#project-settings-panel button[form]').click(); true`,
		fmt.Sprint(lifecycle.ID)))
	b.wait(t, `window.projectUpdateStatus === 500`)
	decodeStepLogTest(t, apiRequest("GET", path, "", 200), &project)
	if project.Name != original.Name ||
		project.Description != original.Description.String ||
		project.LifecycleID != nil {
		t.Fatal("failed project edit committed project metadata or lifecycle")
	}
	b.screenshot(t, "project-update-rolled-back")
	if _, err := f.h.repo.DB.ExecContext(t.Context(),
		"DROP TRIGGER reject_edit_lifecycle"); err != nil {
		t.Fatal(err)
	}
	// Save returns to the project overview.
	b.wait(t, `!document.querySelector('.htmx-settling, .htmx-request')`)
	b.evaluate(
		t,
		`document.querySelector('#project-settings-panel input[name="name"]').value = 'saved-project'; document.querySelector('#project-settings-panel textarea').value = 'saved description'; document.querySelector('#project-settings-panel button[form]').click(); true`,
	)
	b.wait(
		t,
		`document.querySelector('#project-detail .page-header h1')?.textContent === 'saved-project'`,
	)
	b.waitBackTestURL(t, f.server.URL+path)
	b.wait(
		t,
		`document.activeElement === document.querySelector('#page-content')`,
	)
	b.wait(t, `(() => {
const toast = Alpine.$data(document.querySelector('[x-data="toast"]'));
return toast.visible && toast.type === 'success' &&
 toast.message === 'Project updated';
})()`)
	decodeStepLogTest(t, apiRequest("GET", path, "", 200), &project)
	if project.Name != "saved-project" ||
		project.Description != "saved description" ||
		project.LifecycleID == nil ||
		*project.LifecycleID != lifecycle.ID {
		t.Fatal(
			"Save did not persist metadata and lifecycle through the API",
		)
	}
	b.screenshot(t, "project-update-committed")
	open()
	b.evaluate(
		t,
		`document.querySelector('#project-danger-zone summary').click(); window.confirm = () => false; document.querySelector('#project-danger-zone button').click(); true`,
	)
	apiRequest("GET", path, "", 200)
	b.evaluate(
		t,
		`window.confirm = () => true; document.querySelector('#project-danger-zone button').click(); true`,
	)
	b.wait(
		t,
		`location.pathname === '/projects' && document.querySelector('main h1')?.textContent === 'Projects'`,
	)
	apiRequest("GET", path, "", 404)
}

// openProjectEditor follows the project sub-navigation link from the overview.
func openProjectEditor(t *testing.T, b *packageBrowser, overview string) {
	t.Helper()
	b.wait(t, `!document.querySelector('.htmx-request, .htmx-settling')`)
	b.evaluate(
		t,
		`document.querySelector('[data-project-more] > summary').click(); true`,
	)
	b.wait(
		t,
		`document.querySelector('[data-project-more]')?.open`,
	)
	b.evaluate(t, `[...document.querySelectorAll('[data-project-more] a')]
 .find(link => link.textContent.trim() === 'Edit Project').click(); true`)
	b.waitBackTestURL(t, overview+"/edit")
	b.wait(t, `document.querySelector('main [data-project-form] form') &&
 document.querySelector('[data-project-subnav-tabs] a[href$="/edit"][aria-current="page"]') &&
 !document.querySelector('[data-project-more] a[href$="/edit"]') &&
 !document.querySelector('#project-edit-dialog, #project-menu-dialog, .htmx-settling')`)
}
