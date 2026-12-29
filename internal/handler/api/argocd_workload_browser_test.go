//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"strings"
	"testing"

	"durpdeploy/internal/argocd/argocdtest"
)

func TestArgoDeploymentWorkloadBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.NewWorkload(t)
	saveArgoFixture(t, f, upstream)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	app, deployment := argoWorkloadPaths(f)
	back := app + "#argo-resources"
	link := fmt.Sprintf(`
		[...document.querySelectorAll('[data-argo-workload-link]')].find(
			link => link.getAttribute('href') === %q && link.getClientRects().length
		)
	`, deployment)
	for _, width := range []int{375, 1280} {
		setArgoDeployBrowserWidth(t, browser, width)
		browser.navigateBackTest(t, f.baseURL+app)
		browser.wait(t, link)
		tree := `[...document.querySelectorAll('[data-argo-tree="application"]')]
			.find(node => node.getClientRects().length)`
		browser.wait(t, tree+`.innerText.includes("`+argoWorkloadPod+`") &&
			document.documentElement.scrollWidth <= innerWidth`)
		browser.screenshot(t, fmt.Sprintf("argocd-overview-tree-%d", width))
		for _, selector := range []string{"ul details > summary", ":scope > summary"} {
			toggle := tree + fmt.Sprintf(".querySelector(%q).click()", selector)
			browser.evaluate(t, toggle)
			browser.wait(
				t,
				"!"+tree+`.innerText.includes("`+argoWorkloadPod+`")`,
			)
			browser.evaluate(t, toggle)
			browser.wait(t, tree+`.innerText.includes("`+argoWorkloadPod+`")`)
		}
		browser.evaluate(t, link+`.click()`)
		browser.waitBackTestURL(t, f.baseURL+deployment)
		browser.wait(t, `!!document.querySelector('[data-argo-workload]')`)
		browser.wait(t, `document.documentElement.scrollWidth <= innerWidth`)
		assertArgoWorkloadBrowser(t, browser)
		browser.screenshot(
			t,
			fmt.Sprintf("argocd-deployment-workload-%d", width),
		)
		backLink := fmt.Sprintf(`[data-argo-workload] a[href=%q]`, back)
		clickArgoDeployBrowser(t, browser, backLink)
		browser.waitBackTestURL(t, f.baseURL+back)
		browser.wait(t, link)
	}
	upstream.SetMode("tree-unavailable")
	browser.evaluate(t, link+`.click()`)
	browser.waitBackTestURL(t, f.baseURL+deployment)
	browser.wait(t, `
		document.querySelector('[data-argo-workload] [role=status]')?.textContent
			.includes('Pod details are unavailable') &&
		document.querySelector('[data-argo-workload]')?.innerText
			.includes('example.test/web:1.2.3')
	`)
}

func assertArgoWorkloadBrowser(t *testing.T, browser *packageBrowser) {
	t.Helper()
	text := string(browser.evaluate(t, `
		document.querySelector('[data-argo-workload]').innerText
	`))
	for _, want := range []string{
		"Deployment application", "application-dev", "Ready replicas",
		"RollingUpdate", "init-schema", "example.test/web:1.2.3", "8080",
		argoWorkloadPod, "Running", "1/1", "MinimumReplicasAvailable",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("browser Deployment details are missing %q", want)
		}
	}
	assertArgoWorkloadRedacted(
		t, string(browser.evaluate(t, `document.documentElement.outerHTML`)),
	)
}
