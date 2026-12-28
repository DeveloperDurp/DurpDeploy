//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"strings"
	"testing"

	"durpdeploy/internal/events"
	"durpdeploy/internal/window"
)

func TestDeploymentWindowsBrowserE2E(t *testing.T) {
	f := newVerificationE2E(t)
	go f.h.runner.ServeQueue(t.Context())
	nameArgoDeployBrowserProject(t, f, "Checkout service")
	f.api(t, "PUT", fmt.Sprintf("/api/v1/environments/%d", f.environment.ID),
		map[string]string{"name": "Production"}, 200)
	createBrowserEnv(t, f, "Staging")
	b := startPackageBrowser(t)
	setArgoDeployBrowserWidth(t, b, 1440)
	b.setBackTestSession(t, f.baseURL, f.session)
	env, project := windowPaths(f)
	url := func(api string) string {
		return f.baseURL + strings.TrimPrefix(api, "/api/v1")
	}

	// Save the default as an administrator, then replace it as a maintainer.
	policy := closedWindow()
	b.navigateBackTest(t, url(env))
	saveWindowForm(t, b, url(env), policy.Windows[0])
	checkWindowPolicy(t, f, env, policy)
	b.navigateBackTest(t, url(env))
	b.screenshot(t, "windows-environment")

	maintainer := seedBrowserRoleSession(t, f, f.project.ID, "maintainer")
	b.setBackTestSession(t, f.baseURL, maintainer)
	b.navigateBackTest(t, url(env))
	b.wait(t, `!document.querySelector("#deployment-windows")`)
	b.navigateBackTest(t, url(project))
	policy.Windows[0].Start, policy.Windows[0].End = "22:00", "02:00"
	saveWindowForm(t, b, url(project), policy.Windows[0])
	checkWindowPolicy(t, f, project, policy)
	b.navigateBackTest(t, url(project))
	b.screenshot(t, "windows-override")
	setArgoDeployBrowserWidth(t, b, 375)
	b.wait(t, `document.documentElement.scrollWidth <= innerWidth`)
	b.screenshot(t, "windows-override-mobile")
	setArgoDeployBrowserWidth(t, b, 1440)
	overview := url(f.base() + "/deployment-windows")
	b.clickBackTest(t)
	b.waitBackTestURL(t, overview)
	b.wait(
		t,
		`document.querySelector('[data-project-subnav] [aria-current="page"]')
		?.textContent.trim() === "Deployment windows" &&
		document.body.innerText.includes("Production") &&
		document.body.innerText.includes("Staging")`,
	)
	b.wait(
		t,
		`document.querySelector('table[aria-label="Deployment windows"]').offsetWidth > 0`,
	)
	b.screenshot(t, "windows-project")
	b.evaluate(
		t,
		`document.querySelector('a[aria-label="Edit deployment windows for Production"]').click(); true`,
	)
	b.waitBackTestURL(t, url(project))
	setArgoDeployBrowserWidth(t, b, 375)
	b.navigateBackTest(t, overview)
	b.wait(t, `document.documentElement.scrollWidth <= innerWidth &&
		document.querySelector('a[aria-label="Open Production"]')?.offsetWidth > 0`)
	b.screenshot(t, "windows-project-mobile")
	b.evaluate(
		t,
		`document.querySelector('a[aria-label="Open Production"]').click(); true`,
	)
	b.waitBackTestURL(t, url(project))
	setArgoDeployBrowserWidth(t, b, 320)
	b.evaluate(t, `document.querySelector('button[name="add"]').click(); true`)
	b.wait(t, `document.querySelector('[name=start_1]')?.offsetWidth > 0 &&
		document.documentElement.scrollWidth <= innerWidth`)
	b.evaluate(
		t,
		`document.querySelector('button[form="deployment-windows"]').click(); true`,
	)
	b.wait(t, `document.querySelector('#deployment-windows [role="alert"]') &&
		document.querySelector('[name=start_0]').value === "22:00"`)
	b.screenshot(t, "windows-validation")
	b.evaluate(
		t,
		`document.querySelector('button[name="remove"][value="1"]').click(); true`,
	)
	b.wait(t, `!document.querySelector('[name=start_1]') &&
		document.querySelector('[name=start_0]')?.value === "22:00"`)
	setArgoDeployBrowserWidth(t, b, 1440)

	release := verificationRelease(t, f, "2.3.1")
	held := verificationDeploy(t, f, release)
	detail := url(checkWindowHold(t, f, held.ID))
	const waiting = `document.body.innerText.includes("Waiting for deployment window")`
	const runNow = `document.querySelector('[hx-post$="/run-now"]')`
	for _, role := range []string{"viewer", "deployer"} {
		session := seedBrowserRoleSession(t, f, f.project.ID, role)
		b.setBackTestSession(t, f.baseURL, session)
		for _, page := range []string{env, project} {
			b.navigateBackTest(t, url(page))
			b.wait(t, `!document.querySelector("#deployment-windows")`)
		}
		b.navigateBackTest(t, url(f.base()+"/deployments"))
		b.wait(t, waiting+" && !"+runNow)
		b.wait(
			t,
			fmt.Sprintf(
				`!!document.querySelector('#deployments-tbody summary') === %t`,
				role == "deployer",
			),
		)
		if role == "deployer" {
			clickDeploymentControl(t, b, "summary")
			b.wait(
				t,
				`document.querySelector('[hx-post*="/cancel"]')?.offsetWidth > 0`,
			)
		}
		b.navigateBackTest(t, detail)
		b.screenshot(t, "windows-"+role)
		b.wait(t, waiting+" && !"+runNow)
		b.wait(
			t,
			fmt.Sprintf(`!!document.querySelector("#deployment-cancel") === %t`,
				role == "deployer"),
		)
	}
	b.evaluate(t, `document.querySelector("#deployment-cancel").click(); true`)
	b.confirmAction(t, "Cancel deployment #")
	waitVerificationStatus(t, f, held.ID, "cancelled")

	b.setBackTestSession(t, f.baseURL, f.session)
	held = verificationDeploy(t, f, release)
	b.navigateBackTest(t, f.baseURL+"/deployments")
	b.wait(t, waiting+" && "+runNow)
	checkDeploymentActions(t, b)
	setArgoDeployBrowserWidth(t, b, 1440)
	b.navigateBackTest(t, url(checkWindowHold(t, f, held.ID)))
	b.wait(t, waiting+" && "+runNow)
	b.screenshot(t, "windows-detail")
	b.evaluate(t, runNow+".click(); true")
	b.confirmAction(t, "Run deployment #")
	f.completion(t, held.ID, events.DeploymentSucceeded)
	b.wait(t, "!"+runNow)

	// Verify list cancellation refreshes the row and keeps the list open.
	held = verificationDeploy(t, f, release)
	b.navigateBackTest(t, f.baseURL+"/deployments")
	row := fmt.Sprintf(
		`document.querySelector('[data-deployment-id="%d"]')`,
		held.ID,
	)
	cancel := row + `?.querySelector('[hx-post*="/cancel"]')`
	b.wait(t, cancel)
	clickDeploymentControl(t, b, "summary")
	clickDeploymentControl(t, b, `[hx-post*="/cancel"]`)
	b.confirmAction(t, "Cancel deployment #")
	waitVerificationStatus(t, f, held.ID, "cancelled")
	b.wait(t, row+`?.innerText.toLowerCase().includes("cancelled")`)

	held = verificationDeploy(t, f, release)
	b.navigateBackTest(t, f.baseURL+"/deployments")
	b.wait(t, waiting+" && "+runNow)
	clickDeploymentControl(t, b, "summary")
	clickDeploymentControl(t, b, `[hx-post$="/run-now"]`)
	b.confirmAction(t, "Run deployment #")
	f.completion(t, held.ID, events.DeploymentSucceeded)
	b.wait(t, "!"+runNow)
}

