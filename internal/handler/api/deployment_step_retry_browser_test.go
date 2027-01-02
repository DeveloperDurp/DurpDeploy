//go:build e2e && packagebrowser

package api_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"durpdeploy/internal/events"
)

func TestDeploymentStepRetryStagingBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	source := deployStepRetryStagingExample(t, f)
	browser := startPackageBrowser(t)
	browser.setStepLogSession(t, f.baseURL, f.session)
	address := fmt.Sprintf("%s/deployments/%d", f.baseURL, source.ID)
	browser.openStepLogPage(t, address)
	browser.wait(
		t,
		`Boolean(document.querySelector('summary [data-step-retry-btn="1"]')?.getClientRects().length)`,
	)
	browser.evaluate(t, `(() => {
		window.confirm = () => true;
		document.querySelector('summary [data-step-retry-btn="1"]').click();
		return true;
	})()`)
	browser.wait(
		t,
		`Boolean(document.querySelector('[data-step-retry-parent]'))`,
	)
	browser.wait(
		t,
		`document.body.textContent.includes('STAGED_INPUT=original')`,
	)
	if string(
		browser.evaluate(
			t,
			`document.body.textContent.includes('PRODUCER_RAN')`,
		),
	) != "false" {
		t.Fatal("retry unexpectedly executed the producer step")
	}
}

func TestDeploymentStepRetryBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	pinnedImage := e2ePinnedBashImage()
	browser := startPackageBrowser(t)

	var cookie struct {
		Success bool `json:"success"`
	}
	browser.call(
		t,
		"Network.setCookie",
		map[string]any{
			"name":     "session",
			"value":    f.session,
			"url":      f.baseURL,
			"httpOnly": true,
		},
		&cookie,
	)
	if !cookie.Success {
		t.Fatal("session cookie rejected")
	}

	browser.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width":             1280,
		"height":            900,
		"deviceScaleFactor": 1,
		"mobile":            false,
	}, &struct{}{})

	// Seed Step A (brief sleep so browser watches live SSE transition to failed)
	// and Step B via API, then create independent Step C through the web UI.
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "Prepare config",
		"container_image": pinnedImage,
		"network_mode":    "none",
		"script_body":     `sleep 2 && echo "STEP_A_DONE" && touch "$DURPDEPLOY_STAGE_DIR/step_a_ran"`,
	}, 201)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "Publish package",
		"container_image": pinnedImage,
		"network_mode":    "none",
		"script_body":     `echo "STEP_B_DONE"`,
	}, 201)

	projectURL := fmt.Sprintf(
		"%s/projects/%d/steps-page",
		f.baseURL,
		f.project.ID,
	)
	browser.call(
		t,
		"Page.navigate",
		map[string]string{"url": projectURL},
		&struct{}{},
	)
	browser.wait(
		t,
		`document.querySelector('[hx-get$="/steps/new"]') && window.htmx && document.readyState==='complete'`,
	)
	browser.evaluate(
		t,
		`document.querySelector('[hx-get$="/steps/new"]').click()`,
	)
	browser.wait(
		t,
		`document.querySelector('input[type="checkbox"][name="requires_previous_staging"]') && document.readyState==='complete'`,
	)

	// Switch to remote agent target, wait for Alpine to disable the local-only
	// fieldset, then confirm requires_previous_staging inputs remain enabled.
	browser.evaluate(t, `(() => {
		const cb = document.querySelector('input[type="checkbox"][name="requires_previous_staging"]');
		const target = cb.form.querySelector('select[name="execution_target"]');
		target.value = 'agent';
		target.dispatchEvent(new Event('change', { bubbles: true }));
		return true;
	})()`)
	browser.wait(
		t,
		`Boolean(document.querySelector('fieldset[x-show*="executionTarget"]')?.disabled)`,
	)
	if string(browser.evaluate(t, `(() => {
		const cb = document.querySelector('input[type="checkbox"][name="requires_previous_staging"]');
		const fallback = cb.form.querySelector('input[type="hidden"][name="requires_previous_staging"]');
		const enabledForAgent = !cb.matches(':disabled') && !fallback.matches(':disabled');
		const target = cb.form.querySelector('select[name="execution_target"]');
		target.value = 'local';
		target.dispatchEvent(new Event('change', { bubbles: true }));
		return enabledForAgent;
	})()`)) != "true" {
		t.Fatal(
			"requires_previous_staging inputs were disabled under remote agent target",
		)
	}
	browser.wait(
		t,
		`!document.querySelector('fieldset[x-show*="executionTarget"]')?.disabled`,
	)

	stepCScript := `if [ -f "$DURPDEPLOY_STAGE_DIR/step_a_ran" ]; then echo "STEP_C_FAILED_FIRST"; exit 1; fi; echo "STEP_C_SUCCEEDED_RETRY"`
	fillStepC := fmt.Sprintf(`(() => {
		const cb = document.querySelector('input[type="checkbox"][name="requires_previous_staging"]');
		const form = cb.form;
		form.querySelector('input[name="name"]').value = 'Smoke check';
		form.querySelector('input[name="container_image"]').value = %q;
		const script = form.querySelector('textarea[name="script_body"]');
		script.value = %q;
		script.dispatchEvent(new Event('input', { bubbles: true }));
		cb.checked = false;
		cb.dispatchEvent(new Event('change', { bubbles: true }));
		cb.scrollIntoView({ block: 'center', behavior: 'instant' });
		return true;
	})()`, pinnedImage, stepCScript)
	browser.evaluate(t, fillStepC)
	browser.screenshot(t, "step-retry-step-form")
	browser.evaluate(
		t,
		`document.querySelector('input[type="checkbox"][name="requires_previous_staging"]').form.requestSubmit()`,
	)
	browser.wait(t, `document.body.innerText.includes('Smoke check')`)

	// Create release and deploy -> navigate immediately BEFORE failure so the
	// browser watches live SSE transition and receives the Retry step button via
	// HTMX out-of-band swap without reloading the page.
	rel := verificationRelease(t, f, "browser-step-retry-1")
	source := verificationDeploy(t, f, rel)

	sourceURL := fmt.Sprintf("%s/deployments/%d", f.baseURL, source.ID)
	browser.call(
		t,
		"Page.navigate",
		map[string]string{"url": sourceURL},
		&struct{}{},
	)
	// Assert initial render is still in-flight (not failed, no Retry button yet),
	// proving Retry step arrives via live HTMX OOB swap without reloading.
	browser.wait(t, `Boolean(document.querySelector('#status-badge'))`)
	if string(browser.evaluate(
		t,
		`!document.querySelector('#status-badge').innerText.includes('failed') && !document.querySelector('[data-step-retry-btn="2"]')`,
	)) != "true" {
		t.Fatal(
			"deployment page was already failed on initial render before live OOB check",
		)
	}
	// HTMX inserts swapped controls before it binds their request handlers.
	browser.wait(t, `(() => {
		const button = document.querySelector('[data-step-retry-btn="2"]');
		return button && !button.closest('.htmx-added, .htmx-settling') &&
			document.querySelector('#status-badge')?.innerText.includes('failed');
	})()`)
	f.completion(t, source.ID, events.DeploymentFailed)
	if string(browser.evaluate(
		t,
		`Boolean(document.querySelector('[data-step-retry-btn="0"]') || document.querySelector('[data-step-retry-btn="1"]'))`,
	)) != "false" {
		t.Fatal("succeeded steps unexpectedly rendered Retry step buttons")
	}
	// The failed step can be retried from its collapsed header after the swap.
	if string(browser.evaluate(t, `(() => {
		const panel = document.querySelector('details[data-step-index="2"]');
		panel.open = false;
		const controls = panel.querySelector('summary > #step-retry-controls-2');
		const button = controls?.querySelector('[data-step-retry-btn="2"]');
		if (!button?.getClientRects().length ||
			controls.previousElementSibling?.textContent.trim() !== 'Failed') return false;
		let confirmed = false;
		window.confirm = () => { confirmed = true; return false; };
		button.click();
		return confirmed && !panel.open;
	})()`)) != "true" {
		t.Fatal(
			"retry button must show confirmation beside Failed with the logs closed",
		)
	}
	browser.screenshot(t, "step-retry-failed-source")

	// Bypass native window.confirm and click Retry step on Step 3.
	browser.evaluate(t, `(() => {
		window.confirm = () => true;
		document.querySelector('[data-step-retry-btn="2"]').click();
		return true;
	})()`)
	browser.wait(
		t,
		fmt.Sprintf(
			`location.pathname !== '/deployments/%d' && location.pathname.startsWith('/deployments/')`,
			source.ID,
		),
	)
	browser.wait(
		t,
		`document.querySelector('#status-badge')?.innerText.includes('succeeded') && document.querySelector('[data-step-retry-parent]')`,
	)

	// Expand Step 3 logs so the retried output is visible in DOM and screenshot.
	browser.evaluate(t, `(() => {
		const d = document.querySelector('details[data-step-index="2"]');
		if (d) d.open = true;
		return true;
	})()`)
	browser.wait(
		t,
		`document.querySelector('details[data-step-index="2"]')?.innerText.includes('STEP_C_SUCCEEDED_RETRY')`,
	)

	// Verify child deployment UI shows parent lineage and Skipped (outside retry) on steps 1 & 2.
	var childCheck struct {
		Banner   string `json:"banner"`
		P0       string `json:"p0"`
		P1       string `json:"p1"`
		P2       string `json:"p2"`
		HasStepA bool   `json:"hasStepA"`
		HasStepB bool   `json:"hasStepB"`
	}
	if err := json.Unmarshal(browser.evaluate(t, `(() => {
		const banner = document.querySelector('[data-step-retry-parent]')?.innerText || '';
		const p0 = document.querySelector('details[data-step-index="0"]')?.innerText || '';
		const p1 = document.querySelector('details[data-step-index="1"]')?.innerText || '';
		const p2 = document.querySelector('details[data-step-index="2"]')?.innerText || '';
		const allText = document.body.textContent || '';
		return {
			banner,
			p0,
			p1,
			p2,
			hasStepA: allText.includes('STEP_A_DONE'),
			hasStepB: allText.includes('STEP_B_DONE'),
		};
	})()`), &childCheck); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(
		childCheck.Banner,
		fmt.Sprintf("Deployment #%d", source.ID),
	) ||
		!strings.Contains(childCheck.P0, "Skipped (outside retry)") ||
		!strings.Contains(childCheck.P1, "Skipped (outside retry)") ||
		!strings.Contains(childCheck.P2, "STEP_C_SUCCEEDED_RETRY") ||
		childCheck.HasStepA ||
		childCheck.HasStepB {
		t.Fatalf("unexpected child deployment page content: %+v", childCheck)
	}
	browser.screenshot(t, "step-retry-child-succeeded")

	// Return to source deployment and confirm original failure & logs remain unchanged
	// and Step retries table lists the succeeded child deployment.
	browser.call(
		t,
		"Page.navigate",
		map[string]string{"url": sourceURL},
		&struct{}{},
	)
	browser.wait(
		t,
		`document.querySelector('[data-step-retry-history]') && document.querySelector('#status-badge')?.innerText.includes('failed')`,
	)
	browser.wait(
		t,
		`Boolean(document.querySelector('summary [data-step-retry-btn="2"]'))`,
	)
	browser.evaluate(t, `(() => {
		const d = document.querySelector('details[data-step-index="2"]');
		if (d) d.open = true;
		return true;
	})()`)
	browser.wait(
		t,
		`document.querySelector('details[data-step-index="2"]')?.innerText.includes('STEP_C_FAILED_FIRST')`,
	)
	var sourceCheck struct {
		History    string `json:"history"`
		HasFailLog bool   `json:"hasFailLog"`
	}
	if err := json.Unmarshal(browser.evaluate(t, `(() => {
		const history = document.querySelector('[data-step-retry-history]')?.innerText || '';
		const body = document.body.innerText;
		return { history, hasFailLog: body.includes('STEP_C_FAILED_FIRST') };
	})()`), &sourceCheck); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sourceCheck.History, "succeeded") ||
		!sourceCheck.HasFailLog {
		t.Fatalf("unexpected source history content: %+v", sourceCheck)
	}
	browser.screenshot(t, "step-retry-source-history")

	// Scoped project detail keeps status polling, retry lineage, and log history
	// URLs inside /projects/{id}/deployments/.
	scopedSource := fmt.Sprintf(
		"%s/projects/%d/deployments/%d",
		f.baseURL,
		f.project.ID,
		source.ID,
	)
	browser.call(
		t,
		"Page.navigate",
		map[string]string{"url": scopedSource},
		&struct{}{},
	)
	browser.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('#status-badge')?.getAttribute('hx-get') === '/deployments/%d/status?project_id=%d' &&
			document.querySelector('[data-step-retry-history] a')?.getAttribute('href')?.startsWith('/projects/%d/deployments/')`,
			source.ID,
			f.project.ID,
			f.project.ID,
		),
	)
	browser.evaluate(
		t,
		`document.querySelector('[data-step-retry-history] a').click(); true`,
	)
	browser.wait(
		t,
		fmt.Sprintf(
			`location.pathname.startsWith('/projects/%d/deployments/') &&
			document.querySelector('[data-step-retry-parent] a')?.getAttribute('href') === '/projects/%d/deployments/%d' &&
			[...document.querySelectorAll('a[href*="?before="]')].every(a => a.pathname === location.pathname) &&
			document.querySelector('#status-badge')?.getAttribute('hx-get')?.endsWith('?project_id=%d')`,
			f.project.ID,
			f.project.ID,
			source.ID,
			f.project.ID,
		),
	)
}

func TestDeploymentStepRetryContinueBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	pinnedImage := e2ePinnedBashImage()
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name": "Step 1", "container_image": pinnedImage,
		"network_mode": "none",
		"script_body":  `set -eu; printf from-step-1 > "$DURPDEPLOY_STAGE_DIR/input"; echo STEP1_RAN`,
	}, 201)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name": "Step 2", "container_image": pinnedImage,
		"network_mode": "none", "requires_previous_staging": true,
		"script_body": `set -eu; printf 'STEP2_GOT=%s\n' "$(cat "$DURPDEPLOY_STAGE_DIR/input")"; echo STEP2_RAN`,
	}, 201)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name": "Step 3 excluded", "container_image": pinnedImage,
		"network_mode": "none", "requires_previous_staging": false,
		"script_body": "echo STEP3_SHOULD_NOT_RUN",
	}, 201)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name": "Step 4", "container_image": pinnedImage,
		"network_mode": "none", "requires_previous_staging": false,
		"script_body": "echo STEP4_RAN",
	}, 201)
	rel := verificationRelease(t, f, "browser-retry-continue-1")
	var relDetail struct {
		StepsSnapshotSHA256 string `json:"steps_snapshot_sha256"`
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"GET",
			fmt.Sprintf("%s/releases/%d", f.base(), rel.ID),
			nil,
			200,
		),
		&relDetail,
	)
	srcID := seedSelectedFailedSource(
		t,
		f,
		rel.ID,
		relDetail.StepsSnapshotSHA256,
		[]int{0, 1, 3},
		0,
		false,
	)
	browser := startPackageBrowser(t)
	browser.setStepLogSession(t, f.baseURL, f.session)
	browser.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	}, &struct{}{})
	browser.openStepLogPage(
		t,
		fmt.Sprintf("%s/deployments/%d", f.baseURL, srcID),
	)
	browser.wait(
		t,
		`Boolean(document.querySelector('[data-step-retry-btn="0"]'))`,
	)
	if string(browser.evaluate(
		t,
		`(document.querySelector('[data-step-retry-btn="0"]').getAttribute('hx-confirm') || '').includes('continue any following scheduled steps')`,
	)) != "true" {
		t.Fatal("retry button confirmation missing continuation wording")
	}
	browser.screenshot(t, "step-retry-continue-source")
	browser.evaluate(t, `(() => {
		window.confirm = () => true;
		document.querySelector('[data-step-retry-btn="0"]').click();
		return true;
	})()`)
	browser.wait(
		t,
		`document.querySelector('#status-badge')?.innerText.includes('succeeded') && document.querySelector('[data-step-retry-parent]')`,
	)
	browser.evaluate(t, `(() => {
		document.querySelectorAll('details[data-step-index]').forEach(d => d.open = true);
		return true;
	})()`)
	browser.wait(
		t,
		`document.body.textContent.includes('STEP1_RAN') && document.body.textContent.includes('STEP4_RAN')`,
	)
	var check struct {
		Banner string `json:"banner"`
		Body   string `json:"body"`
		Step3  string `json:"step3"`
	}
	if err := json.Unmarshal(browser.evaluate(t, `(() => ({
		banner: document.querySelector('[data-step-retry-parent]')?.innerText || '',
		body: document.body.textContent || '',
		step3: document.querySelector('details[data-step-index="2"]')?.innerText || '',
	}))()`), &check); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(check.Banner, "Retry #1") ||
		strings.Contains(check.Banner, "Single-step retry") ||
		!strings.Contains(check.Body, "STEP1_RAN") ||
		!strings.Contains(check.Body, "STEP2_GOT=from-step-1") ||
		!strings.Contains(check.Body, "STEP2_RAN") ||
		strings.Contains(check.Body, "STEP3_SHOULD_NOT_RUN") ||
		!strings.Contains(check.Step3, "Skipped (excluded)") ||
		!strings.Contains(check.Body, "STEP4_RAN") {
		t.Fatalf("unexpected continuation child page: %+v", check)
	}
	browser.screenshot(t, "step-retry-continue-child")
}
