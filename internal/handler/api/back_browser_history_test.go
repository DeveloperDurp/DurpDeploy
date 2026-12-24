//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBackHistoryBrowserE2E(t *testing.T) {
	// Given: a fresh tab, without a preceding page.
	f := newArtifactE2E(t)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	project := fmt.Sprintf("%s/projects/%d", f.baseURL, f.project.ID)
	deploy := project + "/deploy"
	release := seedRelease(t, f.h.repo, f.project.ID)
	releasePage := fmt.Sprintf("%s/releases/%d", project, release.ID)
	releasesList := project + "/releases"
	browser.navigateBackTest(t, deploy)
	browser.call(t, "Page.resetNavigationHistory", struct{}{}, &struct{}{})
	if string(browser.evaluate(t, "history.length === 1")) != "true" {
		t.Fatal("fresh test tab must have no previous entry")
	}
	// When / Then: a direct link uses the project fallback.
	browser.clickBackTest(t)
	browser.waitBackTestURL(t, project)
	if string(browser.evaluate(t, "history.length === 1")) != "true" {
		t.Fatal(
			"fallback must replace the direct entry, not create a Back loop",
		)
	}
	// Repeated fallback on another retained Back page keeps history at length 1.
	browser.navigateBackTest(t, releasePage)
	browser.call(t, "Page.resetNavigationHistory", struct{}{}, &struct{}{})
	browser.clickBackTest(t)
	browser.waitBackTestURL(t, releasesList)
	if string(browser.evaluate(t, "history.length === 1")) != "true" {
		t.Fatal("repeated fallback must not add history entries")
	}
	// Return to the first entry: total history still includes the forward page.
	browser.navigateBackTest(t, deploy)
	browser.call(t, "Page.resetNavigationHistory", struct{}{}, &struct{}{})
	browser.navigateBackTest(t, project)
	browser.evaluate(t, "history.back(); true")
	browser.waitBackTestURL(t, deploy)
	if string(browser.evaluate(
		t,
		"history.length > 1 && !navigation.canGoBack && navigation.canGoForward",
	)) != "true" {
		t.Fatal("expected first entry with forward history")
	}
	browser.clickBackTest(t)
	browser.waitBackTestURL(t, project)
	if string(browser.evaluate(t, "!navigation.canGoBack")) != "true" {
		t.Fatal("fallback with forward history created a previous entry")
	}

	// Given: several pages in sequence, including a filtered entry URL.
	previous := f.baseURL + "/projects?limit=20&offset=0"
	browser.navigateBackTest(t, previous)
	browser.navigateBackTest(t, project)
	browser.navigateBackTest(t, deploy)
	// When / Then: Back moves backwards, without creating a loop.
	browser.clickBackTest(t)
	browser.waitBackTestURL(t, project)
	browser.evaluate(t, "history.back(); true")
	browser.waitBackTestURL(t, previous)

	// When / Then: a reload preserves Back's destination.
	browser.navigateBackTest(t, project)
	browser.navigateBackTest(t, deploy)
	browser.wire.events = nil
	browser.call(t, "Page.reload", struct{}{}, &struct{}{})
	if err := browser.wire.waitEvent(
		"Page.frameStoppedLoading", browser.session,
	); err != nil {
		t.Fatal(err)
	}
	browser.waitBackTestURL(t, deploy)
	browser.clickBackTest(t)
	browser.waitBackTestURL(t, project)

	// Older browsers still use real history when Navigation is unavailable.
	browser.navigateBackTest(t, previous)
	browser.navigateBackTest(t, deploy)
	browser.evaluate(t,
		"Object.defineProperty(window, 'navigation', {value: undefined}); true",
	)
	browser.clickBackTest(t)
	browser.waitBackTestURL(t, previous)
	// Modified activation remains normal link behavior.
	browser.navigateBackTest(t, deploy)
	if string(browser.evaluate(
		t,
		`document.querySelector('a[x-data=backNavigation]').dispatchEvent(new MouseEvent('click', {bubbles: true, cancelable: true, ctrlKey: true}))`,
	)) != "true" {
		t.Fatal("modified link activation was intercepted")
	}
	browser.waitBackTestURL(t, deploy)

	// Cross-origin history must not be mistaken for an empty tab.
	external := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if _, err := fmt.Fprintf(w,
				`<h1>External page</h1><a href="%s">Open deploy</a>`,
				deploy,
			); err != nil {
				t.Error(err)
			}
		},
	))
	defer external.Close()
	browser.call(t, "Page.navigate", map[string]string{
		"url": external.URL,
	}, &struct{}{})
	browser.wait(t, fmt.Sprintf(
		`location.href === %q && document.readyState === 'complete'`,
		external.URL+"/",
	))
	browser.evaluate(t, "document.querySelector('a').click(); true")
	browser.waitBackTestURL(t, deploy)
	browser.clickBackTest(t)
	browser.wait(t, fmt.Sprintf(
		`location.href === %q && document.querySelector('h1').textContent === 'External page'`,
		external.URL+"/",
	))
}
