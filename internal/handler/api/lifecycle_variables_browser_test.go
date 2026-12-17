//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"testing"
)

func TestLifecycleVariablesBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	var lc struct {
		ID int64 `json:"id"`
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			"/api/v1/lifecycles",
			map[string]string{"name": "Shared pipeline"},
			201,
		),
		&lc,
	)
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/lifecycles/%d/stages", lc.ID),
		map[string]int64{"environment_id": f.environment.ID},
		201,
	)
	f.api(
		t,
		"PUT",
		f.base(),
		map[string]any{"name": f.project.Name, "lifecycle_id": lc.ID},
		200,
	)
	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)
	b.navigateBackTest(t, fmt.Sprintf("%s/lifecycles/%d", f.baseURL, lc.ID))
	// A validation response can render before the page bundle initializes.
	b.evaluate(
		t,
		`const pendingAlpine = window.Alpine; window.Alpine = undefined; setTimeout(() => { window.Alpine = pendingAlpine; }, 250); true`,
	)
	b.captureNavigation(t, "lifecycle-empty")
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/lifecycles/%d/variables", lc.ID),
		map[string]any{
			"name":   "TOKEN",
			"value":  "browser-secret-sentinel",
			"secret": true,
		},
		201,
	)
	b.evaluate(
		t,
		`document.querySelector('#shared-variables details').open = true; true`,
	)
	b.captureNavigation(t, "lifecycle-add")
	b.evaluate(
		t,
		`document.getElementById('shared-name').value='REGION'; document.getElementById('shared-value').value='shared-default'; document.querySelector('[data-shared-variable-form]').requestSubmit(); true`,
	)
	b.wait(
		t,
		`!!document.querySelector('[data-shared-variable="REGION"]') && !document.querySelector('.htmx-request')`,
	)
	b.captureNavigation(t, "lifecycle-populated", func() {
		b.assertVariableTableVisibility(t)
	})
	b.evaluate(
		t,
		`[...document.querySelectorAll('[data-shared-variable="TOKEN"] a')].find(e=>e.getClientRects().length).click(); true`,
	)
	b.wait(t, `document.querySelector('#shared-name')?.value === 'TOKEN'`)
	if string(
		b.evaluate(
			t,
			`(() => { const el = document.getElementById('shared-value'); return el.tagName === 'TEXTAREA' && el.value === '' && el.dataset.secretInput === 'true' && getComputedStyle(el).webkitTextSecurity === 'disc' && !document.body.innerHTML.includes('browser-secret-sentinel'); })()`,
		),
	) != "true" {
		t.Fatal("secret edit exposes plaintext")
	}
	b.captureNavigation(t, "lifecycle-secret-edit")
	b.evaluate(
		t,
		`document.querySelector('[data-shared-variable-form]').requestSubmit(); true`,
	)
	b.wait(
		t,
		`!document.querySelector('[data-shared-variable-form]').hasAttribute('hx-put') && !document.querySelector('.htmx-settling')`,
	)
	b.evaluate(
		t,
		`document.querySelector('#shared-variables details').open=true; document.getElementById('shared-name').value='REGION'; document.getElementById('shared-value').value='keep-on-error'; document.querySelector('[data-shared-variable-form]').requestSubmit(); true`,
	)
	b.wait(
		t,
		`[...document.querySelectorAll('#shared-variables [role=alert]')].some(alert => alert.getClientRects().length && alert.textContent.includes('already exists'))`,
	)
	b.captureNavigation(t, "lifecycle-validation")
	if string(
		b.evaluate(
			t,
			`document.getElementById('shared-value').value === 'keep-on-error'`,
		),
	) != "true" {
		t.Fatal("validation lost the submitted nonsecret value")
	}
	b.evaluate(
		t,
		`document.querySelector('[data-shared-variable="REGION"] a').click(); true`,
	)
	b.wait(
		t,
		`document.querySelector('[data-shared-variable-form]')?.hasAttribute('hx-put')`,
	)
	b.captureNavigation(t, "lifecycle-edit")
	b.navigateBackTest(
		t,
		fmt.Sprintf("%s/lifecycles/%d/variables", f.baseURL, lc.ID),
	)
	b.captureNavigation(t, "lifecycle-standalone")
	b.navigateBackTest(
		t,
		fmt.Sprintf("%s/projects/%d/variables", f.baseURL, f.project.ID),
	)
	b.captureNavigation(t, "project-inherited", func() {
		b.assertVariableTableVisibility(t)
	})
	b.evaluate(
		t,
		`[...document.querySelectorAll('[data-override-for="TOKEN"]')].find(e=>e.getClientRects().length).click(); true`,
	)
	b.wait(
		t,
		`(() => { const v = document.querySelector('#variables-content [name=value]'); return document.querySelector('#variables-content input[name=name]').value === 'TOKEN' && document.querySelector('#variables-content input[name=secret]').checked && v?.tagName === 'TEXTAREA' && v.dataset.secretInput === 'true' && getComputedStyle(v).webkitTextSecurity === 'disc' && v.value === ''; })()`,
	)
	b.evaluate(
		t,
		`[...document.querySelectorAll('[data-override-for="REGION"]')].find(e=>e.getClientRects().length).click(); true`,
	)
	b.wait(
		t,
		`document.querySelector('#variables-content input[name=name]').value === 'REGION' && document.activeElement.name === 'value'`,
	)
	b.evaluate(
		t,
		`const form=document.querySelector('#variables-content form'); form.querySelector('[name=value]').value='project-value'; form.requestSubmit(); true`,
	)
	b.wait(
		t,
		`document.querySelector('[data-inherited-variables]').textContent.includes('Project override')`,
	)
	b.captureNavigation(t, "project-overridden")
	f.api(t, "POST", f.base()+"/variables", map[string]string{
		"name": "REGION", "value": "legacy-duplicate",
	}, 201)
	b.navigateBackTest(
		t,
		fmt.Sprintf("%s/projects/%d/variables", f.baseURL, f.project.ID),
	)
	b.evaluate(
		t,
		`window.confirm=()=>true; [...document.querySelectorAll('[data-inherited-variables] button')].find(e=>e.getClientRects().length && e.textContent==='Reset to inherited').click(); true`,
	)
	b.wait(
		t,
		`!document.querySelector('[data-inherited-variables]').textContent.includes('Project override') && document.querySelector('[data-inherited-variables]').textContent.includes('shared-default')`,
	)
	b.captureNavigation(t, "project-reset")
	b.assertRetainedScope(t, f, lc.ID)
	b.assertConnectedVariablePreview(t, f)
	b.assertLifecyclePermissions(t, f, lc.ID)
}

