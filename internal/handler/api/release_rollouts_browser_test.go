//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"github.com/stretchr/testify/require"
)

func TestReleaseRolloutBrowserE2E(t *testing.T) {
	f := newProjectGroupsE2E(t)
	f.project = seedProject(t, f.h.repo)
	f.environment = seedEnv(t, f.h.repo)
	f.api(t, "PUT", fmt.Sprintf("/api/v1/environments/%d", f.environment.ID),
		map[string]string{"name": "Dev"}, 200)
	rf := setupRolloutE2EFixture(t, f, true)

	rf.api(t, "POST", rf.base()+"/steps", map[string]any{
		"name":             "Promote web step",
		"script_body":      "echo browser-rollout-ok",
		"execution_target": "local",
		"container_image":  "harbor.durp.info/dockerhub/library/bash:5.2",
	}, 201)
	direct := verificationRelease(t, f, "1.9.0")
	if dir := os.Getenv("ROLLOUT_SCREENSHOT_DIR"); dir != "" {
		t.Setenv("DURPDEPLOY_PACKAGE_UI_EVIDENCE", dir)
	}
	b := startPackageBrowser(t)
	b.setBackTestSession(t, rf.baseURL, rf.session)
	click := func(selector string) {
		t.Helper()
		b.evaluate(
			t,
			fmt.Sprintf(`document.querySelector(%q).click(); true`, selector),
		)
	}
	waitState := func(state string) {
		t.Helper()
		b.wait(t, fmt.Sprintf(
			`document.querySelector('#rollout-status-panel')?.dataset.rolloutState === %q`,
			state,
		))
	}
	const deploymentReady = `location.pathname.startsWith('/deployments/') && !!document.querySelector('#status-badge')`
	resize := func(width int) {
		t.Helper()
		b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": width, "height": 900, "deviceScaleFactor": 1, "mobile": false,
		}, &struct{}{})
	}
	resize(1280)

	project := fmt.Sprintf("%s/projects/%d", rf.baseURL, rf.project.ID)
	for i, env := range []string{"Dev", "Staging", "Production"} {
		b.navigateBackTest(t, project)
		b.wait(t, fmt.Sprintf(
			`document.querySelector('#project-detail .page-header [data-promote-release-button]')?.innerText === %q`,
			"Promote to "+env,
		))
		if i == 1 {
			b.wait(
				t,
				`document.querySelector('#project-subnav-rollouts').offsetWidth > 0`,
			)
			b.screenshot(t, "06-manual-promotion")
		}
		click(`[data-promote-release-button]`)
		b.wait(t, `(() => {
			const dlg = document.querySelector('dialog[open]');
			return Boolean(dlg && dlg.querySelector('[data-confirm-promote]') && parseFloat(getComputedStyle(dlg).opacity) >= 0.99);
		})()`)
		if i == 0 {
			b.wait(
				t,
				"document.activeElement.matches('dialog[open] button[autofocus]')",
			)
			b.screenshot(t, "01-promote-release-modal")
		}
		b.evaluate(
			t,
			`window.navigationHead = document.head; document.querySelector('[data-confirm-promote]').click(); true`,
		)
		b.wait(t, deploymentReady)
		b.checkNavigationHead(t, "project promotion")
		var id int64
		_, err := fmt.Sscanf(
			string(b.evaluate(t, "location.pathname")),
			`"/deployments/%d"`,
			&id,
		)
		require.NoError(t, err)
		dep, err := f.h.repo.Queries.GetDeployment(t.Context(), id)
		require.NoError(t, err)
		require.Equal(t, direct.ID, dep.ReleaseID)
		require.Equal(
			t,
			[]int64{rf.environment.ID, rf.staging.ID, rf.prodEnvID}[i],
			dep.EnvironmentID,
		)
		if env == "Production" {
			require.Equal(t, "pending_approval", dep.Status)
			b.screenshot(t, "10-deployment-approval")
			b.evaluate(
				t,
				`window.approvalOpener = document.querySelector('button[hx-post$="/approve"]');
				window.approvalOpener.click();
				document.addEventListener('htmx:beforeSwap', e => {
					if (e.detail.target.id === 'status-badge') setTimeout(() => window.polledDuringApproval = true, 90);
				}); true`,
			)
			b.wait(
				t,
				`document.querySelector('#rerun-confirmation:modal [data-confirm-submit]')?.innerText === "Approve deployment"`,
			)
			b.screenshot(t, "18-approve-deployment")
			b.wait(t, "window.polledDuringApproval")
			b.wait(
				t,
				`document.querySelector('#rerun-confirmation:modal p')?.innerText.includes('Release 1.9.0 in Production.')`,
			)
			require.Equal(t, "true", string(b.evaluate(
				t, "window.approvalOpener.isConnected",
			)), "status poll replaced the confirmation button")
			b.confirmAction(t, fmt.Sprintf("Approve deployment #%d", id))
		}
		waitDeploymentStatus(t, f, id, "succeeded")
	}
	deps, err := f.h.repo.Queries.ListDeploymentsByRelease(
		t.Context(), direct.ID,
	)
	require.NoError(t, err)
	require.Len(t, deps, 3)
	require.Contains(
		t,
		string(rf.api(t, "GET", rf.base()+"/rollouts", nil, 200)),
		`"rollouts":[]`,
	)

	// Start a tracked rollout explicitly. Continue only from its own page.
	start := func(id, firstEnvID int64) {
		t.Helper()
		b.navigateBackTest(t, fmt.Sprintf("%s/releases/%d", project, id))
		b.screenshot(t, "13-release-rollout-link")
		b.evaluate(
			t,
			`window.navigationHead = document.head; document.querySelector('[data-release-rollout]').click(); true`,
		)
		b.wait(
			t,
			fmt.Sprintf(
				`document.querySelector('#rollout-release-id')?.value === "%d"`,
				id,
			),
		)
		b.checkNavigationHead(t, "starting from a specific release")
		b.wait(t, fmt.Sprintf(
			`new FormData(document.querySelector('#rollout-create')).get('expected_environment_id') === "%d"`,
			firstEnvID,
		))
		require.Equal(t, "true", string(b.evaluate(
			t,
			`document.querySelector('[data-promote-submit]').click();
			['#rollout-release-id', '#rollout-restart', '#rollout-note', '[data-promote-submit]']
				.every(selector => document.querySelector(selector).disabled)`,
		)), "prevent preview changes from interrupting a rollout start")
		b.wait(
			t,
			`location.pathname.includes('/rollouts/') && !!document.querySelector('#rollout-status-panel')`,
		)
		b.checkNavigationHead(t, "starting a rollout")
	}
	rel := verificationRelease(t, f, "2.0.0")
	start(rel.ID, f.environment.ID)
	original := string(b.evaluate(t, "location.pathname"))
	advance := func(env string, capture bool) {
		t.Helper()
		b.wait(t, fmt.Sprintf(
			`location.pathname === %s && document.querySelector('[data-rollout-resume]')?.innerText === %q`,
			original,
			"Continue to "+env,
		))
		if capture {
			b.screenshot(t, "11-manual-continue")
		}
		require.Equal(t, "true", string(b.evaluate(
			t,
			`document.querySelector('[data-rollout-resume]').click();
			!!document.querySelector('#rollout-status-panel form [data-disabled-by-htmx]')`,
		)), "preserve in-flight rollout controls during polling")
	}
	advance("Staging", true)
	advance("Production", false)
	b.wait(
		t,
		`!!document.querySelector('[data-rollout-approve-stage="3"]') && document.querySelectorAll('[data-rollout-redeploy]').length === 2`,
	)
	for _, width := range []int{375, 768, 1280} {
		resize(width)
		require.Equal(t, "true", string(b.evaluate(t, `(() => {
			const stage = document.querySelector('[data-rollout-stage="3"]');
			const env = stage.querySelector('[data-stage-environment]');
			const approve = stage.querySelector('button');
			return env.innerText === 'Production' && env.offsetWidth > 0 &&
				env.scrollWidth <= env.clientWidth && stage.scrollWidth <= stage.clientWidth &&
				approve.getAttribute('aria-label').includes('Production') &&
				approve.getBoundingClientRect().right <= innerWidth &&
				document.querySelector('[data-rollout-next]').innerText.includes('administrator');
		})()`)), "stage content at width %d", width)
	}
	b.screenshot(t, "02-rollout-awaiting-approval")
	b.evaluate(
		t,
		`document.querySelector('[data-rollout-approve-stage]').focus();
		window.pollCount = 0;
		document.addEventListener('htmx:afterRequest', e => {
			if (e.detail.elt.id === 'rollout-status-panel') window.pollCount++;
		}); true`,
	)
	b.wait(t, `window.pollCount > 0`)
	require.Equal(
		t,
		"true",
		string(
			b.evaluate(
				t,
				`document.activeElement.matches('[data-rollout-approve-stage]')`,
			),
		),
	)
	b.checkNavigationHead(t, "continuing a rollout")

	// Start another rollout to reproduce a skipped prefix with a pending gate.
	click(`[data-rollout-cancel]`)
	b.wait(
		t,
		`document.querySelector('#rerun-confirmation:modal [data-confirm-submit].btn-error')`,
	)
	b.screenshot(t, "20-cancel-rollout")
	b.confirmAction(t, "Stop rollout")
	waitState("cancelled")
	start(rel.ID, rf.prodEnvID)
	original = string(b.evaluate(t, "location.pathname"))
	b.wait(
		t,
		`!!document.querySelector('[data-rollout-approve-stage="3"]') && document.querySelectorAll('[data-rollout-stage-state="skipped"] [data-rollout-redeploy]').length === 2`,
	)
	b.screenshot(t, "08-redeploy-skipped")
	b.wait(
		t,
		`document.querySelector('#stage-logs-1').textContent.trim().startsWith('Inspect') &&
		document.querySelector('#stage-logs-1 .sr-only')?.textContent.includes('Dev')`,
	)
	for _, stage := range []string{"1", "3"} {
		b.evaluate(t, fmt.Sprintf(`
			window.navigationHead = document.head;
			document.querySelector('[data-rollout-stage="%s"] a.btn').click(); true`, stage))
		b.wait(t, deploymentReady)
		b.checkNavigationHead(t, "opening rollout logs")
		b.evaluate(t, `history.back(); true`)
		b.wait(
			t,
			`!!document.querySelector('[data-rollout-approve-stage="3"]') && !document.querySelector('.htmx-settling')`,
		)
	}

	// Restart from Dev and require fresh promotions and a new Production gate.
	oldApproval := string(
		b.evaluate(
			t,
			`document.querySelector('[data-rollout-approve-stage="3"]').form.action`,
		),
	)
	click(`[data-rollout-redeploy="1"]`)
	b.wait(
		t,
		`document.querySelector('#rerun-confirmation:modal p')?.innerText.includes('Redeploy Dev')`,
	)
	b.screenshot(t, "14-redeploy-confirmation")
	click(`#rerun-confirmation [autofocus]`)
	b.wait(t, `document.activeElement.matches('[data-rollout-redeploy="1"]')`)
	b.evaluate(t, `document.activeElement.click(); true`)
	b.confirmAction(t, "pending approval")
	b.wait(
		t,
		`document.querySelector('[data-rollout-stage="2"]')?.dataset.rolloutStageState === 'waiting' && !document.querySelector('[data-rollout-approve-stage]')`,
	)
	// A paused rollout must not take over the project's release picker.
	unusedRelease := verificationRelease(t, f, "2.0.1")
	b.wait(t, `!!document.querySelector('[data-rollout-resume]')`)
	b.navigateBackTest(t, project)
	b.wait(
		t,
		`document.querySelector('[data-promotion-release]')?.innerText.includes('2.0.1') && document.querySelector('[data-promote-release-button]')?.innerText === 'Promote to Dev' &&
			document.querySelector('[data-active-rollout]')?.pathname === `+original,
	)
	b.screenshot(t, "09-project-releases")
	selectRelease := func(id int64) {
		t.Helper()
		b.evaluate(
			t,
			fmt.Sprintf(
				`document.querySelector('[data-promotion-release]').click();
			document.querySelector('details a[href$="?release_id=%d"]').click(); true`,
				id,
			),
		)
		b.wait(t, fmt.Sprintf(
			`document.querySelector('#project-detail .page-header a[href*="/deploy?"]')?.search === "?release_id=%d"`,
			id,
		))
	}
	selectRelease(unusedRelease.ID)
	selectRelease(rel.ID)
	b.wait(
		t,
		`document.querySelector('[data-promotion-release]')?.innerText.includes('2.0.0') && document.querySelector('[data-promote-release-button]')?.innerText === 'Promote to Production'`,
	)
	require.Equal(t, "false", string(b.evaluate(
		t,
		`Array.from(document.querySelectorAll('[data-environment-release-update]')).some(el => el.innerText.includes('2.0.1'))`,
	)))
	b.screenshot(t, "15-selected-release")
	click(`#project-subnav-rollouts`)
	b.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('#rollout-release-id')?.value === "%d" &&
		!document.querySelector('[data-promote-submit]') && document.querySelector('[data-existing-rollout]')?.pathname === %s`,
			rel.ID,
			original,
		),
	)
	b.wait(
		t,
		`!document.querySelector('#rollout-note').offsetWidth && !document.querySelector('#rollout-restart').offsetWidth`,
	)
	b.screenshot(t, "19-existing-rollout")
	click(`[data-existing-rollout]`)
	advance("Staging", false)
	advance("Production", false)
	b.wait(
		t,
		`!!document.querySelector('[data-rollout-approve-stage="3"]') && document.querySelector('[data-rollout-approve-stage="3"]').form.action !== `+oldApproval,
	)

	// Refresh the page completely and verify rollout progress is preserved!
	rolloutID := strings.Trim(
		string(
			b.evaluate(
				t,
				`document.querySelector('#rollout-status-panel').dataset.rolloutId`,
			),
		),
		`"`,
	)
	rolloutURL := fmt.Sprintf(
		"%s/projects/%d/rollouts/%s", rf.baseURL, rf.project.ID, rolloutID,
	)
	b.navigateBackTest(t, rolloutURL)
	b.wait(
		t,
		`document.querySelector('#rollout-status-panel')?.dataset.rolloutState === 'awaiting_approval' && Boolean(document.querySelector('[data-rollout-approve-stage="3"]'))`,
	)

	// Approve stage 3 directly from the rollout status page -> completes!
	b.evaluate(t, `(() => {
		window.navigationHead = document.head;
		document.querySelector('[data-rollout-approve-stage="3"]').click();
		return true;
	})()`)
	b.confirmAction(t, "to Production")
	// Follow the parent rollout link after approval.
	b.wait(
		t,
		`location.pathname.includes('/deployments/') && !!document.querySelector('#status-badge')`,
	)
	b.checkNavigationHead(t, "approving a deployment")
	b.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('[data-parent-rollout]')?.href === %q`,
			rolloutURL,
		),
	)
	b.screenshot(t, "16-return-to-rollout")
	click(`[data-parent-rollout]`)
	waitState("succeeded")
	b.screenshot(t, "03-rollout-succeeded")

	// Verify the restart preview never submits a deployment or exposes a note.
	b.navigateBackTest(
		t, fmt.Sprintf("%s/projects/%d/rollouts", rf.baseURL, rf.project.ID),
	)
	b.wait(
		t,
		`document.body.innerText.includes('2.0.0') && document.body.innerText.includes('Succeeded')`,
	)
	b.screenshot(t, "04-rollouts-list")
	b.evaluate(
		t,
		fmt.Sprintf(
			`const picker = document.querySelector('#rollout-release-id');
		picker.value = '%d'; picker.dispatchEvent(new Event('change', {bubbles:true})); true`,
			rel.ID,
		),
	)
	b.wait(
		t,
		`document.querySelector('#rollout-guidance')?.innerText.includes('already succeeded') &&
		!document.querySelector('#rollout-preview input') && document.querySelector('[data-promote-submit]').disabled`,
	)
	click(`#rollout-restart`)
	b.wait(
		t,
		`document.querySelector('#rollout-preview')?.innerText.includes('Starts in Dev.') && document.querySelector('#rollout-preview').innerText.includes('run again')`,
	)
	b.screenshot(t, "17-restart-preview")

	// Exercise authorized web UI Pause, Resume, and Cancel controls on a new rollout.
	rf.api(t, "POST", rf.base()+"/steps", map[string]any{
		"name":             "Pause test wait",
		"script_body":      "sleep 2 && echo pause-step-ok",
		"execution_target": "local",
		"container_image":  "harbor.durp.info/dockerhub/library/bash:5.2",
	}, 201)
	rel2 := verificationRelease(t, f, "2.1.0")
	start(rel2.ID, f.environment.ID)
	b.wait(
		t,
		`location.pathname.includes('/rollouts/') && Boolean(document.querySelector('[data-rollout-pause]'))`,
	)
	// Click Pause -> transitions to paused after stage 1 finishes.
	click(`[data-rollout-pause]`)
	b.wait(
		t,
		`document.querySelector('#rollout-status-panel')?.dataset.rolloutState === 'paused' && Boolean(document.querySelector('[data-rollout-resume]'))`,
	)
	original = string(b.evaluate(t, "location.pathname"))
	// A paused rollout stays reachable after 50 newer rollouts.
	for range 50 {
		_, err := f.h.repo.Queries.CreateReleaseRollout(
			t.Context(),
			db.CreateReleaseRolloutParams{
				ProjectID: rf.project.ID, ReleaseID: rel.ID, Operation: "script",
				State: "cancelled", LifecycleNameSnapshot: "Release promotion",
			},
		)
		require.NoError(t, err)
	}
	b.navigateBackTest(t, project+"/rollouts")
	b.wait(
		t,
		`document.querySelectorAll('tbody tr').length === 50 && !!document.querySelector('a[href$="?offset=50"]')`,
	)
	b.evaluate(
		t,
		`window.navigationHead = document.head;
		document.querySelector('a[href$="?offset=50"]').click(); true`,
	)
	b.wait(
		t,
		`location.search === '?offset=50' && !!document.querySelector('a[href$="?offset=0"]') && document.querySelector('tbody a')?.pathname === `+original,
	)
	b.checkNavigationHead(t, "paging through rollouts")
	b.evaluate(
		t,
		fmt.Sprintf(`document.querySelector('#rollout-release-id').value = "%d";
		document.querySelector('#rollout-release-id').dispatchEvent(new Event('change', {bubbles:true})); true`, unusedRelease.ID),
	)
	b.wait(t, `document.querySelector('[data-promote-submit]:enabled')`)
	// Rejected starts must keep the same rows and URL on older pages.
	b.evaluate(
		t,
		`document.querySelector('#rollout-note').value = 'keep this note';
		document.querySelector('#rollout-restart').checked = true;
		document.querySelector('#rollout-release-id').selectedOptions[0].value = '0';
		document.querySelector('[data-promote-submit]').click(); true`,
	)
	b.wait(
		t,
		`document.querySelector('[data-rollout-error]')?.textContent.includes('Select a release')`,
	)
	require.Equal(t, "true", string(b.evaluate(
		t,
		`location.search === '?offset=50' && document.querySelector('#rollout-note').value === 'keep this note' &&
			document.querySelector('#rollout-restart').checked && document.querySelector('tbody a')?.pathname === `+original,
	)))
	b.checkNavigationHead(t, "rollout validation")
	b.screenshot(t, "12-older-rollouts")
	click(`tbody a`)
	advance("Staging", false)
	b.wait(
		t,
		`document.querySelector('#rollout-status-panel')?.dataset.rolloutState !== 'paused' && Boolean(document.querySelector('[data-rollout-cancel]'))`,
	)
	b.checkNavigationHead(t, "opening and resuming an older rollout")
	// Click Cancel -> transitions rollout to cancelled cleanly.
	click(`[data-rollout-cancel]`)
	b.confirmAction(t, "Stop rollout")
	waitState("cancelled")

	// The setting persists separately from stage 1 auto-deployment.
	editURL := fmt.Sprintf("%s/projects/%d/edit", rf.baseURL, rf.project.ID)
	b.navigateBackTest(t, editURL)
	b.wait(
		t,
		`document.querySelector('#project-auto-promote')?.checked === false`,
	)
	b.evaluate(t, `document.querySelector('#project-auto-promote').click();
		document.querySelector('button[type="submit"][form^="project-form-"]').click(); true`)
	b.wait(t, `!location.pathname.endsWith('/edit')`)
	b.navigateBackTest(t, editURL)
	b.wait(
		t,
		`document.querySelector('#project-auto-promote')?.checked === true && !document.querySelector('#project-auto-deploy-disabled').checked`,
	)
	b.evaluate(
		t,
		`document.querySelector('#project-auto-promote').scrollIntoView({block:'center'}); true`,
	)
	b.screenshot(t, "07-project-auto-promote")

	// Switch session to a viewer and verify read-only rollout page hides write controls.
	_, _, viewer := createUserTokenSession(t, f,
		"browser-viewer@e2e.test", "viewer", rf.project.ID, "viewer")
	b.setBackTestSession(t, rf.baseURL, viewer.cookie)
	b.navigateBackTest(t, rolloutURL)
	b.wait(
		t,
		`Boolean(document.querySelector('[data-rollout-readonly]')) && !document.querySelector('[data-rollout-cancel]') && !document.querySelector('[data-rollout-pause]')`,
	)
	b.screenshot(t, "05-rollout-viewer-readonly")
	b.wait(t, `!document.querySelector('main a[href="/admin/users"]')`)
	b.navigateBackTest(t, project)
	b.wait(
		t,
		`!!document.querySelector('#project-detail') && !document.querySelector('[data-promote-release-button]')`,
	)
}

func (b *packageBrowser) confirmAction(t *testing.T, expected string) {
	t.Helper()
	b.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('#rerun-confirmation:modal #rerun-confirmation-message')?.textContent.includes(%q) &&
			document.activeElement.matches('#rerun-confirmation [autofocus]')`,
			expected,
		),
	)
	b.evaluate(
		t,
		`document.querySelector('#rerun-confirmation [data-confirm-submit]').click(); true`,
	)
}
