//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"testing"

	"durpdeploy/internal/argocd/argocdtest"
)

func TestArgoComponentManifestBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManifestComparison(t)
	saveArgoFixture(t, f, upstream)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	setArgoDeployBrowserWidth(t, browser, 375)

	app, deployment := argoWorkloadPaths(f)
	service := argoComponentPath(
		f.project.ID, f.environment.ID, "", "Service", "application",
	)
	for _, resource := range []struct {
		attribute, detail, group, kind string
		want                           []string
	}{
		{"data-argo-component-link", service, "", "Service", []string{"port: 80", "port: 81"}},
		{"data-argo-workload-link", deployment, "apps", "Deployment",
			[]string{"replicas: 4", "replicas: 6", "example.test/web:1.2.4"}},
	} {
		browser.navigateBackTest(t, f.baseURL+app)
		link := visibleArgoComponentLink(resource.attribute, resource.detail)
		browser.wait(t, link)
		browser.evaluate(t, link+`.click()`)
		browser.waitBackTestURL(t, f.baseURL+resource.detail)

		path := argoManifestPath(
			f.project.ID, f.environment.ID, resource.group, resource.kind,
			"application",
		)
		link = visibleArgoComponentLink("data-argo-manifest-link", path)
		browser.wait(t, link)
		browser.evaluate(t, link+`.click()`)
		browser.waitBackTestURL(t, f.baseURL+path)
		diff := assertArgoManifestBrowserView(
			t,
			browser,
			"Diff",
			resource.want...)
		if resource.kind == "Deployment" {
			assertArgoManifestOmits(t, diff, "dnsPolicy:", "schedulerName:")
			clickArgoManifestLink(t, browser, "Live YAML")
			browser.waitBackTestURL(t, f.baseURL+path+"&view=live")
			assertArgoManifestBrowserView(
				t,
				browser,
				"Live YAML",
				"replicas: 4",
				"example.test/web:1.2.3",
				"dnsPolicy: ClusterFirst",
			)
			clickArgoManifestLink(t, browser, "Desired YAML")
			browser.waitBackTestURL(t, f.baseURL+path+"&view=desired")
			desired := assertArgoManifestBrowserView(
				t,
				browser,
				"Desired YAML",
				"replicas: 6",
				"example.test/web:1.2.4",
			)
			assertArgoManifestOmits(t, desired, "dnsPolicy:")
			clickArgoManifestLink(t, browser, "Diff")
			browser.waitBackTestURL(t, f.baseURL+path)
			assertArgoManifestBrowserView(t, browser, "Diff", resource.want...)
		}
		browser.screenshot(t, "argocd-"+resource.kind+"-yaml")
		clickArgoManifestLink(t, browser, "Back to component")
		browser.waitBackTestURL(t, f.baseURL+resource.detail)
		browser.wait(t, link)
	}

	deploymentManifest := f.baseURL + argoManifestPath(
		f.project.ID, f.environment.ID, "apps", "Deployment", "application",
	)
	upstream.SetMode("manifest-no-prediction")
	browser.navigateBackTest(t, deploymentManifest)
	assertArgoManifestBrowserEmptyDiff(t, browser,
		"Diff unavailable. Inspect Live YAML and Desired YAML.")
	clickArgoManifestLink(t, browser, "Live YAML")
	browser.waitBackTestURL(t, deploymentManifest+"&view=live")
	assertArgoManifestBrowserView(t, browser, "Live YAML", "replicas: 4",
		"dnsPolicy: ClusterFirst")

	upstream.SetMode("manifest-no-drift")
	upstream.SetManifestResourceSync("Deployment", "Synced")
	clickArgoManifestLink(t, browser, "Diff")
	browser.waitBackTestURL(t, deploymentManifest)
	assertArgoManifestBrowserEmptyDiff(
		t,
		browser,
		"No drift reported by ArgoCD.",
	)
	clickArgoManifestLink(t, browser, "Live YAML")
	browser.waitBackTestURL(t, deploymentManifest+"&view=live")
	assertArgoManifestBrowserView(t, browser, "Live YAML", "replicas: 4",
		"dnsPolicy: ClusterFirst")
	clickArgoManifestLink(t, browser, "Desired YAML")
	browser.waitBackTestURL(t, deploymentManifest+"&view=desired")
	desired := assertArgoManifestBrowserView(
		t,
		browser,
		"Desired YAML",
		"replicas: 4",
	)
	assertArgoManifestOmits(t, desired, "dnsPolicy:")

	upstream.SetMode("manifest-create")
	browser.navigateBackTest(t, f.baseURL+service)
	path := argoManifestPath(
		f.project.ID,
		f.environment.ID,
		"",
		"Service",
		"application",
	)
	link := visibleArgoComponentLink("data-argo-manifest-link", path)
	browser.wait(t, link)
	browser.evaluate(t, link+`.click()`)
	browser.waitBackTestURL(t, f.baseURL+path)
	assertArgoManifestBrowserView(t, browser, "Diff", "+kind: Service")
}

func clickArgoManifestLink(
	t *testing.T,
	browser *packageBrowser,
	label string,
) {
	t.Helper()
	link := fmt.Sprintf(
		`[...document.querySelectorAll('[data-argo-manifest] a')]
		.find(link => link.textContent.trim() === %q && link.getClientRects().length)`,
		label,
	)
	browser.wait(t, link)
	browser.evaluate(t, link+`.click()`)
}

func assertArgoManifestBrowserView(
	t *testing.T, browser *packageBrowser, active string, want ...string,
) string {
	t.Helper()
	browser.wait(t, fmt.Sprintf(`
		document.querySelector('[data-argo-manifest] nav[aria-label="YAML views"] a[aria-current=page]')?.textContent.trim() === %q &&
		document.querySelector('[data-argo-manifest] pre code') &&
		document.documentElement.scrollWidth <= innerWidth
	`, active))
	content := browser.evaluate(t, `
		document.querySelector('[data-argo-manifest] pre code').innerText
	`)
	assertArgoManifestContains(t, string(content), want...)
	assertArgoManifestRedacted(
		t, string(browser.evaluate(t, `document.documentElement.outerHTML`)),
	)
	return string(content)
}

func assertArgoManifestBrowserEmptyDiff(
	t *testing.T, browser *packageBrowser, message string,
) {
	t.Helper()
	browser.wait(t, fmt.Sprintf(`
		document.querySelector('[data-argo-manifest] nav[aria-label="YAML views"] a[aria-current=page]')?.textContent.trim() === 'Diff' &&
		!document.querySelector('[data-argo-manifest] pre code') &&
		document.querySelector('[data-argo-manifest]')?.innerText.includes(%q)
	`, message))
	assertArgoManifestRedacted(
		t, string(browser.evaluate(t, `document.documentElement.outerHTML`)),
	)
}
