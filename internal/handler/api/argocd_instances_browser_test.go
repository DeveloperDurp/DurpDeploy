//go:build e2e && packagebrowser

package api_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

func TestArgoInstanceAdministrationBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	f.api(t, "PUT", fmt.Sprintf("/api/v1/environments/%d", f.environment.ID),
		map[string]string{"name": "dev"}, 200,
	)
	upstream := argocdtest.New(t)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	const list = "/admin/argocd/instances"
	browser.call(t, "Page.navigate", map[string]string{
		"url": f.baseURL + list,
	}, &struct{}{})
	browser.wait(
		t,
		`document.querySelector('#create-argo-instance-heading')?.closest('details').open === true`,
	)
	checkArgoRegistrationGuide(t, f, browser, list)
	if string(
		browser.evaluate(
			t,
			`document.querySelector('[name=trust_invalid_cert]').checked`,
		),
	) != "false" {
		t.Fatal("certificate enrollment must be opt-in")
	}
	if string(
		browser.evaluate(t, `!!document.querySelector('[name=ca]')`),
	) != "false" {
		t.Fatal("instance registration should read the peer certificate")
	}
	fields := map[string]string{
		"name": "Shared ArgoCD", "url": upstream.Config.URL,
		"token": upstream.Config.Token,
	}
	checkArgoEndpointValidation(t, browser, list)
	browser.screenshot(t, "argocd-instance-pin-register")
	submitArgoInstanceForm(t, browser, list, fields)
	browser.wait(
		t,
		`document.querySelector('[role=alert]')?.textContent.includes('Trust invalid cert') && document.querySelector('[name=token]').value === ''`,
	)
	browser.evaluate(
		t,
		`document.querySelector('[name=trust_invalid_cert]').click()`,
	)
	invalidFields := map[string]string{
		"name": fields["name"], "url": fields["url"], "token": "invalid-token",
	}
	submitArgoInstanceForm(t, browser, list, invalidFields)
	browser.wait(
		t,
		`document.querySelector('#argo-token-error')?.textContent.includes('ArgoCD did not authenticate') &&
 document.querySelector('[name=token]').value === '' &&
 document.querySelector('[name=trust_invalid_cert]').checked`,
	)
	browser.screenshot(t, "argocd-instance-invalid-token")
	submitArgoInstanceForm(t, browser, list, fields)
	browser.wait(
		t,
		`location.pathname.includes('/instances/') && document.querySelector('main').textContent.includes('Pinned certificate') && document.querySelector('[role=status]')?.textContent === 'ArgoCD instance registered.' && !document.querySelector('form[action$="/credentials"]') && !!document.querySelector('form[action$="/rotate"]')`,
	)
	instance := browserRegisteredArgoInstance(t, f, browser)
	checkArgoInstanceInventory(t, f, browser, instance)
	f.api(t, "POST",
		argoInstancesAPI+"/"+instance.ID+"/credentials",
		nil, 404,
	)
	web := fmt.Sprintf("/projects/%d/argocd", f.project.ID)
	edit := fmt.Sprintf("%s%s/edit?new_target=1", f.baseURL, web)
	browser.navigateBackTest(t, edit)
	selectNewArgoBrowserTarget(
		t,
		f,
		browser,
		instance.ID,
		instance.Credentials[0].ID,
	)
	fillArgoBrowserTarget(t, browser, map[string]string{
		"app_project":           upstream.Config.Project,
		"app_name":              upstream.Config.Application,
		"destination_namespace": "application-dev",
	})
	browser.screenshot(t, "argocd-project-connect-target")
	clickArgoDeployBrowser(t, browser, "[data-argo-target-submit]")
	browser.wait(
		t,
		`location.pathname.endsWith('/argocd') && document.querySelector('[data-argo-destination]')?.textContent === 'application-dev'`,
	)
	checkArgoInstanceWithProjectTarget(t, f, browser, instance.ID)
	checkArgoApprovedTargets(t, f, browser, upstream, instance)
	retireArgoInstanceBrowser(
		t,
		f,
		browser,
		instance.ID,
		fmt.Sprintf(
			"%s%s/edit?environment_id=%d",
			f.baseURL,
			web,
			f.environment.ID,
		),
	)
}

