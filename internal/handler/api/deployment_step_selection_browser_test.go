//go:build e2e && packagebrowser

package api_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
)

func TestDeploymentStepSelectionBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)

	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "Deploy application",
		"script_body":     "echo BROWSER_STEP1_OK",
		"container_image": stepSelectionBashImage,
	}, 201)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "Optional database migration",
		"script_body":     "echo BROWSER_STEP2_MUST_NOT_RUN",
		"container_image": stepSelectionBashImage,
	}, 201)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":                      "Run health check",
		"script_body":               "echo BROWSER_STEP3_OK",
		"container_image":           stepSelectionBashImage,
		"requires_previous_staging": false,
	}, 201)

	relRaw := f.api(t, "POST", f.base()+"/releases", map[string]any{
		"version": "1.0.0-browser-sel",
	}, 201)
	var rel struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(relRaw, &rel); err != nil {
		t.Fatal(err)
	}

	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 900,
		"deviceScaleFactor": 1, "mobile": false,
	}, &struct{}{})

	deployBaseURL := fmt.Sprintf(
		"%s/projects/%d/deploy",
		f.baseURL, f.project.ID,
	)
	deployURL := fmt.Sprintf("%s?release_id=%d", deployBaseURL, rel.ID)
	b.navigateBackTest(t, deployBaseURL)
	b.wait(
		t,
		`window.Alpine && window.htmx && document.querySelector('#deploy-release') !== null`,
	)
	selectRelease := fmt.Sprintf(`(() => {
		window.__deployReleaseScrollY = window.scrollY;
		const sel = document.querySelector('#deploy-release');
		sel.value = %q;
		sel.dispatchEvent(new Event('change', {bubbles: true}));
		return true;
	})()`, fmt.Sprint(rel.ID))

	// A failed request restores the selector so the same release can be retried.
	b.call(t, "Network.enable", nil, &struct{}{})
	b.call(t, "Network.setBlockedURLs", map[string]any{
		"urls": []string{deployURL},
	}, &struct{}{})
	b.evaluate(t, selectRelease)
	b.wait(t, `document.querySelector('#deploy-release').value === '' &&
document.querySelector('.alert-error')?.textContent.includes('Could not load the release')`)
	b.call(t, "Network.setBlockedURLs", map[string]any{
		"urls": []string{},
	}, &struct{}{})

	// Selecting a release swaps #page-content via HTMX without a full reload.
	b.evaluate(t, selectRelease)
	b.waitBackTestURL(t, deployURL)
	b.wait(
		t,
		`window.Alpine && window.htmx && !document.querySelector('.htmx-settling') &&
document.querySelectorAll('[data-step-checkbox]').length === 3`,
	)
	if string(b.evaluate(
		t,
		`window.__deployReleaseScrollY === window.scrollY`,
	)) != "true" {
		t.Fatal(
			"selecting a release reloaded the page or changed the scroll position",
		)
	}

	// All 3 steps start checked by default.
	if string(b.evaluate(t, `(() => {
		const boxes = [...document.querySelectorAll('[data-step-checkbox]')];
		return boxes.every(box => box.checked) &&
			document.querySelector('[data-step-selection-summary]').textContent.includes('Included (3 of 3)');
	})()`)) != "true" {
		t.Fatal("expected all 3 release steps checked by default with summary")
	}

	// Unchecking Step 1 while Step 2 (requires_previous_staging=true) stays checked
	// shows a live warning AND server-side 422 alert on submit.
	b.evaluate(t, fmt.Sprintf(`(() => {
		const env = document.querySelector('#deploy-environment');
		env.value = %q;
		env.dispatchEvent(new Event('change', {bubbles: true}));
		const step0 = document.querySelector('#deploy-step-0');
		step0.checked = false;
		step0.dispatchEvent(new Event('change', {bubbles: true}));
		return true;
	})()`, fmt.Sprint(f.environment.ID)))
	b.wait(
		t,
		`document.querySelector('[data-step-selection-warning]')?.textContent.includes('Optional database migration')`,
	)

	// Submitting invalid selection is rejected by server (422) and shows error alert.
	const submitDeploy = `document.querySelector('[data-step-selection]').closest('form').requestSubmit(); true`
	b.evaluate(t, submitDeploy)
	b.wait(
		t,
		`document.querySelector('.alert-error')?.textContent.includes('requires staging files')`,
	)

	// Re-check Step 1 and exclude Step 2 (Optional database migration) on a fresh
	// deploy page so the partial-selection form screenshot is clean.
	b.navigateBackTest(t, deployURL)
	b.wait(t, `window.Alpine && window.htmx &&
document.querySelectorAll('[data-step-checkbox]').length === 3`)
	b.evaluate(t, fmt.Sprintf(`(() => {
		const env = document.querySelector('#deploy-environment');
		env.value = %q;
		env.dispatchEvent(new Event('change', {bubbles: true}));
		const step1 = document.querySelector('#deploy-step-1');
		step1.checked = false;
		step1.dispatchEvent(new Event('change', {bubbles: true}));
		return true;
	})()`, fmt.Sprint(f.environment.ID)))
	b.wait(t, `(() => {
		const text = document.querySelector('[data-step-selection-summary]')?.textContent || '';
		return text.includes('Included (2 of 3)') && text.includes('Optional database migration');
	})()`)
	b.screenshot(t, "step-selection-deploy-form")

	// Refresh the release while the form is open with a partial selection.
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "New release step",
		"script_body":     "echo BROWSER_NEW_STEP_MUST_NOT_RUN",
		"container_image": stepSelectionBashImage,
	}, 201)
	f.api(
		t,
		"POST",
		fmt.Sprintf("%s/releases/%d/refresh", f.base(), rel.ID),
		nil,
		200,
	)
	b.evaluate(t, submitDeploy)
	b.wait(
		t,
		`document.querySelector('.alert-error')?.textContent.includes('release snapshot changed') &&
document.querySelectorAll('[data-step-checkbox]').length === 4 &&
!document.querySelector('[data-step-checkbox]:checked')`,
	)
	b.screenshot(t, "step-selection-stale-release")
	b.evaluate(t, submitDeploy)
	b.wait(
		t,
		`document.querySelector('.alert-error')?.textContent.includes('select at least one release step')`,
	)
	b.evaluate(t, `(() => {
		for (const index of [0, 2]) {
			document.getElementById('deploy-step-' + index).click();
		}
		return true;
	})()`)

	// Submit valid partial selection and verify deployment detail view.
	b.evaluate(t, submitDeploy)
	b.wait(
		t,
		`location.pathname.startsWith('/deployments/') && document.querySelector('[data-deployment-step-selection]')`,
	)

	deps, err := f.h.repo.Queries.ListDeployments(t.Context())
	if err != nil || len(deps) == 0 {
		t.Fatalf("expected created deployment: %v", err)
	}
	f.completion(t, deps[0].ID, events.DeploymentSucceeded)

	// Reload detail page after completion to verify final badges and zero output
	// for the excluded step.
	b.navigateBackTest(
		t,
		fmt.Sprintf("%s/deployments/%d", f.baseURL, deps[0].ID),
	)
	b.wait(
		t,
		`document.querySelector('[data-deployment-step-selection]')?.textContent.includes('Partial selection')`,
	)
	if string(b.evaluate(t, `(() => {
		const panel1 = document.querySelector('details[data-step-index="1"]');
		return panel1 && panel1.textContent.includes('Skipped (excluded)') &&
			panel1.textContent.includes('excluded from this deployment');
	})()`)) != "true" {
		t.Fatal("expected Step 2 panel to display Skipped (excluded)")
	}
	b.screenshot(t, "step-selection-deployment-detail")

	// Verify logs prove Step 2 never ran.
	logs := deploymentLogText(t, f, deps[0].ID)
	if !strings.Contains(logs, "BROWSER_STEP1_OK") ||
		!strings.Contains(logs, "BROWSER_STEP3_OK") ||
		strings.Contains(logs, "BROWSER_STEP2_MUST_NOT_RUN") ||
		strings.Contains(logs, "BROWSER_NEW_STEP_MUST_NOT_RUN") {
		t.Fatalf("unexpected browser deployment logs:\n%s", logs)
	}

	// Verify viewer role sees forbidden page on /projects/{id}/deploy.
	viewer := seedAPIUser(
		t,
		f.h.repo,
		"browser-sel-viewer@example.com",
		"viewer",
	)
	if err := f.h.repo.Queries.AddProjectMember(
		t.Context(),
		db.AddProjectMemberParams{
			ProjectID: f.project.ID, UserID: viewer.ID, Role: "viewer",
		},
	); err != nil {
		t.Fatal(err)
	}
	viewerSession := memberRoleSession(t, f.h, viewer.ID)
	b.setBackTestSession(t, f.baseURL, viewerSession)
	b.navigateBackTest(t, deployURL)
	b.wait(
		t,
		`!document.querySelector('[data-step-selection]') && document.querySelector('[data-permission-denial]') !== null`,
	)
}

