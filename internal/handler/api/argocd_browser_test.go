//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"strings"
	"testing"

	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

func TestArgoConnectionBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	release := argoRelease(t, f)
	instance, credential := registerTestArgoInstance(
		t,
		f,
		upstream.Config,
		"Browser ArgoCD",
	)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	web := fmt.Sprintf("/projects/%d/argocd", f.project.ID)
	navigate := func(path, predicate string) {
		browser.call(
			t,
			"Page.navigate",
			map[string]string{"url": f.baseURL + path},
			&struct{}{},
		)
		browser.wait(
			t,
			"document.readyState === 'complete' && !!window.htmx && "+predicate,
		)
	}
	navigate(
		web+"/edit",
		`document.querySelector('[data-argo-new-target]') !== null`,
	)
	if string(browser.evaluate(t, `(() => {
		const form = document.querySelector('form[action$="/argocd/connection"]');
		return !!form.querySelector('[name=token], [name=url]');
	})()`)) != "false" {
		t.Fatal("new connection exposed raw ArgoCD credential fields")
	}
	browser.screenshot(t, "argocd-connection-empty")
	selectNewArgoBrowserTarget(t, f, browser, instance, credential)
	fillArgoBrowserTarget(t, browser, map[string]string{
		"app_project": upstream.Config.Project, "app_name": upstream.Config.Application,
		"destination_namespace": "application-dev",
	})
	browser.evaluate(
		t,
		`document.querySelector('form[action$="/argocd/connection"]').requestSubmit()`,
	)
	browser.wait(
		t,
		`location.pathname.endsWith('/argocd') && document.querySelector('[data-argo-destination]')?.textContent === 'application-dev'`,
	)
	path := f.base() + "/argocd/connection"
	var saved repository.ArgoConnection
	decodeLifecycleTest(t, f.api(t, "GET", path, nil, 200), &saved)
	navigate(web+"/edit", directArgoTargetEditor(instance, credential,
		upstream.Config.Project, upstream.Config.Application, "argocd"))
	browser.screenshot(t, "argocd-project-direct-target")
	browser.evaluate(
		t,
		`document.querySelector('form[action$="/argocd/connection"]').requestSubmit()`,
	)
	browser.wait(
		t,
		`location.pathname.endsWith('/argocd') && document.querySelector('[data-argo-destination]')?.textContent === 'application-dev'`,
	)
	assertArgoBrowserReusedGrant(t, f, instance, saved.GrantID)
	var updated repository.ArgoConnection
	decodeLifecycleTest(t, f.api(t, "GET", path, nil, 200), &updated)
	if updated.GrantID != saved.GrantID || updated.Revision <= saved.Revision {
		t.Fatal("the connection edit did not save with its current grant")
	}
	navigate(
		fmt.Sprintf("/projects/%d", f.project.ID),
		`document.querySelector('[data-project-argocd-namespace]')?.textContent === 'application-dev'`,
	)
	browser.screenshot(t, "argocd-project-namespace-link")
	navigate(
		web+"/sync",
		`document.querySelector('[name=fingerprint]') !== null`,
	)
	if !strings.Contains(
		string(browser.evaluate(t, `document.body.innerText`)),
		argocdtest.Revision,
	) {
		t.Fatal("confirmation omitted the pinned Application revision")
	}
	browser.screenshot(t, "argocd-sync-confirmation")
	browser.evaluate(
		t,
		fmt.Sprintf(
			`document.querySelector('[name=release_id]').value = %q; document.querySelector('form[action$="/argocd/sync"]').requestSubmit();`,
			fmt.Sprint(release.ID),
		),
	)
	browser.wait(
		t,
		`location.pathname.startsWith('/deployments/') && document.querySelector('#argocd-operation')?.textContent.includes('application-dev') && document.querySelector('#status-badge')?.getAttribute('data-deployment-status') === 'succeeded'`,
	)
	browser.screenshot(t, "argocd-sync-deployment")
	if strings.Contains(
		string(browser.evaluate(t, `document.body.innerText`)),
		"ARGO_RELEASE_SCRIPT_MUST_NOT_RUN",
	) {
		t.Fatal("browser sync ran release scripts")
	}
	for _, width := range []int{375, 768, 1280} {
		browser.call(
			t,
			"Emulation.setDeviceMetricsOverride",
			map[string]any{
				"width":             width,
				"height":            900,
				"deviceScaleFactor": 1,
				"mobile":            false,
			},
			&struct{}{},
		)
		navigate(
			web,
			`document.querySelector('[data-argo-sync]')?.innerText.trim() === 'Up to date'`,
		)
		browser.wait(t, `document.documentElement.scrollWidth <= innerWidth`)
		text := string(browser.evaluate(t, `document.body.innerText`))
		if strings.Contains(text, argocdtest.Token) ||
			strings.Contains(text, argocdtest.PrivateValue) {
			t.Fatal("browser exposed ArgoCD credentials or source values")
		}
		browser.screenshot(t, fmt.Sprintf("argocd-overview-%d", width))
	}
	navigate(
		web+"/edit",
		`document.querySelector('form[action$="/connection/delete"] button') !== null`,
	)
	for _, accept := range []bool{false, true} {
		browser.wire.events = nil
		browser.evaluate(
			t,
			`setTimeout(() => document.querySelector('form[action$="/connection/delete"] button').click(), 0); true`,
		)
		if err := browser.wire.waitEvent("Page.javascriptDialogOpening", browser.session); err != nil {
			t.Fatal(err)
		}
		browser.call(
			t,
			"Page.handleJavaScriptDialog",
			map[string]bool{"accept": accept},
			&struct{}{},
		)
		if !accept {
			browser.wait(t, `location.pathname.endsWith('/argocd/edit')`)
			f.api(t, "GET", f.base()+"/argocd/connection", nil, 200)
		}
	}
	browser.wait(
		t,
		`location.pathname.endsWith('/argocd') && !!document.querySelector('a[href$="/argocd/edit"]') && !document.querySelector('[data-argo-destination]')`,
	)
	var unlinked repository.ArgoDashboard
	decodeLifecycleTest(
		t,
		f.api(t, "GET", f.base()+"/argocd", nil, 200),
		&unlinked,
	)
	if unlinked.Connection != nil || len(unlinked.History) != 1 ||
		upstream.Posts() != 1 {
		t.Fatal(
			"browser unlink changed workloads or discarded synchronization history",
		)
	}
	browser.screenshot(t, "argocd-unlinked-history")
	legacy := grantTestArgoInstance(t, f, instance, credential,
		f.project.ID, f.environment.ID,
		testArgoInstanceIdentity(upstream.Config, "application-dev"))
	f.api(t, "PUT", path, map[string]any{
		"environment_id": f.environment.ID, "instance_target_id": legacy.ID,
	}, 200)
	browser.call(t, "Network.enable", nil, &struct{}{})
	browser.call(t, "Network.setBlockedURLs", map[string]any{
		"urls": []string{"*/argocd/target-options*"},
	}, &struct{}{})
	const retry = `[data-argo-new-target] button`
	navigate(
		web+"/edit",
		fmt.Sprintf(
			`!!document.querySelector(%q)?.getClientRects().length`,
			retry,
		),
	)
	browser.call(t, "Network.setBlockedURLs", map[string]any{
		"urls": []string{},
	}, &struct{}{})
	clickArgoDeployBrowser(t, browser, retry)
	browser.wait(t, `(() => {
 const cluster = document.querySelector('#argo-target-cluster');
 return cluster && !cluster.required && cluster.value === '' &&
   cluster.selectedOptions[0]?.textContent === 'Keep current cluster';
})()`)
	clickArgoDeployBrowser(t, browser, "[data-argo-target-submit]")
	browser.wait(t, `location.pathname.endsWith('/argocd')`)
	decodeLifecycleTest(t, f.api(t, "GET", path, nil, 200), &updated)
	if updated.GrantID != legacy.ID {
		t.Fatal("editing a target with a saved cluster URL changed its grant")
	}
	upstream.SetMode("unavailable")
	navigate(
		web,
		`document.querySelector('[data-argo-health]')?.innerText.trim() === 'Not reported'`,
	)
	browser.screenshot(t, "argocd-unavailable")
	upstream.SetMode("succeed")
	upstream.Edit(func(app map[string]any) {
		app["spec"].(map[string]any)["destination"].(map[string]any)["namespace"] = "changed"
	})
	navigate(
		web,
		`document.body.innerText.includes('Application or destination changed')`,
	)
	browser.screenshot(t, "argocd-destination-changed")
	viewer := seedAPIUser(t, f.h.repo, "argocd-viewer@browser.test", "viewer")
	if err := f.h.repo.Queries.AddProjectMember(t.Context(), db.AddProjectMemberParams{ProjectID: f.project.ID, UserID: viewer.ID, Role: "viewer"}); err != nil {
		t.Fatal(err)
	}
	browser.setBackTestSession(
		t,
		f.baseURL,
		memberRoleSession(t, f.h, viewer.ID),
	)
	navigate(
		web+"/edit",
		`document.querySelector('form[action$="/argocd/connection"]') === null`,
	)
	browser.screenshot(t, "argocd-viewer-forbidden")
}

