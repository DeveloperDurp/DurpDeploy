//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"strings"
	"testing"

	"durpdeploy/internal/db"
)

func TestReleaseProvenanceBrowserE2E(t *testing.T) {
	f, _ := newProvenanceE2E(t, provenanceDSN(t, "SQLite"))
	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)
	project := strings.TrimPrefix(f.base(), "/api/v1")
	path := project + "/releases"
	const repositoryDefault = "https://git.example.test/group/browser-default.git"
	setBrowserRepositoryDefault(t, f, b, project, repositoryDefault)
	source := publicSource()
	for _, width := range []int{375, 1280} {
		b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": width, "height": 844, "deviceScaleFactor": 1, "mobile": false,
		}, &struct{}{})
		b.navigateBackTest(t, f.baseURL+path)
		b.screenshot(t, fmt.Sprintf("release-history-%d", width))
		openNewReleaseFromHistory(t, b, path)
		b.screenshot(t, fmt.Sprintf("new-release-collapsed-%d", width))
		openReleaseSourceByKeyboard(t, b)
		b.wait(
			t,
			fmt.Sprintf(
				`document.querySelector('#release-repository-default')?.textContent.includes(%q) && !document.querySelector('#release-repository_url').value`,
				repositoryDefault,
			),
		)
		b.screenshot(t, fmt.Sprintf("new-release-expanded-%d", width))
		b.evaluate(
			t,
			`document.querySelector('#release-create-form button[type="submit"]').scrollIntoView({block: 'nearest'}); true`,
		)
		b.wait(t, `(() => {
 const box = document.querySelector('#release-create-form button[type="submit"]').getBoundingClientRect();
 return box.top >= 0 && box.bottom <= innerHeight;
})()`)
		version := fmt.Sprintf("browser-%d", width)
		b.evaluate(t, fmt.Sprintf(`(() => {
 const form = document.querySelector('#release-version').form;
 for (const [name,value] of Object.entries({version:%q,repository_url:%q,commit_sha:%q,artifact_ref:%q,ci_run_url:%q})) form.elements[name].value=value;
 form.requestSubmit(); return true;
})()`, version, source.RepositoryURL, source.CommitSHA, source.ArtifactRef, source.CIRunURL))
		b.wait(
			t,
			fmt.Sprintf(
				`!document.querySelector('.htmx-request,.htmx-settling') && [...document.querySelectorAll('#releases-content tbody tr')].some(r => r.textContent.includes(%q))`,
				version,
			),
		)
		var releases struct{ Items []db.Release }
		decodeStepLogTest(
			t,
			f.api(t, "GET", f.base()+"/releases", nil, 200),
			&releases,
		)
		var release db.Release
		for _, item := range releases.Items {
			if item.Version == version {
				release = item
			}
		}
		if release.ID == 0 {
			t.Fatal("browser release was not persisted")
		}
		b.navigateBackTest(
			t,
			fmt.Sprintf("%s%s/%d", f.baseURL, path, release.ID),
		)
		if string(b.evaluate(t, fmt.Sprintf(`(() => {
 const section=document.querySelector('[data-release-provenance]');
 return section && [%q,%q,%q,%q].every(v => section.textContent.includes(v)) && document.documentElement.scrollWidth <= innerWidth;
})()`, source.RepositoryURL, source.CommitSHA, source.ArtifactRef, source.CIRunURL))) != "true" {
			t.Fatal("source metadata is missing or overflows")
		}
		b.screenshot(t, fmt.Sprintf("provenance-release-%d", width))
		b.navigateBackTest(t, f.baseURL+path)
		openNewReleaseFromHistory(t, b, path)
		b.evaluate(
			t,
			`(() => {
 const form = document.querySelector('#release-create-form');
 form.elements.version.value = 'unsafe';
 form.elements.repository_url.value = 'https://user:browser-secret@example.test/repo';
 form.elements.artifact_ref.value = 'keep.zip';
 form.querySelector('button[type="submit"]').click();
 return true;
})()`,
		)
		b.wait(
			t,
			`document.querySelector('#release-create-error') && !document.querySelector('.htmx-request,.htmx-settling')`,
		)
		if string(
			b.evaluate(
				t,
				`(() => {
 const form = document.querySelector('#release-create-form');
 return !document.documentElement.outerHTML.includes('browser-secret') &&
 !form.elements.repository_url.value && form.elements.repository_url.getAttribute('aria-invalid') === 'true' &&
 form.elements.artifact_ref.value === 'keep.zip' && form.elements.version.value === 'unsafe' &&
 form.querySelector('details').open && document.documentElement.scrollWidth <= innerWidth &&
 form.closest('dialog')?.matches(':modal') && document.activeElement.id === 'release-create-error';
})()`,
			),
		) != "true" {
			t.Fatal(
				"rejected provenance leaked credentials or broke form layout",
			)
		}
		b.screenshot(t, fmt.Sprintf("provenance-rejection-%d", width))
		checkReleaseDialogDismissal(t, b, path)
	}
	checkBrowserRepositoryInheritance(t, f, b, path, repositoryDefault)
	checkReleaseWithoutJavaScript(t, f, b, path)
	checkReleaseDialogAfterRoleChange(t, f, b, path)
	checkBrowserReleaseViewer(t, f, b, path)
}