func TestDeploymentStepSelectionAnsibleCheckModePreservationBrowserE2E(
	t *testing.T,
) {
	f, definition, _, _ := newAnsibleE2E(t)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "Prepare",
		"script_body":     "echo PREP_OK",
		"container_image": stepSelectionBashImage,
	}, 201)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "Dependent migrate",
		"script_body":     "echo MIGRATE_SKIP",
		"container_image": stepSelectionBashImage,
	}, 201)
	falseVal := false
	definition.RequiresPreviousStaging = &falseVal
	f.api(t, "POST", f.base()+"/steps", definition, 201)

	relRaw := f.api(t, "POST", f.base()+"/releases", map[string]any{
		"version": "1.0.0-ansible-sel",
	}, 201)
	var rel struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(relRaw, &rel); err != nil {
		t.Fatal(err)
	}

	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)
	deployURL := fmt.Sprintf(
		"%s/projects/%d/deploy?release_id=%d",
		f.baseURL, f.project.ID, rel.ID,
	)
	b.navigateBackTest(t, deployURL)
	b.wait(t, `window.Alpine && window.htmx &&
document.querySelectorAll('[data-step-checkbox]').length === 3 &&
document.querySelector('[name=ansible_check_mode]') !== null`)

	// Check Ansible check mode, enter a note, and create an invalid selection
	// (uncheck Step 1 while dependent Step 2 stays checked).
	b.evaluate(t, fmt.Sprintf(`(() => {
		const env = document.querySelector('#deploy-environment');
		env.value = %q;
		env.dispatchEvent(new Event('change', {bubbles: true}));
		const check = document.querySelector('[name=ansible_check_mode]');
		check.checked = true;
		const note = document.querySelector('#deploy-note');
		note.value = 'keep-check-mode';
		const step0 = document.querySelector('#deploy-step-0');
		step0.checked = false;
		step0.dispatchEvent(new Event('change', {bubbles: true}));
		document.querySelector('[data-step-selection]').closest('form').requestSubmit();
		return true;
	})()`, fmt.Sprint(f.environment.ID)))

	// 422 response swaps the form in place and MUST preserve ansible_check_mode
	// and note while displaying the validation alert.
	b.wait(t, `(() => {
		const alert = document.querySelector('.alert-error');
		const check = document.querySelector('[name=ansible_check_mode]');
		const note = document.querySelector('#deploy-note');
		return alert && alert.textContent.includes('requires staging files') &&
			check && check.checked && note && note.value === 'keep-check-mode';
	})()`)

	// Correct the selection IN PLACE without navigating, and resubmit.
	b.evaluate(t, `(() => {
		const step0 = document.querySelector('#deploy-step-0');
		const step1 = document.querySelector('#deploy-step-1');
		step0.checked = true;
		step0.dispatchEvent(new Event('change', {bubbles: true}));
		step1.checked = false;
		step1.dispatchEvent(new Event('change', {bubbles: true}));
		document.querySelector('[data-step-selection]').closest('form').requestSubmit();
		return true;
	})()`)
	b.wait(
		t,
		`location.pathname.startsWith('/deployments/') && document.querySelector('[data-deployment-step-selection]')`,
	)

	deps, err := f.h.repo.Queries.ListDeployments(t.Context())
	if err != nil || len(deps) != 1 {
		t.Fatalf("expected 1 created deployment, got %d (err=%v)",
			len(deps), err)
	}
	if !deps[0].AnsibleCheckMode.Valid || deps[0].AnsibleCheckMode.Int64 != 1 {
		t.Fatalf("expected preserved ansible_check_mode=1, got %+v",
			deps[0].AnsibleCheckMode)
	}
	if !deps[0].Note.Valid || deps[0].Note.String != "keep-check-mode" {
		t.Fatalf("expected preserved note, got %+v", deps[0].Note)
	}
	steps, err := f.h.repo.Queries.ListDeploymentSteps(t.Context(), deps[0].ID)
	if err != nil || len(steps) != 3 ||
		steps[0].Included != 1 || steps[1].Included != 0 || steps[2].Included != 1 {
		t.Fatalf("unexpected persisted steps after in-place fix: %+v (err=%v)",
			steps, err)
	}
}
