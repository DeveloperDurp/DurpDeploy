//go:build e2e && packagebrowser

package api_test

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

func TestArgoPackagePermissionPrerequisitesBrowserE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	upstream.RemoveAppProject()
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "1.0.0")
	permission := argocd.Permission{
		Resource: "applications",
		Action:   "create",
		Object:   "applications/application",
	}
	upstream.DenyPermission(permission)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	path := fmt.Sprintf("/projects/%d/deploy", f.project.ID)
	browser.navigateBackTest(
		t,
		fmt.Sprintf(
			"%s%s?operation=argocd&release_id=%d",
			f.baseURL,
			path,
			release.ID,
		),
	)
	waitArgoDeployBrowserForm(t, browser, path, release.ID)
	selectArgoDeployBrowserField(
		t,
		browser,
		argoDeployEnvironment,
		f.environment.ID,
	)
	clickArgoDeployBrowser(t, browser, argoDeploySubmit)
	message := (&argocd.PermissionError{Permission: permission}).Error()
	browser.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('[role="alert"]')?.textContent.includes(%q)`,
			message,
		),
	)
	repositories, applications := upstream.ManagedWrites()
	if upstream.AppProjectWrites() != 0 || repositories != 0 ||
		applications != 0 ||
		upstream.Posts() != 0 {
		t.Fatal("denied review wrote to ArgoCD")
	}
	browser.screenshot(t, "argocd-package-permission-denied")
}

func TestArgoPackageReportsMissingNamespaceBrowserE2E(t *testing.T) {
	f, deployment := argoPackageMissingNamespace(t)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	browser.navigateBackTest(t,
		fmt.Sprintf("%s/deployments/%d", f.baseURL, deployment.ID))
	browser.wait(t, fmt.Sprintf(`(() => {
		const logs = document.querySelector('#deployment-messages');
		return !!document.querySelector('[data-deployment-status="failed"]') &&
			logs?.open && logs.innerText.includes(%q);
	})()`, argoMissingNamespaceMessage))
	browser.screenshot(t, "argocd-sync-missing-namespace")
}

func TestArgoPackageUnreadableExternalProjectBrowserE2E(t *testing.T) {
	f, upstream := setupUnreadableExternalArgoProject(t)
	release := verificationRelease(t, f, "1.0.0")
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	path := fmt.Sprintf("/projects/%d/deploy", f.project.ID)
	browser.navigateBackTest(t, fmt.Sprintf(
		"%s%s?operation=argocd&release_id=%d", f.baseURL, path, release.ID,
	))
	waitArgoDeployBrowserForm(t, browser, path, release.ID)
	selectArgoDeployBrowserField(
		t,
		browser,
		argoDeployEnvironment,
		f.environment.ID,
	)
	clickArgoDeployBrowser(t, browser, argoDeploySubmit)
	waitArgoDeployBrowserReview(
		t,
		browser,
		path,
		release.ID,
		f.environment.ID,
		fmt.Sprintf(
			`document.querySelector('[data-argocd-package-review]')?.innerText.includes(%q)`,
			argoExternalProjectWarning,
		),
	)
	if repositories, applications := upstream.ManagedWrites(); repositories != 0 ||
		applications != 0 ||
		upstream.Posts() != 0 ||
		upstream.AppProjectWrites() != 0 {
		t.Fatal("review wrote resources to ArgoCD")
	}
	browser.screenshot(t, "argocd-unreadable-external-project-review")
}

func TestArgoPackageReviewsDeletedApplicationBrowserE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "1.0.0")
	plan := prepareArgoPackage(t, f, release.ID)
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	settleArgoPackage(t, f, deployment, "succeeded")
	upstream.SetApplication(nil)

	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	path := fmt.Sprintf("/projects/%d/deploy", f.project.ID)
	browser.navigateBackTest(
		t,
		fmt.Sprintf("%s%s?operation=argocd&release_id=%d",
			f.baseURL, path, release.ID),
	)
	waitArgoDeployBrowserForm(t, browser, path, release.ID)
	selectArgoDeployBrowserField(
		t,
		browser,
		argoDeployEnvironment,
		f.environment.ID,
	)
	clickArgoDeployBrowser(t, browser, argoDeploySubmit)
	waitArgoDeployBrowserReview(
		t,
		browser,
		path,
		release.ID,
		f.environment.ID,
		`document.querySelector('[data-argocd-package-review]')?.textContent.includes('Create the ArgoCD Application')`,
	)
	if _, writes := upstream.ManagedWrites(); writes != 1 {
		t.Fatal("review recreated the Application before deployment")
	}
	browser.screenshot(t, "argocd-recreate-deleted-application-review")
}

func TestArgoPackageSharedAppProjectBrowserE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	settings := setupArgoPackage(t, f, upstream)
	upstream.SetAppProject(
		sharedArgoPackageProject(upstream, settings.SourceURL, false),
	)
	release := verificationRelease(t, f, "1.0.0")
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	path := fmt.Sprintf("/projects/%d/deploy", f.project.ID)
	deployURL := fmt.Sprintf(
		"%s%s?operation=argocd&release_id=%d",
		f.baseURL,
		path,
		release.ID,
	)
	browser.navigateBackTest(t, deployURL)
	waitArgoDeployBrowserForm(t, browser, path, release.ID)
	selectArgoDeployBrowserField(
		t,
		browser,
		argoDeployEnvironment,
		f.environment.ID,
	)
	clickArgoDeployBrowser(t, browser, argoDeploySubmit)
	browser.wait(
		t,
		fmt.Sprintf(
			`document.body.innerText.includes(%q)`,
			argoSharedProjectDestinationMessage,
		),
	)
	browser.screenshot(t, "argocd-shared-project-destination-required")

	upstream.SetAppProject(
		sharedArgoPackageProject(upstream, settings.SourceURL, true),
	)
	browser.navigateBackTest(t, deployURL)
	waitArgoDeployBrowserForm(t, browser, path, release.ID)
	selectArgoDeployBrowserField(
		t,
		browser,
		argoDeployEnvironment,
		f.environment.ID,
	)
	clickArgoDeployBrowser(t, browser, argoDeploySubmit)
	waitArgoDeployBrowserReview(
		t,
		browser,
		path,
		release.ID,
		f.environment.ID,
		`document.querySelector('[data-argocd-package-review]')?.innerText.includes('(create if missing)')`,
	)
	browser.screenshot(t, "argocd-shared-project-deployment-review")
}

func TestArgoCancelActiveCreateBrowserE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "1.0.0")
	plan := prepareArgoPackage(t, f, release.ID)
	started, interrupted := upstream.HoldNextApplicationCreate(t)
	go f.h.runner.ServeQueue(t.Context())
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	select {
	case <-started:
	case <-time.After(12 * time.Second):
		t.Fatal("fixture did not start the Application create")
	}

	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	// Hold the initial operation response until cancellation supersedes it.
	operation := fmt.Sprintf("%s/projects/%d/argocd/syncs/%d",
		f.baseURL, f.project.ID, deployment.ID)
	browser.call(t, "Fetch.enable", map[string]any{
		"patterns": []map[string]string{{
			"urlPattern": operation, "requestStage": "Response",
		}},
	}, &struct{}{})
	browser.navigateBackTest(
		t,
		fmt.Sprintf("%s/deployments/%d", f.baseURL, deployment.ID),
	)
	if err := browser.wire.waitEvent("Fetch.requestPaused", browser.session); err != nil {
		t.Fatalf("initial operation response: %v", err)
	}
	browser.wait(
		t,
		`document.querySelector('#deployment-cancel')?.getClientRects().length > 0`,
	)
	browser.screenshot(t, "argocd-cancel-active-create")
	browser.evaluate(
		t,
		`document.querySelector('#deployment-cancel').click(); true`,
	)
	browser.confirmAction(t, "Cancel deployment #")
	waitForArgoCancelRequest(t, f, deployment.ID)
	select {
	case <-interrupted:
	case <-time.After(3 * time.Second):
		t.Fatal("Cancel did not interrupt the active Application create")
	}
	settleArgoPackage(t, f, deployment, "cancelled")
	if err := browser.wire.waitEvent("Fetch.requestPaused", browser.session); err != nil {
		t.Fatalf("cancellation did not refresh the operation: %v", err)
	}
	browser.call(t, "Fetch.disable", struct{}{}, &struct{}{})
	browser.wait(
		t,
		`!!document.querySelector('[data-deployment-status="cancelled"]') &&
		!document.querySelector('#deployment-cancel') &&
		document.querySelector('[data-argo-operation-phase]')?.textContent.trim() === 'Cancelled' &&
		document.querySelector('#deployment-messages')?.innerText.includes('Deployment cancelled before synchronization.') &&
		!document.querySelector('#deployment-messages')?.innerText.includes('Application configuration is unconfirmed')`,
	)
	browser.screenshot(t, "argocd-create-cancelled")
	if upstream.Posts() != 0 {
		t.Fatal("cancelled Application setup reached synchronization")
	}
}

func waitForArgoCancelRequest(t *testing.T, f *artifactE2E, id int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		request, err := f.h.repo.Queries.GetArgoSyncRequest(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if request.CancelRequested != 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the browser did not request cancellation")
}

func TestArgoHelmValueMappingsBrowserE2E(t *testing.T) {
	requireArgoHelm(t)
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	setupArgoPackage(t, f, upstream)
	f.changePackage(argoMappedHelmZIP(t))
	addArgoHelmVariable(t, f, "SUFFIX", "preview", 0, false)
	addArgoHelmVariable(t, f, ".enabled", "true", 0, false)
	addArgoHelmVariable(t, f, ".releaseDate", "2026-11-28", 0, false)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	project := fmt.Sprintf("/projects/%d", f.project.ID)
	variablesURL := f.baseURL + project + "/variables"
	browser.navigateBackTest(t, variablesURL)
	clickArgoDeployBrowser(t, browser, `[data-variable-create] > summary`)
	browser.wait(
		t,
		`document.querySelector('[data-variable-create] input[name=name]')?.getClientRects().length > 0`,
	)
	browser.evaluate(
		t,
		`(() => {
		const form = document.querySelector('[data-variable-create] form');
		const name = form.elements.namedItem('name');
		name.value = 'image.tag';
		name.dispatchEvent(new Event('input', {bubbles: true}));
		form.elements.namedItem('value').value = 'browser-tag';
		return true;
	})()`,
	)
	browser.screenshot(t, "project-variable-helm-path")
	clickArgoDeployBrowser(
		t,
		browser,
		`[data-variable-create] button[type="submit"]`,
	)
	browser.wait(
		t,
		`[...document.querySelectorAll('[data-variable-menu] summary[aria-label="Actions for image.tag"]')].some(menu => menu.getClientRects().length)`,
	)
	release := verificationRelease(t, f, "2.1.0")

	path := project + "/deploy"
	browser.navigateBackTest(
		t,
		fmt.Sprintf("%s%s?operation=argocd&release_id=%d",
			f.baseURL, path, release.ID),
	)
	waitArgoDeployBrowserForm(t, browser, path, release.ID)
	selectArgoDeployBrowserField(
		t,
		browser,
		argoDeployEnvironment,
		f.environment.ID,
	)
	clickArgoDeployBrowser(t, browser, argoDeploySubmit)
	waitArgoDeployBrowserReview(
		t,
		browser,
		path,
		release.ID,
		f.environment.ID,
		`document.querySelector('[data-argocd-package-review]')?.innerText.includes('browser-tag-preview')`,
	)
	browser.screenshot(t, "argocd-helm-value-mapping-review")

	browser.navigateBackTest(t, variablesURL)
	browser.evaluate(t, `(() => {
		const summary = [...document.querySelectorAll('[data-variable-menu] summary[aria-label="Actions for image.tag"]')].find(menu => menu.getClientRects().length);
		summary.click();
		summary.parentElement.querySelector('[data-variable-action=edit]').click();
		return true;
	})()`)
	browser.wait(
		t,
		`[...document.querySelectorAll('form[hx-put] input[name=name]')].some(input => input.getClientRects().length && input.value === 'image.tag')`,
	)
	browser.screenshot(t, "project-variable-helm-path-edit")
	browser.evaluate(t, `(() => {
		const input = [...document.querySelectorAll('form[hx-put] input[name=name]')].find(input => input.getClientRects().length && input.value === 'image.tag');
		input.value = 'image.repository';
		input.dispatchEvent(new Event('input', {bubbles: true}));
		input.form.querySelector('button[type="submit"]').click();
		return true;
	})()`)
	browser.wait(
		t,
		`[...document.querySelectorAll('[data-variable-menu] summary[aria-label="Actions for image.repository"]')].some(menu => menu.getClientRects().length)`,
	)

	addArgoHelmVariable(
		t,
		f,
		"image.tag",
		"scoped-tag",
		f.environment.ID,
		false,
	)
	browser.navigateBackTest(t, variablesURL)
	assertScopedHelmVariableEditor(t, browser)
}

func assertScopedHelmVariableEditor(t *testing.T, browser *packageBrowser) {
	t.Helper()
	openVariableGroup(t, browser, "image.tag")
	clickArgoDeployBrowser(
		t,
		browser,
		`[data-variable-group-form] button[type="button"]`,
	)
	browser.wait(
		t,
		`!document.querySelector('[data-variable-group-form]') && document.activeElement.matches('[data-variable-group-actions] summary')`,
	)
	browser.evaluate(t, `(() => {
		const group = [...document.querySelectorAll('[data-variable-group="image.tag"]')].find(group => group.getClientRects().length);
		group.querySelector('[data-variable-group-actions] summary').click();
		group.querySelector('[data-variable-group-manage]').click();
		const row = group.querySelector('tr[id^="variable-row-"], [data-mobile-variable]');
		row.querySelector('[data-variable-menu] > summary').click();
		row.querySelector('[data-variable-action=edit]').click();
		return true;
	})()`)
	browser.wait(
		t,
		`[...document.querySelectorAll('[data-variable-group="image.tag"] input[name=name]')].some(input => input.getClientRects().length && input.value === 'image.tag')`,
	)
}

func TestArgoHelmPackageBrowserE2E(t *testing.T) {
	requireArgoHelm(t)
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	upstream.Config.Application = "helm-" + strings.Repeat("a", 49)
	setupArgoPackage(t, f, upstream)
	f.changePackage(argoHelmZIP(t))
	addArgoHelmVariable(t, f, "WORKLOAD_NAME", "helm-preview-dev",
		f.environment.ID, false)
	addArgoHelmVariable(t, f, "REPLICAS", "3", 0, false)
	release := verificationRelease(t, f, "2.0.0")

	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	path := fmt.Sprintf("/projects/%d/deploy", f.project.ID)
	browser.navigateBackTest(
		t,
		fmt.Sprintf("%s%s?operation=argocd&release_id=%d",
			f.baseURL, path, release.ID),
	)
	waitArgoDeployBrowserForm(t, browser, path, release.ID)
	selectArgoDeployBrowserField(t, browser, argoDeployEnvironment,
		f.environment.ID)
	clickArgoDeployBrowser(t, browser, argoDeploySubmit)
	waitArgoDeployBrowserReview(
		t,
		browser,
		path,
		release.ID,
		f.environment.ID,
		`document.querySelector('[data-argocd-package-review]')?.innerText.includes('helm-preview-dev')`,
	)
	browser.screenshot(t, "argocd-helm-values-review")
	if a, b := upstream.ManagedWrites(); a != 0 || b != 0 ||
		upstream.Posts() != 0 {
		t.Fatal("reviewing a Helm deployment wrote to ArgoCD")
	}
}

func TestArgoPackageOnboardingBrowserE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	upstream.RemoveAppProject()
	upstream.RemoveWorkloadNamespace()
	instance, credential := registerTestArgoInstance(
		t,
		f,
		upstream.Config,
		"Package ArgoCD",
	)
	packageFile := "file:" + argoWorkloadZIP(
		t,
		"browser-private-value",
		"config/values.yaml",
	)
	f.changePackage(packageFile)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	browser.call(t, "Page.navigate", map[string]string{
		"url": fmt.Sprintf("%s/projects/%d/edit", f.baseURL, f.project.ID),
	}, &struct{}{})
	browser.wait(t, `!!document.querySelector('[data-project-form]')`)
	if string(browser.evaluate(
		t,
		`(() => {
 const links = [...document.querySelectorAll('[data-project-form] a[href$="/argocd"]')];
 return links.length === 1 && !!links[0].closest('[data-project-more]');
})()`,
	)) != "true" {
		t.Fatal("Edit Project duplicates ArgoCD navigation outside More")
	}
	browser.screenshot(t, "argocd-project-edit-menu-only")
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
		`document.querySelector('a[href$="/argocd/application"]')?.textContent.trim() === 'Set up new Application'`,
	)
	browser.screenshot(t, "argocd-new-application-setup")
	browser.evaluate(
		t,
		`document.querySelector('a[href$="/argocd/application"]').click()`,
	)
	setupArgoPackageRepositoryBrowser(t, f, browser)
	if string(browser.evaluate(t, `(() => {
		const form = document.querySelector('[data-argocd-package-form]');
		return !!form.querySelector('[data-argo-setup-file], [name=token], [name=url]');
	})()`)) != "false" {
		t.Fatal(
			"new package configuration exposed raw ArgoCD credential inputs",
		)
	}
	selectNewArgoBrowserTarget(t, f, browser, instance, credential)
	fillArgoBrowserTarget(t, browser, map[string]string{
		"app_project": upstream.Config.Project, "app_name": upstream.Config.Application,
		"destination_namespace": "application-dev",
	})
	browser.screenshot(t, "argocd-package-configuration")
	browser.evaluate(
		t,
		`document.querySelector('[data-argocd-package-form]').requestSubmit()`,
	)
	browser.wait(
		t,
		`location.pathname.endsWith('/argocd') && !!document.querySelector('[data-argo-destination]') && document.querySelector('[data-argo-sync]')?.innerText.trim()==='Not deployed'`,
	)
	browser.screenshot(t, "argocd-package-ready-to-deploy")
	checkArgoNewApplicationMenu(
		t,
		browser,
		"argocd-new-application-target-menu",
	)
	clickArgoDeployBrowser(t, browser,
		`[data-project-subnav-tabs] a`)
	browser.wait(t, fmt.Sprintf(`!!document.querySelector(%q)`,
		argoProjectDeployLink))
	clickArgoDeployBrowser(t, browser, argoProjectDeployLink)
	browser.wait(
		t,
		`location.pathname.endsWith('/deploy') && !!document.querySelector('a[href$="/releases"]')`,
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
		`document.querySelector('dialog[open] #release-create-form button[type="submit"]')?.textContent.trim() === 'Create package release'`,
	)
	browser.evaluate(
		t,
		`document.querySelector('#release-version').value='branch/version';document.querySelector('#release-create-form').requestSubmit()`,
	)
	browser.wait(
		t,
		`document.querySelector('dialog[open] #release-create-error')?.textContent.trim() && document.querySelector('#release-version')?.value === 'branch/version'`,
	)
	browser.evaluate(
		t,
		`document.querySelector('#release-version').value='1.0.0';document.querySelector('#release-create-form').requestSubmit()`,
	)
	openArgoNewReleaseDeploy(t, browser, "1.0.0")
	selectArgoDeployBrowserField(
		t,
		browser,
		argoDeployEnvironment,
		f.environment.ID,
	)
	clickArgoDeployBrowser(t, browser, argoDeploySubmit)
	repairArgoYAMLFolderBrowser(t, f, browser)
	reprepareArgoAfterReleaseRefreshBrowser(t, f, browser, upstream)
	browser.wait(
		t,
		`[...document.querySelectorAll('[data-argocd-package-review] dt')].some(
		dt => dt.textContent === 'AppProject to create' && dt.nextElementSibling?.textContent === 'applications')`,
	)
	browser.wait(
		t,
		`document.querySelector('[data-argocd-package-review]')?.innerText.includes('(create if missing)')`,
	)
	if strings.Contains(
		string(browser.evaluate(t, `document.body.innerText`)),
		"browser-private-value",
	) {
		t.Fatal("browser exposed workload secret")
	}
	if a, b := upstream.ManagedWrites(); a != 0 || b != 0 ||
		upstream.Posts() != 0 || upstream.AppProjectWrites() != 0 ||
		upstream.WorkloadNamespaceExists() {
		t.Fatal("browser preparation deployed before approval")
	}
	browser.wait(
		t,
		`document.querySelector('[data-argocd-package-review]')?.innerText.includes('All namespaced and cluster-scoped resources (*/*)') &&
		document.querySelector('[data-argocd-package-review]')?.innerText.includes('A global administrator must approve this grant.')`,
	)
	browser.screenshot(t, "argocd-package-review-desktop")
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
	browser.wait(t, `document.documentElement.scrollWidth <= innerWidth`)
	browser.screenshot(t, "argocd-package-review-phone")
	reviewForm := captureArgoReviewForm(t, browser)
	browser.evaluate(
		t,
		`document.querySelector('form[action$="/argocd/sync"]').requestSubmit()`,
	)
	browser.wait(t, `location.pathname.startsWith('/deployments/')`)
	var id int64
	if err := json.Unmarshal(browser.evaluate(t, `Number(location.pathname.split('/').pop())`), &id); err != nil {
		t.Fatal(err)
	}
	deployment, err := f.h.repo.Queries.GetDeployment(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	f.web(
		t,
		"POST",
		fmt.Sprintf("/projects/%d/argocd/sync", f.project.ID),
		reviewForm,
		303,
	)
	rows, err := f.h.repo.Queries.ListArgoSyncDeployments(
		t.Context(),
		db.ListArgoSyncDeploymentsParams{ProjectID: f.project.ID},
	)
	if err != nil || len(rows) != 1 || rows[0].ID != id {
		t.Fatalf("reopened review created a different deployment: %v", err)
	}
	checkAwaitingFirstArgoApplicationBrowser(t, f, browser)
	observeArgoDeploymentCompletion(t, f, browser, id)
	browser.wait(
		t,
		`document.querySelector('#argocd-operation')?.innerText.includes('Create AppProject applications')`,
	)
	browser.wait(
		t,
		`document.querySelector('#argocd-operation')?.innerText.includes('All namespaced and cluster-scoped resources (*/*)') &&
		document.querySelector('#argocd-operation')?.innerText.includes('A global administrator must approve this grant.')`,
	)
	browser.screenshot(t, "argocd-app-project-approval")
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/approve", id),
		nil,
		200,
	)
	settleArgoPackage(t, f, deployment, "succeeded")
	browser.wait(
		t,
		`window.argoCompletionRequests?.has('status-badge') && window.argoCompletionRequests?.has('argocd-operation') && document.querySelector('#status-badge')?.dataset.deploymentStatus === 'succeeded' && document.querySelector('[data-argo-operation-phase]')?.textContent === 'Workloads applied' && document.querySelector('#argocd-sync-details')?.open && !document.querySelector('#deployment-cancel')`,
	)
	browser.screenshot(t, "argocd-package-completion-phone")
	if a, b := upstream.ManagedWrites(); a != 1 || b != 1 ||
		upstream.Posts() != 1 || upstream.AppProjectWrites() != 1 ||
		!upstream.WorkloadNamespaceExists() {
		t.Fatal("browser workflow repeated an external write")
	}
	f.changePackage("file:" + argoWorkloadZIP(t, "second-browser-value"))
	browser.call(
		t,
		"Page.navigate",
		map[string]string{
			"url": fmt.Sprintf(
				"%s/projects/%d/argocd/sync?environment_id=%d",
				f.baseURL,
				f.project.ID,
				f.environment.ID,
			),
		},
		&struct{}{},
	)
	browser.wait(t, `!!document.querySelector('[data-argocd-package-release]')`)
	browser.evaluate(
		t,
		`document.querySelector('summary[role=button]').click();document.querySelector('[data-argocd-package-release] [name=version]').value='1.0.0';document.querySelector('[data-argocd-package-release]').requestSubmit()`,
	)
	browser.wait(
		t,
		`document.querySelector('[data-package-version-error]')?.innerText.includes('already exists') && document.querySelector('[data-argocd-package-release] [name=version]')?.value==='1.0.0'`,
	)
	if !strings.Contains(
		string(browser.evaluate(t, `document.querySelector('h1').innerText`)),
		"Deploy Application",
	) {
		t.Fatal("duplicate version left the Application deployment flow")
	}
	browser.evaluate(
		t,
		`document.querySelector('[data-argocd-package-release] [name=version]').value='2.0.0';document.querySelector('[data-argocd-package-release]').requestSubmit()`,
	)
	browser.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('[data-argocd-package-review]')?.innerText.includes('2.0.0') && document.querySelector('[data-argocd-package-review] [name=environment_id]')?.value === %q`,
			fmt.Sprint(f.environment.ID),
		),
	)
	browser.wait(t, `
		document.querySelector('form[action$="/argocd/sync"] button')?.innerText.trim() === 'Deploy'
	`)
	upstream.SetMode("running")
	browser.evaluate(
		t,
		`document.querySelector('form[action$="/argocd/sync"]').requestSubmit()`,
	)
	browser.wait(t, `location.pathname.startsWith('/deployments/')`)
	if err := json.Unmarshal(browser.evaluate(t, `Number(location.pathname.split('/').pop())`), &id); err != nil {
		t.Fatal(err)
	}
	deployment, err = f.h.repo.Queries.GetDeployment(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if deployment.Status == "pending_approval" {
		t.Fatal(
			"an existing AppProject must use the environment's approval rules",
		)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		pollArgoNow(t, f, deployment, f.h.runner)
		request, err := f.h.repo.Queries.GetArgoSyncRequest(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if request.State == "observing" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	browser.call(
		t,
		"Page.navigate",
		map[string]string{
			"url": fmt.Sprintf(
				"%s/projects/%d/argocd",
				f.baseURL,
				f.project.ID,
			),
		},
		&struct{}{},
	)
	browser.wait(
		t,
		`document.querySelector('[data-argocd-status]')?.getAttribute('hx-trigger')==='every 5s' && !!document.querySelector('[data-argo-active-deployment][data-argo-deployment-state=running]') && document.querySelector('[data-argo-deployment-summary]')?.innerText.includes('Release 2.0.0')`,
	)
	upstream.Edit(func(app map[string]any) {
		status := app["status"].(map[string]any)
		status["sync"].(map[string]any)["status"] = "Synced"
		status["health"].(map[string]any)["status"] = "Healthy"
	})
	browser.evaluate(t, `document.querySelector('[data-argo-refresh]').click()`)
	browser.wait(
		t,
		`document.querySelector('[data-argo-health]')?.innerText.trim()==='Healthy' && document.querySelector('[data-argo-active-deployment]')?.innerText.trim()==='Confirming sync with ArgoCD'`,
	)
	browser.screenshot(t, "argocd-package-active-deployment-summary")
	upstream.Complete("Succeeded")
	settleArgoPackage(t, f, deployment, "succeeded")
	browser.wait(
		t,
		`document.querySelector('[data-argocd-status]')?.getAttribute('hx-trigger')==='none' && document.querySelector('[data-argo-health]')?.innerText.trim()==='Healthy' && document.querySelector('[data-argo-deployment-state]')?.innerText.trim()==='Succeeded'`,
	)
	browser.screenshot(t, "argocd-package-live-completion")
	if a, b := upstream.ManagedWrites(); a != 1 || b != 2 ||
		upstream.Posts() != 2 {
		t.Fatal(
			"second package was not configured and synchronized exactly once",
		)
	}
}

func observeArgoDeploymentCompletion(
	t *testing.T, f *artifactE2E, browser *packageBrowser, id int64,
) {
	t.Helper()
	browser.call(t, "Page.navigate", map[string]string{
		"url": fmt.Sprintf("%s/deployments/%d", f.baseURL, id),
	}, &struct{}{})
	browser.wait(
		t,
		`!!document.querySelector('#argocd-sync-details') && document.querySelector('#status-badge')?.dataset.deploymentStatus==='pending_approval' && window.Alpine?.$data(document.querySelector('[x-data^="deploymentStepLogs"]'))?.source?.readyState===EventSource.OPEN`,
	)
	browser.evaluate(t, `
window.argoCompletionRequests = new Set();
document.querySelector('#argocd-sync-details').open = true;
document.body.addEventListener('htmx:confirm', event => {
  const id = event.detail.elt.id;
  // Stop polls before HTMX can abort an in-flight completion refresh.
  if ((id === 'status-badge' || id === 'argocd-operation') &&
      !event.detail.triggeringEvent) {
    event.preventDefault();
  }
});
document.body.addEventListener('htmx:beforeRequest', event => {
  if (event.detail.requestConfig.triggeringEvent?.type === 'argocd-deployment-complete') {
    window.argoCompletionRequests.add(event.detail.elt.id);
  }
});`)
}

func checkAwaitingFirstArgoApplicationBrowser(
	t *testing.T, f *artifactE2E, browser *packageBrowser,
) {
	t.Helper()
	browser.call(t, "Page.navigate", map[string]string{
		"url": fmt.Sprintf("%s/projects/%d/argocd", f.baseURL, f.project.ID),
	}, &struct{}{})
	browser.wait(
		t,
		`document.querySelector('[data-argo-deployment-state=pending_approval]')?.innerText.trim()==='Waiting for approval' && document.querySelector('[data-argo-sync]')?.innerText.trim()==='Not created' && !document.body.innerText.includes('Unavailable') && !document.body.innerText.includes('Application settings are saved')`,
	)
	browser.evaluate(t, `document.querySelector('[data-argo-refresh]').click()`)
	browser.wait(
		t,
		`document.querySelector('[data-argo-refresh-result]')?.innerText.trim()==='Status refreshed' && document.querySelector('[data-argo-sync]')?.innerText.trim()==='Not created'`,
	)
	browser.screenshot(t, "argocd-package-awaiting-first-application")
}

func setupArgoPackageRepositoryBrowser(
	t *testing.T, f *artifactE2E, browser *packageBrowser,
) {
	t.Helper()
	browser.wait(
		t,
		`!!document.querySelector('[data-argocd-package-form]') && !!document.querySelector('a[href$="/package-repository/edit?from=argocd"]') && !!document.querySelector('a[href$="/edit?section=git#git-steps"]')`,
	)
	browser.evaluate(
		t,
		`document.querySelector('a[href$="/package-repository/edit?from=argocd"]').click()`,
	)
	browser.wait(
		t,
		`location.pathname.endsWith('/package-repository/edit') && location.search === '?from=argocd' && !!document.querySelector('[name=url_template]') && !document.querySelector('[x-cloak]')`,
	)
	browser.evaluate(t, fmt.Sprintf(`(() => {
const auth = document.querySelector('[name=auth_type]');
auth.value = 'bearer';
auth.dispatchEvent(new Event('change', {bubbles: true}));
document.querySelector('[name=url_template]').value = %q;
document.querySelector('[name=credential]').value = 'artifact-secret';
})()`, f.upstream+"/{version}.zip"))
	browser.wait(t, `!document.querySelector('[name=credential]').disabled`)
	browser.evaluate(
		t,
		`document.querySelector('form[action$="/package-repository?from=argocd"] button[name=next][value=argocd]').click()`,
	)
	browser.wait(t, `!!document.querySelector('[data-argocd-package-form]')`)
	if string(
		browser.evaluate(
			t,
			`!!document.querySelector('a[href$="/package-repository/edit?from=argocd"]')`,
		),
	) != "false" {
		t.Fatal("saved repository was not recognized in ArgoCD setup")
	}
	browser.screenshot(t, "argocd-package-repository-continue")
}

func reprepareArgoAfterReleaseRefreshBrowser(
	t *testing.T,
	f *artifactE2E,
	browser *packageBrowser,
	upstream *argocdtest.Fixture,
) {
	t.Helper()
	var reviewedRelease string
	if err := json.Unmarshal(browser.evaluate(t,
		`document.querySelector('[data-argocd-package-review] [name=release_id]').value`,
	), &reviewedRelease); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		f.api(
			t,
			"POST",
			fmt.Sprintf("%s/releases/%s/refresh", f.base(), reviewedRelease),
			nil,
			200,
		)
	}
	browser.evaluate(
		t,
		`document.querySelector('form[action$="/argocd/sync"]').requestSubmit()`,
	)
	browser.wait(
		t,
		fmt.Sprintf(
			`document.body.innerText.includes('changed') && !location.pathname.startsWith('/deployments/') &&
			document.querySelector('[data-project-subnav-tabs] a[href="/projects/%d/argocd"]')?.getAttribute('aria-current') === 'page' &&
			!document.querySelector('[data-project-more] a[href="/projects/%d/argocd"]') &&
			!!document.querySelector('[data-project-subnav] a[href="/projects/%d/rollouts?release_id=%s"]')`,
			f.project.ID,
			f.project.ID,
			f.project.ID,
			reviewedRelease,
		),
	)
	if a, b := upstream.ManagedWrites(); a != 0 || b != 0 ||
		upstream.Posts() != 0 {
		t.Fatal("stale browser review caused an external write")
	}
	browser.screenshot(t, "argocd-package-refreshed-review-rejected")
	browser.call(t, "Page.navigate", map[string]string{
		"url": fmt.Sprintf(
			"%s/projects/%d/deploy?operation=argocd&release_id=%s",
			f.baseURL,
			f.project.ID,
			reviewedRelease,
		),
	}, &struct{}{})
	browser.wait(t, `!!document.querySelector('#deploy-environment')`)
	selectArgoDeployBrowserField(
		t,
		browser,
		argoDeployEnvironment,
		f.environment.ID,
	)
	clickArgoDeployBrowser(t, browser, argoDeploySubmit)
	browser.wait(t, `!!document.querySelector('[data-argocd-package-review]')`)
}

func repairArgoYAMLFolderBrowser(
	t *testing.T, f *artifactE2E, browser *packageBrowser,
) {
	t.Helper()
	browser.wait(
		t,
		`document.querySelector('[data-argocd-folder-options]')?.textContent.includes('invalid workload YAML') && !document.querySelector('form[action$="/application-plan"]')`,
	)
	var id int64
	if err := json.Unmarshal(browser.evaluate(t,
		`Number(new URL(document.querySelector('[data-argocd-folder-options]').action).searchParams.get('release_id'))`,
	), &id); err != nil || id == 0 {
		t.Fatalf("read selected release: id=%d err=%v", id, err)
	}
	failure := f.api(t, "POST", f.base()+"/argocd/application-plan",
		map[string]int64{"release_id": id}, 422)
	var errorResponse struct {
		Error   string   `json:"error"`
		Folders []string `json:"yaml_folder_options"`
	}
	if err := json.Unmarshal(failure, &errorResponse); err != nil ||
		!strings.Contains(errorResponse.Error, "invalid workload YAML") ||
		!slices.Equal(errorResponse.Folders, []string{"manifests"}) {
		t.Fatalf("API did not offer the package folder: %s (%v)", failure, err)
	}
	browser.screenshot(t, "argocd-package-wrong-folder")
	clickArgoDeployBrowser(
		t,
		browser,
		`[data-argocd-folder-options] a[href$="#argo-yaml-folder"]`,
	)
	browser.wait(
		t,
		`document.querySelector('[data-argocd-package-form] [name=return_to_deploy]')?.value === '1'`,
	)
	browser.evaluate(
		t,
		`document.querySelector('#argo-yaml-folder').value='manifests'; document.querySelector('[data-argocd-package-form]').requestSubmit()`,
	)
	browser.wait(
		t,
		fmt.Sprintf(
			`location.pathname.endsWith('/deploy') && new URL(location).searchParams.has('plan_id') && document.querySelector('[data-argocd-package-review] [name=release_id]')?.value === %q`,
			strconv.FormatInt(id, 10),
		),
	)
	browser.evaluate(t, `window.argoReviewBeforeReload = true`)
	browser.call(t, "Page.reload", nil, &struct{}{})
	browser.wait(
		t,
		`!window.argoReviewBeforeReload && location.pathname.endsWith('/deploy') && document.querySelector('[name=request_key]')?.value === new URL(location).searchParams.get('plan_id')`,
	)
	browser.screenshot(t, "argocd-package-folder-repaired")
}

func captureArgoReviewForm(t *testing.T, browser *packageBrowser) url.Values {
	t.Helper()
	var input map[string]string
	if err := json.Unmarshal(browser.evaluate(t, `Object.fromEntries(new FormData(document.querySelector('[data-argocd-package-review] form')))`), &input); err != nil {
		t.Fatal(err)
	}
	form := url.Values{}
	for name, value := range input {
		form.Set(name, value)
	}
	return form
}

func TestArgoPackageLegacySetupImportBrowserE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	setupArgoPackage(t, f, upstream)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	browser.navigateBackTest(
		t,
		fmt.Sprintf(
			"%s/projects/%d/argocd/application",
			f.baseURL,
			f.project.ID,
		),
	)
	browser.wait(t, `!!document.querySelector('[data-argo-setup-file]')`)
	importArgoSetupBrowser(t, browser, upstream.Config)
}