func setBrowserRepositoryDefault(
	t *testing.T,
	f *artifactE2E,
	b *packageBrowser,
	project, repositoryDefault string,
) {
	t.Helper()
	b.navigateBackTest(t, f.baseURL+project+"/edit")
	if string(
		b.evaluate(
			t,
			`document.querySelector('#project-default-repository-url').form.method`,
		),
	) != `"post"` {
		t.Fatal(
			"the native project form must keep the repository URL out of the query string",
		)
	}
	b.evaluate(t, fmt.Sprintf(`(() => {
 const field = document.querySelector('#project-default-repository-url');
 field.value = %q;
 field.form.requestSubmit();
 return true;
})()`, repositoryDefault))
	b.wait(t, fmt.Sprintf(`location.pathname === %q`, project))
	var response struct {
		DefaultRepositoryURL string `json:"default_repository_url"`
	}
	decodeStepLogTest(t, f.api(t, "GET", f.base(), nil, 200), &response)
	if response.DefaultRepositoryURL != repositoryDefault {
		t.Fatal("project settings did not save the repository default")
	}
}

func openNewReleaseFromHistory(t *testing.T, b *packageBrowser, path string) {
	t.Helper()
	if string(
		b.evaluate(
			t,
			`!document.querySelector('#releases-content form[hx-post]')`,
		),
	) != "true" {
		t.Fatal("release history has an inline creation form")
	}
	b.evaluate(
		t,
		fmt.Sprintf(
			`document.querySelector('a[href=%q]').click(); true`,
			path+"/new",
		),
	)
	b.wait(
		t,
		fmt.Sprintf(
			`location.pathname === %q && document.querySelector('dialog[open] #release-create-form')`,
			path,
		),
	)
	if string(b.evaluate(t, `(() => {
 const form = document.querySelector('#release-create-form');
 const dialog = form.closest('dialog');
 const create = form.querySelector('button[type="submit"]');
 const cancel = form.querySelector('[data-form-cancel]');
 const box = dialog.querySelector('.modal-box').getBoundingClientRect();
 return !form.querySelector('details').open && form.querySelector('summary').textContent === 'Source details (optional)' &&
 [...form.querySelectorAll('[required]')].map(field => field.name).join() === 'version' &&
 dialog.matches(':modal') && dialog.getAttribute('aria-label') === 'New Release' &&
 document.title.startsWith('Releases — ') &&
 document.activeElement === form.elements.version &&
 create?.form === form && create.textContent.trim() === 'Create Release' &&
 cancel?.pathname === location.pathname && cancel.textContent.trim() === 'Cancel' &&
 box.width <= 512 && box.x >= 0 && box.right <= innerWidth &&
 (innerWidth >= 768 || [create, cancel].every(el => el.getBoundingClientRect().height >= 44)) &&
 document.documentElement.scrollWidth <= innerWidth;
})()`)) != "true" {
		b.screenshot(t, "new-release-layout-failure")
		t.Fatal(
			"new release modal lacks focus, accessible actions, or collapsed source fields",
		)
	}
}

