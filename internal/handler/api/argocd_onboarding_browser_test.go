//go:build e2e && packagebrowser

package api_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/argocd/argocdtest"
)

func openArgoProjectMenu(t *testing.T, browser *packageBrowser) {
	t.Helper()
	browser.wait(
		t,
		`!!document.querySelector('[data-project-subnav]')?._x_dataStack`,
	)
	if string(browser.evaluate(t, `(() => {
 const links = document.querySelectorAll('#project-detail a[href$="/argocd"]');
 return links.length === 1 && !!links[0].closest('[data-project-more]');
})()`)) != "true" {
		t.Fatal(
			"project ArgoCD navigation must appear only in the project More menu",
		)
	}
	browser.screenshot(t, "argocd-project-subnav-overview")
	browser.evaluate(
		t,
		`document.querySelector('[data-project-more] > summary').click()`,
	)
	browser.wait(t, `document.querySelector('[data-project-more]').open`)
	browser.screenshot(t, "argocd-project-more-navigation")
	browser.evaluate(
		t,
		`document.querySelector('[data-project-more] a[href$="/argocd"]').click()`,
	)
	browser.wait(t, `location.pathname.endsWith('/argocd')`)
}

func TestArgoConnectionDraftRecoveryBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	instance, credential := registerTestArgoInstance(
		t,
		f,
		upstream.Config,
		"Recovery ArgoCD",
	)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	browser.call(
		t,
		"Page.navigate",
		map[string]string{
			"url": fmt.Sprintf("%s/projects/%d", f.baseURL, f.project.ID),
		},
		&struct{}{},
	)
	openArgoProjectMenu(t, browser)
	browser.wait(
		t,
		`document.querySelector('a[href$="/argocd/edit"]') !== null`,
	)
	browser.evaluate(
		t,
		`document.querySelector('a[href$="/argocd/edit"]').click()`,
	)
	selectNewArgoBrowserTarget(t, f, browser, instance, credential)
	fillArgoBrowserTarget(t, browser, map[string]string{
		"app_project": upstream.Config.Project, "app_name": "misspelled-application",
		"destination_namespace": "application-dev",
	})
	browser.evaluate(
		t,
		`document.querySelector('form[action$="/argocd/connection"]').requestSubmit()`,
	)
	browser.wait(
		t,
		`document.querySelector('[role=alert]')?.textContent.includes('Application not found or not readable')`,
	)
	browser.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('[name=environment_id]')?.value === %q &&
		document.querySelector('#argo-target-instance')?.value === %q &&
		document.querySelector('[name=app_name]')?.value === 'misspelled-application'`,
			fmt.Sprint(f.environment.ID),
			instance,
		),
	)
	if strings.Contains(
		string(browser.evaluate(t, `document.documentElement.outerHTML`)),
		argocdtest.Token,
	) {
		t.Fatal("the connection error exposed the ArgoCD token")
	}
	browser.screenshot(t, "argocd-preserved-connection-error")
}

func TestArgoConnectionIdentityRecoveryBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	browser.call(
		t,
		"Page.navigate",
		map[string]string{
			"url": fmt.Sprintf(
				"%s/projects/%d/argocd/edit",
				f.baseURL,
				f.project.ID,
			),
		},
		&struct{}{},
	)
	browser.wait(
		t,
		`document.readyState === 'complete' && !!window.htmx && !!document.querySelector('[name=application]')`,
	)
	browser.evaluate(
		t,
		`document.querySelector('[name=application]').value = 'misspelled-application'; document.querySelector('form[action$="/argocd/connection"]').requestSubmit()`,
	)
	browser.wait(t, `document.querySelector('[role=alert]') !== null`)
	if string(
		browser.evaluate(t, `document.querySelector('[name=token]').required`),
	) != "true" {
		t.Fatal(
			"changed Application identity did not require replacement credentials during recovery",
		)
	}
}

func TestArgoOnboardingBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	var renamed struct{ Name string }
	decodeLifecycleTest(t, f.api(
		t, "PUT", fmt.Sprintf("/api/v1/environments/%d", f.environment.ID),
		map[string]string{
			"name": strings.Repeat(
				"development-environment-",
				3,
			) + f.environment.Name,
		}, 200,
	), &renamed)
	f.environment.Name = renamed.Name
	upstream := argocdtest.New(t)
	upstream.Edit(func(app map[string]any) {
		resources := app["status"].(map[string]any)["resources"].([]any)
		resources[0].(map[string]any)["name"] = strings.Repeat(
			"application-", 8,
		)
	})
	upstream.SetMode("running")
	saveArgoFixture(t, f, upstream)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	project := fmt.Sprintf("/projects/%d", f.project.ID)
	browser.call(
		t,
		"Page.navigate",
		map[string]string{"url": f.baseURL + project},
		&struct{}{},
	)
	browser.wait(
		t,
		`document.querySelector('[data-project-argocd-namespace]') !== null`,
	)
	openArgoProjectMenu(t, browser)
	browser.wait(
		t,
		`document.querySelector('[data-argo-destination]') !== null`,
	)
	browser.evaluate(
		t,
		`document.querySelector('[data-project-subnav-tabs] a').click()`,
	)
	browser.wait(
		t,
		`document.querySelector('[data-project-argocd-namespace]') !== null`,
	)
	clickArgoDeployBrowser(t, browser, `a[href*="/deploy?operation=argocd"]`)
	browser.wait(
		t,
		`location.pathname.endsWith('/deploy') &&
		!!document.querySelector('a[href$="/releases"]')`,
	)
	clickArgoDeployBrowser(t, browser, `a[href$="/releases"]`)
	browser.wait(
		t,
		`document.readyState === 'complete' && !!window.htmx &&
		location.pathname.endsWith('/releases') &&
		!document.querySelector('#page-content.htmx-settling') &&
		document.querySelector('a[hx-get$="/releases/new"]')`,
	)
	clickArgoDeployBrowser(t, browser, `a[href$="/releases/new"]`)
	browser.wait(
		t,
		`document.querySelector('#release-create-form button[type="submit"]')?.textContent.trim() === 'Create release label'`,
	)
	browser.screenshot(t, "argocd-first-release-label")
	browser.evaluate(
		t,
		`document.querySelector('#release-version').value = 'first-browser-sync'; document.querySelector('#release-create-form').requestSubmit()`,
	)
	browser.wait(
		t,
		`!document.querySelector('dialog[open] #release-create-form') &&
		Array.from(document.querySelectorAll('a')).some(a => a.textContent.trim() === 'first-browser-sync')`,
	)
	if upstream.Posts() != 0 {
		t.Fatal("creating a release synchronized before confirmation")
	}
	openArgoNewReleaseDeploy(t, browser, "first-browser-sync")
	selectArgoDeployBrowserField(
		t,
		browser,
		argoDeployEnvironment,
		f.environment.ID,
	)
	clickArgoDeployBrowser(t, browser, argoDeploySubmit)
	browser.wait(t, `!!document.querySelector('[data-argo-source-revisions]')`)
	if string(browser.evaluate(t,
		`document.querySelector('[data-argo-source-revisions]').textContent`,
	)) != fmt.Sprintf("%q", argocdtest.Revision) {
		t.Fatal("code version review omitted the exact planned revision")
	}
	browser.evaluate(
		t,
		`document.querySelector('form[action$="/argocd/sync"]').requestSubmit()`,
	)
	// The operation card polls every 15 seconds. An early page load can
	// show the previous phase until the next poll.
	browser.waitFor(
		t,
		`location.pathname.startsWith('/deployments/') && document.querySelector('[data-argo-operation-phase]')?.textContent === 'Synchronizing with ArgoCD'`,
		25*time.Second,
	)
	upstream.Complete("Succeeded")
	var deploymentID int64
	if err := json.Unmarshal(browser.evaluate(t, `Number(location.pathname.split('/').pop())`), &deploymentID); err != nil {
		t.Fatal(err)
	}
	deployment, err := f.h.repo.Queries.GetDeployment(t.Context(), deploymentID)
	if err != nil {
		t.Fatal(err)
	}
	pollArgoNow(t, f, deployment, f.h.runner)
	browser.waitFor(
		t,
		`document.querySelector('#status-badge')?.dataset.deploymentStatus === 'succeeded' && document.querySelector('[data-argo-operation-phase]')?.textContent === 'Workloads applied'`,
		25*time.Second,
	)
	browser.screenshot(t, "argocd-live-completion")
	browser.evaluate(
		t,
		`Array.from(document.querySelectorAll('a')).find(a=>a.textContent.trim()==='Back to release').click()`,
	)
	browser.wait(
		t,
		`location.pathname.includes('/releases/') && !!document.querySelector('[data-argocd-release-context]')`,
	)
	if string(
		browser.evaluate(
			t,
			`document.querySelector('[data-release-step-snapshot]').open`,
		),
	) != "false" {
		t.Fatal(
			"Application release details expanded separate scripts by default",
		)
	}
	browser.evaluate(
		t,
		`Array.from(document.querySelectorAll('a')).find(a=>a.textContent.trim()==='Back to releases').click()`,
	)
	browser.wait(
		t,
		`location.pathname.endsWith('/releases') && !!document.querySelector('[data-release-cards]')`,
	)
	browser.call(
		t,
		"Page.navigate",
		map[string]string{
			"url": fmt.Sprintf("%s/deployments/%d", f.baseURL, deploymentID),
		},
		&struct{}{},
	)
	browser.wait(t, `!!document.querySelector('#argocd-operation a')`)
	if strings.Contains(
		string(browser.evaluate(t, `document.body.innerText`)),
		"Current step unavailable",
	) {
		t.Fatal("ArgoCD progress used the script-step placeholder")
	}
	if upstream.Posts() != 1 {
		t.Fatal("onboarding sent duplicate synchronization requests")
	}
	browser.evaluate(t, `document.querySelector('#argocd-operation a').click()`)
	browser.wait(
		t,
		`location.pathname.endsWith('/argocd') && !!document.querySelector('[data-argo-destination]')`,
	)
	browser.call(
		t,
		"Page.reload",
		map[string]bool{"ignoreCache": true},
		&struct{}{},
	)
	browser.wait(
		t,
		`document.readyState === 'complete' && location.pathname.endsWith('/argocd') && !!document.querySelector('[data-argo-destination]')`,
	)
	browser.wait(t, `(() => {
 const cell = document.querySelector('[aria-label="ArgoCD sync requests"] table td[title] + td[title]');
 const name = cell?.querySelector('span');
 return name && name.innerText === cell.title && name.scrollWidth <= name.clientWidth;
})()`)
	browser.wait(
		t,
		`Array.from(document.querySelectorAll('[aria-label="ArgoCD namespace resources"] table td[title]')).every(cell => {
 const value = cell.querySelector('span');
 return value && value.innerText === cell.title && value.scrollWidth <= value.clientWidth;
})`,
	)
	browser.wait(
		t,
		`!document.querySelector('[data-argocd-status-help]') && !!document.querySelector('[data-argo-refresh]') && document.querySelector('[data-argo-sync]')?.innerText.trim()==='Up to date'`,
	)
	browser.screenshot(t, "argocd-status-actions-and-full-history")
	browser.call(
		t,
		"Page.navigate",
		map[string]string{
			"url": fmt.Sprintf(
				"%s%s/releases/%d",
				f.baseURL,
				project,
				deployment.ReleaseID,
			),
		},
		&struct{}{},
	)
	browser.wait(
		t,
		`document.querySelector('[data-argocd-release-context]')?.textContent.includes('Latest Application sync for this release')`,
	)
	if !strings.Contains(
		string(
			browser.evaluate(
				t,
				`document.querySelector('[data-argocd-release-context]').textContent`,
			),
		),
		argocdtest.Revision,
	) {
		t.Fatal("release details omitted the approved sync revision")
	}
	browser.screenshot(t, "argocd-release-sync-context")
	browser.call(
		t,
		"Emulation.setDeviceMetricsOverride",
		map[string]any{
			"width":             390,
			"height":            844,
			"deviceScaleFactor": 1,
			"mobile":            false,
		},
		&struct{}{},
	)
	browser.evaluate(
		t,
		`document.querySelector('[data-argocd-release-context] a[href$="/argocd"]').click()`,
	)
	browser.wait(
		t,
		`location.pathname.endsWith('/argocd') && document.querySelector('[data-argo-resource-cards]')?.innerText.includes('Healthy') && document.querySelector('[data-argo-history-cards]')?.innerText.includes('succeeded') && document.documentElement.scrollWidth <= innerWidth`,
	)
	browser.screenshot(t, "argocd-mobile-resource-status")
	browser.evaluate(
		t,
		`document.querySelector('a[href="#argo-resources"]').click()`,
	)
	browser.wait(
		t,
		`location.hash === '#argo-resources' && document.activeElement?.id === 'argo-resources' && document.querySelector('#argo-resources').getBoundingClientRect().top >= 0 && document.querySelector('#argo-resources').getBoundingClientRect().top < innerHeight`,
	)
	browser.call(
		t,
		"Page.navigate",
		map[string]string{"url": f.baseURL + project + "/releases"},
		&struct{}{},
	)
	browser.wait(
		t,
		`document.querySelector('[data-release-cards]')?.innerText.includes('first-browser-sync') && document.documentElement.scrollWidth <= innerWidth`,
	)
	if string(
		browser.evaluate(
			t,
			`!document.querySelector('#release-create-form') &&
			!!document.querySelector('a[href$="/releases/new"]')?.getClientRects().length &&
			document.querySelector('[data-release-cards]').getBoundingClientRect().top < innerHeight`,
		),
	) != "true" {
		t.Fatal(
			"the mobile release list hid its creation link or release cards",
		)
	}
	browser.screenshot(t, "argocd-mobile-release-labels")
	browser.evaluate(
		t,
		`document.querySelector('[data-release-cards] a').click()`,
	)
	browser.wait(
		t,
		`location.pathname.includes('/releases/') && document.querySelector('[data-argocd-release-context]')?.textContent.includes('Latest Application sync for this release')`,
	)
	browser.call(t, "Page.navigate", map[string]string{
		"url": f.baseURL + project + "/argocd/edit",
	}, &struct{}{})
	browser.wait(t, fmt.Sprintf(`(() => {
 const bound = document.querySelector('[data-argo-bound-environment] strong');
 const control = document.querySelector('[name=environment_id]');
 return bound?.innerText === %q && control?.type === 'hidden' &&
   control.value === '%d' && bound.scrollWidth <= bound.clientWidth;
})()`, f.environment.Name, f.environment.ID))
	var next struct{ ID int64 }
	decodeLifecycleTest(t, f.api(t, "POST", "/api/v1/environments",
		map[string]string{"name": f.environment.Name + "-next"}, 201), &next)
	browser.call(t, "Page.navigate", map[string]string{
		"url": fmt.Sprintf("%s%s/argocd/edit?new_target=1&environment_id=%d",
			f.baseURL, project, next.ID),
	}, &struct{}{})
	browser.wait(t, `(() => {
 const selected = document.querySelector('[data-argo-selected-environment] strong');
 const control = document.querySelector('[name=environment_id]');
 return selected && selected.innerText === control.selectedOptions[0].text && selected.scrollWidth <= selected.clientWidth;
})()`)
	browser.screenshot(t, "argocd-mobile-selected-environment")
	browser.evaluate(t, `(() => {
 const control = document.querySelector('[name=environment_id]');
 control.selectedIndex = 0;
 control.dispatchEvent(new Event('change', {bubbles: true}));
})()`)
	browser.wait(
		t,
		`getComputedStyle(document.querySelector('[data-argo-selected-environment]')).display === 'none'`,
	)
	browser.evaluate(t, `(() => {
 const control = document.querySelector('[name=environment_id]');
 control.selectedIndex = 1;
 control.dispatchEvent(new Event('change', {bubbles: true}));
})()`)
	browser.wait(
		t,
		`document.querySelector('[data-argo-selected-environment] strong').innerText === document.querySelector('[name=environment_id]').selectedOptions[0].text`,
	)
}

func TestArgoReleaseLabelRecoveryBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	release := verificationRelease(t, f, "existing-browser-label")
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	web := fmt.Sprintf("/projects/%d/releases", f.project.ID)
	browser.call(
		t,
		"Page.navigate",
		map[string]string{"url": f.baseURL + web},
		&struct{}{},
	)
	browser.wait(
		t,
		`document.readyState === 'complete' && !!window.htmx && document.querySelector('a[href$="/releases/new"]')`,
	)
	clickArgoDeployBrowser(t, browser, `a[href$="/releases/new"]`)
	browser.wait(
		t,
		`document.querySelector('dialog[open] #release-create-form')?.innerText.includes('Create release label')`,
	)
	browser.evaluate(
		t,
		`document.querySelector('#release-version').value = 'existing-browser-label'; document.querySelector('#release-create-form').requestSubmit()`,
	)
	browser.wait(
		t,
		`document.querySelector('dialog[open] #release-create-error')?.textContent.includes('already exists') && document.querySelector('#release-version')?.value === 'existing-browser-label'`,
	)
	if strings.Contains(
		string(browser.evaluate(t, `document.body.innerText`)),
		"Attached packages are pulled",
	) {
		t.Fatal("label validation fell back to script package guidance")
	}
	browser.evaluate(
		t,
		`document.querySelector('#release-version').value = 'recovered-browser-label'; document.querySelector('#release-create-form').requestSubmit()`,
	)
	browser.wait(
		t,
		`document.querySelector('#releases-content')?.innerText.includes('recovered-browser-label') && !document.querySelector('dialog[open] #release-create-form')`,
	)
	browser.call(
		t,
		"Page.navigate",
		map[string]string{
			"url": fmt.Sprintf("%s/projects/%d", f.baseURL, f.project.ID),
		},
		&struct{}{},
	)
	browser.wait(
		t,
		`document.readyState === 'complete' && document.querySelector('[data-environment-release-update]')?.textContent.includes('Available release label: recovered-browser-label')`,
	)
	if strings.Contains(
		string(
			browser.evaluate(
				t,
				`document.querySelector('[data-environment-release-update]').textContent`,
			),
		),
		"→",
	) ||
		strings.Contains(
			string(browser.evaluate(t, `document.body.innerText`)),
			"Ready to deploy",
		) {
		t.Fatal("a new Application label was presented as a code upgrade")
	}
	browser.call(
		t,
		"Page.navigate",
		map[string]string{
			"url": fmt.Sprintf("%s%s/%d", f.baseURL, web, release.ID),
		},
		&struct{}{},
	)
	browser.wait(
		t,
		`document.readyState === 'complete' && !!window.htmx && document.querySelector('form[action$="/refresh"] button')?.textContent.includes('Refresh saved values')`,
	)
	browser.wire.events = nil
	browser.evaluate(
		t,
		`window.argoRefreshForm = document.querySelector('form[action$="/refresh"]'); setTimeout(() => window.argoRefreshForm.querySelector('button').click(), 0); true`,
	)
	if err := browser.wire.waitEvent("Page.javascriptDialogOpening", browser.session); err != nil {
		t.Fatal(err)
	}
	browser.call(
		t,
		"Page.handleJavaScriptDialog",
		map[string]bool{"accept": true},
		&struct{}{},
	)
	browser.wait(
		t,
		`document.querySelector('form[action$="/refresh"]') !== window.argoRefreshForm && !!document.querySelector('[data-argocd-release-context]') && !document.querySelector('#release-refresh-error')?.textContent`,
	)
	if upstream.Posts() != 0 {
		t.Fatal("refreshing saved release values synchronized ArgoCD")
	}
	browser.screenshot(t, "argocd-release-label-recovery")
}

func TestArgoEnvironmentReturnBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	web := fmt.Sprintf("/projects/%d/argocd/edit", f.project.ID)
	browser.call(
		t,
		"Page.navigate",
		map[string]string{"url": f.baseURL + web},
		&struct{}{},
	)
	browser.wait(
		t,
		`document.readyState === 'complete' && !!window.htmx && !!document.querySelector('a[href^="/environments/new?argocd_project_id="]')`,
	)
	browser.evaluate(
		t,
		`document.querySelector('a[href^="/environments/new?argocd_project_id="]').click()`,
	)
	browser.wait(
		t,
		`location.pathname === '/environments/new' && !!document.querySelector('[name=argocd_project_id]')`,
	)
	browser.evaluate(
		t,
		`document.querySelector('[name=name]').value = 'Browser Application environment'; document.querySelector('#environment-settings-form').requestSubmit()`,
	)
	browser.wait(
		t,
		`location.pathname.endsWith('/argocd/edit') && document.querySelector('[name=environment_id] option:checked')?.textContent === 'Browser Application environment'`,
	)
	browser.screenshot(t, "argocd-environment-return")
}