func checkDeploymentActions(t *testing.T, b *packageBrowser) {
	t.Helper()
	const runNow = `document.querySelector('[hx-post$="/run-now"]')`
	b.screenshot(t, "windows-list")
	clickDeploymentControl(t, b, "summary")
	b.wait(t, runNow+`?.offsetWidth > 0`)
	b.screenshot(t, "windows-actions")
	b.evaluate(t, runNow+".focus(); true")
	b.call(t, "Input.dispatchKeyEvent", map[string]any{
		"type": "keyDown", "key": "Escape", "code": "Escape", "windowsVirtualKeyCode": 27,
	}, &struct{}{})
	b.wait(t, `!document.querySelector('#deployments-tbody details[open]') &&
		document.activeElement.matches('#deployments-tbody summary')`)
	b.evaluate(t, `document.querySelector('.page-header button').click(); true`)
	b.wait(t, `!document.querySelector('.deployments-compact')`)
	b.screenshot(t, "windows-list-expanded")
	b.evaluate(t, `document.querySelector('.page-header button').click(); true`)
	b.wait(t, `document.querySelector('.deployments-compact')`)
	setArgoDeployBrowserWidth(t, b, 375)
	b.wait(t, `document.documentElement.scrollWidth <= innerWidth`)
	b.screenshot(t, "windows-list-mobile")
	clickDeploymentControl(t, b, "summary")
	b.wait(
		t,
		runNow+`?.offsetHeight >= 44 && document.documentElement.scrollWidth <= innerWidth`,
	)
	b.screenshot(t, "windows-actions-mobile")
	clickDeploymentControl(t, b, `[hx-post$="/run-now"]`)
	b.wait(t, `document.querySelector('#rerun-confirmation:modal [autofocus]')`)
	b.evaluate(
		t,
		`document.querySelector('#rerun-confirmation [autofocus]').click(); true`,
	)
	b.wait(t, `document.activeElement.matches('#deployments-tbody summary') &&
		!document.querySelector('#deployments-tbody details[open]')`)
}

