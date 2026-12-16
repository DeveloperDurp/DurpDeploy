//go:build e2e && packagebrowser

package api_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/verification"
)

func TestVerificationPollingBrowserE2E(t *testing.T) {
	// Given: a terminal deployment and the stale verification state from a read.
	f := newVerificationE2E(t)
	configureBashVerification(t, f, "echo healthy")
	deployment := verificationDeploy(t, f,
		verificationRelease(t, f, "browser-poll"))
	f.completion(t, deployment.ID, events.DeploymentSucceeded)
	setVerificationPollingState(t, f, deployment.ID, "pending")
	browser := startPackageBrowser(t)
	var cookie struct{ Success bool }
	browser.call(t, "Network.setCookie", map[string]any{
		"name": "session", "value": f.session, "url": f.baseURL,
		"httpOnly": true,
	}, &cookie)
	if !cookie.Success {
		t.Fatal("browser session was not established")
	}
	browser.call(t, "Page.navigate", map[string]string{
		"url": fmt.Sprintf("%s/deployments/%d", f.baseURL, deployment.ID),
	}, &struct{}{})
	const card = `document.querySelector('[hx-get$="/verification"]')`
	browser.wait(t, `document.readyState === 'complete' && window.htmx && `+
		card+`?.getAttribute('hx-trigger') === 'every 3s'`)
	browser.evaluate(t, "document.fonts.ready.then(() => true)")
	capture := func(status string) {
		for _, width := range []int{375, 768, 1280} {
			browser.call(
				t,
				"Emulation.setDeviceMetricsOverride",
				map[string]any{
					"width":             width,
					"height":            900,
					"deviceScaleFactor": 1,
					"mobile":            false,
				},
				&struct{}{},
			)
			browser.wait(
				t,
				"document.documentElement.scrollWidth <= innerWidth",
			)
			browser.evaluate(t, `new Promise(resolve => {
 requestAnimationFrame(() => requestAnimationFrame(() => resolve(true)));
})`)
			browser.screenshot(
				t,
				fmt.Sprintf("verification-poll-%s-%d", status, width),
			)
		}
	}
	capture("pending")
	// When: the authoritative check becomes terminal after the page loaded.
	setVerificationPollingState(t, f, deployment.ID, "succeeded")
	// Then: HTMX polling updates the status without a navigation or reload.
	browser.wait(t, card+`?.getAttribute('hx-trigger') === 'none' && `+
		card+`.innerText.includes('succeeded')`)
	capture("succeeded")
}

