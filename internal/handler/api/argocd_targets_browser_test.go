//go:build e2e && packagebrowser

package api_test

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

const (
	argoDeployForm        = `form[action$="/deploy"]`
	argoConfirmationForm  = `form[action$="/argocd/sync"]`
	argoDeployEnvironment = "#deploy-environment"
	argoDeployRelease     = argoDeployForm + " select[name=release_id]"
	argoDeploySubmit      = argoDeployForm + " button[type=submit]"
	argoDeployPlanField   = argoConfirmationForm + " input[name=plan_id]"
	argoProjectDeployLink = `#project-detail a[href*="/deploy?operation=argocd"]`
)

func TestArgoEnvironmentPromotionBrowserE2E(t *testing.T) {
	f, stages, release := argoPromotionFixture(t)
	nameArgoDeployBrowserProject(t, f, "Web Store")
	browser := startPackageBrowser(t)
	setArgoDeployBrowserWidth(t, browser, 1280)
	browser.setBackTestSession(t, f.baseURL, f.session)
	path := fmt.Sprintf("/projects/%d/deploy", f.project.ID)
	chooser := fmt.Sprintf("%s%s?operation=argocd&release_id=%d",
		f.baseURL, path, release.ID)

	for index, stage := range stages {
		if index == 1 {
			checkArgoPromotionMobileStageName(t, f, browser, chooser, stages)
		}
		browser.navigateBackTest(t, chooser)
		waitArgoDeployBrowserForm(t, browser, path, release.ID)
		for next := index + 1; next < len(stages); next++ {
			id := stages[next].environment.ID
			browser.wait(t, fmt.Sprintf(`
				!document.querySelector('#deploy-environment option[value="%d"]') &&
				document.querySelector('[data-promotion-environment-id="%d"]')?.innerText.includes(%q)
			`, id, id, stages[next-1].environment.Name))
		}

		selectArgoDeployBrowserField(
			t,
			browser,
			argoDeployEnvironment,
			stage.environment.ID,
		)
		submit := argoDeploySubmit
		switch index {
		case 0:
			browser.screenshot(t, "argocd-promotion-before-dev")
		case 1:
			browser.screenshot(t, "argocd-promotion-after-dev")
			browser.navigateBackTest(
				t,
				fmt.Sprintf("%s/projects/%d", f.baseURL, f.project.ID),
			)
			submit = "[data-promote-release-button]"
			browser.wait(t, fmt.Sprintf(
				`document.querySelector(%q)?.innerText === %q`,
				submit, "Promote to "+stage.environment.Name,
			))
		}
		clickArgoDeployBrowser(t, browser, submit)

		confirmation := fmt.Sprintf(`
			document.querySelector('[data-argocd-package-review]')?.innerText.includes(%q)
		`, "application-"+stage.environment.Name)
		waitArgoDeployBrowserReview(t, browser, path, release.ID,
			stage.environment.ID, confirmation)
		waitArgoDeployPlanURL(t, browser, release.ID, stage.environment.ID)
		if index == 1 {
			reloadArgoDeployBrowserReview(
				t,
				browser,
				path,
				release.ID,
				stage.environment.ID,
				confirmation,
			)
			browser.screenshot(t, "argocd-promotion-tst-review")
		}
		requireNoArgoStageWrites(t, stage)
		deployment := confirmArgoDeployBrowser(
			t,
			f,
			browser,
			release.ID,
			stage.environment.ID,
		)
		if stage.environment.Name == "prod" {
			approveArgoDeployBrowser(t, browser, stage, deployment)
		}
		settleArgoPackage(t, f, deployment, "succeeded")
		if stage.upstream.Posts() != 1 {
			t.Fatalf("expected one ArgoCD sync in %s", stage.environment.Name)
		}
	}
	waitArgoDeployBrowserSuccess(t, browser, "application-prod")
	browser.screenshot(t, "argocd-promotion-prod-deployed")
	stages[1].upstream.Edit(func(app map[string]any) {
		app["status"].(map[string]any)["health"] = map[string]any{
			"status": "Degraded",
		}
	})

	setArgoDeployBrowserWidth(t, browser, 390)
	browser.navigateBackTest(
		t,
		fmt.Sprintf("%s/projects/%d", f.baseURL, f.project.ID),
	)
	browser.wait(t, fmt.Sprintf(`(() => {
		const section = document.querySelector('#project-environments');
		const rows = [...(section?.querySelectorAll('[data-environment-name]') ?? [])];
		return rows.map(row => row.dataset.environmentName).join(',') === 'dev,tst,prod' &&
			rows[0].innerText.includes('Development') &&
			rows[1].innerText.includes('Test') &&
			rows[2].innerText.includes('Production') &&
			rows.every(row =>
				row.querySelector('[data-project-environment-name]')?.closest('a')?.getAttribute('href').includes('/argocd?environment_id=') &&
				row.querySelector('[data-project-environment-name]').closest('a').getBoundingClientRect().height >= 44 &&
				row.querySelector('[data-project-argocd-namespace]')?.textContent === 'application-' + row.dataset.environmentName &&
				row.querySelector('[data-project-deployment-status] .badge-success')?.textContent === 'Deploy succeeded' &&
				row.querySelector('[data-project-deployed-version]')?.textContent.trim() === %q &&
				row.querySelector('[data-project-deployed-version]').clientHeight <= 20) &&
			document.documentElement.scrollWidth <= innerWidth;
	})()`, "Deployed "+release.Version))
	browser.evaluate(
		t,
		`document.querySelector('#project-environments').scrollIntoView()`,
	)
	browser.wait(t, `(() => {
		const rows = [...document.querySelectorAll('#project-environments [data-project-argo-status]')];
		return rows.length === 3 && rows.every((status, i) =>
			status.querySelector('[data-argo-health]')?.textContent.trim() === (i === 1 ? 'Needs attention' : 'Healthy') &&
			status.querySelector('[data-argo-sync]')?.textContent.trim() === 'Up to date' &&
			status.querySelector('time')?.dateTime &&
			/(Z|[+-][0-9]{2}:[0-9]{2})$/.test(
				status.querySelector('time')?.dateTime ?? '',
			) &&
			/just now|ago/.test(status.querySelector('time')?.innerText));
	})()`)
	browser.screenshot(t, "argocd-project-environments-phone")
	clickArgoDeployBrowser(t, browser,
		`#project-environments [data-environment-name="prod"] a`)
	browser.wait(t, fmt.Sprintf(`
		location.pathname.endsWith('/argocd') &&
		new URLSearchParams(location.search).get('environment_id') === '%d' &&
		document.querySelector('[data-argo-environment="prod"]')?.getAttribute('aria-current') === 'page' &&
		document.activeElement?.id === 'argo-selected-stage' &&
		!document.querySelector('[data-argocd-status] a[href*="/deploy?"]') &&
		document.querySelector('#argo-resources + p')?.textContent.includes('application-prod') &&
		document.querySelector('h1')?.getBoundingClientRect().top >= 0 &&
		new Set([...document.querySelectorAll('[data-argo-environment]')].map(link => link.offsetTop)).size === 1
	`, stages[2].environment.ID))
	checkArgoNewApplicationMenu(
		t,
		browser,
		"argocd-new-application-target-menu-phone",
	)
	clickArgoDeployBrowser(t, browser,
		`[data-argocd-status] a[aria-label="Back to project"]`)
	browser.wait(t, fmt.Sprintf(`!!document.querySelector(%q)`,
		argoProjectDeployLink))
	clickArgoDeployBrowser(t, browser, argoProjectDeployLink)
	waitArgoDeployBrowserForm(t, browser, path, release.ID)
	browser.wait(t, `
		document.querySelector('#deploy-environment').value === '' &&
		document.querySelector('form[action$="/deploy"] button[type=submit]').disabled
	`)
	selectArgoDeployBrowserField(t, browser, argoDeployEnvironment,
		stages[2].environment.ID)
	browser.wait(t, fmt.Sprintf(`
		document.querySelector('#deploy-environment').value === '%d' &&
		document.querySelector('#deploy-environment').selectedOptions[0].text.includes('Production') &&
		document.querySelector('form[action$="/deploy"]').innerText.includes('Approval required') &&
		document.querySelector('form[action$="/deploy"]').innerText.includes('Previously deployed here') &&
		document.querySelector('form[action$="/deploy"] button[type=submit]').innerText === 'Review redeploy'
	`, stages[2].environment.ID))
	clickArgoDeployBrowser(t, browser, argoDeploySubmit)
	browser.wait(t, fmt.Sprintf(`
		document.querySelector('[data-argocd-package-review]')?.innerText.includes(%q) &&
		document.querySelector('[data-argo-redeploy-effect]')?.innerText.includes('Live resources match this package.') &&
		document.activeElement?.id === 'deployment-flow' &&
		document.activeElement?.innerText.trim() === 'Review redeploy' &&
		document.querySelector('[data-argocd-package-review] details + form') !== null &&
		document.querySelector('form[action$="/argocd/sync"] button')?.innerText.trim() === 'Request Approval'
	`, release.Version))
}