// Use pointer events to catch the card link covering a menu control.
func clickDeploymentControl(t *testing.T, b *packageBrowser, selector string) {
	t.Helper()
	var point struct{ X, Y float64 }
	decodeStepLogTest(t, b.evaluate(t, fmt.Sprintf(`(() => {
		const el = document.querySelector(%q);
		const rect = el.getBoundingClientRect();
		return {X: rect.x + rect.width / 2, Y: rect.y + rect.height / 2};
	})()`, "#deployments-tbody "+selector)), &point)
	for _, kind := range []string{"mousePressed", "mouseReleased"} {
		b.call(t, "Input.dispatchMouseEvent", map[string]any{
			"type": kind, "x": point.X, "y": point.Y, "button": "left", "clickCount": 1,
		}, &struct{}{})
	}
}

func saveWindowForm(
	t *testing.T,
	b *packageBrowser,
	page string,
	w window.Window,
) {
	t.Helper()
	b.wait(
		t,
		fmt.Sprintf(
			`document.querySelector("#deployment-windows")?.action === %q`,
			page,
		),
	)
	b.evaluate(t, `(() => {
		const mode = document.querySelector('#deployment-windows [name=mode]');
		mode.value = "custom";
		mode.dispatchEvent(new Event("change", {bubbles:true}));
	})()`)
	b.wait(t, `document.querySelector('[name=start_0]')?.offsetWidth > 0`)
	b.evaluate(t, fmt.Sprintf(`(() => {
		const form = document.querySelector('#deployment-windows');
		for (const day of form.querySelectorAll("[name=days_0]")) {
			if (day.checked !== (day.value === "%d")) day.labels[0].click();
		}
		form.elements.start_0.value = %q;
		form.elements.end_0.value = %q;
		document.querySelector('button[form="deployment-windows"]').click();
		return true;
	})()`, w.Days[0], w.Start, w.End))
	b.wait(
		t,
		fmt.Sprintf(
			`location.href === %q && document.readyState === "complete"`,
			page+"?saved=1",
		),
	)
}
