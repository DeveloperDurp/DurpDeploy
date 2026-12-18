//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"net/http"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
)

func TestLifecycleDeploymentTargetBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	dev := createNamedEnv(t, f, "dev")
	testEnv := createNamedEnv(t, f, "test")
	prod := createNamedEnv(t, f, "prod")

	var lifecycle struct{ ID int64 }
	decodeLifecycleTest(
		t,
		f.api(
			t,
			http.MethodPost,
			"/api/v1/lifecycles",
			map[string]string{"name": "Dev -> Test -> Prod"},
			http.StatusCreated,
		),
		&lifecycle,
	)
	stagesPath := fmt.Sprintf("/api/v1/lifecycles/%d/stages", lifecycle.ID)
	f.api(t, http.MethodPost, stagesPath, map[string]any{
		"environment_id": dev.ID,
		"sort_order":     1,
	}, http.StatusCreated)
	f.api(t, http.MethodPost, stagesPath, map[string]any{
		"environment_id": testEnv.ID,
		"sort_order":     2,
	}, http.StatusCreated)
	f.api(t, http.MethodPost, stagesPath, map[string]any{
		"environment_id":    prod.ID,
		"sort_order":        3,
		"requires_approval": true,
	}, http.StatusCreated)
	f.api(t, http.MethodPut, f.base(), map[string]any{
		"name":         "Lifecycle target demo",
		"lifecycle_id": lifecycle.ID,
	}, http.StatusOK)
	f.api(t, http.MethodPost, f.base()+"/steps", map[string]any{
		"name":            "Print target",
		"script_body":     "echo deployed",
		"interpreter":     "bash",
		"container_image": "harbor.durp.info/dockerhub/library/bash:5.2",
	}, http.StatusCreated)

	var v1, v2 db.Release
	decodeLifecycleTest(
		t,
		f.api(
			t,
			http.MethodPost,
			f.base()+"/releases",
			map[string]string{"version": "1.0.0"},
			http.StatusCreated,
		),
		&v1,
	)
	decodeLifecycleTest(
		t,
		f.api(
			t,
			http.MethodPost,
			f.base()+"/releases",
			map[string]string{"version": "2.0.0"},
			http.StatusCreated,
		),
		&v2,
	)

	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width":             1280,
		"height":            900,
		"deviceScaleFactor": 1,
		"mobile":            false,
	}, &struct{}{})

	deployPath := fmt.Sprintf("%s/projects/%d/deploy", f.baseURL, f.project.ID)

	// Open /deploy without release_id, then pick v1 and verify dev is auto-selected.
	b.navigateBackTest(t, deployPath)
	b.wait(
		t,
		`window.Alpine && document.querySelector('#deploy-environment')?.disabled`,
	)
	b.evaluate(
		t,
		fmt.Sprintf(
			`(() => {
				const select = document.querySelector('#deploy-release');
				select.value = '%d';
				select.dispatchEvent(new Event('change', {bubbles: true}));
				return true;
			})()`,
			v1.ID,
		),
	)
	b.wait(
		t,
		fmt.Sprintf(
			`new URLSearchParams(location.search).get('release_id') === '%d' && `+
				`!document.querySelector('#deploy-environment').disabled && `+
				`document.querySelector('#deploy-environment').value === '%d' && `+
				`document.querySelector('[data-submit-label="deploy-form"]')?.textContent.trim() === 'Deploy'`,
			v1.ID,
			dev.ID,
		),
	)
	b.screenshot(t, "lifecycle-target-dev")

	submitAndSucceed := func(wantEnvID int64, needsApproval bool) {
		t.Helper()
		b.evaluate(
			t,
			`document.querySelector('form[action$="/deploy"] button[type="submit"]').click(); true`,
		)
		b.wait(t, `location.pathname.startsWith('/deployments/')`)
		var page struct{ Items []db.Deployment }
		decodeStepLogTest(
			t,
			f.api(
				t,
				http.MethodGet,
				f.base()+"/deployments",
				nil,
				http.StatusOK,
			),
			&page,
		)
		if len(page.Items) == 0 || page.Items[0].EnvironmentID != wantEnvID {
			t.Fatalf(
				"submitted deployment env = %+v, want %d",
				page.Items,
				wantEnvID,
			)
		}
		dep := page.Items[0]
		if needsApproval {
			if dep.Status != "pending_approval" {
				t.Fatalf(
					"prod deployment status = %q, want pending_approval",
					dep.Status,
				)
			}
			f.api(
				t,
				http.MethodPost,
				fmt.Sprintf("/api/v1/deployments/%d/approve", dep.ID),
				nil,
				http.StatusOK,
			)
		}
		f.completion(t, dep.ID, events.DeploymentSucceeded)
	}

	// Deploy v1 to auto-selected dev without manually changing #deploy-environment.
	submitAndSucceed(dev.ID, false)

	// Next visit for v1 auto-selects test.
	v1URL := fmt.Sprintf("%s?release_id=%d", deployPath, v1.ID)
	b.navigateBackTest(t, v1URL)
	b.wait(
		t,
		fmt.Sprintf(
			`window.Alpine && document.querySelector('#deploy-environment')?.value === '%d' && `+
				`document.querySelector('[data-submit-label="deploy-form"]')?.textContent.trim() === 'Deploy'`,
			testEnv.ID,
		),
	)
	b.screenshot(t, "lifecycle-target-test")
	submitAndSucceed(testEnv.ID, false)

	// Next visit for v1 auto-selects prod and updates button to Request Approval.
	b.navigateBackTest(t, v1URL)
	b.wait(
		t,
		fmt.Sprintf(
			`window.Alpine && document.querySelector('#deploy-environment')?.value === '%d' && `+
				`document.querySelector('[data-submit-label="deploy-form"]')?.textContent.trim() === 'Request Approval'`,
			prod.ID,
		),
	)
	b.screenshot(t, "lifecycle-target-prod")
	submitAndSucceed(prod.ID, true)

	// Once all lifecycle stages are deployed, no environment is preselected.
	b.navigateBackTest(t, v1URL)
	b.wait(
		t,
		`window.Alpine && document.querySelector('#deploy-environment')?.value === '' && `+
			`document.querySelectorAll('#deploy-environment optgroup[data-gate-group="already-deployed"] option').length === 3`,
	)
	b.screenshot(t, "lifecycle-target-all-deployed")

	// Switching the release dropdown to v2 auto-selects dev again.
	b.evaluate(
		t,
		fmt.Sprintf(
			`(() => {
				const select = document.querySelector('#deploy-release');
				select.value = '%d';
				select.dispatchEvent(new Event('change', {bubbles: true}));
				return true;
			})()`,
			v2.ID,
		),
	)
	b.wait(
		t,
		fmt.Sprintf(
			`new URLSearchParams(location.search).get('release_id') === '%d' && `+
				`document.querySelector('#deploy-environment')?.value === '%d'`,
			v2.ID,
			dev.ID,
		),
	)
}