func checkArgoRegistrationGuide(
	t *testing.T,
	f *artifactE2E,
	browser *packageBrowser,
	list string,
) {
	t.Helper()
	for _, viewport := range []struct {
		width, height int
		name          string
	}{{1280, 900, "desktop"}, {360, 780, "phone"}} {
		browser.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": viewport.width, "height": viewport.height,
			"deviceScaleFactor": 1, "mobile": false,
		}, &struct{}{})
		browser.evaluate(
			t,
			`document.querySelector('form a[href="/docs/argocd/api-token"]').focus()`,
		)
		browser.wait(t, `(() => {
 const link = document.activeElement;
 return link.textContent === 'Token setup guide' &&
   link.getAttribute('href') === '/docs/argocd/api-token' &&
   link.target === '_blank' && link.relList.contains('noopener') &&
   getComputedStyle(link.parentElement, '::before').opacity === '1' &&
   document.documentElement.scrollWidth <= innerWidth;
})()`)
		browser.screenshot(t, "argocd-instance-token-setup-"+viewport.name)
	}
	browser.navigateBackTest(t, f.baseURL+"/docs")
	browser.screenshot(t, "documentation-index-phone")
	browser.evaluate(t, `document.querySelector('#argocd-api-token').click()`)
	browser.wait(t, `location.pathname === '/docs/argocd/api-token' &&
 document.querySelector('article h1')?.textContent === 'Set up an ArgoCD API token' &&
 document.querySelector('article')?.textContent.includes('argocd account generate-token --account durpdeploy')`)
	browser.screenshot(t, "argocd-local-token-guide-phone")
	browser.call(
		t,
		"Emulation.clearDeviceMetricsOverride",
		struct{}{},
		&struct{}{},
	)
	browser.navigateBackTest(t, f.baseURL+list)
}

func checkArgoInstanceInventory(
	t *testing.T,
	f *artifactE2E,
	browser *packageBrowser,
	instance repository.ArgoInstanceDetail,
) {
	t.Helper()
	list := f.baseURL + "/admin/argocd/instances"
	browser.navigateBackTest(t, list)
	browser.wait(
		t,
		`document.querySelector('#create-argo-instance-heading')?.closest('details').open === false &&
 document.querySelector('[data-inventory-search]')?.getClientRects().length > 0`,
	)
	browser.screenshot(t, "argocd-instance-inventory-desktop")
	for _, query := range []string{"no-such-instance", strings.ToUpper(instance.Name), "no-such-instance", instance.Endpoint} {
		browser.evaluate(t, fmt.Sprintf(`(() => {
 const search = document.querySelector('input[type=search]');
 search.value = %q;
 search.dispatchEvent(new Event('input', {bubbles: true}));
})()`, query))
		browser.wait(
			t,
			fmt.Sprintf(
				`Boolean(document.querySelector('[data-inventory-search]').getClientRects().length) === %t`,
				query != "no-such-instance",
			),
		)
		if query == "no-such-instance" {
			browser.wait(
				t,
				`document.querySelector('[role=status]')?.innerText === 'No instances match this search.'`,
			)
		}
	}
	browser.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 375, "height": 812, "deviceScaleFactor": 1, "mobile": false,
	}, &struct{}{})
	browser.navigateBackTest(t, list)
	browser.wait(
		t,
		`getComputedStyle(document.querySelector('[data-inventory-search]')).display === 'grid' &&
 document.documentElement.scrollWidth <= document.documentElement.clientWidth`,
	)
	browser.screenshot(t, "argocd-instance-inventory-mobile")
	browser.call(t, "Emulation.clearDeviceMetricsOverride", nil, &struct{}{})
	browser.evaluate(
		t,
		`document.querySelector('#create-argo-instance-heading').click()`,
	)
	submitArgoInstanceForm(
		t,
		browser,
		"/admin/argocd/instances",
		map[string]string{
			"name": "Instance registration retry", "url": instance.Endpoint, "token": "invalid-fixture-token",
		},
	)
	browser.wait(
		t,
		`document.querySelector('#create-argo-instance-heading').closest('details').open &&
 document.querySelector('[role=alert]')?.textContent.includes('Trust invalid cert') &&
 document.querySelector('[name=token]').value === ''`,
	)
	clickArgoDeployBrowser(t, browser, "[data-inventory-search] a")
	browser.wait(
		t,
		fmt.Sprintf(
			`location.pathname.endsWith(%q)`,
			"/instances/"+instance.ID,
		),
	)
}

