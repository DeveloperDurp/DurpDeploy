//go:build e2e && packagebrowser

package api_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"durpdeploy/internal/db"
)

func TestProjectSubNavRolesBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	dev := f.environment
	staging := createBrowserEnv(t, f, "Staging")
	prod := createBrowserEnv(t, f, "Prod")

	var lc struct{ ID int64 }
	decodeStepLogTest(t, f.api(t, "POST", "/api/v1/lifecycles",
		map[string]string{"name": "Standard"}, 201), &lc)
	for i, envID := range []int64{dev.ID, staging.ID, prod.ID} {
		f.api(t, "POST", fmt.Sprintf("/api/v1/lifecycles/%d/stages", lc.ID),
			map[string]any{"environment_id": envID, "sort_order": i + 1}, 201)
	}
	var proj struct{ ID int64 }
	decodeStepLogTest(t, f.api(t, "POST", "/api/v1/projects", map[string]any{
		"name":         "Billing Service",
		"description":  "Handles invoices and payment webhooks.",
		"lifecycle_id": lc.ID,
	}, 201), &proj)

	projAPI := fmt.Sprintf("/api/v1/projects/%d", proj.ID)
	var rel1, rel2 struct{ ID int64 }
	decodeStepLogTest(t, f.api(t, "POST", projAPI+"/releases",
		map[string]string{"version": "v1.4.0"}, 201), &rel1)
	decodeStepLogTest(t, f.api(t, "POST", projAPI+"/releases",
		map[string]string{"version": "v1.5.0"}, 201), &rel2)

	deployer := seedBrowserRoleSession(t, f, proj.ID, "deployer")
	viewer := seedBrowserRoleSession(t, f, proj.ID, "viewer")

	b := startPackageBrowser(t)
	projectPath := fmt.Sprintf("/projects/%d", proj.ID)
	selectedPath := fmt.Sprintf("%s?release_id=%d", projectPath, rel1.ID)

	setViewport := func(width int) {
		b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": width, "height": 900,
			"deviceScaleFactor": 1, "mobile": false,
		}, &struct{}{})
	}

	for _, tc := range []struct {
		name      string
		session   string
		canWrite  bool
		canDeploy bool
	}{
		{"admin", f.session, true, true},
		{"deployer", deployer, false, true},
		{"viewer", viewer, false, false},
	} {
		b.setBackTestSession(t, f.baseURL, tc.session)
		setViewport(1280)
		b.navigateBackTest(t, f.baseURL+selectedPath)
		wantRollout := projectPath + "/rollouts"
		if tc.canDeploy {
			wantRollout = fmt.Sprintf(
				"%s/rollouts?release_id=%d",
				projectPath,
				rel1.ID,
			)
		}
		b.wait(
			t,
			fmt.Sprintf(`!document.querySelector('#project-menu-dialog') &&
			document.querySelector('[data-project-subnav] a[href=%q]')?.getAttribute('aria-current') === 'page' &&
			document.querySelector('[data-project-subnav] a[href=%q]')`,
				projectPath, wantRollout),
		)
		if string(b.evaluate(t, fmt.Sprintf(
			`(() => {
			const hasDeploy = !!document.querySelector('.page-header a[href^="%s/deploy"]');
			const hasSchedules = !!document.querySelector('[data-project-more] a[href="%s/schedules"]');
			const hasSaveTpl = !!document.querySelector('[data-project-more] a[href="%s/project-templates/new"]');
			const hasEdit = !!document.querySelector('[data-project-more] a[href="%s/edit"]');
			const hasMembers = !!document.querySelector('[data-project-more] a[href="%s/edit#project-members"]');
			return hasDeploy === %t && hasSchedules === %t && hasSaveTpl === %t &&
				hasEdit === %t && hasMembers === %t &&
				document.documentElement.scrollWidth <= innerWidth;
		})()`,
			projectPath,
			projectPath,
			projectPath,
			projectPath,
			projectPath,
			tc.canDeploy,
			tc.canWrite,
			tc.canWrite,
			tc.canWrite,
			!tc.canWrite,
		))) != "true" {
			t.Fatalf("%s desktop role visibility check failed", tc.name)
		}
		b.screenshot(t, fmt.Sprintf("subnav-%s-desktop-1280", tc.name))

		b.evaluate(
			t,
			`document.querySelector('[data-project-more] > summary').click(); true`,
		)
		b.wait(t, `document.querySelector('[data-project-more]').open`)
		b.screenshot(t, fmt.Sprintf("subnav-%s-more-desktop-1280", tc.name))
		b.call(t, "Input.dispatchKeyEvent", map[string]any{
			"type": "keyDown", "key": "Escape", "code": "Escape",
			"windowsVirtualKeyCode": 27,
		}, &struct{}{})
		b.wait(t, `!document.querySelector('[data-project-more]').open`)

		setViewport(375)
		b.wait(t, `document.documentElement.scrollWidth <= innerWidth`)
		b.screenshot(t, fmt.Sprintf("subnav-%s-mobile-375", tc.name))
		b.evaluate(
			t,
			`document.querySelector('[data-project-more] > summary').click(); true`,
		)
		b.wait(t, `document.querySelector('[data-project-more]').open`)
		b.screenshot(t, fmt.Sprintf("subnav-%s-more-mobile-375", tc.name))
	}

	// Verify sub-page persistence and active indicator on Releases (desktop).
	b.setBackTestSession(t, f.baseURL, f.session)
	setViewport(1280)
	b.navigateBackTest(t, f.baseURL+projectPath+"/releases")
	b.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('[data-project-subnav] a[href="%s/releases"]')?.getAttribute('aria-current') === 'page'`,
			projectPath,
		),
	)
	b.screenshot(t, "subnav-admin-releases-desktop-1280")

	// Verify Deploy preserves older release_id in Rollouts link and sets active tab.
	b.navigateBackTest(
		t,
		fmt.Sprintf(
			"%s%s/deploy?release_id=%d",
			f.baseURL,
			projectPath,
			rel1.ID,
		),
	)
	b.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('[data-project-subnav] a[href="%s/deployments"]')?.getAttribute('aria-current') === 'page' &&
			!!document.querySelector('[data-project-subnav] a[href="%s/rollouts?release_id=%d"]')`,
			projectPath,
			projectPath,
			rel1.ID,
		),
	)

	// Verify /deployments stays decoupled from project sub-navigation even
	// when filtered to a project.
	b.navigateBackTest(t, f.baseURL+"/deployments")
	b.wait(
		t,
		`!document.querySelector('[data-project-subnav]') &&
		document.querySelector('#app-navbar a[href="/deployments"]')?.getAttribute('aria-current') === 'page'`,
	)
	b.evaluate(t, fmt.Sprintf(`(() => {
		const sel = document.querySelector('#deployment-filters select[name="project_id"]');
		sel.value = '%d';
		sel.dispatchEvent(new Event('input', {bubbles: true}));
		return true;
	})()`, proj.ID))
	b.wait(
		t,
		fmt.Sprintf(
			`new URLSearchParams(location.search).get('project_id') === '%d' &&
			!document.querySelector('[data-project-subnav]') &&
			document.querySelector('#app-navbar a[href="/deployments"]')?.getAttribute('aria-current') === 'page'`,
			proj.ID,
		),
	)

	// Verify changing release in Rollouts picker updates #project-subnav-rollouts OOB.
	b.navigateBackTest(
		t,
		fmt.Sprintf(
			"%s%s/rollouts?release_id=%d",
			f.baseURL,
			projectPath,
			rel1.ID,
		),
	)
	b.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('#project-subnav-rollouts')?.getAttribute('href') === '%s/rollouts?release_id=%d'`,
			projectPath,
			rel1.ID,
		),
	)
	b.evaluate(t, fmt.Sprintf(`(() => {
		const sel = document.querySelector('#rollout-release-id');
		sel.value = '%d';
		sel.dispatchEvent(new Event('change', {bubbles: true}));
		return true;
	})()`, rel2.ID))
	b.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('#project-subnav-rollouts')?.getAttribute('href') === '%s/rollouts?release_id=%d'`,
			projectPath,
			rel2.ID,
		),
	)

	// Verify navigating away (both boosted click and browser Back) while a
	// rollout preview request is in flight aborts the preview and never
	// overwrites the destination page's active subnav.
	verifyRolloutAbort := func(leaveJS string) {
		t.Helper()
		b.evaluate(t, fmt.Sprintf(`(() => {
			const origSend = XMLHttpRequest.prototype.send;
			const origOpen = XMLHttpRequest.prototype.open;
			const origAbort = XMLHttpRequest.prototype.abort;
			window.__rolloutPreviewAborted = false;
			window.__rolloutDelayElapsed = false;
			XMLHttpRequest.prototype.open = function(method, url) {
				this._rolloutIntercept = typeof url === 'string' &&
					url.includes('%s/rollouts') && url.includes('release_id=%d');
				return origOpen.apply(this, arguments);
			};
			XMLHttpRequest.prototype.abort = function() {
				if (this._rolloutIntercept) {
					this._aborted = true;
					window.__rolloutPreviewAborted = true;
					const result = origAbort.apply(this, arguments);
					this.dispatchEvent(new ProgressEvent('abort'));
					this.dispatchEvent(new ProgressEvent('loadend'));
					return result;
				}
				return origAbort.apply(this, arguments);
			};
			XMLHttpRequest.prototype.send = function(body) {
				if (this._rolloutIntercept) {
					const xhr = this;
					setTimeout(() => {
						if (!xhr._aborted) origSend.call(xhr, body);
						XMLHttpRequest.prototype.open = origOpen;
						XMLHttpRequest.prototype.send = origSend;
						XMLHttpRequest.prototype.abort = origAbort;
						window.__rolloutDelayElapsed = true;
					}, 300);
					return;
				}
				return origSend.call(this, body);
			};
			const sel = document.querySelector('#rollout-release-id');
			sel.value = '%d';
			sel.dispatchEvent(new Event('change', {bubbles: true}));
			%s
			return true;
		})()`, projectPath, rel1.ID, rel1.ID, leaveJS))
		b.wait(
			t,
			fmt.Sprintf(
				`location.pathname === '%s/releases' &&
				window.__rolloutPreviewAborted === true &&
				window.__rolloutDelayElapsed === true &&
				document.querySelectorAll('[data-project-subnav] [aria-current="page"]').length === 1 &&
				document.querySelector('[data-project-subnav] a[href="%s/releases"]')?.getAttribute('aria-current') === 'page' &&
				document.querySelector('#project-subnav-rollouts')?.getAttribute('href') === '%s/rollouts'`,
				projectPath,
				projectPath,
				projectPath,
			),
		)
	}
	verifyRolloutAbort(fmt.Sprintf(
		`document.querySelector('[data-project-subnav] a[href="%s/releases"]').click();`,
		projectPath,
	))
	// Navigate Releases -> Rollouts via subnav, then press Back mid-preview.
	b.evaluate(
		t,
		`document.querySelector('#project-subnav-rollouts').click(); true`,
	)
	b.wait(
		t,
		fmt.Sprintf(
			`location.pathname === '%s/rollouts' && !!document.querySelector('#rollout-release-id')`,
			projectPath,
		),
	)
	verifyRolloutAbort(`history.back();`)

	// Verify late /projects/{id}/deployments filter XHR on project B is aborted
	// on Back to A, preserving A's URL, rows, and sub-navigation links.
	otherRel := seedRelease(t, f.h.repo, f.project.ID)
	depA := seedDeployment(t, f.h.repo, rel1.ID, dev.ID, "succeeded")
	depB := seedDeployment(t, f.h.repo, otherRel.ID, dev.ID, "succeeded")
	b.navigateBackTest(
		t,
		fmt.Sprintf("%s%s/deployments", f.baseURL, projectPath),
	)
	b.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('[data-project-subnav] a[href="%s"]') &&
			!document.querySelector('#deployment-filters select[name="project_id"]') &&
			document.querySelector('#app-navbar a[href="/projects"]')?.getAttribute('aria-current') === 'page' &&
			!!document.querySelector('#deployments-tbody [data-deployment-id="%d"]')`,
			projectPath,
			depA.ID,
		),
	)
	b.evaluate(t, fmt.Sprintf(`(() => {
		const a = document.createElement('a');
		a.href = '/projects/%d/deployments';
		const nav = document.querySelector('[data-project-subnav]');
		nav.appendChild(a);
		window.htmx.process(a);
		a.click();
		return true;
	})()`, f.project.ID))
	b.wait(
		t,
		fmt.Sprintf(
			`location.pathname === '/projects/%d/deployments' &&
			!!document.querySelector('[data-project-subnav] a[href="/projects/%d"]') &&
			!!document.querySelector('#deployments-tbody [data-deployment-id="%d"]')`,
			f.project.ID, f.project.ID, depB.ID,
		),
	)
	b.evaluate(t, `(() => {
		const origSend = XMLHttpRequest.prototype.send;
		const origOpen = XMLHttpRequest.prototype.open;
		const origAbort = XMLHttpRequest.prototype.abort;
		window.__filterAborted = false;
		window.__filterDelayElapsed = false;
		XMLHttpRequest.prototype.open = function(method, url) {
			this._filterIntercept = typeof url === 'string' &&
				url.includes('/deployments') && url.includes('q=late-b');
			return origOpen.apply(this, arguments);
		};
		XMLHttpRequest.prototype.abort = function() {
			if (this._filterIntercept) {
				this._aborted = true;
				window.__filterAborted = true;
				const result = origAbort.apply(this, arguments);
				this.dispatchEvent(new ProgressEvent('abort'));
				this.dispatchEvent(new ProgressEvent('loadend'));
				return result;
			}
			return origAbort.apply(this, arguments);
		};
		XMLHttpRequest.prototype.send = function(body) {
			if (this._filterIntercept) {
				const xhr = this;
				setTimeout(() => {
					if (!xhr._aborted) origSend.call(xhr, body);
					XMLHttpRequest.prototype.open = origOpen;
					XMLHttpRequest.prototype.send = origSend;
					XMLHttpRequest.prototype.abort = origAbort;
					window.__filterDelayElapsed = true;
				}, 300);
				return;
			}
			return origSend.call(this, body);
		};
		const form = document.querySelector('#deployment-filters');
		form.querySelector('input[name="q"]').value = 'late-b';
		form.requestSubmit();
		history.back();
		return true;
	})()`)
	b.wait(
		t,
		fmt.Sprintf(
			`location.pathname === '%s/deployments' &&
			window.__filterAborted === true &&
			window.__filterDelayElapsed === true &&
			!!document.querySelector('#deployments-tbody [data-deployment-id="%d"]') &&
			!document.querySelector('#deployments-tbody [data-deployment-id="%d"]') &&
			!!document.querySelector('[data-project-subnav] a[href="%s"]') &&
			!document.querySelector('[data-project-subnav] a[href="/projects/%d"]')`,
			projectPath, depA.ID, depB.ID, projectPath, f.project.ID,
		),
	)

	// Verify a 300ms-debounced filter on B is suppressed when Back starts
	// before debounce expires and A's history restore finishes after 450ms,
	// and that filtering on A still works once restore completes.
	b.evaluate(t, fmt.Sprintf(`(() => {
		const a = document.createElement('a');
		a.href = '/projects/%d/deployments';
		const nav = document.querySelector('[data-project-subnav]');
		nav.appendChild(a);
		window.htmx.process(a);
		a.click();
		return true;
	})()`, f.project.ID))
	b.wait(
		t,
		fmt.Sprintf(
			`location.pathname === '/projects/%d/deployments' &&
			!!document.querySelector('[data-project-subnav] a[href="/projects/%d"]') &&
			!!document.querySelector('#deployments-tbody [data-deployment-id="%d"]')`,
			f.project.ID, f.project.ID, depB.ID,
		),
	)
	b.evaluate(t, fmt.Sprintf(`(() => {
		const origSend = XMLHttpRequest.prototype.send;
		const origOpen = XMLHttpRequest.prototype.open;
		const origSetHeader = XMLHttpRequest.prototype.setRequestHeader;
		window.__debouncedSent = false;
		window.__restoreDelayElapsed = false;
		XMLHttpRequest.prototype.open = function(method, url) {
			this._reqURL = typeof url === 'string' ? url : '';
			this._isHistoryRestore = false;
			return origOpen.apply(this, arguments);
		};
		XMLHttpRequest.prototype.setRequestHeader = function(name, value) {
			if (String(name).toLowerCase() === 'hx-history-restore-request' &&
				String(value) === 'true') {
				this._isHistoryRestore = true;
			}
			return origSetHeader.apply(this, arguments);
		};
		XMLHttpRequest.prototype.send = function(body) {
			if (this._reqURL.includes('q=debounced-b')) {
				window.__debouncedSent = true;
			}
			if (this._isHistoryRestore &&
				this._reqURL.includes('%s/deployments')) {
				const xhr = this;
				setTimeout(() => {
					window.__restoreDelayElapsed = true;
					origSend.call(xhr, body);
					XMLHttpRequest.prototype.open = origOpen;
					XMLHttpRequest.prototype.send = origSend;
					XMLHttpRequest.prototype.setRequestHeader = origSetHeader;
				}, 450);
				return;
			}
			return origSend.call(this, body);
		};
		const input = document.querySelector('#deployment-filters input[name="q"]');
		input.value = 'debounced-b';
		input.dispatchEvent(new Event('input', {bubbles: true}));
		history.back();
		return true;
	})()`, projectPath))
	b.wait(
		t,
		fmt.Sprintf(
			`window.__restoreDelayElapsed === true &&
			location.pathname === '%s/deployments' &&
			window.__debouncedSent === false &&
			!!document.querySelector('#deployments-tbody [data-deployment-id="%d"]') &&
			!document.querySelector('#deployments-tbody [data-deployment-id="%d"]') &&
			!!document.querySelector('[data-project-subnav] a[href="%s"]') &&
			!document.querySelector('[data-project-subnav] a[href="/projects/%d"]')`,
			projectPath, depA.ID, depB.ID, projectPath, f.project.ID,
		),
	)
	b.evaluate(t, fmt.Sprintf(`(() => {
		const form = document.querySelector('#deployment-filters');
		form.querySelector('input[name="q"]').value = '#%d';
		form.requestSubmit();
		return true;
	})()`, depA.ID))
	b.wait(
		t,
		fmt.Sprintf(
			`new URLSearchParams(location.search).get('q') === '#%d' &&
			!!document.querySelector('#deployments-tbody [data-deployment-id="%d"]')`,
			depA.ID, depA.ID,
		),
	)

	// Verify ProjectSubNav sits at the same vertical position below h1 and
	// headings show only the project name across project tabs.
	b.navigateBackTest(t, f.baseURL+projectPath)
	var overview struct {
		Top  float64 `json:"top"`
		Name string  `json:"name"`
	}
	if err := json.Unmarshal(
		b.evaluate(t, `(() => ({
			top: document.querySelector('[data-project-subnav]').getBoundingClientRect().top,
			name: document.querySelector('h1').textContent.trim(),
		}))()`),
		&overview,
	); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{
		"/releases",
		"/rollouts",
		"/steps-page",
		"/variables",
		"/credentials",
		"/package-repository",
		"/argocd",
		"/runbooks",
		"/schedules",
		"/notifications",
		"/project-templates/new",
		"/edit",
	} {
		b.navigateBackTest(t, f.baseURL+projectPath+sub)
		var state struct {
			Top        float64 `json:"top"`
			Below      bool    `json:"below"`
			Title      string  `json:"title"`
			ActiveHref string  `json:"activeHref"`
			InTabs     bool    `json:"inTabs"`
			InMore     bool    `json:"inMore"`
		}
		if err := json.Unmarshal(
			b.evaluate(t, `(() => {
				const h1 = document.querySelector('h1');
				const nav = document.querySelector('[data-project-subnav]');
				const active = nav.querySelector('[aria-current="page"]');
				const href = active?.getAttribute('href') || '';
				return {
					top: nav.getBoundingClientRect().top,
					below: Boolean(h1.compareDocumentPosition(nav) & Node.DOCUMENT_POSITION_FOLLOWING),
					title: h1.textContent.trim(),
					activeHref: href,
					inTabs: Boolean(active?.closest('[data-project-subnav-tabs]')),
					inMore: href ? Boolean(nav.querySelector('[data-project-more] a[href="' + href + '"]')) : false,
				};
			})()`),
			&state,
		); err != nil {
			t.Fatal(err)
		}
		if !state.Below || state.Top != overview.Top ||
			state.Title != overview.Name || !state.InTabs || state.InMore {
			t.Fatalf(
				"%s subnav below=%v top=%.1f title=%q inTabs=%v inMore=%v, want below=true top=%.1f title=%q inTabs=true inMore=false",
				sub,
				state.Below,
				state.Top,
				state.Title,
				state.InTabs,
				state.InMore,
				overview.Top,
				overview.Name,
			)
		}
	}
	b.navigateBackTest(
		t,
		fmt.Sprintf("%s%s/deployments", f.baseURL, projectPath),
	)
	var depState struct {
		Top   float64 `json:"top"`
		Title string  `json:"title"`
	}
	if err := json.Unmarshal(
		b.evaluate(t, `(() => ({
			top: document.querySelector('[data-project-subnav]').getBoundingClientRect().top,
			title: document.querySelector('h1').textContent.trim(),
		}))()`),
		&depState,
	); err != nil {
		t.Fatal(err)
	}
	if depState.Top != overview.Top || depState.Title != overview.Name {
		t.Fatalf(
			"deployments subnav top=%.1f title=%q, want top=%.1f title=%q",
			depState.Top,
			depState.Title,
			overview.Top,
			overview.Name,
		)
	}
	// Clicking a deployment card routes to /projects/{id}/deployments/{depID}
	// inside the same project shell with Projects highlighted.
	b.evaluate(t, fmt.Sprintf(
		`document.querySelector('#deployments-tbody [data-deployment-id="%d"] a').click(); true`,
		depA.ID,
	))
	b.wait(
		t,
		fmt.Sprintf(
			`location.pathname === '%s/deployments/%d' &&
			document.querySelector('h1')?.textContent.trim() === %q &&
			document.querySelector('h2')?.textContent.trim() === 'Deployment #%d' &&
			document.querySelector('[data-project-subnav] a[href="%s/deployments"]')?.getAttribute('aria-current') === 'page' &&
			document.querySelector('#app-navbar a[href="/projects"]')?.getAttribute('aria-current') === 'page' &&
			!document.querySelector('nav[aria-label="Breadcrumb"]')`,
			projectPath,
			depA.ID,
			overview.Name,
			depA.ID,
			projectPath,
		),
	)
	// Clicking the same deployment from the global /deployments filter list
	// also routes into the project shell.
	b.navigateBackTest(t, f.baseURL+"/deployments")
	b.wait(
		t,
		fmt.Sprintf(
			`!!document.querySelector('#deployments-tbody [data-deployment-id="%d"] a[href="%s/deployments/%d"]')`,
			depA.ID,
			projectPath,
			depA.ID,
		),
	)
	b.evaluate(t, fmt.Sprintf(
		`document.querySelector('#deployments-tbody [data-deployment-id="%d"] a').click(); true`,
		depA.ID,
	))
	b.wait(
		t,
		fmt.Sprintf(
			`location.pathname === '%s/deployments/%d' &&
			document.querySelector('#app-navbar a[href="/projects"]')?.getAttribute('aria-current') === 'page'`,
			projectPath, depA.ID,
		),
	)
}

func createBrowserEnv(
	t *testing.T,
	f *artifactE2E,
	name string,
) struct{ ID int64 } {
	t.Helper()
	var env struct{ ID int64 }
	decodeStepLogTest(t, f.api(t, "POST", "/api/v1/environments",
		map[string]string{"name": name}, 201), &env)
	return env
}

func seedBrowserRoleSession(
	t *testing.T,
	f *artifactE2E,
	projectID int64,
	role string,
) string {
	t.Helper()
	user, err := f.h.repo.Queries.CreateUser(
		t.Context(),
		db.CreateUserParams{
			Email:        fmt.Sprintf("subnav-%s@example.com", role),
			Name:         fmt.Sprintf("Subnav %s", role),
			PasswordHash: "x",
			Role:         role,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.h.repo.Queries.AddProjectMember(
		t.Context(),
		db.AddProjectMemberParams{
			ProjectID: projectID,
			UserID:    user.ID,
			Role:      role,
		},
	); err != nil {
		t.Fatal(err)
	}
	sess := fmt.Sprintf("subnav-%s-session", role)
	if _, err := f.h.repo.Queries.CreateSession(
		t.Context(),
		db.CreateSessionParams{
			ID:        sess,
			UserID:    user.ID,
			CsrfToken: "csrf-" + role,
			ExpiresAt: 4102444800,
		},
	); err != nil {
		t.Fatal(err)
	}
	return sess
}
