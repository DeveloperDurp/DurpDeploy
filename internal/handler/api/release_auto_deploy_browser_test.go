//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"testing"
)

func TestReleaseAutoDeployBrowserE2E(t *testing.T) {
	f := newAutoDeployBrowserFixture(t)
	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)

	lifecycleURL := fmt.Sprintf("%s/lifecycles/%d", f.baseURL, f.lifecycleID)
	projectURL := fmt.Sprintf("%s/projects/%d", f.baseURL, f.project.ID)
	editURL := fmt.Sprintf("%s/projects/%d/edit", f.baseURL, f.project.ID)

	idle := `!document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling')`

	// Desktop lifecycle page: toggle stage 1 auto-deploy AND approval in place,
	// verifying the HTMX outerHTML row swap preserves both rows, updates
	// hx-vals, and synchronizes the mobile list BEFORE any page reload.
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	}, &struct{}{})
	b.navigateBackTest(t, lifecycleURL)
	b.wait(
		t,
		idle+` && document.querySelectorAll('#lifecycle-stages > table tbody > tr').length === 2`,
	)
	b.evaluate(t, `(() => {
		const cb = document.querySelector('table [data-lifecycle-stage-action="auto-deploy"]');
		cb.click();
		return true;
	})()`)
	b.wait(
		t,
		idle+` && document.querySelectorAll('#lifecycle-stages > table tbody > tr').length === 2 && `+
			`Boolean(document.querySelector('table [data-lifecycle-stage-action="auto-deploy"]')?.checked) && `+
			`Boolean(document.querySelector('[data-mobile-lifecycle-stage-list] [data-lifecycle-stage-action="auto-deploy"]')?.checked) && `+
			`(document.querySelector('table [data-lifecycle-stage-action="auto-deploy"]')?.getAttribute('hx-vals') || '').includes('"false"')`,
	)

	// Toggle approval on stage 1 and back off on desktop, confirming both views
	// stay synchronized and both rows survive without reloading.
	b.evaluate(t, `(() => {
		const cb = document.querySelector('#lifecycle-stages > table tbody > tr:first-child [data-lifecycle-stage-action="approval"]');
		cb.click();
		return true;
	})()`)
	b.wait(
		t,
		idle+` && document.querySelectorAll('#lifecycle-stages > table tbody > tr').length === 2 && `+
			`Boolean(document.querySelector('#lifecycle-stages > table tbody > tr:first-child [data-lifecycle-stage-action="approval"]')?.checked) && `+
			`(document.querySelector('#lifecycle-stages > table tbody > tr:first-child [data-lifecycle-stage-action="approval"]')?.getAttribute('hx-vals') || '').includes('"false"') && `+
			`Boolean(document.querySelector('[data-mobile-lifecycle-stage-list] > li:first-child [data-lifecycle-stage-action="approval"]')?.checked) && `+
			`Boolean(document.querySelector('table [data-lifecycle-stage-action="auto-deploy"]')?.checked)`,
	)
	b.evaluate(t, `(() => {
		const cb = document.querySelector('#lifecycle-stages > table tbody > tr:first-child [data-lifecycle-stage-action="approval"]');
		cb.click();
		return true;
	})()`)
	b.wait(
		t,
		idle+` && document.querySelectorAll('#lifecycle-stages > table tbody > tr').length === 2 && `+
			`!document.querySelector('#lifecycle-stages > table tbody > tr:first-child [data-lifecycle-stage-action="approval"]')?.checked && `+
			`!document.querySelector('[data-mobile-lifecycle-stage-list] > li:first-child [data-lifecycle-stage-action="approval"]')?.checked`,
	)

	// Resize to mobile (375px) WITHOUT reloading: mobile toggle must already
	// reflect the desktop toggle, have zero overflow, and toggling off + back
	// on from mobile must synchronize desktop without reloading.
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 375, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	}, &struct{}{})
	b.wait(
		t,
		idle+` && Boolean(document.querySelector('[data-mobile-lifecycle-stage-list] [data-lifecycle-stage-action="auto-deploy"]')?.checked) && document.documentElement.scrollWidth <= innerWidth`,
	)
	b.evaluate(t, `(() => {
		const cb = document.querySelector('[data-mobile-lifecycle-stage-list] [data-lifecycle-stage-action="auto-deploy"]');
		cb.click();
		return true;
	})()`)
	b.wait(
		t,
		idle+` && !document.querySelector('[data-mobile-lifecycle-stage-list] [data-lifecycle-stage-action="auto-deploy"]')?.checked && `+
			`!document.querySelector('table [data-lifecycle-stage-action="auto-deploy"]')?.checked`,
	)
	// Resize back to desktop WITHOUT reloading and confirm desktop reflects
	// mobile's toggle-off, then toggle back ON from mobile.
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	}, &struct{}{})
	b.wait(
		t,
		idle+` && !document.querySelector('table [data-lifecycle-stage-action="auto-deploy"]')?.checked`,
	)
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 375, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	}, &struct{}{})
	b.evaluate(t, `(() => {
		const cb = document.querySelector('[data-mobile-lifecycle-stage-list] [data-lifecycle-stage-action="auto-deploy"]');
		cb.click();
		return true;
	})()`)
	b.wait(
		t,
		idle+` && Boolean(document.querySelector('[data-mobile-lifecycle-stage-list] [data-lifecycle-stage-action="auto-deploy"]')?.checked) && `+
			`Boolean(document.querySelector('table [data-lifecycle-stage-action="auto-deploy"]')?.checked) && `+
			`document.documentElement.scrollWidth <= innerWidth`,
	)
	b.screenshot(t, "auto-deploy-lifecycle-375")

	// Switch back to desktop, reload to confirm DB persistence, capture
	// screenshot, and verify reorder block toast.
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	}, &struct{}{})
	b.navigateBackTest(t, lifecycleURL)
	b.wait(
		t,
		`Boolean(document.querySelector('table [data-lifecycle-stage-action="auto-deploy"]')?.checked) && document.body.textContent.includes('Stage 1 only')`,
	)
	b.screenshot(t, "auto-deploy-lifecycle-1280")

	// Moving stage 1 down while auto-deploy is enabled is blocked with toast.
	b.evaluate(t, `(() => {
		const btn = document.querySelector('table [data-lifecycle-stage-action="move-down"]');
		btn.click();
		return true;
	})()`)
	b.wait(
		t,
		`document.body.textContent.includes('auto-deploy can only be enabled on stage 1')`,
	)

	// Desktop project detail page shows enabled badge.
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	}, &struct{}{})
	b.navigateBackTest(t, projectURL)
	b.wait(t, `document.querySelector('[data-project-auto-deploy="enabled"]')`)
	b.screenshot(t, "auto-deploy-project-enabled-1280")

	// Edit project page: verify status text, check opt-out, save, and confirm
	// project detail now shows disabled badge.
	b.navigateBackTest(t, editURL)
	b.wait(
		t,
		`document.querySelector('#project-auto-deploy-disabled') && document.querySelector('[data-project-auto-deploy-status]').textContent.includes('Enabled via lifecycle stage 1')`,
	)
	b.screenshot(t, "auto-deploy-project-edit-1280")
	b.evaluate(t, `(() => {
		const cb = document.querySelector('#project-auto-deploy-disabled');
		cb.checked = true;
		document.querySelector('button[type="submit"][form^="project-form-"]').click();
		return true;
	})()`)
	b.wait(t, `document.querySelector('[data-project-auto-deploy="disabled"]')`)
	b.screenshot(t, "auto-deploy-project-disabled-1280")
}