func retireArgoInstanceBrowser(
	t *testing.T,
	f *artifactE2E,
	browser *packageBrowser,
	instanceID, edit string,
) {
	t.Helper()
	browser.navigateBackTest(t, edit)
	confirmArgoBrowserAction(
		t,
		browser,
		`form[action$="/connection/delete"] button`,
	)
	browser.wait(
		t,
		`location.pathname.endsWith('/argocd') && !document.querySelector('[data-argo-destination]')`,
	)
	path := "/admin/argocd/instances/" + instanceID
	browser.navigateBackTest(t, f.baseURL+path)
	browser.evaluate(
		t,
		`document.querySelector('form[action$="/delete"]').closest('details').open = true`,
	)
	clickArgoDeployBrowser(t, browser, `form[action$="/delete"] button`)
	browser.wait(
		t,
		`document.querySelector('[role=status]')?.textContent === 'ArgoCD instance deleted.'`,
	)
	f.api(t, "GET", "/api/v1"+path, nil, 404)
	var grants []repository.ArgoInstanceGrant
	decodeLifecycleTest(
		t,
		f.api(t, "GET", f.base()+"/argocd/instances", nil, 200),
		&grants,
	)
	if len(grants) != 0 {
		t.Fatal("retiring the instance left unused project grants")
	}
}

func confirmArgoBrowserAction(
	t *testing.T,
	browser *packageBrowser,
	selector string,
) {
	t.Helper()
	browser.wire.events = nil
	browser.evaluate(t, fmt.Sprintf(
		`setTimeout(() => document.querySelector(%q).click(), 0); true`,
		selector,
	))
	if err := browser.wire.waitEvent("Page.javascriptDialogOpening", browser.session); err != nil {
		t.Fatal(err)
	}
	browser.call(
		t,
		"Page.handleJavaScriptDialog",
		map[string]bool{"accept": true},
		&struct{}{},
	)
}

func checkArgoApprovedTargets(
	t *testing.T, f *artifactE2E, browser *packageBrowser,
	upstream *argocdtest.Fixture, instance repository.ArgoInstanceDetail,
) {
	t.Helper()
	identity := testArgoInstanceIdentity(upstream.Config, "application-dev")
	identity.Destination.Name, identity.Destination.Server = argocdtest.ClusterName, ""
	upstream.SetClusterServers("https://replacement.kubernetes.example")
	grantTestArgoInstance(t, f, instance.ID, instance.Credentials[0].ID,
		f.project.ID, f.environment.ID, identity,
	)
	upstream.SetClusterServers("https://kubernetes.default.svc")
	identity.Project, identity.Namespace = "another-team", "team-apps"
	grantTestArgoInstance(t, f, instance.ID, instance.Credentials[0].ID,
		f.project.ID, f.environment.ID, identity,
	)
	browser.setBackTestSession(t, f.baseURL, argoTargetMaintainerSession(t, f))
	defer browser.setBackTestSession(t, f.baseURL, f.session)
	browser.navigateBackTest(
		t,
		fmt.Sprintf("%s/projects/%d/argocd/edit?environment_id=%d",
			f.baseURL, f.project.ID, f.environment.ID),
	)
	browser.wait(t, `(() => {
 const options = Array.from(document.querySelector('[name=instance_target_id]')?.options ?? []);
 const visible = options.filter(option => option.value && !option.disabled);
 return visible.length === 3 && new Set(visible.map(option => option.textContent.trim())).size === 3 &&
   visible.some(option => option.selected && option.textContent.includes('applications:argocd') && option.textContent.includes('in-cluster (https://kubernetes.default.svc)')) &&
   visible.some(option => !option.selected && option.textContent.includes('in-cluster (https://replacement.kubernetes.example)')) &&
   visible.some(option => !option.selected && option.textContent.includes('another-team:team-apps') && option.textContent.includes('in-cluster (https://kubernetes.default.svc)')) &&
   !document.querySelector('[data-argo-new-target]');
})()`)
	browser.evaluate(t, `(() => {
 const details = [...document.querySelectorAll('[data-argo-approved-target] details')];
 details.find(el => el.getClientRects().length).querySelector('summary').click();
})()`)
	browser.wait(t, `(() => {
 const details = document.querySelector('[data-argo-approved-target] details[open]');
 const target = details?.closest('[data-argo-approved-target]');
 return details?.innerText.includes('argocd') && ['applications', 'application-dev', 'in-cluster'].every(value => target.innerText.includes(value));
})()`)
	browser.screenshot(t, "argocd-project-instance-picker")
}

