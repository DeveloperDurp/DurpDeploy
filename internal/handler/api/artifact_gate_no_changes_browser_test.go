//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"testing"
)

func TestArtifactGateNoChangesBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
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

	// 1. Verify the toggle on /templates/new as well.
	browser.call(t, "Page.navigate", map[string]string{
		"url": f.baseURL + "/templates/new",
	}, &struct{}{})
	browser.wait(
		t,
		`document.querySelector('#template-review-format')?._x_model`,
	)
	browser.evaluate(t, `(() => {
		const sel = document.querySelector('#template-review-format');
		sel.value = 'terraform';
		sel.dispatchEvent(new Event('change', { bubbles: true }));
		return true;
	})()`)
	browser.wait(
		t,
		`!document.querySelector('#template-skip-no-changes').disabled &&
			document.body.innerText.includes('opentofu_plan_exit_code')`,
	)
	browser.evaluate(t, `(() => {
		const cb = document.querySelector('#template-skip-no-changes');
		cb.checked = true;
		cb.dispatchEvent(new Event('change', { bubbles: true }));
		return true;
	})()`)
	browser.screenshot(t, "artifact-no-change-template-form")

	// Create a release that requires manual approval for all Terraform plans.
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
		`(() => {
			const select = document.querySelector('[name="approval_review_format"]');
			return select?._x_model && !select.closest('.htmx-added, .htmx-settling');
		})()`,
	)

	// Open the Network and artifact approval disclosure and verify toggle
	// visibility tracks the Terraform review format.
	planScript := fmt.Sprintf(
		`printf 'browser-no-change-plan' > "$DURPDEPLOY_STAGE_DIR/tfplan" && printf '%%s' '%s' > "$DURPDEPLOY_STAGE_DIR/review.json"`,
		tfNoChangePlanJSON,
	)
	fillStep := fmt.Sprintf(`(() => {
		const form = document.querySelector('[name="approval_review_format"]').form;
		const details = form.querySelector('details');
		if (details) details.open = true;
		form.querySelector('input[name="name"]').value = 'Terraform plan';
		form.querySelector('input[name="container_image"]').value = %q;
		const script = form.querySelector('textarea[name="script_body"]');
		script.value = %q;
		script.dispatchEvent(new Event('input', { bubbles: true }));
		form.querySelector('input[name="approval_artifact_path"]').value = 'tfplan';
		form.querySelector('input[name="approval_review_path"]').value = 'review.json';
		const format = form.querySelector('select[name="approval_review_format"]');
		format.value = 'terraform';
		format.dispatchEvent(new Event('change', { bubbles: true }));
		return true;
	})()`, e2eBashImage(), planScript)
	browser.evaluate(t, fillStep)
	browser.wait(
		t,
		`!document.querySelector('[name="skip_approval_when_no_changes"]').disabled &&
			document.querySelector('[data-step-add-form]').innerText.includes('opentofu_plan_exit_code')`,
	)
	browser.evaluate(
		t,
		`document.querySelector('[data-step-add-form]').requestSubmit()`,
	)
	browser.wait(t, `!document.querySelector('#step-edit-dialog').open &&
		document.querySelector('[data-step-action="edit"]') &&
		!document.querySelector('.htmx-settling')`)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "Terraform apply",
		"container_image": e2eBashImage(),
		"script_body":     `test "$(cat "$DURPDEPLOY_APPROVED_DIR/tfplan")" = browser-no-change-plan && echo applied-ok`,
	}, 201)
	release := verificationRelease(t, f, "browser-no-change")

	// Change only the checkbox on the saved step.
	browser.evaluate(
		t,
		`document.querySelector('[data-step-action="edit"]').click()`,
	)
	browser.wait(t, `document.querySelector('#step-edit-dialog').open &&
		document.querySelector('[data-step-edit-form] [name="skip_approval_when_no_changes"]:enabled:not(:checked)') &&
		!document.querySelector('.htmx-settling')`)
	browser.evaluate(
		t,
		`(() => {
			const cb = document.querySelector('[name="skip_approval_when_no_changes"]');
			cb.click();
			cb.scrollIntoView({ block: 'center', behavior: 'instant' });
			return true;
		})()`,
	)
	browser.screenshot(t, "artifact-no-change-step-form")
	browser.evaluate(
		t,
		`document.querySelector('[name="approval_review_format"]').form.requestSubmit()`,
	)
	browser.wait(
		t,
		`!document.querySelector('#step-edit-dialog').open &&
			document.querySelector('#step-list')?.textContent.includes('Terraform plan')`,
	)

	browser.navigateBackTest(t, fmt.Sprintf("%s/projects/%d/releases/%d",
		f.baseURL, f.project.ID, release.ID))
	const snapshot = `document.querySelector('[data-release-step-snapshot]')?.innerText`
	const enabled = `.includes('Skip approval when the Terraform plan has no changes')`
	browser.wait(
		t,
		snapshot+`.includes('This step requires approval for every Terraform plan')`,
	)
	confirmArgoBrowserAction(t, browser, `form[action$="/refresh"] button`)
	browser.wait(
		t,
		snapshot+enabled+` && !document.querySelector('.htmx-settling')`,
	)
	browser.evaluate(
		t,
		`document.querySelector('a[href*="/deploy?release_id="]').click()`,
	)
	browser.wait(
		t,
		`document.querySelector('[data-step-selection]')?.innerText`+enabled,
	)
	browser.evaluate(t, fmt.Sprintf(`(() => {
		const env = document.querySelector('#deploy-environment');
		env.value = %q;
		env.dispatchEvent(new Event('change', {bubbles: true}));
		env.form.requestSubmit();
	})()`, fmt.Sprint(f.environment.ID)))

	// Verify the deployment page shows Approval skipped: no changes and no
	// human approver or decision buttons.
	browser.waitFor(
		t,
		`document.querySelector('[data-artifact-auto-approved]')?.innerText.includes('Approval skipped: no changes')`,
		f.completionTimeout,
	)
	browser.wait(
		t,
		`document.querySelector('#status-badge')?.innerText.includes('succeeded')`,
	)
	if string(browser.evaluate(
		t,
		`document.querySelector('section[aria-label="Artifact approval"]').innerText.includes('Approved by user #')`,
	)) != "false" {
		t.Fatal(
			"deployment page displayed a human approver for an automatic skip",
		)
	}
	if string(browser.evaluate(
		t,
		`Boolean(document.querySelector('form[action$="/approve"]'))`,
	)) != "false" {
		t.Fatal("approve button remained visible after automatic skip")
	}
	browser.screenshot(t, "artifact-no-change-approved")
}