func TestLifecycleDeploymentTargetArgoReleaseSwitchBrowserE2E(t *testing.T) {
	f, stages, v1 := argoPromotionFixture(t)
	var v2 db.Release
	decodeLifecycleTest(
		t,
		f.api(
			t,
			http.MethodPost,
			f.base()+"/releases",
			map[string]string{"version": "2.0.0"},
			http.StatusCreated,
		),
		&v2,
	)

	// Deploy v1 to dev and finish it so v1's next lifecycle target is tst while
	// v2's next lifecycle target is still dev.
	plan := prepareArgoPromotion(t, f, v1.ID, stages[0].environment.ID)
	var devDep db.Deployment
	decodeLifecycleTest(
		t,
		f.api(
			t,
			http.MethodPost,
			f.base()+"/argocd/sync",
			argoPackageInput(plan),
			http.StatusCreated,
		),
		&devDep,
	)
	settleArgoPackage(t, f, devDep, "succeeded")

	b := startPackageBrowser(t)
	setArgoDeployBrowserWidth(t, b, 1280)
	b.setBackTestSession(t, f.baseURL, f.session)

	deployPath := fmt.Sprintf("/projects/%d/deploy", f.project.ID)
	b.navigateBackTest(
		t,
		fmt.Sprintf(
			"%s%s?operation=argocd&release_id=%d",
			f.baseURL,
			deployPath,
			v2.ID,
		),
	)
	waitArgoDeployBrowserForm(t, b, deployPath, v2.ID)
	b.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('#deploy-environment')?.value === '%d' && `+
				`document.querySelector('form[action$="/deploy"]')?.dataset.environmentAutoSelected === 'true'`,
			stages[0].environment.ID,
		),
	)

	// Switching from auto-selected dev on v2 to v1 must not carry environment_id
	// and must auto-select tst.
	selectArgoDeployBrowserField(t, b, argoDeployRelease, v1.ID)
	waitArgoDeployBrowserForm(t, b, deployPath, v1.ID)
	b.wait(
		t,
		fmt.Sprintf(
			`!new URLSearchParams(location.search).has('environment_id') && `+
				`document.querySelector('#deploy-environment')?.value === '%d' && `+
				`document.querySelector('form[action$="/deploy"]')?.dataset.environmentAutoSelected === 'true'`,
			stages[1].environment.ID,
		),
	)

	// Explicitly selecting dev on v1 (redeploy) marks it manual, so switching
	// releases to v2 preserves the explicit dev target.
	selectArgoDeployBrowserField(
		t,
		b,
		argoDeployEnvironment,
		stages[0].environment.ID,
	)
	selectArgoDeployBrowserField(t, b, argoDeployRelease, v2.ID)
	waitArgoDeployBrowserForm(t, b, deployPath, v2.ID)
	b.wait(
		t,
		fmt.Sprintf(
			`new URLSearchParams(location.search).get('environment_id') === '%d' && `+
				`document.querySelector('#deploy-environment')?.value === '%d' && `+
				`!document.querySelector('form[action$="/deploy"]')?.dataset.environmentAutoSelected`,
			stages[0].environment.ID,
			stages[0].environment.ID,
		),
	)

	// An explicit environment_id with an initially empty release must survive
	// selecting a release that was already deployed to that environment.
	b.navigateBackTest(
		t,
		fmt.Sprintf(
			"%s%s?operation=argocd&environment_id=%d",
			f.baseURL,
			deployPath,
			stages[0].environment.ID,
		),
	)
	waitArgoDeployBrowserForm(t, b, deployPath, 0)
	b.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('form[action$="/deploy"]')?.dataset.environmentId === '%d' && `+
				`!document.querySelector('form[action$="/deploy"]')?.dataset.environmentAutoSelected`,
			stages[0].environment.ID,
		),
	)
	selectArgoDeployBrowserField(t, b, argoDeployRelease, v1.ID)
	waitArgoDeployBrowserForm(t, b, deployPath, v1.ID)
	b.wait(
		t,
		fmt.Sprintf(
			`new URLSearchParams(location.search).get('environment_id') === '%d' && `+
				`document.querySelector('#deploy-environment')?.value === '%d' && `+
				`!document.querySelector('form[action$="/deploy"]')?.dataset.environmentAutoSelected`,
			stages[0].environment.ID,
			stages[0].environment.ID,
		),
	)
}
