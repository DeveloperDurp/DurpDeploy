//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"strings"
	"testing"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/events"
)

func TestTerraformPlanColorsBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":                   "Terraform plan",
		"container_image":        "harbor.durp.info/dockerhub/library/bash:5.2",
		"approval_artifact_path": "tfplan",
		"approval_review_path":   "review.json",
		"approval_review_format": "terraform",
		"script_body": "echo terraform-plan-ready\n" + waitForLogBrowser + `
printf '\033[1;32m+ added\033[0m neutral\n\033[31m- removed\033[0m\n\033[33m~ modified\033[0m\n'
printf '  + plain-add\n  - plain-remove\n  ~ plain-modify\n  -/+ replacement\n'
printf '\033[32m<img src=x onerror=alert(1)>\033[0m\n'
printf plan > "$DURPDEPLOY_STAGE_DIR/tfplan"
printf '%s' '{"format_version":"1.2","resource_changes":[{"address":"example.add","change":{"actions":["create"],"after":{"message":"<img src=x>","password":"hidden-value"},"after_sensitive":{"password":true}}},{"address":"example.remove","change":{"actions":["delete"],"before":{"message":"old"},"before_sensitive":false}},{"address":"example.modify","change":{"actions":["update"],"before":{"message":"old","secret_token":"rotated-old-secret","unchanged_field":"stays-the-same","nested_long_config_block_for_wrapping_verification":{"very_long_nested_attribute_key_that_must_not_clip_value":"old-wrapped"}},"after":{"message":"new","secret_token":"rotated-new-secret","unchanged_field":"stays-the-same","nested_long_config_block_for_wrapping_verification":{"very_long_nested_attribute_key_that_must_not_clip_value":"old-wrapped","added_long_attribute_key_with_very_long_name_for_layout_check":"visible-after-long-path"}},"before_sensitive":{"secret_token":true},"after_sensitive":{"secret_token":true}}},{"address":"example.noop","change":{"actions":["no-op"],"before":{"keep":"identical"},"after":{"keep":"identical"},"before_sensitive":false,"after_sensitive":false}}]}' > "$DURPDEPLOY_STAGE_DIR/review.json"`,
	}, 201)
	f.api(t, "POST", f.base()+"/steps", map[string]string{
		"name": "Terraform apply", "script_body": "true",
		"container_image": "harbor.durp.info/dockerhub/library/bash:5.2",
	}, 201)
	release := verificationRelease(t, f, "plan-colors")
	b := startPackageBrowser(t)
	b.setStepLogSession(t, f.baseURL, f.session)
	deployment := verificationDeploy(t, f, release)
	address := fmt.Sprintf("%s/deployments/%d", f.baseURL, deployment.ID)
	b.openStepLogPage(t, address)
	b.evaluate(
		t,
		`document.querySelector('[data-step-index="0"]').open = true; true`,
	)
	b.wait(
		t,
		`Alpine.$data(document.querySelector('[x-data^="deploymentStepLogs"]')).source?.readyState === 1 &&
 document.querySelector('[data-step-index="0"]')?.textContent.includes('terraform-plan-ready')`,
	)
	f.resumeLogStep(t, deployment.ID, "Terraform plan")
	const colors = `(() => {
 const logs = document.querySelector('[data-step-index="0"]');
 const has = (cls, text) => [...logs.querySelectorAll('.'+cls)].some(s => s.textContent.includes(text));
 return has('text-success','+ added') && has('text-error','- removed') &&
 has('text-warning','~ modified') && has('text-success','plain-add') &&
 has('text-error','plain-remove') && has('text-warning','plain-modify') &&
 has('text-warning','replacement') && has('font-bold','+ added') &&
 !logs.querySelector('img') && !logs.textContent.includes('\u001b') &&
 [...logs.querySelectorAll('span')].some(s => s.textContent === ' neutral' && !s.className);
})()`
	b.wait(t, colors)
	if string(
		b.evaluate(
			t,
			`Alpine.$data(document.querySelector('[x-data^="deploymentStepLogs"]')).panels[0].live.some(entry => entry.line.includes('+ added'))`,
		),
	) != "true" {
		t.Fatal("color check did not exercise live streamed output")
	}
	f.completion(t, deployment.ID, events.ArtifactAwaitingApproval)
	logs := f.api(t, "GET", fmt.Sprintf(
		"/api/v1/deployments/%d/logs", deployment.ID,
	), nil, 200)
	if !strings.Contains(string(logs), `\u001b[1;32m+ added`) {
		t.Fatal("public log API lost the original terminal colors")
	}
	b.navigateBackTest(t, address)
	b.evaluate(
		t,
		`document.querySelector('[data-step-index="0"]').open = true; true`,
	)
	b.wait(t, colors)
	var review artifact.TerraformReviewResponse
	decodeStepLogTest(
		t,
		f.api(t, "GET", gateAPIPath(deployment.ID)+"/0/review", nil, 200),
		&review,
	)
	if len(review.Resources) != 4 ||
		!strings.Contains(review.Resources[0].After, "[REDACTED]") ||
		strings.Contains(review.Resources[0].After, "hidden-value") ||
		review.Resources[2].ChangedCount != 2 ||
		review.Resources[2].RedactedCount != 1 ||
		review.Resources[2].UnchangedCount != 2 ||
		review.Resources[3].ChangedCount != 0 ||
		review.Resources[3].UnchangedCount != 1 {
		t.Fatalf(
			"public review contract lost diff counts or exposed sensitive values: %+v",
			review.Resources,
		)
	}
	attrMap := func(attrs []artifact.TerraformAttributeChange) map[string]artifact.TerraformAttributeChange {
		out := make(map[string]artifact.TerraformAttributeChange, len(attrs))
		for _, attr := range attrs {
			out[attr.Path] = attr
		}
		return out
	}
	addAttrs := attrMap(review.Resources[0].Attributes)
	if addAttrs["message"].Action != artifact.TerraformAttributeAdd ||
		!strings.Contains(addAttrs["message"].After, "img src=x") ||
		addAttrs["password"].Action != artifact.TerraformAttributeAdd ||
		addAttrs["password"].After != `"[REDACTED]"` {
		t.Fatalf("unexpected add attribute records: %+v", addAttrs)
	}
	removeAttrs := attrMap(review.Resources[1].Attributes)
	if removeAttrs["message"].Action != artifact.TerraformAttributeRemove ||
		removeAttrs["message"].Before != `"old"` {
		t.Fatalf("unexpected remove attribute records: %+v", removeAttrs)
	}
	modAttrs := attrMap(review.Resources[2].Attributes)
	longAddPath := "nested_long_config_block_for_wrapping_verification." +
		"added_long_attribute_key_with_very_long_name_for_layout_check"
	if modAttrs["message"].Action != artifact.TerraformAttributeUpdate ||
		modAttrs["message"].Before != `"old"` ||
		modAttrs["message"].After != `"new"` ||
		modAttrs["secret_token"].Action != artifact.TerraformAttributeRedacted ||
		modAttrs["secret_token"].Value != `"[REDACTED]"` ||
		modAttrs["unchanged_field"].Action != artifact.TerraformAttributeUnchanged ||
		modAttrs["unchanged_field"].Value != `"stays-the-same"` ||
		modAttrs[longAddPath].Action != artifact.TerraformAttributeAdd ||
		modAttrs[longAddPath].After != `"visible-after-long-path"` {
		t.Fatalf("unexpected modify attribute records: %+v", modAttrs)
	}
	noopAttrs := attrMap(review.Resources[3].Attributes)
	if noopAttrs["keep"].Action != artifact.TerraformAttributeUnchanged ||
		noopAttrs["keep"].Value != `"identical"` {
		t.Fatalf("unexpected noop attribute records: %+v", noopAttrs)
	}
	for _, leaked := range []string{"hidden-value", "rotated-old-secret", "rotated-new-secret"} {
		if strings.Contains(fmt.Sprint(review), leaked) {
			t.Fatalf("review exposed sensitive value %q", leaked)
		}
	}
	b.wait(t, `document.querySelector('[data-terraform-review]') !== null`)
	b.evaluate(t, `new Promise(resolve => {
 document.body.addEventListener('htmx:afterSettle', function settled(event) {
  if (!event.target.matches('[data-artifact-gates]')) return;
  document.body.removeEventListener('htmx:afterSettle', settled);
  resolve(true);
 });
})`)
	b.evaluate(
		t,
		`document.querySelector('[data-terraform-review]').open = true; true`,
	)
	b.wait(
		t,
		`document.querySelector('[data-terraform-plan] .badge-success')?.textContent === '+ Add' && document.querySelector('[data-terraform-plan] .badge-error')?.textContent === '− Remove' && document.querySelector('[data-terraform-plan] .badge-warning')?.textContent === '~ Modify'`,
	)
	const defaultDiffState = `(() => {
 const plan = document.querySelector('[data-terraform-plan]');
 const noop = plan.querySelector('[data-terraform-resource-unchanged]');
 const unchanged = plan.querySelector('details[data-terraform-unchanged]');
 const redacted = plan.querySelector('[data-terraform-redacted]');
 const longVal = [...plan.querySelectorAll('pre')].find(p => p.textContent.includes('visible-after-long-path'));
 return plan.querySelectorAll('.border-error').length === 2 &&
  plan.querySelectorAll('.border-success').length === 4 &&
  plan.querySelectorAll('.border-warning').length === 1 &&
  !plan.querySelector('img') &&
  !plan.textContent.includes('hidden-value') &&
  !plan.textContent.includes('rotated-old-secret') &&
  !plan.textContent.includes('rotated-new-secret') &&
  redacted && redacted.innerText.includes('secret_token') &&
  redacted.innerText.includes('masked') &&
  longVal && longVal.getBoundingClientRect().width > 100 &&
  unchanged && !unchanged.open &&
  !plan.innerText.includes('stays-the-same') &&
  noop && getComputedStyle(noop).display === 'none';
})()`
	b.wait(t, defaultDiffState)
	// Toggle unchanged fields via toolbar and via native disclosure sync.
	b.evaluate(
		t,
		`document.querySelector('[data-terraform-toggle-attrs]').click(); true`,
	)
	b.wait(
		t,
		`document.querySelector('[data-terraform-plan]').innerText.includes('stays-the-same') && document.querySelector('[data-terraform-toggle-attrs]').getAttribute('aria-pressed') === 'true'`,
	)
	b.evaluate(
		t,
		`document.querySelector('[data-terraform-toggle-attrs]').click(); true`,
	)
	b.wait(
		t,
		`!document.querySelector('[data-terraform-plan]').innerText.includes('stays-the-same') && document.querySelector('[data-terraform-toggle-attrs]').getAttribute('aria-pressed') === 'false'`,
	)
	b.evaluate(
		t,
		`document.querySelectorAll('details[data-terraform-unchanged]').forEach(d => { d.open = true; }); true`,
	)
	b.wait(
		t,
		`document.querySelector('[data-terraform-toggle-attrs]').getAttribute('aria-pressed') === 'true'`,
	)
	b.evaluate(
		t,
		`document.querySelectorAll('details[data-terraform-unchanged]').forEach(d => { d.open = false; }); true`,
	)
	b.wait(
		t,
		`document.querySelector('[data-terraform-toggle-attrs]').getAttribute('aria-pressed') === 'false'`,
	)
	b.evaluate(
		t,
		`document.querySelector('[data-terraform-toggle-resources]').click(); true`,
	)
	b.wait(
		t,
		`getComputedStyle(document.querySelector('[data-terraform-resource-unchanged]')).display !== 'none'`,
	)
	b.evaluate(
		t,
		`document.querySelector('[data-terraform-toggle-resources]').click(); true`,
	)
	b.wait(t, defaultDiffState)
	b.captureNavigation(t, "terraform-plan-colors", func() {
		b.wait(t, defaultDiffState)
		b.evaluate(
			t,
			`document.querySelector('[data-terraform-plan]').scrollIntoView(); true`,
		)
	})
	b.captureNavigation(t, "terraform-colored-logs", func() {
		b.evaluate(
			t,
			`(() => { const logs = document.querySelector('[data-step-index="0"]'); logs.open = true; logs.scrollIntoView(); return true; })()`,
		)
		b.wait(t, colors)
	})
}