func TestArgoStatusActionsBrowserE2E(t *testing.T) {
	const refresh = `document.querySelector('[data-argo-refresh]').focus();
document.querySelector('[data-argo-refresh]').click()`
	const refreshReady = `window.argoStatusRefreshReady?.()`
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	browser := startPackageBrowser(t)
	// A rendered button can still be waiting for HTMX to bind its click handler.
	browser.call(t, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": `(() => {
  const processed = new WeakSet();
  document.addEventListener('htmx:afterProcessNode', event => {
    if (event.target.matches?.('[data-argo-refresh]')) processed.add(event.target);
  });
  window.argoStatusRefreshReady = () => processed.has(document.querySelector('[data-argo-refresh]'));
})()`,
	}, &struct{}{})
	refreshStatus := func() {
		browser.wait(t, refreshReady)
		browser.evaluate(t, refresh)
	}
	browser.setBackTestSession(t, f.baseURL, f.session)
	web := fmt.Sprintf("/projects/%d/argocd", f.project.ID)
	browser.call(t, "Page.navigate", map[string]string{
		"url": f.baseURL + web,
	}, &struct{}{})
	browser.wait(t, refreshReady)
	for _, state := range []struct{ health, label, sync, configuration string }{
		{"Healthy", "Healthy", "Synced", "Up to date"},
		{"Progressing", "Starting", "OutOfSync", "Changes pending"},
		{"Degraded", "Needs attention", "OutOfSync", "Changes pending"},
		{"Missing", "Not created", "OutOfSync", "Changes pending"},
		{"Suspended", "Paused", "Synced", "Up to date"},
		{"Unknown", "Not reported", "Unknown", "Not reported"},
	} {
		upstream.Edit(func(app map[string]any) {
			status := app["status"].(map[string]any)
			status["sync"].(map[string]any)["status"] = state.sync
			status["health"].(map[string]any)["status"] = state.health
			status["resources"].([]any)[0].(map[string]any)["health"].(map[string]any)["status"] = state.health
		})
		var dashboard repository.ArgoDashboard
		decodeLifecycleTest(
			t,
			f.api(t, "GET", f.base()+"/argocd", nil, 200),
			&dashboard,
		)
		if dashboard.Application.Sync != state.sync ||
			dashboard.Application.Health != state.health ||
			dashboard.Application.Resources[0].Health != state.health {
			t.Fatal("status presentation changed the public API values")
		}
		for _, width := range []int{375, 1280} {
			browser.call(
				t,
				"Emulation.setDeviceMetricsOverride",
				map[string]any{
					"width": width, "height": 900, "deviceScaleFactor": 1, "mobile": false,
				},
				&struct{}{},
			)
			refreshStatus()
			browser.wait(t, fmt.Sprintf(`location.pathname===%q &&