func checkArgoNewApplicationMenu(
	t *testing.T,
	browser *packageBrowser,
	screenshot string,
) {
	t.Helper()
	browser.evaluate(t, `[...document.querySelectorAll('summary')]
   .find(summary => summary.textContent.trim() === 'Manage targets').click(); true`)
	browser.wait(t, `(() => {
 const link = document.querySelector('details[open] a[href$="/argocd/application?new_target=1"]');
 const bounds = link?.getBoundingClientRect();
 return link?.textContent.trim() === 'Set up new Application' &&
   bounds.width > 0 && bounds.left >= 0 && bounds.right <= innerWidth;
})()`)
	browser.screenshot(t, screenshot)
}

func openArgoNewReleaseDeploy(
	t *testing.T,
	browser *packageBrowser,
	version string,
) {
	t.Helper()
	link := fmt.Sprintf(`Array.from(document.querySelectorAll('a')).find(
		a => a.textContent.trim() === %q && a.getClientRects().length > 0
	)`, version)
	browser.wait(t, "!!("+link+")")
	browser.evaluate(t, "("+link+").click()")
	const deploy = `a[href*="/deploy?operation=argocd&release_id="]`
	browser.wait(t, fmt.Sprintf(`!!document.querySelector(%q)`, deploy))
	clickArgoDeployBrowser(t, browser, deploy)
	browser.wait(t, `!!document.querySelector('#deploy-environment')`)
}

func TestArgoExistingSourceSharedDeployBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	nameArgoDeployBrowserProject(t, f, "Docs Portal")
	f.api(t, "PUT", fmt.Sprintf("/api/v1/environments/%d", f.environment.ID),
		map[string]string{"name": "Development"}, 200)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	release := argoRelease(t, f)
	another := verificationRelease(t, f, "another-release")
	browser := startPackageBrowser(t)
	setArgoDeployBrowserWidth(t, browser, 1280)
	browser.setBackTestSession(t, f.baseURL, f.session)
	project := fmt.Sprintf("/projects/%d", f.project.ID)
	path := project + "/deploy"
	browser.navigateBackTest(t, f.baseURL+project)
	link := fmt.Sprintf(
		`#project-detail a[href="%s?operation=argocd#deployment-flow"]`, path,
	)
	browser.wait(t, fmt.Sprintf(`!!document.querySelector(%q)`, link))
	clickArgoDeployBrowser(t, browser, link)
	waitArgoDeployBrowserForm(t, browser, path, 0)
	browser.wait(t, `
		document.querySelector('#deploy-environment')?.selectedOptions[0]?.textContent.trim() === 'Choose a release first' &&
		document.activeElement?.id === 'deployment-flow' &&
		document.querySelector('form[action$="/deploy"] button[type=submit]')?.disabled
	`)
	selectArgoDeployBrowserField(t, browser, argoDeployRelease, release.ID)
	browser.wait(t, fmt.Sprintf(`
		new URLSearchParams(location.search).get('release_id') === '%d'`, release.ID))
	waitArgoDeployBrowserForm(t, browser, path, release.ID)
	selectArgoDeployBrowserField(
		t,
		browser,
		argoDeployEnvironment,
		f.environment.ID,
	)
	selectArgoDeployBrowserField(t, browser, argoDeployRelease, another.ID)
	waitArgoDeployBrowserForm(t, browser, path, another.ID)
	browser.wait(t, fmt.Sprintf(`
		document.querySelector('#deploy-environment').value === '%d' &&
		new URLSearchParams(location.search).get('environment_id') === '%d'
	`, f.environment.ID, f.environment.ID))
	browser.evaluate(t, `(() => {
		const field = document.querySelector('#deploy-environment');
		field.value = '';
		field.dispatchEvent(new Event('change', {bubbles: true}));
	})()`)
	selectArgoDeployBrowserField(t, browser, argoDeployRelease, release.ID)
	waitArgoDeployBrowserForm(t, browser, path, release.ID)
	browser.wait(t, `
		document.querySelector('#deploy-environment').value === '' &&
		!new URLSearchParams(location.search).has('environment_id') &&
		document.querySelector('form[action$="/deploy"] button[type=submit]')?.disabled
	`)
	selectArgoDeployBrowserField(
		t, browser, argoDeployEnvironment, f.environment.ID,
	)
	browser.screenshot(t, "argocd-existing-source-shared-deploy")
	clickArgoDeployBrowser(t, browser, argoDeploySubmit)
	revision := fmt.Sprintf(`
		document.querySelector('[data-argo-source-revisions]')?.innerText.trim() === %q
	`, argocdtest.Revision)
	waitArgoDeployBrowserReview(
		t,
		browser,
		path,
		release.ID,
		f.environment.ID,
		revision,
	)
	if upstream.Posts() != 0 {
		t.Fatal("review synchronized the Application")
	}
	browser.screenshot(t, "argocd-existing-source-shared-review")
	deployment := confirmArgoDeployBrowser(
		t,
		f,
		browser,
		release.ID,
		f.environment.ID,
	)
	waitArgoDeployBrowserSuccess(t, browser, "application-dev")
	if upstream.Posts() != 1 {
		t.Fatalf("expected one ArgoCD sync, got %d", upstream.Posts())
	}
	if strings.Contains(string(browser.evaluate(t, `document.body.innerText`)),
		"ARGO_RELEASE_SCRIPT_MUST_NOT_RUN") {
		t.Fatalf("ArgoCD deployment %d ran release scripts", deployment.ID)
	}
	browser.navigateBackTest(
		t,
		fmt.Sprintf("%s%s/releases/%d", f.baseURL, project, release.ID),
	)
	const releaseDeploy = ".page-header a.btn-primary"
	browser.wait(t, fmt.Sprintf(`
		document.querySelector(%q)?.textContent.trim() === 'Deploy release'
	`, releaseDeploy))
	f.api(t, "DELETE", f.base()+"/argocd/connection?revision=1", nil, 204)
	clickArgoDeployBrowser(t, browser, releaseDeploy)
	browser.wait(t, fmt.Sprintf(`
		location.pathname === %q &&
		document.body.textContent.includes('This project has no ArgoCD deployment targets.') &&
		!document.querySelector('#deploy-environment')
	`, path))
}

