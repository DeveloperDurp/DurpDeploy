//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"testing"

	"durpdeploy/internal/db"
)

func TestGLMUsabilityBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)
	for i := range 9 {
		f.api(t, "POST", "/api/v1/environments", map[string]string{
			"name": fmt.Sprintf("Searchable environment %d", i),
		}, 201)
	}
	project := fmt.Sprintf("/projects/%d", f.project.ID)
	b.navigateBackTest(t, f.baseURL+project)
	b.wait(t, `document.querySelector('#project-detail') && window.Alpine`)
	b.evaluate(
		t,
		`localStorage.setItem('deployment-density','comfortable'); true`,
	)
	b.evaluate(
		t,
		`(() => { const input = document.querySelector('[aria-label="Search project environments"]'); input.value='Searchable environment 8'; input.dispatchEvent(new Event('input',{bubbles:true})); return true; })()`,
	)
	b.wait(
		t,
		`[...document.querySelectorAll('[data-environment-name]')].filter(row => row.getClientRects().length).map(row => row.dataset.environmentName).join() === 'Searchable environment 8'`,
	)
	if string(
		b.evaluate(
			t,
			`!document.querySelector('[data-project-permissions], [aria-label="Project workflow"]') && !document.body.textContent.includes('Open Project menu, then Steps')`,
		),
	) != "true" {
		t.Fatal("project overview includes redundant navigation or role copy")
	}
	b.evaluate(
		t,
		`document.querySelector('[aria-controls="project-menu-dialog"]').click(); true`,
	)
	b.wait(
		t,
		`document.querySelector('#project-menu-dialog').matches(':modal')`,
	)
	b.wait(
		t,
		`['steps-page','variables','releases'].every(section => document.querySelector('#project-menu-dialog a[href$="/'+section+'"]'))`,
	)
	b.evaluate(
		t,
		`document.querySelector('#project-menu-dialog [aria-label="Close project menu"]').click(); true`,
	)
	b.navigateBackTest(t, f.baseURL+project+"/steps-page")
	b.wait(
		t,
		`document.querySelector('#step-list').textContent.includes('No steps yet.')`,
	)
	b.captureNavigation(t, "glm-empty-steps")

	var release db.Release
	decodeStepLogTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/releases",
			map[string]string{"version": "glm-ui"},
			201,
		),
		&release,
	)
	b.navigateBackTest(t, f.baseURL+project+"/deploy")
	b.wait(t, `document.querySelector('#deploy-environment')?.disabled`)
	b.navigateBackTest(
		t,
		fmt.Sprintf(
			"%s%s/deploy?release_id=%d",
			f.baseURL,
			project,
			release.ID,
		),
	)
	b.wait(t, `!document.querySelector('#deploy-environment').disabled`)
	b.evaluate(
		t,
		`(() => { const input = document.querySelector('[aria-label="Search deployment environments"]'); input.value='Searchable environment 8'; input.dispatchEvent(new Event('input',{bubbles:true})); return true; })()`,
	)
	b.wait(
		t,
		`Array.from(document.querySelector('#deploy-environment').options).filter(option => option.value && !option.hidden).length === 1`,
	)
	b.evaluate(
		t,
		`(() => { const select=document.querySelector('#deploy-environment'); select.value=Array.from(select.options).find(option => option.textContent.includes('Searchable environment 8')).value; select.dispatchEvent(new Event('change',{bubbles:true})); const input=document.querySelector('[aria-label="Search deployment environments"]'); input.value='unmatched'; input.dispatchEvent(new Event('input',{bubbles:true})); return true; })()`,
	)
	b.wait(
		t,
		`document.querySelector('#deploy-environment').selectedOptions[0].hidden === false`,
	)
	b.evaluate(
		t,
		`(() => { const input=document.querySelector('[aria-label="Search deployment environments"]'); window.searchSubmits=0; window.searchDestination=document.querySelector('#deploy-environment').value; input.form.addEventListener('submit',event=>{event.preventDefault();window.searchSubmits++;},true); input.focus(); return true; })()`,
	)
	for _, kind := range []string{"keyDown", "keyUp"} {
		b.call(t, "Input.dispatchKeyEvent", map[string]any{
			"type": kind, "key": "Enter", "code": "Enter",
			"windowsVirtualKeyCode": 13,
		}, &struct{}{})
	}
	if string(
		b.evaluate(
			t,
			`window.searchSubmits === 0 && document.querySelector('#deploy-environment').value === window.searchDestination`,
		),
	) != "true" {
		t.Fatal(
			"Enter in environment search submitted or changed the destination",
		)
	}
	var failed db.Deployment
	for _, state := range []string{"pending_approval", "awaiting_artifact_approval", "failed"} {
		d := seedDeployment(t, f.h.repo, release.ID, f.environment.ID, state)
		if state == "failed" {
			failed = d
		}
	}
	// API filter values stay machine-readable while the list labels use words.
	f.api(
		t,
		"GET",
		"/api/v1/deployments?status=pending_approval&from=946684800",
		nil,
		200,
	)
	b.navigateBackTest(t, f.baseURL+"/deployments")
	b.wait(t, `document.querySelectorAll('[data-deployment-id]').length === 3`)
	b.evaluate(t, fmt.Sprintf(`(() => {
 const search = document.querySelector('#deployment-filters [name=q]');
 search.value = '#%d';
 search.dispatchEvent(new Event('input', {bubbles:true}));
 return true;
})()`, failed.ID))
	b.wait(
		t,
		fmt.Sprintf(
			`[...document.querySelectorAll('[data-deployment-id]')].map(row=>row.dataset.deploymentId).join() === '%d' && document.querySelector('[data-deployment-id] a').getAttribute('aria-label').includes('#%d')`,
			failed.ID,
			failed.ID,
		),
	)
	b.navigateBackTest(t, f.baseURL+"/deployments")
	if string(
		b.evaluate(
			t,
			`(() => { const input = document.querySelector('[name=from]'); input.value='11/16/2026'; return !input.checkValidity(); })()`,
		),
	) != "true" {
		t.Fatal("date filters accept the ambiguous date format")
	}
	b.evaluate(t, `(() => {
 const form = document.querySelector('#deployment-filters');
 form.elements.from.value = '2026-02-30';
 form.elements.from.dispatchEvent(new Event('input', {bubbles:true}));
 form.requestSubmit();
 return true;
})()`)
	b.wait(
		t,
		`document.querySelector('[x-text="dateError"]').innerText.includes('valid From date')`,
	)
	b.evaluate(
		t,
		`new Promise(resolve => setTimeout(() => resolve(true), 450))`,
	)
	if got := string(
		b.evaluate(t, `!new URLSearchParams(location.search).has('from')`),
	); got != "true" {
		t.Fatal("the deployment list applied an impossible date")
	}
	b.evaluate(t, `(() => {
 const from = document.querySelector('#deployment-filters [name=from]');
 from.value = '';
 from.dispatchEvent(new Event('input', {bubbles:true}));
 return true;
})()`)
	var comfortable float64
	decodeStepLogTest(
		t,
		b.evaluate(
			t,
			`document.querySelector('[data-resource-card]').getBoundingClientRect().height`,
		),
		&comfortable,
	)
	b.evaluate(
		t,
		`document.querySelector('[x-data="deploymentList"] .page-header button').click(); true`,
	)
	b.wait(t, `document.querySelector('.deployments-compact')`)
	var compact float64
	decodeStepLogTest(
		t,
		b.evaluate(
			t,
			`document.querySelector('[data-resource-card]').getBoundingClientRect().height`,
		),
		&compact,
	)
	if compact >= comfortable {
		t.Fatalf(
			"compact row height %v >= comfortable %v",
			compact,
			comfortable,
		)
	}
	b.navigateBackTest(t, f.baseURL+"/deployments")
	b.wait(t, `document.querySelector('.deployments-compact')`)
	b.captureNavigation(t, "glm-compact-deployments")
	b.evaluate(
		t,
		`window.dispatchEvent(new CustomEvent('show-toast', {detail:{message:'Saved',type:'success'}})); true`,
	)
	b.wait(
		t,
		`document.querySelector('[x-data="toast"]').getBoundingClientRect().top > document.querySelector('#app-navbar').getBoundingClientRect().bottom`,
	)
	b.navigateBackTest(t, f.baseURL+"/")
	b.wait(
		t,
		`[...document.querySelectorAll('#home-attention a[aria-label^="Open deployment"]')].every(link => link.innerText.trim() !== '')`,
	)
	b.wait(t, `document.querySelector('#home-attention [data-rerun-confirm]')`)
	b.evaluate(
		t,
		`document.querySelector('#home-attention [data-rerun-confirm]').click(); true`,
	)
	b.wait(t, `document.querySelector('#rerun-confirmation').matches(':modal')`)
	b.evaluate(
		t,
		`new Promise(resolve => setTimeout(() => resolve(true), 5500))`,
	)
	if string(
		b.evaluate(
			t,
			`Alpine.$data(document.querySelector('#rerun-confirmation')).opener.isConnected`,
		),
	) != "true" {
		t.Fatal("dashboard polling replaced the pending confirmation target")
	}
	b.evaluate(
		t,
		`document.querySelector('#rerun-confirmation [autofocus]').click(); true`,
	)
	b.wait(t, `!document.querySelector('#rerun-confirmation').open`)

	b.navigateBackTest(t, f.baseURL+"/statistics")
	b.wait(t, `document.querySelector('[data-chart-color="pending_approval"]')`)
	if string(
		b.evaluate(
			t,
			`getComputedStyle(document.querySelector('[data-chart-color="pending_approval"]')).color !== getComputedStyle(document.querySelector('[data-chart-color="awaiting_artifact_approval"]')).color`,
		),
	) != "true" {
		t.Fatal("approval categories have indistinguishable chart colors")
	}
	// Documentation is discoverable in the existing account menu.
	b.wait(
		t,
		`document.querySelector('#app-navbar a[href="/api/swagger/index.html"]')`,
	)
	b.evaluate(t, `localStorage.setItem('theme', 'mocha'); true`)
	b.call(
		t,
		"Page.navigate",
		map[string]string{"url": f.baseURL + "/api/swagger/index.html"},
		&struct{}{},
	)
	b.wait(
		t,
		`window.ui && document.querySelector('#app-navbar') && document.documentElement.dataset.theme === 'mocha'`,
	)
	b.wait(
		t,
		`document.querySelector('.swagger-ui .info p') && getComputedStyle(document.querySelector('.swagger-ui .info p')).color === getComputedStyle(document.body).color`,
	)
	b.evaluate(
		t,
		`Alpine.$data(document.querySelector('#app-navbar')).theme = 'light'; true`,
	)
	b.wait(t, `document.documentElement.dataset.theme === 'light'`)
	b.evaluate(
		t,
		`document.querySelector('.opblock-summary-control').click(); true`,
	)
	b.wait(
		t,
		`document.querySelector('.highlight-code code') && getComputedStyle(document.querySelector('.highlight-code code')).color === 'rgb(238, 238, 238)'`,
	)
	for _, width := range []int{390, 1280} {
		b.call(
			t,
			"Emulation.setDeviceMetricsOverride",
			map[string]any{
				"width":             width,
				"height":            844,
				"deviceScaleFactor": 1,
				"mobile":            false,
			},
			&struct{}{},
		)
		if string(
			b.evaluate(t, `document.documentElement.scrollWidth <= innerWidth`),
		) != "true" {
			t.Fatal("themed Swagger overflows the viewport")
		}
		b.screenshot(t, fmt.Sprintf("glm-themed-swagger-%d", width))
	}
}