document.querySelector('[data-argo-sync]')?.innerText.trim()===%q &&
document.querySelector('[data-argo-health]')?.innerText.trim()===%q &&
document.querySelectorAll('[data-argo-resource-cards] .badge')[1]?.innerText.trim()===%q &&
document.querySelectorAll('[aria-label="ArgoCD namespace resources"] table .badge')[1]?.innerText.trim()===%q &&
!document.querySelector('[data-argocd-status-help]') &&
document.querySelector('[data-argo-refresh-result]')?.innerText.trim()==='Status refreshed' &&
!document.querySelector('.htmx-request,.htmx-settling') &&
document.activeElement.id==='argocd-refresh-status' &&
document.documentElement.scrollWidth<=innerWidth`, web, state.configuration, state.label, state.label, state.label))
			browser.screenshot(
				t,
				fmt.Sprintf("argocd-status-%s-%d", state.health, width),
			)
		}
	}
	if upstream.Posts() != 0 {
		t.Fatal("refreshing status submitted synchronization")
	}
	viewer := seedAPIUser(t, f.h.repo, "status-viewer@browser.test", "viewer")
	if err := f.h.repo.Queries.AddProjectMember(t.Context(), db.AddProjectMemberParams{
		ProjectID: f.project.ID, UserID: viewer.ID, Role: "viewer",
	}); err != nil {
		t.Fatal(err)
	}
	browser.setBackTestSession(
		t,
		f.baseURL,
		memberRoleSession(t, f.h, viewer.ID),
	)
	browser.call(
		t,
		"Page.navigate",
		map[string]string{"url": f.baseURL + web},
		&struct{}{},
	)
	browser.wait(
		t,
		`!!document.querySelector('[data-argo-refresh]') &&
		!document.querySelector('a[href$="/argocd/edit"]') &&
		!document.querySelector('.page-header a[href$="/deploy"], .page-header a[href*="/deploy?"]')`,
	)
	upstream.SetMode("unavailable")
	refreshStatus()
	browser.wait(
		t,
		`document.querySelector('[data-argo-health]')?.innerText.trim()==='Not reported' && document.querySelector('[data-argo-refresh-result]')?.innerText.includes('could not reach') && !document.querySelector('.htmx-request,.htmx-settling')`,
	)
	upstream.SetMode("succeed")
	refreshStatus()
	browser.wait(
		t,
		`document.body.innerText.includes('Connected') && document.querySelector('[data-argo-refresh-result]')?.innerText.trim()==='Status refreshed' && !document.querySelector('.htmx-request,.htmx-settling')`,
	)
	if upstream.Posts() != 0 {
		t.Fatal("viewer status refresh submitted synchronization")
	}
}