func checkReleaseDialogDismissal(t *testing.T, b *packageBrowser, path string) {
	t.Helper()
	for _, kind := range []string{"rawKeyDown", "keyUp"} {
		b.call(t, "Input.dispatchKeyEvent", map[string]any{
			"type": kind, "key": "Escape", "code": "Escape", "windowsVirtualKeyCode": 27,
		}, &struct{}{})
	}
	dismissed := fmt.Sprintf(
		`location.pathname === %q && document.title.startsWith('Releases — ') && !document.querySelector('dialog[open], #release-create-form') && document.activeElement === document.querySelector('a[href=%q]')`,
		path,
		path+"/new",
	)
	b.wait(t, dismissed)
	openNewReleaseFromHistory(t, b, path)
	b.wait(t, `!document.querySelector('#release-version').value`)
	b.evaluate(
		t,
		`document.querySelector('#release-create-form [data-form-cancel]').click(); true`,
	)
	b.wait(t, dismissed)
}

func openReleaseSourceByKeyboard(t *testing.T, b *packageBrowser) {
	t.Helper()
	b.evaluate(t, `document.querySelector('#release-version').focus(); true`)
	for _, kind := range []string{"rawKeyDown", "keyUp"} {
		b.call(t, "Input.dispatchKeyEvent", map[string]any{
			"type": kind, "key": "Tab", "code": "Tab", "windowsVirtualKeyCode": 9,
		}, &struct{}{})
	}
	b.wait(
		t,
		`document.activeElement === document.querySelector('#release-create-form summary')`,
	)
	for _, kind := range []string{"keyDown", "keyUp"} {
		event := map[string]any{
			"type": kind, "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13,
		}
		if kind == "keyDown" {
			event["text"] = "\r"
		}
		b.call(t, "Input.dispatchKeyEvent", event, &struct{}{})
	}
	b.wait(t, `document.querySelector('#release-create-form details').open`)
}

func checkBrowserRepositoryInheritance(
	t *testing.T,
	f *artifactE2E,
	b *packageBrowser,
	path, repositoryDefault string,
) {
	t.Helper()
	b.navigateBackTest(t, f.baseURL+path+"/new")
	b.wait(
		t,
		`document.querySelector('.breadcrumbs a[href$="/releases"]') && document.querySelector('#release-create-form') && !document.querySelector('dialog[open]')`,
	)
	b.evaluate(
		t,
		`document.querySelector('#release-create-form [data-form-cancel]').click(); true`,
	)
	b.wait(
		t,
		fmt.Sprintf(
			`location.pathname === %q && document.querySelector('#releases-content')`,
			path,
		),
	)
	checkDuplicateReleaseCount(t, f, 2)
	openNewReleaseFromHistory(t, b, path)
	b.evaluate(t, `(() => {
 const version = document.querySelector('#release-version');
 version.value = 'version-only';
 version.form.requestSubmit();
 return true;
})()`)
	b.wait(
		t,
		fmt.Sprintf(
			`location.pathname === %q && document.querySelector('#releases-content').textContent.includes('version-only')`,
			path,
		),
	)
	var results struct{ Items []db.Release }
	decodeStepLogTest(
		t,
		f.api(t, "GET", f.base()+"/releases", nil, 200),
		&results,
	)
	for _, release := range results.Items {
		if release.Version == "version-only" &&
			release.RepositoryUrl == repositoryDefault {
			return
		}
	}
	t.Fatal("version-only release did not inherit the repository default")
}

