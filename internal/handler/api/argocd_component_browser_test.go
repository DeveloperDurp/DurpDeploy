//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"strings"
	"testing"

	"durpdeploy/internal/argocd/argocdtest"
)

func TestArgoComponentBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.NewComponents(t)
	saveArgoFixture(t, f, upstream)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	app, deployment := argoWorkloadPaths(f)
	for _, width := range []int{1280, 375} {
		setArgoDeployBrowserWidth(t, browser, width)
		browser.navigateBackTest(t, f.baseURL+app)
		browser.wait(
			t,
			visibleArgoComponentLink("data-argo-workload-link", deployment),
		)
		for _, tc := range []struct {
			kind string
			want []string
		}{
			{"Service", []string{"Ports", "http", "TCP", "web", "30080"}},
			{"Secret", []string{"Keys", "client-key", "password"}},
		} {
			path := argoComponentPath(
				f.project.ID,
				f.environment.ID,
				"",
				tc.kind,
				"application",
			)
			link := visibleArgoComponentLink("data-argo-component-link", path)
			browser.wait(t, link)
			browser.evaluate(t, link+`.click()`)
			browser.waitBackTestURL(t, f.baseURL+path)
			assertArgoComponentBrowser(t, browser, tc.kind, tc.want)
			browser.screenshot(
				t,
				fmt.Sprintf("%s-%d", strings.ToLower(tc.kind), width),
			)
			back := app + "#argo-resources"
			backLink := fmt.Sprintf(`[data-argo-component] a[href=%q]`, back)
			clickArgoDeployBrowser(t, browser, backLink)
			browser.waitBackTestURL(t, f.baseURL+back)
			browser.wait(t, link)
		}
	}
}

func visibleArgoComponentLink(attribute, path string) string {
	return fmt.Sprintf(`
		[...document.querySelectorAll('a[%s]')].find(
			link => link.getAttribute('href') === %q && link.getClientRects().length
		)
	`, attribute, path)
}

func assertArgoComponentBrowser(
	t *testing.T, browser *packageBrowser, kind string, want []string,
) {
	t.Helper()
	browser.wait(t, `!!document.querySelector('[data-argo-component]')`)
	browser.wait(t, `document.documentElement.scrollWidth <= innerWidth`)
	page := string(browser.evaluate(t, `
		document.querySelector('[data-argo-component]').innerText
	`))
	for _, value := range append(want, kind+" application", "application-dev") {
		if !strings.Contains(page, value) {
			t.Fatalf("browser %s details are missing %q", kind, value)
		}
	}
	assertArgoComponentRedacted(
		t, string(browser.evaluate(t, `document.documentElement.outerHTML`)),
	)
}