func (b *packageBrowser) assertConnectedVariablePreview(
	t *testing.T, f *artifactE2E,
) {
	t.Helper()
	for i := range 7 {
		f.api(t, "POST", f.base()+"/variables", map[string]string{
			"name":  fmt.Sprintf("LOCAL_PREVIEW_%d", i),
			"value": "project-local-preview",
		}, 201)
	}
	for _, width := range []int{375, 390, 768, 1280} {
		b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": width, "height": 844, "deviceScaleFactor": 1,
			"mobile": false,
		}, &struct{}{})
		b.navigateBackTest(t,
			fmt.Sprintf("%s/projects/%d", f.baseURL, f.project.ID))
		if string(b.evaluate(t, `(() => {
 const group = document.querySelector('[data-project-variable-preview]');
 const inherited = group?.querySelector('[data-inherited-variables]');
 const manage = [...document.querySelectorAll('a')].find(a => a.textContent === 'Manage →');
 return group?.classList.contains('card') && inherited &&
  inherited.closest('.card') === group && !inherited.classList.contains('card') &&
  parseFloat(getComputedStyle(inherited).borderTopWidth) > 0 &&
  group.textContent.includes('LOCAL_PREVIEW') && group.textContent.includes('project-local-preview') &&
  group.textContent.includes('showing 6 of 7') && !group.textContent.includes('manage all') &&
  [...group.parentElement.querySelectorAll('a')].filter(a => a.href === manage?.href).length === 1 &&
  inherited.textContent.includes('REGION') && inherited.textContent.includes('shared-default') &&
  inherited.textContent.includes('••••••••') && !inherited.querySelector('button') &&
  manage?.href.endsWith('/variables') && document.documentElement.scrollWidth <= innerWidth &&
  !document.body.innerHTML.includes('browser-secret-sentinel');
})()`)) != "true" {
			t.Fatal("project and inherited variable previews are not connected")
		}
		b.screenshot(t, fmt.Sprintf("connected-project-variables-%d", width))
	}
}