func nameArgoDeployBrowserProject(t *testing.T, f *artifactE2E, name string) {
	t.Helper()
	project, err := f.h.repo.Queries.UpdateProject(
		t.Context(),
		db.UpdateProjectParams{
			ID: f.project.ID, Name: name, Description: f.project.Description,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	f.project = project
}

func setArgoDeployBrowserWidth(
	t *testing.T,
	browser *packageBrowser,
	width int,
) {
	t.Helper()
	browser.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": width, "height": 844, "deviceScaleFactor": 1, "mobile": false,
	}, &struct{}{})
}

func waitArgoDeployBrowserForm(
	t *testing.T, browser *packageBrowser, path string, releaseID int64,
) {
	t.Helper()
	value := ""
	if releaseID != 0 {
		value = strconv.FormatInt(releaseID, 10)
	}
	browser.wait(t, fmt.Sprintf(`
		location.pathname === %q && document.readyState === 'complete' && !!window.htmx &&
		document.querySelector(%q)?.value === %q &&
		['Review deployment', 'Review redeploy'].includes(document.querySelector(%q)?.innerText.trim())
	`, path, argoDeployRelease, value, argoDeploySubmit))
}

func selectArgoDeployBrowserField(
	t *testing.T, browser *packageBrowser, selector string, id int64,
) {
	t.Helper()
	browser.wait(t, fmt.Sprintf(`!!document.querySelector(%q)`,
		fmt.Sprintf(`%s option[value="%d"]`, selector, id)))
	browser.evaluate(t, fmt.Sprintf(`(() => {
		const field = document.querySelector(%q);
		field.value = '%d';
		field.dispatchEvent(new Event('change', {bubbles: true}));
	})()`, selector, id))
}