func TestVerificationRollbackBrowserE2E(t *testing.T) {
	// Given: the real web/API server and installed browser harness.
	f := newVerificationE2E(t)
	f.completionTimeout = time.Minute
	browser := startPackageBrowser(t)
	setSession := func(session string) {
		var cookie struct{ Success bool }
		browser.call(t, "Network.setCookie", map[string]any{
			"name": "session", "value": session, "url": f.baseURL,
			"httpOnly": true,
		}, &cookie)
		if !cookie.Success {
			t.Fatal("browser session was not established")
		}
	}
	setSession(f.session)
	capture := func(name, path, predicate string) {
		browser.call(
			t,
			"Page.navigate",
			map[string]string{"url": f.baseURL + path},
			&struct{}{},
		)
		browser.wait(
			t,
			"document.readyState === 'complete' && window.Alpine && ("+predicate+")",
		)
		for _, width := range []int{375, 768, 1280} {
			browser.call(
				t,
				"Emulation.setDeviceMetricsOverride",
				map[string]any{
					"width":             width,
					"height":            900,
					"deviceScaleFactor": 1,
					"mobile":            false,
				},
				&struct{}{},
			)
			browser.wait(
				t,
				"document.documentElement.scrollWidth <= innerWidth",
			)
			browser.evaluate(t, `new Promise(resolve => {
 window.scrollTo(0, 0);
 requestAnimationFrame(() => requestAnimationFrame(() => resolve(true)));
})`)
			browser.screenshot(
				t,
				fmt.Sprintf("verification-%s-%d", name, width),
			)
		}
	}
	capture(
		"environment-new",
		"/environments/new",
		"document.querySelector('[name=verification_type]') !== null && "+
			"document.getElementById('verification-help').textContent.includes('fixed server container')",
	)
	editPath := fmt.Sprintf("/environments/%d/edit", f.environment.ID)
	capture(
		"environment-edit",
		editPath,
		"document.querySelector('[name=verification_type]') !== null",
	)
	// When: the operator configures verification through the actual HTMX form.
	browser.evaluate(t, `(() => {
 const form = document.querySelector('form[hx-put]');
 window.environmentFormBeforeSave = form;
 form.querySelector('[name=verification_type]').value = 'bash';
 form.querySelector('[name=verification_target]').value = 'echo browser-verified';
 form.querySelector('[name=verification_timeout_seconds]').value = '30';
 form.requestSubmit(); return true;
})()`)
	browser.wait(
		t,
		"document.querySelector('form[hx-put]') !== window.environmentFormBeforeSave && document.querySelector('[name=verification_type]').value === 'bash'",
	)
	configured := string(
		f.api(
			t,
			"GET",
			fmt.Sprintf("/api/v1/environments/%d", f.environment.ID),
			nil,
			200,
		),
	)
	if !strings.Contains(configured, "browser-verified") {
		t.Fatal("browser form did not save verification")
	}
	capture(
		"environment-bash",
		editPath,
		"document.querySelector('[name=verification_type]').value === 'bash'",
	)
	addRollbackHealthCheck(t, f)
	v1 := verificationRelease(t, f, "browser-v1")
	releasePath := fmt.Sprintf("/projects/%d/releases/%d", f.project.ID, v1.ID)
	capture(
		"release-unused",
		releasePath,
		"document.querySelector('form[action$=refresh]') !== null",
	)
	first := verificationDeploy(t, f, v1)
	f.completion(t, first.ID, events.DeploymentSucceeded)
	deployPartialRollbackCandidate(t, f, v1)
	seen, err := f.h.repo.Queries.ListDeploymentLogsByDeployment(
		t.Context(),
		first.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	var before int64
	for _, log := range seen {
		if log.StepName.String == verification.LogStepName &&
			!log.StepIndex.Valid {
			before = log.ID
			break
		}
	}
	if before == 0 {
		t.Fatal("expected a cursor before the verification output")
	}
	firstPath := fmt.Sprintf("/deployments/%d", first.ID)
	browser.navigateBackTest(
		t,
		fmt.Sprintf("%s%s?before=%d", f.baseURL, firstPath, before),
	)
	browser.wait(t, `document.querySelector('a[href$="#deployment-messages"]')`)
	browser.evaluate(
		t,
		`document.querySelector('a[href$="#deployment-messages"]').click(); true`,
	)
	browser.waitBackTestURL(t, f.baseURL+firstPath+"#deployment-messages")
	browser.wait(
		t,
		`document.querySelector('#deployment-messages[open]').innerText.includes('browser-verified')`,
	)
	capture(
		"release-used",
		releasePath,
		"document.querySelector('form[action$=refresh]') !== null && !document.body.innerText.includes('snapshot is immutable')",
	)
	steps, err := f.h.repo.Queries.ListStepsByProject(t.Context(), f.project.ID)
	if err != nil || len(steps) != 2 {
		t.Fatalf("project steps=%+v error=%v", steps, err)
	}
	f.api(t, "PUT", fmt.Sprintf("%s/steps/%d", f.base(), steps[0].ID),
		map[string]any{
			"name":            "Deploy",
			"script_body":     "echo refreshed-release-step",
			"interpreter":     "bash",
			"container_image": "harbor.durp.info/dockerhub/library/bash:5.2",
		}, 200)
	// When: the operator refreshes a deployed release through the HTMX form.
	browser.evaluate(t, `(() => {
 window.confirm = () => true;
 document.querySelector('form[action$=refresh]').requestSubmit();
 return true;
})()`)
	browser.wait(
		t,
		"document.body.innerText.includes('refreshed-release-step')",
	)
	capture("release-refreshed", releasePath,
		"document.body.innerText.includes('refreshed-release-step')")
	// Then: the refreshed release and the original deployment have distinct steps.
	historical, err := f.h.repo.Queries.ListDeploymentSteps(
		t.Context(),
		first.ID,
	)
	if err != nil || len(historical) != 3 ||
		historical[0].ScriptBody != steps[0].ScriptBody {
		t.Fatalf("historical steps=%+v error=%v", historical, err)
	}
	capture(
		"succeeded",
		fmt.Sprintf("/deployments/%d", first.ID),
		"document.querySelector('[aria-live=polite]').innerText.includes('succeeded')",
	)
	configureBashVerification(
		t,
		f,
		"echo browser-verification-failed; exit 1",
	)
	v2 := verificationRelease(t, f, "browser-v2")
	second := verificationDeploy(t, f, v2)
	f.completion(t, second.ID, events.DeploymentFailed)
	capture(
		"failed",
		fmt.Sprintf("/deployments/%d", second.ID),
		"document.querySelector('[aria-live=polite]').innerText.includes('failed')",
	)
	rollbackPath := fmt.Sprintf("/deployments/%d/rollback", second.ID)
	capture(
		"latest-rollback-action",
		fmt.Sprintf("/deployments/%d", second.ID),
		fmt.Sprintf(
			`document.querySelector('#deployment-actions a[href=%q]')`,
			rollbackPath,
		),
	)
	capture(
		"stale-rollback-action",
		fmt.Sprintf("/deployments/%d", first.ID),
		fmt.Sprintf(
			`document.querySelector('#deployment-actions a[href=%q]')?.textContent.includes('Rollback from')`,
			rollbackPath,
		),
	)
	capture(
		"rollback-confirmation",
		rollbackPath,
		fmt.Sprintf(
			`document.querySelector('[name=target_deployment_id]')?.value === %q`,
			fmt.Sprint(first.ID),
		),
	)
	if string(
		browser.evaluate(
			t,
			"document.body.innerText.includes('browser-v1') && document.body.innerText.includes('browser-v2')",
		),
	) != "true" {
		t.Fatal("confirmation omitted exact versions")
	}
	browser.evaluate(
		t,
		`document.querySelector('main a[x-data="backNavigation"]').click(); true`,
	)
	browser.waitBackTestURL(
		t,
		fmt.Sprintf("%s/deployments/%d", f.baseURL, first.ID),
	)
	browser.wait(
		t,
		`document.querySelector('#deployment-actions a').textContent.includes('Rollback from')`,
	)
	// A direct preview can have a blank browser entry without app history.
	browser.call(
		t,
		"Page.navigate",
		map[string]string{"url": "about:blank"},
		&struct{}{},
	)
	browser.navigateBackTest(t, f.baseURL+rollbackPath)
	browser.evaluate(
		t,
		`document.querySelector('main a[data-back-in-app]').click(); true`,
	)
	browser.waitBackTestURL(
		t,
		fmt.Sprintf("%s/deployments/%d", f.baseURL, second.ID),
	)

	// Then: a viewer can inspect the deployment but sees no rollback submit form.
	viewer := seedAPIUser(t, f.h.repo, "browser-viewer@example.test", "viewer")
	if err := f.h.repo.Queries.AddProjectMember(
		t.Context(),
		db.AddProjectMemberParams{
			ProjectID: f.project.ID,
			UserID:    viewer.ID,
			Role:      "deployer",
		},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.Queries.CreateSession(
		t.Context(),
		db.CreateSessionParams{
			ID:        "verification-browser-viewer",
			UserID:    viewer.ID,
			CsrfToken: f.csrf,
			ExpiresAt: 4102444800,
		},
	); err != nil {
		t.Fatal(err)
	}
	setSession("verification-browser-viewer")
	capture(
		"viewer-rollback",
		rollbackPath,
		"document.body.innerText.includes('Viewers cannot')",
	)
	if string(
		browser.evaluate(
			t,
			"document.querySelector('[name=target_deployment_id]') === null",
		),
	) != "true" {
		t.Fatal("viewer sees rollback form")
	}
	setSession(f.session)

	// And: lifecycle and approval states are visible before submission.
	var lifecycle struct{ ID int64 }
	if err := json.Unmarshal(
		f.api(
			t,
			"POST",
			"/api/v1/lifecycles",
			map[string]string{"name": "Browser lifecycle"},
			201,
		),
		&lifecycle,
	); err != nil {
		t.Fatal(err)
	}
	f.api(
		t,
		"PUT",
		f.base(),
		map[string]any{"name": f.project.Name, "lifecycle_id": lifecycle.ID},
		200,
	)
	capture(
		"rollback-blocked",
		rollbackPath,
		"document.body.innerText.includes('not part of the lifecycle')",
	)
	var stage struct{ ID int64 }
	if err := json.Unmarshal(
		f.api(
			t,
			"POST",
			fmt.Sprintf("/api/v1/lifecycles/%d/stages", lifecycle.ID),
			map[string]any{
				"environment_id":    f.environment.ID,
				"sort_order":        1,
				"requires_approval": true,
			},
			201,
		),
		&stage,
	); err != nil {
		t.Fatal(err)
	}
	capture(
		"rollback-approval",
		rollbackPath,
		"document.body.innerText.includes('Approval is required')",
	)
	f.api(
		t,
		"PATCH",
		fmt.Sprintf("/api/v1/lifecycles/%d/stages/%d", lifecycle.ID, stage.ID),
		map[string]bool{"requires_approval": false},
		200,
	)
	configureBashVerification(t, f, "echo browser-rollback-verified")
	capture(
		"rollback-ready",
		rollbackPath,
		"document.querySelector('[name=target_deployment_id]') !== null",
	)
	// When: the user confirms through the browser's native form submission.
	browser.wire.events = nil
	browser.evaluate(
		t,
		"setTimeout(() => document.querySelector('form[action$=rollback]').requestSubmit(), 100); true",
	)
	if err := browser.wire.waitEvent(
		"Page.frameStoppedLoading",
		browser.session,
	); err != nil {
		t.Fatal(err)
	}
	browser.wait(t, `/^\/deployments\/[0-9]+$/.test(location.pathname)`)
	var latest db.Deployment
	var currentPath string
	if err := json.Unmarshal(
		browser.evaluate(t, "location.pathname"),
		&currentPath,
	); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(
		f.api(t, "GET", "/api/v1"+currentPath, nil, 200),
		&latest,
	); err != nil {
		t.Fatal(err)
	}
	// The rollback runs real containers. Give it the same deadline as v1 and v2.
	f.completion(t, latest.ID, events.DeploymentSucceeded)
	browser.wait(t, fmt.Sprintf(
		`location.pathname === '/deployments/%d' && document.body.innerText.includes('browser-rollback-verified')`,
		latest.ID,
	))
	rollbackLogs := string(
		f.api(t, "GET", "/api/v1"+currentPath+"/logs", nil, 200),
	)
	if !strings.Contains(rollbackLogs, "deployment-step-complete") ||
		strings.Contains(rollbackLogs, "refreshed-release-step") {
		t.Fatal("rollback did not execute the original deployment steps")
	}
	capture(
		"rolled-back",
		fmt.Sprintf("/deployments/%d", latest.ID),
		"document.querySelector('[aria-live=polite]').innerText.includes('succeeded')",
	)
	capture(
		"rollback-unavailable",
		rollbackPath,
		"document.body.innerText.includes('Rollback unavailable')",
	)
}