func checkArgoInstanceWithProjectTarget(
	t *testing.T, f *artifactE2E, browser *packageBrowser, instanceID string,
) {
	t.Helper()
	path := "/admin/argocd/instances/" + instanceID
	var detail repository.ArgoInstanceDetail
	decodeLifecycleTest(
		t,
		f.api(t, "GET", "/api/v1"+path, nil, 200),
		&detail,
	)
	if len(detail.Grants) != 1 {
		t.Fatal("saving the project target did not retain its instance grant")
	}
	f.web(t, "POST", path+"/grants/"+detail.Grants[0].ID+"/revoke", nil, 404)
	if page := f.web(t, "POST", path+"/delete", nil, 409); !strings.Contains(
		page,
		"Unlink the project targets before deleting this instance.",
	) {
		t.Fatal("the stale delete response did not explain what to unlink")
	}
	browser.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 375, "height": 812, "deviceScaleFactor": 1, "mobile": false,
	}, &struct{}{})
	browser.navigateBackTest(t, f.baseURL+path)
	browser.wait(t, `(() => {
 const main = document.querySelector('main');
 return main?.querySelector('#argo-instance-settings, #argo-instance-credentials') &&
   !main.querySelector('#argo-instance-grants, form[action$="/revoke"], form[action$="/delete"]') &&
   !main.textContent.includes('Project grants') &&
   !main.textContent.includes('application-dev') &&
   document.documentElement.scrollWidth <= document.documentElement.clientWidth;
})()`)
	browser.screenshot(t, "argocd-instance-settings-mobile")
	browser.evaluate(t, `Array.from(document.querySelectorAll('main summary'))
   .find(summary => summary.textContent.trim() === 'Delete instance').click()`)
	browser.wait(t, `document.querySelector('main details[open]')?.innerText
   .includes('Unlink the project targets')`)
	browser.call(t, "Emulation.clearDeviceMetricsOverride", nil, &struct{}{})
	checkArgoEnvironmentRetirementBrowser(t, f, browser, detail.Grants[0])
}

