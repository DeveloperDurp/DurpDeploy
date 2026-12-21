//go:build e2e && packagebrowser

package api_test

import (
	"testing"
)

func TestSwaggerNavigationBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)
	b.navigateBackTest(t, f.baseURL+"/api/swagger/index.html")
	b.wait(
		t,
		`window.ui && document.querySelector('#app-navbar')?._x_dataStack?.length && document.querySelector('#swagger-ui .opblock')`,
	)
	if string(
		b.evaluate(
			t,
			`document.querySelectorAll('#app-navbar').length === 1 && !!document.querySelector('#app-navbar [data-account-menu]') && !document.querySelector('#api-theme-toggle')`,
		),
	) != "true" {
		t.Fatal("documentation does not share the signed-in navigation")
	}
	if string(
		b.evaluate(
			t,
			`['Bearer token','Basic token'].every(value => window.ui.getConfigs().requestInterceptor({headers:{Authorization:value}}).headers.Authorization === value) && window.ui.getConfigs().requestInterceptor({headers:{Authorization:'raw-token'}}).headers.Authorization === 'Bearer raw-token'`,
		),
	) != "true" {
		t.Fatal("shared layout broke Swagger authorization normalization")
	}
	b.wait(t, `document.documentElement.dataset.theme === 'mocha'`)
	if string(
		b.evaluate(
			t,
			`!document.querySelector('#app-navbar [aria-label="Toggle theme"]') && !!document.querySelector('#app-navbar [data-account-menu] a[href="/settings/profile"]')`,
		),
	) != "true" {
		t.Fatal("signed-in navbar must move theme toggle into Profile")
	}
	f.api(
		t,
		"PUT",
		"/api/v1/users/me/preferences",
		map[string]string{"theme": "light"},
		200,
	)
	b.navigateBackTest(t, f.baseURL+"/api/swagger/index.html")
	b.wait(t, `window.ui && document.documentElement.dataset.theme === 'light'`)
	b.captureNavigation(t, "swagger-shared-navigation")
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 1, "mobile": true,
	}, &struct{}{})
	b.evaluate(
		t,
		`document.querySelector('#app-navbar [data-mobile-nav] > summary').click(); true`,
	)
	b.wait(t, `document.querySelector('#app-navbar [data-mobile-nav]').open`)
	b.evaluate(
		t,
		`document.querySelector('#app-navbar [data-mobile-nav] a[href="/projects"]').click(); true`,
	)
	b.waitBackTestURL(t, f.baseURL+"/projects")
	b.wait(t, `window.ui === undefined`)
	b.evaluate(t, `history.back(); true`)
	b.waitBackTestURL(t, f.baseURL+"/api/swagger/index.html")
	b.wait(t, `window.ui && document.querySelector('#swagger-ui .opblock')`)
	b.evaluate(t, `history.forward(); true`)
	b.waitBackTestURL(t, f.baseURL+"/projects")
	b.wait(
		t,
		`!document.querySelector('#swagger-ui') && window.ui === undefined`,
	)
	if string(
		b.evaluate(
			t,
			`document.querySelectorAll('#app-navbar').length === 1 && !document.querySelector('#swagger-ui')`,
		),
	) != "true" {
		t.Fatal("navigation out of documentation left the old page behind")
	}
	b.evaluate(
		t,
		`document.querySelector('#app-navbar a[href="/api/swagger/index.html"]').click(); true`,
	)
	b.waitBackTestURL(t, f.baseURL+"/api/swagger/index.html")
	b.wait(t, `window.ui && document.querySelector('#swagger-ui .opblock')`)
	b.evaluate(
		t,
		`document.querySelector('#app-navbar form[action="/logout"]').requestSubmit(); true`,
	)
	b.wait(t, `location.pathname === '/login'`)
	b.navigateBackTest(t, f.baseURL+"/api/swagger/")
	b.wait(
		t,
		`window.ui && document.querySelector('#app-navbar a[href="/login"]') && !document.querySelector('#app-navbar [data-account-menu]')`,
	)
}
