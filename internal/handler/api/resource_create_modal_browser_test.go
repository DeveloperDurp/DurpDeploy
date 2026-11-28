//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"testing"
)

const environmentSearchPreserved = `new URLSearchParams(location.search).get('q') === 'environments' &&
 document.querySelector('#environments-content input[name=q]')?.value === 'environments'`

func TestResourceCreateModalBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)
	for _, resource := range []string{"projects", "environments", "lifecycles", "templates"} {
		t.Run(resource, func(t *testing.T) {
			verifyResourceCreateModal(t, f, b, resource)
		})
	}
}

func verifyResourceCreateModal(
	t *testing.T,
	f *artifactE2E,
	b *packageBrowser,
	resource string,
) {
	t.Helper()
	api := "/api/v1/" + resource
	payload := map[string]string{"name": "duplicate-" + resource}
	if resource == "templates" {
		payload["container_image"] = "harbor.durp.info/dockerhub/library/alpine:3.20"
		payload["script_body"] = "echo original"
		payload["interpreter"] = "bash"
	}
	f.api(t, "POST", api, payload, 201)
	listURL := f.baseURL + "/" + resource
	if resource == "environments" {
		listURL += "?q=environments"
	}
	b.navigateBackTest(t, listURL)
	open := func() {
		b.wait(
			t,
			`!document.querySelector('.htmx-settling, .htmx-request')`,
		)
		b.evaluate(
			t,
			`document.querySelector('[data-template-create-menu] > summary')?.click(); true`,
		)
		b.evaluate(
			t,
			fmt.Sprintf(
				`document.querySelector('.page-header a[href=%q]').click(); true`,
				"/"+resource+"/new",
			),
		)
		b.wait(
			t,
			`document.querySelector('#project-edit-dialog')?.matches(':modal') && document.querySelector('#project-edit-content input[name="name"]')`,
		)
	}
	open()
	assertDialogKeyboardBounds(t, b, "#project-edit-dialog")
	b.captureNavigation(t, resource+"-create-modal", func() {
		b.wait(
			t,
			`document.getAnimations().every(a => a.playState !== 'running')`,
		)
		if string(b.evaluate(t, `(() => {
 const dialog = document.querySelector('#project-edit-dialog');
 const box = dialog.querySelector('.modal-box');
 box.scrollTop = box.scrollHeight;
 const save = dialog.querySelector('button[form]').getBoundingClientRect();
 return box.scrollWidth <= box.clientWidth && save.top >= box.getBoundingClientRect().top &&
 save.bottom <= innerHeight && (innerWidth >= 768 || save.height >= 44) && !dialog.querySelector('[hx-delete]');
})()`)) != "true" {
			t.Fatal("creation modal clips fields or hides Save")
		}
	})
	b.evaluate(
		t,
		`document.querySelector('#project-edit-content input[name="name"]').value = 'discard'; document.querySelector('#project-edit-content a[x-data="backNavigation"]').click(); true`,
	)
	b.wait(
		t,
		`!document.querySelector('#project-edit-dialog').open && (document.activeElement?.hasAttribute('hx-get') || document.activeElement?.matches('[data-template-create-menu] > summary'))`,
	)
	open()
	for _, kind := range []string{"mousePressed", "mouseReleased"} {
		b.call(
			t,
			"Input.dispatchMouseEvent",
			map[string]any{
				"type":       kind,
				"x":          1,
				"y":          100,
				"button":     "left",
				"clickCount": 1,
			},
			&struct{}{},
		)
	}
	b.wait(t, `!document.querySelector('#project-edit-dialog').open`)
	open()
	b.wait(
		t,
		`!document.querySelector('.htmx-settling, .htmx-request')`,
	)
	b.evaluate(
		t,
		fmt.Sprintf(
			`const form = document.querySelector('#project-edit-content'); form.querySelector('[name="name"]').value = %q; const desc = form.querySelector('[name="description"]'); if (desc) desc.value = 'retained'; const image = form.querySelector('[name="container_image"]'); if (image) image.value = 'harbor.durp.info/dockerhub/library/alpine:3.20'; const script = form.querySelector('[name="script_body"]'); if (script) script.value = 'echo retained'; form.querySelector('button[form]').click(); true`,
			payload["name"],
		),
	)
	b.wait(
		t,
		`document.querySelector('#project-edit-dialog').open && document.querySelector('#project-edit-content .text-error')?.textContent.includes('already exists')`,
	)
	assertSingleModalError(
		t,
		b,
		"#project-edit-dialog",
		"already exists",
	)
	if string(
		b.evaluate(
			t,
			`(() => { const form = document.querySelector('#project-edit-content'); const field = form.querySelector('[name="description"], [name="script_body"]'); return field.value.includes('retained'); })()`,
		),
	) != "true" {
		t.Fatal("validation discarded submitted fields")
	}
	b.wait(
		t,
		`!document.querySelector('.htmx-settling, .htmx-request')`,
	)
	name := "modal-created-" + resource
	b.evaluate(
		t,
		fmt.Sprintf(
			`window.createModalSentinel = true; document.querySelector('#project-edit-content input[name="name"]').value = %q; document.querySelector('#project-edit-content button[form]').click(); true`,
			name,
		),
	)
	if resource == "projects" {
		b.wait(t, fmt.Sprintf(
			`document.querySelector('#project-detail h1')?.textContent === %q`,
			name,
		))
	} else {
		b.wait(
			t,
			fmt.Sprintf(
				`!document.querySelector('#project-edit-dialog').open && document.querySelector('main').textContent.includes(%q) && location.pathname === %q && window.createModalSentinel === true`,
				name,
				"/"+resource,
			),
		)
		if resource == "environments" {
			b.wait(t, environmentSearchPreserved)
		}
	}
	var result struct {
		Items []struct {
			ID   int64
			Name string
		}
	}
	decodeStepLogTest(t, f.api(t, "GET", api, nil, 200), &result)
	var id int64
	for _, item := range result.Items {
		if item.Name == "discard" {
			t.Fatal("canceling created a resource")
		}
		if item.Name == name {
			id = item.ID
		}
	}
	if id == 0 {
		t.Fatal("creation missing from API list")
	}
	if resource == "projects" {
		b.waitBackTestURL(t, fmt.Sprintf("%s/projects/%d", f.baseURL, id))
	}
	f.api(t, "GET", fmt.Sprintf("%s/%d", api, id), nil, 200)
}

func TestResourceEditModalBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)
	for _, resource := range []string{"environments", "templates"} {
		t.Run(resource, func(t *testing.T) {
			verifyResourceEditModal(t, f, b, resource)
		})
	}
}

func verifyResourceEditModal(
	t *testing.T,
	f *artifactE2E,
	b *packageBrowser,
	resource string,
) {
	t.Helper()
	api := "/api/v1/" + resource
	payload := map[string]string{"name": "original-" + resource}
	if resource == "templates" {
		payload["container_image"] = "harbor.durp.info/dockerhub/library/alpine:3.20"
		payload["script_body"] = "echo original"
		payload["interpreter"] = "bash"
	}
	var created struct{ ID int64 }
	decodeStepLogTest(t, f.api(t, "POST", api, payload, 201), &created)
	payload["name"] = "duplicate-" + resource
	f.api(t, "POST", api, payload, 201)
	apiPath := fmt.Sprintf("%s/%d", api, created.ID)
	href := fmt.Sprintf("/%s/%d/edit", resource, created.ID)
	listURL := f.baseURL + "/" + resource
	if resource == "environments" {
		listURL += "?q=environments"
	}
	b.navigateBackTest(t, listURL)
	open := func() {
		b.wait(
			t,
			`!document.querySelector('.htmx-settling, .htmx-request')`,
		)
		b.evaluate(
			t,
			fmt.Sprintf(
				`document.querySelector('[data-resource-card] a[href=%q]').click(); true`,
				href,
			),
		)
		b.wait(
			t,
			`document.querySelector('#project-edit-dialog')?.matches(':modal') && document.querySelector('#project-edit-content [data-create-form]')`,
		)
	}
	open()
	assertDialogKeyboardBounds(t, b, "#project-edit-dialog")
	b.captureNavigation(t, resource+"-edit-modal", func() {
		b.wait(
			t,
			`document.getAnimations().every(a => a.playState !== 'running')`,
		)
		if string(b.evaluate(t, `(() => {
 const box = document.querySelector('#project-edit-dialog .modal-box');
 box.scrollTop = box.scrollHeight;
 const save = box.querySelector('button[form]').getBoundingClientRect();
 return box.scrollWidth <= box.clientWidth && save.top >= box.getBoundingClientRect().top &&
 save.bottom <= innerHeight && (innerWidth >= 768 || save.height >= 44);
})()`)) != "true" {
			t.Fatal("edit modal clips fields or hides Save")
		}
	})
	b.evaluate(
		t,
		`document.querySelector('#project-edit-content [name="name"]').value = 'discard'; document.querySelector('#project-edit-content a[x-data="backNavigation"]').click(); true`,
	)
	b.wait(
		t,
		`!document.querySelector('#project-edit-dialog').open && document.activeElement?.closest('[data-resource-card]')`,
	)
	var saved struct {
		Name      string
		Lifecycle struct{ Name string }
		Stages    []struct{ ID int64 }
	}
	decodeStepLogTest(t, f.api(t, "GET", apiPath, nil, 200), &saved)
	if saved.Name != "original-"+resource {
		t.Fatal("canceling persisted an edit")
	}
	open()
	b.wait(
		t,
		`!document.querySelector('.htmx-settling, .htmx-request')`,
	)
	b.wait(
		t,
		`!document.querySelector('.htmx-settling, .htmx-request')`,
	)
	b.evaluate(
		t,
		fmt.Sprintf(
			`const content = document.querySelector('#project-edit-content'); content.querySelector('[name="name"]').value = %q; content.querySelector('textarea:enabled').value = 'retained'; content.querySelector('button[form]').click(); true`,
			payload["name"],
		),
	)
	b.wait(
		t,
		`document.querySelector('#project-edit-dialog').open && document.querySelector('#project-edit-content .text-error')?.textContent.includes('already exists')`,
	)
	assertSingleModalError(
		t,
		b,
		"#project-edit-dialog",
		"already exists",
	)
	if string(
		b.evaluate(
			t,
			`document.querySelector('#project-edit-content textarea:enabled').value === 'retained'`,
		),
	) != "true" {
		t.Fatal("validation discarded submitted fields")
	}
	b.wait(
		t,
		`!document.querySelector('.htmx-settling, .htmx-request')`,
	)
	name := "modal-saved-" + resource
	b.evaluate(
		t,
		fmt.Sprintf(
			`window.editResourceSentinel = true; document.querySelector('#project-edit-content [name="name"]').value = %q; document.querySelector('#project-edit-content button[form]').click(); true`,
			name,
		),
	)
	b.wait(
		t,
		fmt.Sprintf(
			`!document.querySelector('#project-edit-dialog').open && document.querySelector('main').textContent.includes(%q)`,
			name,
		),
	)
	if string(
		b.evaluate(
			t,
			fmt.Sprintf(
				`location.pathname === %q && window.editResourceSentinel === true`,
				"/"+resource,
			),
		),
	) != "true" {
		t.Fatal("editing navigated or reloaded the document")
	}
	decodeStepLogTest(t, f.api(t, "GET", apiPath, nil, 200), &saved)
	if saved.Name != name {
		t.Fatal("Save missing from API")
	}
	if resource == "environments" {
		b.wait(t, environmentSearchPreserved)
	}
	open()
	b.wait(
		t,
		`!document.querySelector('.htmx-settling, .htmx-request')`,
	)
	const deletion = `document.querySelector('#project-edit-content button[hx-delete]')`
	b.evaluate(
		t,
		`window.confirm = () => false; `+deletion+`.click(); true`,
	)
	f.api(t, "GET", apiPath, nil, 200)
	b.evaluate(
		t,
		`window.confirm = () => true; `+deletion+`.click(); true`,
	)
	b.wait(
		t,
		fmt.Sprintf(
			`!document.querySelector('#project-edit-dialog').open && !document.querySelector('[data-resource-card] a[href=%q]')`,
			href,
		),
	)
	f.api(t, "GET", apiPath, nil, 404)
	if resource == "environments" {
		b.wait(t, environmentSearchPreserved)
	}
}