func clickArgoDeployBrowser(
	t *testing.T,
	browser *packageBrowser,
	selector string,
) {
	t.Helper()
	browser.evaluate(
		t,
		fmt.Sprintf(`document.querySelector(%q).click()`, selector),
	)
}

func waitArgoDeployBrowserReview(
	t *testing.T,
	browser *packageBrowser,
	path string,
	releaseID, environmentID int64,
	confirmation string,
) {
	t.Helper()
	browser.wait(t, fmt.Sprintf(`(() => {
		const form = document.querySelector(%q);
		return location.pathname === %q &&
			form?.querySelector('input[type=hidden][name=release_id]')?.value === '%d' &&
			form?.querySelector('input[type=hidden][name=environment_id]')?.value === '%d' &&
			!form.querySelector('select[name=release_id], select[name=environment_id]') &&
			(%s);
	})()`, argoConfirmationForm, path, releaseID, environmentID, confirmation))
}

func waitArgoDeployPlanURL(
	t *testing.T, browser *packageBrowser, releaseID, environmentID int64,
) {
	t.Helper()
	browser.wait(t, fmt.Sprintf(`(() => {
		const search = new URLSearchParams(location.search);
		const plan = document.querySelector(%q)?.value;
		return !!plan && search.get('plan_id') === plan &&
			search.get('release_id') === '%d' && search.get('environment_id') === '%d';
	})()`, argoDeployPlanField, releaseID, environmentID))
}

func reloadArgoDeployBrowserReview(
	t *testing.T,
	browser *packageBrowser,
	path string,
	releaseID, environmentID int64,
	confirmation string,
) {
	t.Helper()
	planID := browser.evaluate(
		t,
		fmt.Sprintf(`document.querySelector(%q).value`, argoDeployPlanField),
	)
	browser.evaluate(t, `window.argoReviewBeforeReload = true`)
	browser.call(t, "Page.reload", struct{}{}, &struct{}{})
	browser.wait(t, fmt.Sprintf(`!window.argoReviewBeforeReload &&
		document.querySelector(%q)?.value === %s`, argoDeployPlanField, planID))
	waitArgoDeployBrowserReview(
		t,
		browser,
		path,
		releaseID,
		environmentID,
		confirmation,
	)
}

