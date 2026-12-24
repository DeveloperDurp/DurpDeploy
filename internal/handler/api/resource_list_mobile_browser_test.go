//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"strings"
	"testing"

	"durpdeploy/internal/db"
)

func TestResourceListMobileBrowserE2E(t *testing.T) {
	// Given: API-created lists with long values and a multi-stage project.
	f := newArtifactE2E(t)
	var lifecycle struct{ ID int64 }
	description := strings.Repeat("description-without-spaces-", 8)
	decodeStepLogTest(t, f.api(t, "POST", "/api/v1/lifecycles",
		map[string]string{
			"name":        strings.Repeat("mobile-lifecycle-", 5),
			"description": description,
		}, 201), &lifecycle)
	var project struct {
		ID   int64
		Name string
	}
	decodeStepLogTest(t, f.api(t, "POST", "/api/v1/projects",
		map[string]any{
			"name":         strings.Repeat("mobile-project-", 5),
			"description":  description,
			"lifecycle_id": lifecycle.ID,
		}, 201), &project)
	var release db.Release
	decodeStepLogTest(t, f.api(t, "POST",
		fmt.Sprintf("/api/v1/projects/%d/releases", project.ID),
		map[string]string{"version": strings.Repeat("release-", 10)},
		201), &release)
	for i := range 4 {
		var environment struct{ ID int64 }
		decodeStepLogTest(t, f.api(t, "POST", "/api/v1/environments",
			map[string]string{
				"name": fmt.Sprintf(
					"%d-%s",
					i,
					strings.Repeat("environment-", 5),
				),
				"description": description,
				"tags":        strings.Repeat("long-tag-", 8),
			}, 201), &environment)
		f.api(t, "POST",
			fmt.Sprintf("/api/v1/lifecycles/%d/stages", lifecycle.ID),
			map[string]int64{"environment_id": environment.ID}, 201)
		if i < 3 {
			seedDeployment(t, f.h.repo, release.ID, environment.ID, "succeeded")
		}
	}
	viewer := seedAPIUser(t, f.h.repo, "list-viewer@example.test", "viewer")
	if err := f.h.repo.Queries.AddProjectMember(t.Context(),
		db.AddProjectMemberParams{
			ProjectID: project.ID, UserID: viewer.ID, Role: "deployer",
		}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.Queries.CreateSession(t.Context(),
		db.CreateSessionParams{
			ID: "resource-list-viewer", UserID: viewer.ID,
			CsrfToken: f.csrf, ExpiresAt: 4102444800,
		}); err != nil {
		t.Fatal(err)
	}
	b := startPackageBrowser(t)
	for _, session := range []string{f.session, "resource-list-viewer"} {
		captureResourceLists(t, f, b, session, project.ID, lifecycle.ID)
	}
	for _, path := range []string{
		fmt.Sprintf("/environments/%d/edit", f.environment.ID),
		fmt.Sprintf("/lifecycles/%d", lifecycle.ID),
	} {
		b.navigateBackTest(t, f.baseURL+path)
		if string(b.evaluate(
			t,
			`!document.querySelector('main button[hx-delete], main input[name="_method"][value="delete"]')`,
		)) != "true" {
			t.Fatal("viewer edit page exposes Delete")
		}
	}
	// And: the project link still opens its detail through HTMX.
	b.setBackTestSession(t, f.baseURL, f.session)
	for _, path := range []string{"/environments/new", "/lifecycles/new"} {
		b.navigateBackTest(t, f.baseURL+path)
		if string(b.evaluate(
			t,
			`!document.querySelector('main button[hx-delete], main input[name="_method"][value="delete"]')`,
		)) != "true" {
			t.Fatal("new form exposes Delete")
		}
	}
	b.navigateBackTest(t, f.baseURL+"/projects")
	b.evaluate(t, fmt.Sprintf(
		`document.querySelector('main a[href="/projects/%d"]').click(); true`,
		project.ID))
	b.wait(
		t,
		fmt.Sprintf(
			`location.pathname === '/projects/%d' && document.activeElement?.id === 'page-content'`,
			project.ID,
		),
	)
	// And: row actions retain their navigation and fragment behavior.
	historyPath := fmt.Sprintf("/deployments?project_id=%d", project.ID)
	var history struct{ Total int64 }
	decodeStepLogTest(t, f.api(t, "GET", "/api/v1"+historyPath,
		nil, 200), &history)
	if history.Total != 3 {
		t.Fatal("project deployment API filter lost its history")
	}
	for _, session := range []string{f.session, "resource-list-viewer"} {
		verifyResourceProjectMenu(
			t,
			f,
			b,
			session,
			project.ID,
			fmt.Sprintf("/projects/%d/deployments", project.ID),
		)
	}
	b.setBackTestSession(t, f.baseURL, f.session)
	b.navigateBackTest(t, f.baseURL+"/environments")
	edit := fmt.Sprintf("/environments/%d/edit", f.environment.ID)
	b.evaluate(t, fmt.Sprintf(
		`document.querySelector('main a[href=%q]').click(); true`, edit))
	b.wait(
		t,
		`document.querySelector('#project-edit-dialog').matches(':modal') && document.querySelector('main button[hx-delete]') !== null`,
	)
	b.captureNavigation(t, "mobile-environment-edit", func() {
		assertEditDeleteControl(t, b, `main button[hx-delete]`)
	})
	b.evaluate(
		t,
		`window.environmentFormBeforeSave = document.querySelector('form[hx-put]'); document.querySelector('input[name="name"]').value = 'saved-phone-environment'; document.querySelector('button[form="environment-settings-form"]').click(); true`,
	)
	b.wait(
		t,
		`!document.querySelector('#project-edit-dialog').open && document.querySelector('main').textContent.includes('saved-phone-environment')`,
	)
	var saved struct{ Name string }
	decodeStepLogTest(
		t,
		f.api(
			t,
			"GET",
			fmt.Sprintf("/api/v1/environments/%d", f.environment.ID),
			nil,
			200,
		),
		&saved,
	)
	if saved.Name != "saved-phone-environment" {
		t.Fatal("Save did not persist environment settings")
	}
	b.wait(t, `!document.querySelector('.htmx-settling, .htmx-request')`)
	b.evaluate(
		t,
		fmt.Sprintf(
			`document.querySelector('main a[href=%q]').click(); true`,
			edit,
		),
	)
	b.wait(
		t,
		`document.querySelector('#project-edit-dialog').matches(':modal')`,
	)
	b.captureNavigation(t, "mobile-environment-saved", func() {
		assertEditDeleteControl(t, b, `main button[hx-delete]`)
	})
	b.evaluate(
		t,
		`document.querySelector('main a[x-data="backNavigation"]').click(); true`,
	)
	b.wait(
		t,
		`location.pathname === '/environments' && !document.querySelector('#project-edit-dialog').open && !document.querySelector('#project-edit-content').childElementCount && !document.querySelector('.htmx-settling, .htmx-request')`,
	)
	b.evaluate(
		t,
		fmt.Sprintf(
			`document.querySelector('main a[href=%q]').click(); true`,
			edit,
		),
	)
	b.wait(
		t,
		`document.querySelector('#project-edit-dialog').matches(':modal') && document.querySelector('main button[hx-delete]') !== null`,
	)
	b.evaluate(
		t,
		`window.confirm = () => false; document.querySelector('main button[hx-delete]').click(); true`,
	)
	f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/environments/%d", f.environment.ID),
		nil,
		200,
	)
	b.evaluate(t, fmt.Sprintf(
		`window.confirm = () => true; document.querySelector('button[hx-delete="/environments/%d"]').click(); true`,
		f.environment.ID,
	))
	b.wait(t, fmt.Sprintf(
		`location.pathname === '/environments' && !document.querySelector('button[hx-delete="/environments/%d"]')`,
		f.environment.ID,
	))
	f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/environments/%d", f.environment.ID),
		nil,
		404,
	)
	b.captureNavigation(t, "mobile-environments-deleted", func() {
		assertResourceListMobile(t, b)
	})
	b.navigateBackTest(t, f.baseURL+"/lifecycles")
	lifecyclePath := fmt.Sprintf("/lifecycles/%d", lifecycle.ID)
	b.evaluate(t, fmt.Sprintf(
		`document.querySelector('main a[href=%q]').click(); true`,
		lifecyclePath,
	))
	b.wait(
		t,
		`!document.querySelector('dialog[open]') && !!document.querySelector('#shared-variables') && document.querySelector('main form[hx-confirm^="Delete this lifecycle"]') !== null`,
	)
	b.captureNavigation(t, "mobile-lifecycle-edit", func() {
		assertEditDeleteControl(
			t,
			b,
			`main form[hx-confirm^="Delete this lifecycle"] button`,
		)
	})
	b.evaluate(
		t,
		`window.confirm = () => false; document.querySelector('main form[hx-confirm^="Delete this lifecycle"] button').click(); true`,
	)
	f.api(t, "GET", "/api/v1"+lifecyclePath, nil, 200)
	b.evaluate(
		t,
		`window.navigationHead = document.head; window.confirm = () => true; document.querySelector('main form[hx-confirm^="Delete this lifecycle"] button').click(); true`,
	)
	b.wait(
		t,
		`document.querySelector('[x-data="toast"]').innerText.includes('lifecycle is in use')`,
	)
	f.api(t, "PUT", fmt.Sprintf("/api/v1/projects/%d", project.ID),
		map[string]any{"name": project.Name, "lifecycle_id": 0}, 200)
	b.evaluate(
		t,
		`document.querySelector('main form[hx-confirm^="Delete this lifecycle"] button').click(); true`,
	)
	b.wait(
		t,
		`location.pathname === '/lifecycles' && document.readyState === 'complete' && window.Alpine && document.querySelector('main h1')?.textContent === 'Lifecycles' && !document.querySelector('main table')`,
	)
	b.checkNavigationHead(t, "deleting an unused lifecycle")
	f.api(t, "GET", "/api/v1"+lifecyclePath, nil, 404)
	b.captureNavigation(t, "mobile-lifecycles-empty")
}