func importArgoSetupBrowser(
	t *testing.T, browser *packageBrowser, config argocd.Config,
) {
	t.Helper()
	config.Token = "ignored-import-token"
	setup := repository.ArgoPackageInput{
		Config: config,
		Destination: argocd.Destination{
			Server: "https://kubernetes.default.svc", Namespace: "application-dev",
		},
	}
	contents, err := json.Marshal(setup)
	if err != nil {
		t.Fatal(err)
	}
	browser.evaluate(
		t,
		`document.querySelector('[data-argo-setup-file]').closest('details').open = true;
		document.querySelector('[name=token]').value = 'previous-user-token'`,
	)
	chooseArgoSetupFile(t, browser, `{"url":"https://example.invalid"}`)
	browser.wait(
		t,
		`document.querySelector('[data-argo-setup-status]')?.textContent.includes('Could not read') && document.querySelector('[name=token]').value === 'previous-user-token'`,
	)
	browser.evaluate(
		t,
		`window.readSetupFile = File.prototype.text;
		File.prototype.text = function () {
			const result = window.readSetupFile.call(this);
			return new Promise(resolve => { window.finishSetupRead = () => resolve(result); });
		}`,
	)
	chooseArgoSetupFile(t, browser, string(contents))
	browser.wait(
		t,
		`!!window.finishSetupRead && document.querySelector('[data-argo-setup-pending] button[type=submit]').disabled`,
	)
	browser.evaluate(
		t,
		`window.finishSetupRead(); File.prototype.text = window.readSetupFile`,
	)
	browser.wait(t, `!document.querySelector('[data-argo-setup-pending]')`)
	if string(
		browser.evaluate(
			t,
			`document.querySelector('[data-argo-setup-status]').textContent.startsWith('Setup loaded') && document.querySelector('[name=token]').value === '' && document.querySelector('[name=destination_namespace]').value === 'application-dev'`,
		),
	) != "true" {
		t.Fatalf(
			"setup import did not fill the destination and clear the token: %s",
			browser.evaluate(
				t,
				`document.querySelector('[data-argo-setup-status]').textContent`,
			),
		)
	}
	browser.screenshot(t, "argocd-platform-setup-loaded")
}

func chooseArgoSetupFile(
	t *testing.T,
	browser *packageBrowser,
	contents string,
) {
	t.Helper()
	// The browser container cannot read fixture files from the test host.
	browser.evaluate(t, fmt.Sprintf(`(() => {
		const input = document.querySelector('[data-argo-setup-file]');
		const selection = new DataTransfer();
		selection.items.add(new File([%q], 'setup.json', {type: 'application/json'}));
		input.files = selection.files;
		input.dispatchEvent(new Event('change', {bubbles: true}));
	})()`, contents))
}
