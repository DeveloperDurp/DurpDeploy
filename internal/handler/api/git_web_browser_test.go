//go:build e2e && packagebrowser

package api_test

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"durpdeploy/internal/db"
)

func TestGitStepsBrowserE2E(t *testing.T) {
	f, h, remote := privateGitStepsAPI(t)
	remoteURL, err := url.Parse(remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	wantMR := "https://" + remoteURL.Host + "/team/deploy/-/merge_requests/77"
	remote.EnableMergeRequestPushOptions(t, wantMR)
	sha := remote.Commit(t, gitStepFiles("Deploy", "Configure"))
	f.expect(t, "POST", "/steps", map[string]string{
		"name": "Deploy", "script_body": "echo old", "container_image": gitStepsImage,
	}, 201, nil)
	server := httptest.NewServer(f.router)
	t.Cleanup(server.Close)
	user := seedAPIUser(t, h.repo, "git-browser@example.com", "admin")
	session := rand.Text()
	_, err = h.repo.Queries.CreateSession(t.Context(), db.CreateSessionParams{
		ID: session, UserID: user.ID, CsrfToken: rand.Text(),
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, server.URL, session)
	project := f.path[len("/api/v1"):]
	edit := server.URL + project + "/edit"
	browser.navigateBackTest(t, edit)
	browser.evaluate(
		t,
		`document.querySelector('#project-details summary').click(); true`,
	)
	browser.wait(t, `!document.querySelector('#project-details').open &&
		!!document.querySelector('#project-settings-panel .page-header button[form]')`)
	browser.wait(
		t,
		`document.querySelector('#project-settings-panel #git-steps')?.open === false`,
	)
	browser.evaluate(
		t,
		`document.querySelector('#git-steps summary').click(); true`,
	)
	browser.wait(t, `document.querySelector('#git-steps')?.open === true`)
	browser.navigateBackTest(t, server.URL+project)
	browser.evaluate(
		t,
		`document.querySelector('[aria-controls="project-menu-dialog"]').click(); true`,
	)
	browser.wait(t, `document.querySelector('#project-menu-dialog')?.open`)
	browser.wait(t, `![...document.querySelectorAll('#project-menu-dialog a')]
		.some(link => link.textContent.trim() === 'Git Steps')`)
	browser.screenshot(t, "project-menu-settings")
	browser.evaluate(
		t,
		`document.querySelector('#project-menu-dialog a[href$="/edit"]').click(); true`,
	)
	browser.waitBackTestURL(t, edit)
	browser.wait(t, `document.querySelector('#git-steps')?.open === false`)
	browser.evaluate(
		t,
		`document.querySelector('#git-steps summary').click(); true`,
	)
	browser.wait(
		t,
		`document.querySelector('#git-steps')?.open && document.querySelector('#project-name')`,
	)
	repoURL, err := json.Marshal(remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	browser.evaluate(t, fmt.Sprintf(`(() => {
		const field = document.querySelector('#git-steps [name=repository_url]');
		field.value = %s;
		field.form.elements.branch.value = 'main';
		field.form.querySelector('details summary').click();
		field.form.elements.username.value = %q;
		field.form.elements.password.value = %q;
		document.querySelector('button[form="git-source-form"]').click();
		return true;
	})()`, repoURL, gitTestUsername, gitTestPassword))
	browser.wait(
		t,
		`location.pathname.endsWith('/edit') && document.querySelector('#git-steps')?.open &&
		!!document.querySelector('#git-steps form[action$="/git-source/disconnect"]')`,
	)
	browser.wait(t, fmt.Sprintf(`(() => {
		const form = document.querySelector('#git-source-form');
		return form.textContent.includes('Credentials saved') &&
			form.elements.username.value === '' &&
			form.elements.password.value === '' &&
			!form.outerHTML.includes(%q) && !form.outerHTML.includes(%q);
	})()`, gitTestUsername, gitTestPassword))
	f.awaitPreview(t, sha)
	browser.evaluate(
		t,
		`document.querySelector('#project-name').value = 'unsaved project name';
		 document.querySelector("#refresh-git-status").click(); true`,
	)
	browser.wait(
		t,
		`[...document.querySelectorAll('#git-steps li')].some(li => li.textContent.includes('Configure') && li.textContent.includes('(add)') && li.textContent.includes('position 2'))`,
	)
	browser.wait(
		t,
		`[...document.querySelectorAll('#git-steps li pre')].some(pre => pre.textContent.includes('echo old') && pre.textContent.includes('echo Deploy'))`,
	)
	browser.wait(
		t,
		`document.querySelector('#project-name').value === 'unsaved project name' &&
		!document.querySelector('.htmx-settling, .htmx-request, .htmx-added')`,
	)
	browser.evaluate(
		t,
		`document.querySelector('#git-source-form details summary').click(); true`,
	)
	browser.captureNavigation(t, "project-git-steps-expanded", func() {
		browser.wait(t, `document.querySelector('#git-steps').open &&
			document.querySelector('#git-source-form details').open &&
			document.documentElement.scrollWidth <= innerWidth`)
	})
	browser.evaluate(
		t,
		`document.querySelector('#check-git-now').click(); true`,
	)
	browser.wait(
		t,
		`document.querySelector('#git-steps')?.textContent.includes('Git check queued') &&
		document.querySelector('#project-name').value === 'unsaved project name' &&
		!document.querySelector('.htmx-settling, .htmx-request, .htmx-added')`,
	)
	rejected := browser.evaluate(t, `(async () => {
		const form = document.querySelector('#git-steps [name=confirm_replacement]').form;
		const response = await fetch(form.action, {
			method: 'POST', body: new URLSearchParams(new FormData(form)),
		});
		return response.status;
	})()`)
	if string(rejected) != "409" {
		t.Fatalf("unconfirmed replacement returned %s", rejected)
	}
	browser.screenshot(t, "git-steps-preview")
	browser.evaluate(t, `(() => {
		const confirm = document.querySelector('#git-steps [name=confirm_replacement]');
		confirm.checked = true;
		confirm.form.requestSubmit();
		return true;
	})()`)
	browser.wait(
		t,
		`document.querySelector('#git-steps')?.textContent.includes('Applied commit') &&
		!document.querySelector('#git-steps [name=preview_token]')`,
	)
	f.expect(t, "POST", "/steps", map[string]string{
		"name": "Manual Drift", "script_body": "echo drift",
		"container_image": gitStepsImage,
	}, 201, nil)
	browser.evaluate(
		t,
		`document.querySelector('#refresh-git-status').click(); true`,
	)
	browser.wait(
		t,
		`document.querySelector('#git-steps')?.textContent.includes('modified after the applied Git commit') &&
		!document.querySelector('.htmx-settling, .htmx-request, .htmx-added')`,
	)
	browser.evaluate(
		t,
		`document.querySelector('[data-git-export-menu] summary').click(); true`,
	)
	browser.wait(
		t,
		`document.querySelector('[data-git-export-menu]')?.open === true`,
	)
	result := browser.evaluate(t, `(async () => {
		const response = await fetch(document.querySelector('#git-steps a[download]').href);
		const bytes = new Uint8Array(await response.arrayBuffer());
		return response.ok && response.headers.get('content-type') === 'application/zip' &&
			bytes[0] === 80 && bytes[1] === 75;
	})()`)
	if string(result) != "true" {
		t.Fatal("browser could not download Git steps ZIP")
	}
	browser.evaluate(t, `(() => {
		document.querySelector('#project-name').value = 'unsaved before push';
		document.querySelector('[data-git-export-push-trigger]').click();
		return true;
	})()`)
	browser.wait(
		t,
		`document.querySelector('#git-export-push-dialog')?.open === true`,
	)
	browser.evaluate(t, `(() => {
		const form = document.querySelector('#git-export-push-form');
		form.elements.branch.value = 'durpdeploy/browser-export';
		form.requestSubmit();
		return true;
	})()`)
	browser.wait(t, fmt.Sprintf(`(() => {
		const panel = document.querySelector('#git-steps');
		const link = panel?.querySelector('a[href=%q]');
		return panel?.textContent.includes('durpdeploy/browser-export') &&
			!!link &&
			document.querySelector('#project-name').value === 'unsaved before push' &&
			!document.querySelector('.htmx-settling, .htmx-request, .htmx-added');
	})()`, wantMR))
	browser.evaluate(t, fmt.Sprintf(`(() => {
		const form = document.querySelector('#git-source-form');
		form.querySelector('details summary').click();
		form.elements.username.value = %q;
		form.elements.password.value = %q;
		document.querySelector('button[form="git-source-form"]').click();
		return true;
	})()`, gitTestUsername, gitTestPassword))
	browser.wait(t, `(() => {
		const form = document.querySelector('#git-source-form');
		return form?.elements.remove_credential &&
			form.elements.password.value === '' &&
			document.querySelector('#git-steps').textContent.includes('Applied commit');
	})()`)
	browser.evaluate(t, `(() => {
		const form = document.querySelector('#git-source-form');
		form.querySelector('details summary').click();
		form.elements.remove_credential.click();
		document.querySelector('button[form="git-source-form"]').click();
		return true;
	})()`)
	browser.wait(t, `(() => {
		const form = document.querySelector('#git-source-form');
		return form && !form.elements.remove_credential &&
			document.querySelector('#git-steps').textContent.includes('Applied commit');
	})()`)
	browser.evaluate(
		t,
		`document.querySelector('form[action$="/git-source/disconnect"] button').click(); true`,
	)
	browser.wait(
		t,
		`document.querySelector('#git-steps')?.textContent.includes('No Git source configured.')`,
	)
}