func verifyResourceProjectMenu(
	t *testing.T,
	f *artifactE2E,
	b *packageBrowser,
	session string,
	projectID int64,
	historyPath string,
) {
	t.Helper()
	b.setBackTestSession(t, f.baseURL, session)
	projectPath := fmt.Sprintf("/projects/%d", projectID)
	b.navigateBackTest(t, f.baseURL+projectPath)
	b.wait(
		t,
		`!document.querySelector('#project-menu-dialog') && !!document.querySelector('[data-project-subnav]')?._x_dataStack`,
	)
	if session == "resource-list-viewer" && string(b.evaluate(
		t,
		`!document.querySelector('main .page-header a[href$="/deploy"], [data-project-subnav] a[href$="/schedules"], [data-project-subnav] a[href$="/project-templates/new"], [data-project-subnav] a[href$="/edit"]') && !!document.querySelector('[data-project-more] a[href$="/edit#project-members"]')`,
	)) != "true" {
		t.Fatal("viewer project sub-navigation exposes write controls")
	}
	b.captureNavigation(t, "project-subnav-overview", func() {
		b.wait(t, fmt.Sprintf(`(() => {
 const nav = document.querySelector('nav[aria-label="Project sections"][data-project-subnav]');
 const tabs = [...nav.querySelectorAll('[data-project-subnav-tabs] a')];
 const more = nav.querySelector('[data-project-more] > summary');
 const overview = nav.querySelector('a[href=%q]');
 const deployments = nav.querySelector('a[href=%q]');
 if (!overview || overview.getAttribute('aria-current') !== 'page') return false;
 if (!deployments || deployments.textContent.trim() !== 'Deployments') return false;
 const moreRect = more.getBoundingClientRect();
 const navRect = nav.getBoundingClientRect();
 const linksOk = tabs.every(a => !a.classList.contains('btn') && (innerWidth >= 768 || a.getBoundingClientRect().height >= 44));
 return linksOk && navRect.right <= innerWidth &&
  moreRect.left >= 0 && moreRect.right <= innerWidth &&
  (innerWidth >= 768 || moreRect.height >= 44);
})()`, projectPath, historyPath))
	})
	// Tab traversal across primary tabs into More, Space open, Tab into dropdown, Escape focus return.
	b.evaluate(
		t,
		`document.querySelector('[data-project-subnav-tabs] a').focus(); true`,
	)
	for range 6 {
		b.call(t, "Input.dispatchKeyEvent", map[string]any{
			"type": "keyDown", "key": "Tab", "code": "Tab",
			"windowsVirtualKeyCode": 9,
		}, &struct{}{})
		b.call(t, "Input.dispatchKeyEvent", map[string]any{
			"type": "keyUp", "key": "Tab", "code": "Tab",
			"windowsVirtualKeyCode": 9,
		}, &struct{}{})
	}
	b.wait(
		t,
		`document.activeElement === document.querySelector('[data-project-more] > summary')`,
	)
	b.call(t, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyDown", "key": " ", "code": "Space", "text": " ",
		"windowsVirtualKeyCode": 32,
	}, &struct{}{})
	b.call(t, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyUp", "key": " ", "code": "Space",
		"windowsVirtualKeyCode": 32,
	}, &struct{}{})
	b.wait(t, `document.querySelector('[data-project-more]').open`)
	b.call(t, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyDown", "key": "Tab", "code": "Tab",
		"windowsVirtualKeyCode": 9,
	}, &struct{}{})
	b.call(t, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyUp", "key": "Tab", "code": "Tab",
		"windowsVirtualKeyCode": 9,
	}, &struct{}{})
	b.wait(
		t,
		`!!document.activeElement?.closest('[data-project-more] .project-subnav-menu')`,
	)
	b.captureNavigation(t, "project-subnav-more", func() {
		b.wait(t, `(() => {
 const more = document.querySelector('[data-project-more]');
 if (!more?.open) return false;
 const panel = more.querySelector('.project-subnav-menu');
 const box = panel.getBoundingClientRect();
 const links = [...panel.querySelectorAll('a')];
 return box.left >= 0 && box.right <= innerWidth &&
  links.length > 0 &&
  links.every(a => !a.classList.contains('btn') &&
   (innerWidth >= 768 || a.getBoundingClientRect().height >= 44));
})()`)
	})
	b.call(t, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyDown", "key": "Escape", "code": "Escape",
		"windowsVirtualKeyCode": 27,
	}, &struct{}{})
	b.wait(
		t,
		`!document.querySelector('[data-project-more]').open && document.activeElement === document.querySelector('[data-project-more] > summary')`,
	)
	// Keyboard Enter opens More, outside click closes it cleanly.
	b.call(t, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyDown", "key": "Enter", "code": "Enter", "text": "\r",
		"windowsVirtualKeyCode": 13,
	}, &struct{}{})
	b.call(t, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyUp", "key": "Enter", "code": "Enter",
		"windowsVirtualKeyCode": 13,
	}, &struct{}{})
	b.wait(t, `document.querySelector('[data-project-more]').open`)
	for _, kind := range []string{"mousePressed", "mouseReleased"} {
		b.call(t, "Input.dispatchMouseEvent", map[string]any{
			"type":       kind,
			"x":          1,
			"y":          100,
			"button":     "left",
			"clickCount": 1,
		}, &struct{}{})
	}
	b.wait(t, `!document.querySelector('[data-project-more]').open`)
	// Keyboard Enter on Deployments primary tab navigates via HTMX boost and preserves subnav.
	b.evaluate(t, fmt.Sprintf(
		`window.projectHistoryNavigation = true; document.querySelector('[data-project-subnav] a[href=%q]').focus(); true`,
		historyPath,
	))
	for _, kind := range []string{"keyDown", "keyUp"} {
		b.call(t, "Input.dispatchKeyEvent", map[string]any{
			"type": kind, "key": "Enter", "code": "Enter",
			"windowsVirtualKeyCode": 13,
		}, &struct{}{})
	}
	b.wait(t, fmt.Sprintf(`location.pathname === %q &&
 !document.querySelector('select[name="project_id"]') &&
 document.querySelectorAll('#deployments-tbody [data-deployment-id]').length === 3 &&
 document.querySelector('[data-project-subnav] a[href=%q]')?.getAttribute('aria-current') === 'page' &&
 document.querySelector('#app-navbar a[href="/projects"]')?.classList.contains('menu-active') &&
 !document.querySelector('#project-menu-dialog') &&
 window.projectHistoryNavigation === true`, historyPath, historyPath))
	// Navigate to Releases from Deployments via sub-navigation and confirm active tab + navbar update.
	releasesPath := fmt.Sprintf("/projects/%d/releases", projectID)
	b.evaluate(t, fmt.Sprintf(
		`document.querySelector('[data-project-subnav] a[href=%q]').click(); true`,
		releasesPath,
	))
	b.wait(t, fmt.Sprintf(`location.pathname === %q &&
 document.querySelector('[data-project-subnav] a[href=%q]')?.getAttribute('aria-current') === 'page' &&
 document.querySelector('#app-navbar a[href="/projects"]')?.classList.contains('menu-active') &&
 window.projectHistoryNavigation === true`, releasesPath, releasesPath))
}