func checkBrowserReleaseViewer(
	t *testing.T,
	f *artifactE2E,
	b *packageBrowser,
	path string,
) {
	t.Helper()
	_, session := (releaseContentFixture{f: f}).viewer(t)
	b.setBackTestSession(t, f.baseURL, session)
	b.navigateBackTest(t, f.baseURL+path)
	if string(
		b.evaluate(
			t,
			fmt.Sprintf(
				`!document.querySelector('a[href=%q], #release-create-form')`,
				path+"/new",
			),
		),
	) != "true" {
		t.Fatal("viewer can see a release creation control")
	}
	b.navigateBackTest(t, f.baseURL+path+"/new")
	b.wait(
		t,
		`document.querySelector('main').textContent.includes('Viewers cannot create a release.') && !document.querySelector('#release-create-form')`,
	)
}

func checkReleaseWithoutJavaScript(
	t *testing.T, f *artifactE2E, b *packageBrowser, path string,
) {
	t.Helper()
	b.call(t, "Emulation.setScriptExecutionDisabled",
		map[string]bool{"value": true}, &struct{}{})
	defer b.call(t, "Emulation.setScriptExecutionDisabled",
		map[string]bool{"value": false}, &struct{}{})
	b.call(t, "Page.navigate",
		map[string]string{"url": f.baseURL + path}, &struct{}{})
	b.wait(t, fmt.Sprintf(
		`location.pathname === %q && document.readyState === 'complete' && !window.htmx`,
		path,
	))
	b.evaluate(t, fmt.Sprintf(
		`document.querySelector('a[href=%q]').click(); true`, path+"/new",
	))
	b.wait(t, fmt.Sprintf(
		`location.pathname === %q && document.querySelector('#release-create-form') && !window.htmx`,
		path+"/new",
	))
	b.evaluate(t, `(() => {
 const form = document.querySelector('#release-create-form');
 form.elements.version.value = 'without-javascript';
 form.querySelector('button[type="submit"]').click();
 return true;
})()`)
	b.wait(t, fmt.Sprintf(
		`location.pathname === %q && document.querySelector('#releases-content')?.textContent.includes('without-javascript')`,
		path,
	))
}

func checkReleaseDialogAfterRoleChange(
	t *testing.T, f *artifactE2E, b *packageBrowser, path string,
) {
	t.Helper()
	editor := seedAPIUser(
		t,
		f.h.repo,
		"release-editor@project.test",
		"maintainer",
	)
	f.api(t, "POST", f.base()+"/members", map[string]any{
		"user_id": editor.ID, "role": "maintainer",
	}, 201)
	b.setBackTestSession(t, f.baseURL, memberRoleSession(t, f.h, editor.ID))
	b.navigateBackTest(t, f.baseURL+path)
	opener := fmt.Sprintf("a[href=%q]", path+"/new")
	b.wait(t, fmt.Sprintf(`document.querySelector(%q)`, opener))
	memberPath := fmt.Sprintf("%s/members/%d", f.base(), editor.ID)
	f.api(t, "PUT", memberPath,
		map[string]string{"role": "viewer"}, 200)
	b.evaluate(
		t,
		fmt.Sprintf(`document.querySelector(%q).click(); true`, opener),
	)
	b.wait(t, fmt.Sprintf(`(() => {
 const denial = document.querySelector('dialog[open] [data-permission-denial]');
 return location.pathname === %q && denial?.textContent.includes('cannot create a release') &&
 !document.querySelector('#release-create-form');
})()`, path))
	b.evaluate(
		t,
		`document.querySelector('dialog[open] [data-permission-denial] .card-actions a').click(); true`,
	)
	b.wait(t, fmt.Sprintf(
		`!document.querySelector('dialog[open]') && document.activeElement === document.querySelector(%q)`,
		opener,
	))
	f.api(t, "DELETE", memberPath, nil, 204)
	b.evaluate(t, fmt.Sprintf(`(() => {
 const target = document.querySelector('#project-edit-content');
 target.addEventListener('htmx:afterSettle', () => { window.releaseDenialSettled = true; }, {once: true});
 document.querySelector(%q).click();
 return true;
})()`, opener))
	b.wait(
		t,
		`window.releaseDenialSettled && document.body.textContent.includes("You don't have access to this") && !document.querySelector('dialog[open], #release-create-form')`,
	)
}