func confirmArgoDeployBrowser(
	t *testing.T,
	f *artifactE2E,
	browser *packageBrowser,
	releaseID, environmentID int64,
) db.Deployment {
	t.Helper()
	clickArgoDeployBrowser(
		t,
		browser,
		argoConfirmationForm+" button[type=submit]",
	)
	browser.wait(
		t,
		`location.pathname.startsWith('/deployments/') && !!document.querySelector('#status-badge')`,
	)
	var id int64
	if err := json.Unmarshal(browser.evaluate(t, `Number(location.pathname.split('/').pop())`), &id); err != nil {
		t.Fatal(err)
	}
	deployment, err := f.h.repo.Queries.GetDeployment(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if deployment.Operation != repository.ArgoSyncOperation ||
		deployment.ReleaseID != releaseID || deployment.EnvironmentID != environmentID {
		t.Fatalf(
			"deployment did not use the reviewed ArgoCD release and environment: %+v",
			deployment,
		)
	}
	return deployment
}

func approveArgoDeployBrowser(
	t *testing.T,
	browser *packageBrowser,
	stage argoPromotionStage,
	deployment db.Deployment,
) {
	t.Helper()
	if deployment.Status != "pending_approval" {
		t.Fatal("prod did not wait for approval")
	}
	requireNoArgoStageWrites(t, stage)
	approve := `button[hx-post$="/approve"]`
	browser.wait(
		t,
		fmt.Sprintf(`!!window.htmx && !!document.querySelector(%q)`, approve),
	)
	browser.screenshot(t, "argocd-promotion-prod-approval")
	browser.evaluate(
		t,
		`document.querySelector('button[hx-post$="/approve"]').click(); true`,
	)
	browser.confirmAction(t, "Approve deployment #")
	browser.wait(t, `!!document.querySelector('#status-badge') &&
		document.querySelector('#status-badge').dataset.deploymentStatus !== 'pending_approval'`)
}

func requireNoArgoStageWrites(t *testing.T, stage argoPromotionStage) {
	t.Helper()
	repositories, applications := stage.upstream.ManagedWrites()
	syncs := stage.upstream.Posts()
	if repositories != 0 || applications != 0 || syncs != 0 {
		t.Fatalf(
			"ArgoCD wrote before submission or approval in %s: repos=%d applications=%d syncs=%d",
			stage.environment.Name,
			repositories,
			applications,
			syncs,
		)
	}
}

func waitArgoDeployBrowserSuccess(
	t *testing.T,
	browser *packageBrowser,
	namespace string,
) {
	t.Helper()
	browser.wait(t, fmt.Sprintf(`
		document.querySelector('#argocd-operation')?.innerText.includes(%q) &&
		document.querySelector('#status-badge')?.dataset.deploymentStatus === 'succeeded'
	`, namespace))
}

func checkArgoPromotionMobileStageName(
	t *testing.T, f *artifactE2E, browser *packageBrowser, chooser string,
	stages []argoPromotionStage,
) {
	t.Helper()
	environment := stages[1].environment
	path := fmt.Sprintf("/api/v1/environments/%d", environment.ID)
	label := strings.Repeat("testingenvironment", 4)
	f.api(t, "PUT", path, map[string]string{"name": label}, 200)
	setArgoDeployBrowserWidth(t, browser, 390)
	browser.navigateBackTest(t, chooser)
	browser.wait(t, fmt.Sprintf(`
		document.querySelector('#deploy-environment option[value="%d"]')?.textContent.trim() === %q &&
		document.querySelector('[data-promotion-environment-id="%d"]')?.innerText.includes(%q)
	`, environment.ID, label, stages[2].environment.ID, label))
	selectArgoDeployBrowserField(
		t,
		browser,
		argoDeployEnvironment,
		environment.ID,
	)
	browser.wait(t, fmt.Sprintf(`
		document.querySelector('#deploy-environment')?.selectedOptions[0]?.textContent.trim() === %q
	`, label))
	browser.screenshot(t, "argocd-promotion-long-stage-phone")
	if string(
		browser.evaluate(
			t,
			`document.documentElement.scrollWidth <= innerWidth`,
		),
	) != "true" {
		t.Fatalf(
			"Deploy overflows the phone viewport: %s",
			browser.evaluate(t, `({
			viewport: innerWidth, page: document.documentElement.scrollWidth,
			select: document.querySelector('#deploy-environment').getBoundingClientRect().width
		})`),
		)
	}
	setArgoDeployBrowserWidth(t, browser, 1280)
	f.api(t, "PUT", path, map[string]string{"name": environment.Name}, 200)
}
