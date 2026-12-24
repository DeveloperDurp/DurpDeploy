//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"testing"
)

func TestReleaseDeferredPackageBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	f.api(t, "PUT", f.base()+"/package-repository", map[string]any{
		"url_template": f.upstream + "/{version}.zip",
		"auth_type":    "bearer", "credential": "artifact-secret",
	}, 200)
	f.changePackage("missing")
	browser := startPackageBrowser(t)
	// Observe the current form after HTMX binds its submit handler.
	browser.call(t, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": `document.addEventListener('htmx:afterProcessNode', event => {
  if (event.target.matches?.('form[action$="/refresh"]')) {
    window.releaseRefreshForm = event.target;
  }
});`,
	}, &struct{}{})
	var cookie struct{ Success bool }
	browser.call(t, "Network.setCookie", map[string]any{
		"name": "session", "value": f.session,
		"url": f.baseURL, "httpOnly": true,
	}, &cookie)
	if !cookie.Success {
		t.Fatal("browser session was not established")
	}
	pageURL := fmt.Sprintf(
		"%s/projects/%d/releases", f.baseURL, f.project.ID,
	)
	browser.call(t, "Page.navigate", map[string]string{"url": pageURL},
		&struct{}{})
	browser.wait(
		t,
		"document.readyState === 'complete' && window.htmx && document.querySelector('a[href$=\"/releases/new\"]')",
	)
	browser.evaluate(
		t,
		`window.releaseHead = document.head; window.releaseHistory = history.length;
document.querySelector('a[href$="/releases/new"]').click(); true`,
	)
	browser.wait(
		t,
		`document.querySelector('dialog[open] #release-create-form')`,
	)
	browser.evaluate(t, `(() => {
 const form = document.querySelector('#release-create-form');
 form.elements.version.value = 'feature/42';
 form.elements.artifact_ref.value = 'kept.zip';
 form.requestSubmit();
 return true;
})()`)
	browser.wait(
		t,
		`document.querySelector('#release-create-error') && !document.querySelector('.htmx-request, .htmx-settling')`,
	)
	if string(browser.evaluate(t, `(() => {
 const form = document.querySelector('#release-create-form');
 return form.elements.version.value === 'feature/42' &&
 form.elements.artifact_ref.value === 'kept.zip' && form.querySelector('details').open;
})()`)) != "true" {
		t.Fatal("package version validation did not preserve safe values")
	}
	browser.evaluate(
		t,
		`document.querySelector('[data-release-package-help] summary').click(); true`,
	)
	browser.wait(
		t,
		`document.querySelector('[data-release-package-help][open]')?.textContent.includes('first valid pull locks the package checksum')`,
	)
	browser.evaluate(
		t,
		`document.querySelector('#release-version').value = '2.0.0'; document.querySelector('#release-create-form button[type="submit"]').click(); true`,
	)
	browser.wait(
		t,
		"document.querySelector('#releases-content tbody a') !== null",
	)
	if string(browser.evaluate(t, fmt.Sprintf(
		`window.releaseHead === document.head && history.length === window.releaseHistory && location.href === %q && !document.querySelector('dialog[open]')`,
		pageURL,
	))) != "true" {
		t.Fatal("saving the release dialog reloaded or left the release list")
	}
	captureReleaseState(t, browser, "release-deferred-list")
	browser.evaluate(
		t,
		"document.querySelector('#releases-content tbody a').click(); true",
	)
	browser.wait(
		t,
		`document.querySelector('[data-package-pending][role=status]') &&
window.releaseRefreshForm === document.querySelector('form[action$="/refresh"]')`,
	)
	captureReleaseState(t, browser, "release-deferred-detail")
	f.changePackage("package")
	if string(browser.evaluate(t, `(() => {
  let confirmed = false;
  window.confirm = message => {
    confirmed = message.includes('replace its checksum');
    return true;
  };
  document.querySelector('form[action$="/refresh"] button').click();
  return confirmed;
})()`)) != "true" {
		t.Fatal("checksum replacement confirmation missing")
	}
	browser.wait(
		t,
		"document.querySelector('[data-package-pending]') === null && document.body.textContent.includes('Pinned ZIP package')",
	)
	captureReleaseState(t, browser, "release-pinned-detail")
}

func captureReleaseState(t *testing.T, browser *packageBrowser, state string) {
	t.Helper()
	for _, width := range []int{375, 768, 1280} {
		browser.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": width, "height": 900, "deviceScaleFactor": 1, "mobile": false,
		}, &struct{}{})
		if string(
			browser.evaluate(
				t,
				"document.documentElement.scrollWidth > innerWidth",
			),
		) != "false" {
			t.Fatalf("%s overflows viewport %d", state, width)
		}
		browser.screenshot(t, fmt.Sprintf("%s-%d", state, width))
	}
}