func checkArgoEnvironmentRetirementBrowser(
	t *testing.T,
	f *artifactE2E,
	browser *packageBrowser,
	grant repository.ArgoInstanceGrant,
) {
	t.Helper()
	active := fmt.Sprintf("/environments/%d", grant.EnvironmentID)
	browser.navigateBackTest(t, f.baseURL+active+"/edit")
	browser.evaluate(t, `document.body.addEventListener('htmx:afterRequest',
   event => window.environmentDeleteResponse = event.detail.xhr.responseText, {once: true}); true`)
	confirmArgoBrowserAction(t, browser, `button[hx-delete]`)
	browser.wait(
		t,
		`window.environmentDeleteResponse?.includes('unlink them first')`,
	)
	f.api(t, "GET", "/api/v1"+active, nil, 200)

	unused := createUnusedArgoEnvironment(t, f, grant)
	path := fmt.Sprintf("/environments/%d", unused.ID)
	browser.navigateBackTest(t, f.baseURL+path+"/edit")
	confirmArgoBrowserAction(t, browser, `button[hx-delete]`)
	browser.wait(t, `location.pathname === '/environments'`)
	f.api(t, "GET", "/api/v1"+path, nil, 404)

	// Unlinked environment with finished ArgoCD sync history returns 409.
	var histEnv db.Environment
	decodeLifecycleTest(t, f.api(t, "POST", "/api/v1/environments",
		map[string]string{"name": "argo-history-env"}, 201), &histEnv)
	histPath := fmt.Sprintf("/environments/%d", histEnv.ID)
	rel, err := f.h.repo.Queries.CreateRelease(
		t.Context(),
		db.CreateReleaseParams{
			ProjectID: grant.ProjectID,
			Version:   "argo-hist-v1",
			StepsJson: "[]",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	dep, err := f.h.repo.Queries.CreateDeployment(
		t.Context(),
		db.CreateDeploymentParams{
			ReleaseID:     rel.ID,
			EnvironmentID: histEnv.ID,
			Status:        "succeeded",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.DB.ExecContext(
		t.Context(),
		`INSERT INTO argocd_sync_requests(
			deployment_id, config_ciphertext, config_key, snapshot_json,
			operation_key, actor_id, state, created_at
		) VALUES(?, 'ct', 'k', '{}', 'browser-op-1', 1, 'finished', 1)`,
		dep.ID,
	); err != nil {
		t.Fatal(err)
	}
	f.api(t, "DELETE", "/api/v1"+histPath, nil, 409)
	browser.navigateBackTest(t, f.baseURL+histPath+"/edit")
	browser.evaluate(
		t,
		`document.body.addEventListener('htmx:afterRequest', event => {
   window.environmentHistoryDeleteStatus = event.detail.xhr.status;
   window.environmentHistoryDeleteBody = event.detail.xhr.responseText;
 }, {once: true}); true`,
	)
	confirmArgoBrowserAction(t, browser, `button[hx-delete]`)
	browser.wait(t, `window.environmentHistoryDeleteStatus === 409 &&
   window.environmentHistoryDeleteBody?.includes('environment cannot be deleted while ArgoCD sync history exists')`)
	f.api(t, "GET", "/api/v1"+histPath, nil, 200)
}

func checkArgoEndpointValidation(
	t *testing.T, browser *packageBrowser, path string,
) {
	t.Helper()
	submitArgoInstanceForm(t, browser, path, map[string]string{
		"name": "Endpoint validation", "url": "http://review.invalid",
		"token": "review-token",
	})
	browser.wait(t, `(() => {
 const endpoint = document.querySelector('[name=url]');
 return endpoint.validity.patternMismatch && document.activeElement === endpoint &&
   document.querySelector('[name=token]').value === 'review-token';
})()`)
	browser.evaluate(t, `(() => {
 const form = document.querySelector('form[action="/admin/argocd/instances"]');
 form.reset();
 form.elements.url.dispatchEvent(new Event('input', {bubbles: true}));
})()`)
}

func TestArgoProjectPackageTargetBrowserE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	configureArgoInstancePackage(t, f)
	target := projectArgoTestTarget(t, f, upstream)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	web := fmt.Sprintf("%s/projects/%d/argocd", f.baseURL, f.project.ID)
	browser.navigateBackTest(t, web+"/application?new_target=1")
	selectNewArgoBrowserTarget(
		t,
		f,
		browser,
		target.InstanceID,
		target.CredentialID,
	)
	checkArgoPackageTargetDraft(t, f, browser, target)
	clickArgoDeployBrowser(t, browser, "[data-argo-target-submit]")
	browser.wait(t, `location.pathname.endsWith('/argocd') &&
 document.querySelector('[data-argo-destination]')?.textContent === 'application-dev'`)
	browser.screenshot(t, "argocd-project-package-target-saved")
	path := f.base() + "/argocd/application"
	saved := readSavedArgoProjectTarget(
		t,
		f,
		path,
		"package",
		f.api(t, "GET", path, nil, 200),
	)
	if saved.Application.Name != "team-service" ||
		saved.Application.Namespace != "team-apps" {
		t.Fatal(
			"the package target did not save the corrected Application identity",
		)
	}
	edit := fmt.Sprintf(
		"%s/application?environment_id=%d",
		web,
		f.environment.ID,
	)
	browser.navigateBackTest(t, edit)
	browser.wait(
		t,
		directArgoTargetEditor(target.InstanceID, target.CredentialID,
			target.Application.Project, "team-service", "team-apps"),
	)
	clickArgoDeployBrowser(t, browser, "[data-argo-target-submit]")
	browser.wait(t, `location.pathname.endsWith('/argocd')`)
	assertArgoBrowserReusedGrant(t, f, target.InstanceID, saved.GrantID)
	var updated repository.ArgoPackageSettings
	decodeLifecycleTest(t, f.api(t, "GET", path, nil, 200), &updated)
	if updated.Connection.GrantID != saved.GrantID ||
		updated.Connection.Revision <= saved.Revision {
		t.Fatal("the package edit did not save with its current grant")
	}

	browser.setBackTestSession(t, f.baseURL, argoTargetMaintainerSession(t, f))
	browser.navigateBackTest(t, edit)
	browser.wait(t, fmt.Sprintf(`(() => {
 const picker = document.querySelector('[name=instance_target_id]');
 return picker?.value === %q && !document.querySelector('[data-argo-new-target], #argo-target-instance');
})()`, saved.GrantID))
	browser.screenshot(t, "argocd-project-package-approved-maintainer")
	browser.setBackTestSession(t, f.baseURL, f.session)
	retireArgoInstanceBrowser(t, f, browser, target.InstanceID, edit)
}

func directArgoTargetEditor(
	instance, credential, project, app, namespace string,
) string {
	return fmt.Sprintf(`(() => {
 const editor = document.querySelector('[data-argo-new-target]');
 const submit = document.querySelector('[data-argo-target-submit]');
 const data = submit && new FormData(submit.form);
 return editor?.getClientRects().length && submit && !submit.disabled &&
   !document.querySelector('[data-argo-target-approved], [data-argo-target-new], [name=instance_target_id]') &&
   data.get('target_mode') === 'new' && data.get('instance_id') === %q &&
   data.get('credential_id') === %q && data.get('destination_name') === 'in-cluster' &&
   data.get('app_project') === %q && data.get('app_name') === %q &&
   data.get('app_namespace') === %q && data.get('destination_namespace') === 'application-dev';
})()`, instance, credential, project, app, namespace)
}

func assertArgoBrowserReusedGrant(
	t *testing.T,
	f *artifactE2E,
	instanceID, grantID string,
) {
	t.Helper()
	var instance repository.ArgoInstanceDetail
	decodeLifecycleTest(t, f.api(t, "GET", argoInstancesAPI+"/"+instanceID,
		nil, 200), &instance)
	if len(instance.Grants) != 1 || instance.Grants[0].ID != grantID {
		t.Fatal("saving an unchanged target did not reuse exactly one grant")
	}
}

func checkArgoPackageTargetDraft(
	t *testing.T, f *artifactE2E, browser *packageBrowser,
	target repository.ArgoNewTargetInput,
) {
	t.Helper()
	browser.evaluate(
		t,
		`document.querySelector('[data-argo-new-target] summary').click()`,
	)
	browser.wait(
		t,
		`document.querySelector('[data-argo-new-target] details[open] [name=app_namespace]')?.value === 'argocd'`,
	)
	fillArgoBrowserTarget(t, browser, map[string]string{
		"app_project": target.Application.Project, "app_name": "Invalid app",
		"app_namespace": "team-apps", "manifest_path": "manifests",
		"destination_namespace": "application-dev",
	})
	browser.screenshot(t, "argocd-project-package-target-advanced")
	clickArgoDeployBrowser(t, browser, "[data-argo-target-submit]")
	browser.wait(
		t,
		fmt.Sprintf(`(() => {
 const field = document.querySelector('[name=app_name]');
 return field && field === document.activeElement && field.getAttribute('aria-invalid') === 'true' &&
   field.value === 'Invalid app' &&
   field.getAttribute('aria-describedby')?.split(' ').includes('argo-app_name-error') &&
   document.getElementById('argo-app_name-error')?.textContent.includes('lowercase Application name') &&
   document.querySelector('details[open] [name=app_namespace]')?.value === 'team-apps' &&
   document.querySelector('[name=environment_id]').value === %q &&
   document.querySelector('[name=app_project]').value === %q &&
   document.querySelector('[name=manifest_path]').value === 'manifests' &&
   document.querySelector('[name=destination_namespace]').value === 'application-dev' &&
   document.querySelector('#argo-target-instance').value === %q &&
   document.querySelector('#argo-target-credential')?.value === %q &&
   document.querySelector('#argo-target-cluster')?.value === 'in-cluster';
})()`, fmt.Sprint(f.environment.ID), target.Application.Project,
			target.InstanceID, target.CredentialID),
	)
	browser.screenshot(t, "argocd-project-package-target-draft")
	assertArgoBrowserNoGrants(t, f, target.InstanceID)
	fillArgoBrowserTarget(
		t,
		browser,
		map[string]string{"app_name": "team-service"},
	)
	browser.wait(t, `(() => {
 const field = document.querySelector('[name=app_name]');
 return !field.hasAttribute('aria-invalid') && !document.getElementById('argo-app_name-error') &&
   field.getAttribute('aria-describedby') === 'argo-app_name-hint';
})()`)
}

func browserRegisteredArgoInstance(
	t *testing.T, f *artifactE2E, browser *packageBrowser,
) repository.ArgoInstanceDetail {
	t.Helper()
	var instances []db.ArgocdInstance
	decodeLifecycleTest(
		t,
		f.api(t, "GET", argoInstancesAPI, nil, 200),
		&instances,
	)
	if len(instances) != 1 {
		t.Fatal("admin form did not register the instance")
	}
	var instance repository.ArgoInstanceDetail
	decodeLifecycleTest(t, f.api(t, "GET", argoInstancesAPI+"/"+instances[0].ID,
		nil, 200,
	), &instance)
	if len(instance.Credentials) != 1 || len(instance.Grants) != 0 {
		t.Fatal("registering an instance should save only its credential")
	}
	html := string(browser.evaluate(t, `document.documentElement.outerHTML`))
	if strings.Contains(html, argocdtest.Token) {
		t.Fatal("admin detail echoed a saved credential")
	}
	browser.wait(t, `!!document.querySelector('#argo-instance-settings') &&
 !document.querySelector('form[action$="/grants"], [name=destination_name]')`)
	return instance
}

func submitArgoInstanceForm(
	t *testing.T,
	browser *packageBrowser,
	suffix string,
	fields map[string]string,
) {
	t.Helper()
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	browser.evaluate(t, fmt.Sprintf(`(() => {
 const form = document.querySelector(%q);
 for (const [name, value] of Object.entries(%s)) form.elements[name].value = value;
 form.requestSubmit();
})()`, "form[action$="+fmt.Sprintf("%q", suffix)+"]", encoded))
}

func selectNewArgoBrowserTarget(
	t *testing.T,
	f *artifactE2E,
	browser *packageBrowser,
	instanceID, credentialID string,
) {
	t.Helper()
	// Alpine can initialize the form before HTMX binds the swap's change handlers.
	browser.wait(
		t,
		`(() => {
 const instance = document.querySelector('#argo-target-instance:not(:disabled)');
 return document.readyState === 'complete' && !!window.htmx &&
   !!document.querySelector('[name=environment_id]')?._x_model &&
   !!instance?.getClientRects().length &&
   !instance.closest('.htmx-added, .htmx-settling');
})()`,
	)
	selectArgoDeployBrowserField(
		t,
		browser,
		"select[name=environment_id]",
		f.environment.ID,
	)
	browser.evaluate(t, fmt.Sprintf(`(() => {
 const instance = document.querySelector('#argo-target-instance');
 instance.value = %q;
 instance.dispatchEvent(new Event('change', {bubbles: true}));
})()`, instanceID))
	browser.wait(t, fmt.Sprintf(`(() => {
 const submit = document.querySelector('[data-argo-target-submit]');
 const cluster = document.querySelector('#argo-target-cluster');
 return submit && !submit.disabled && cluster?.querySelector('option[value="in-cluster"]') &&
   document.getElementById(cluster.getAttribute('aria-describedby'))?.textContent.trim() &&
   document.querySelector('#argo-target-credential').value === %q &&
   !submit.form.querySelector('[name=url], [name=token], [name=ca], [name=destination_server]') &&
   submit.form.querySelectorAll('button[type=submit]').length === 1;
})()`, credentialID))
	fillArgoBrowserTarget(
		t,
		browser,
		map[string]string{"destination_name": argocdtest.ClusterName},
	)
	assertArgoBrowserNoGrants(t, f, instanceID)
}

func assertArgoBrowserNoGrants(
	t *testing.T,
	f *artifactE2E,
	instanceID string,
) {
	t.Helper()
	var detail repository.ArgoInstanceDetail
	decodeLifecycleTest(t, f.api(t, "GET", argoInstancesAPI+"/"+instanceID,
		nil, 200), &detail)
	if len(detail.Grants) != 0 {
		t.Fatal(
			"a project target draft persisted a grant before a successful save",
		)
	}
}

func fillArgoBrowserTarget(
	t *testing.T,
	browser *packageBrowser,
	fields map[string]string,
) {
	t.Helper()
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	browser.evaluate(t, fmt.Sprintf(`(() => {
 const form = document.querySelector('[data-argo-target-submit]').form;
 for (const [name, value] of Object.entries(%s)) {
  form.elements[name].value = value;
  form.elements[name].dispatchEvent(new Event('input', {bubbles: true}));
 }
})()`, encoded))
}
