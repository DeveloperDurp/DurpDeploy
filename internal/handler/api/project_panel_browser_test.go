//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"testing"

	"durpdeploy/internal/db"
)

func TestProjectPanelScopeBrowserE2E(t *testing.T) {
	p := newProjectPanelFixture(t)
	f := p.f
	b := startPackageBrowser(t)
	for _, lifecycleID := range []int64{0, p.lifecycleID} {
		f.api(t, "PUT", f.base(), map[string]any{
			"name": f.project.Name, "lifecycle_id": lifecycleID,
		}, 200)
		for _, role := range []string{"viewer", "deployer"} {
			user := seedAPIUser(
				t,
				f.h.repo,
				fmt.Sprintf(
					"panel-browser-%d-%s@example.test",
					lifecycleID,
					role,
				),
				role,
			)
			if err := f.h.repo.Queries.AddProjectMember(t.Context(),
				db.AddProjectMemberParams{
					ProjectID: f.project.ID, UserID: user.ID, Role: "deployer",
				}); err != nil {
				t.Fatal(err)
			}
			if err := f.h.repo.Queries.AddProjectMember(t.Context(),
				db.AddProjectMemberParams{
					ProjectID: p.empty.ID, UserID: user.ID, Role: "deployer",
				}); err != nil {
				t.Fatal(err)
			}
			b.setBackTestSession(
				t,
				f.baseURL,
				memberRoleSession(t, f.h, user.ID),
			)
			for _, width := range []int{375, 1280} {
				t.Run(
					fmt.Sprintf("%d/%s/%d", lifecycleID, role, width),
					func(t *testing.T) {
						checkProjectPanelBrowser(
							t,
							p,
							b,
							lifecycleID,
							role,
							width,
						)
					},
				)
			}
		}
	}
}

func checkProjectPanelBrowser(
	t *testing.T,
	p projectPanelFixture,
	b *packageBrowser,
	lifecycleID int64,
	role string,
	width int,
) {
	t.Helper()
	f := p.f
	b.call(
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
	b.navigateBackTest(t, f.baseURL+"/projects")
	if string(b.evaluate(t, fmt.Sprintf(`(() => {
 const link = document.querySelector('#projects-list article a[href="/projects/%d"]');
 const card = link?.closest('article');
 const grid = card?.querySelector('[data-project-environment-grid]');
 const untouched = document.querySelector('#projects-list article a[href="/projects/%d"]')?.closest('article');
 return !!grid && card.textContent.includes('own-attempt') &&
 !card.textContent.includes('No environments') && !card.textContent.includes('foreign-version') &&
 untouched?.textContent.includes('No deployments yet') &&
 grid.querySelector('.bg-error') !== null;
})()`, f.project.ID, p.empty.ID))) != "true" {
		t.Fatal(
			"rendered project card lost its failed attempt or environment",
		)
	}
	b.screenshot(
		t,
		fmt.Sprintf(
			"project-panel-list-%d-%s-%d",
			lifecycleID,
			role,
			width,
		),
	)
	b.navigateBackTest(
		t,
		fmt.Sprintf(
			"%s/projects/%d",
			f.baseURL,
			f.project.ID,
		),
	)
	if string(b.evaluate(t, fmt.Sprintf(`(() => {
 const card = [...document.querySelectorAll('#project-detail [data-project-environment-cards] > li')]
   .find(el => el.querySelector('[data-project-environment-name]')?.textContent === %q);
 if (!card || !card.innerText.includes('own-success') || !card.innerText.includes('own-attempt') ||
 card.textContent.includes('No successful deploys') || card.textContent.includes('foreign-version')) return false;
 const attemptLink = card.querySelector('a.project-env-version');
 const liveLink = card.querySelector('.project-env-footer a[href]');
 const indicator = card.querySelector('[data-project-status-indicator="failed"]');
 const timeEl = card.querySelector('time[data-project-deployment-time]');
 const visibleText = card.innerText.toLowerCase();
 return attemptLink?.getAttribute('href') === %q &&
 liveLink?.getAttribute('href') === %q &&
 !card.querySelector('span.w-2') &&
 card.dataset.projectDeploymentStatus === 'failed' &&
 card.dataset.statusTone === 'error' &&
 !!indicator?.querySelector('svg') &&
 !visibleText.includes('failed') &&
 !!timeEl?.getAttribute('datetime') &&
 timeEl.innerText.trim().length > 0 &&
 document.documentElement.scrollWidth <= innerWidth;
})()`,
		f.environment.Name,
		fmt.Sprintf("/projects/%d/deployments/%d", f.project.ID, p.attempt.ID),
		fmt.Sprintf("/projects/%d/deployments/%d", f.project.ID, p.success.ID),
	))) != "true" {
		t.Fatal(
			"project detail must show visual status card, project-scoped deployment links, live release, and deployment time without history dots or visible failed text",
		)
	}
	b.screenshot(
		t,
		fmt.Sprintf(
			"project-panel-detail-%d-%s-%d",
			lifecycleID,
			role,
			width,
		),
	)
	if lifecycleID != 0 && role == "deployer" && width == 1280 {
		attemptPath := fmt.Sprintf(
			"/projects/%d/deployments/%d",
			f.project.ID,
			p.attempt.ID,
		)
		livePath := fmt.Sprintf(
			"/projects/%d/deployments/%d",
			f.project.ID,
			p.success.ID,
		)
		b.evaluate(t, fmt.Sprintf(`(() => {
 const card = [...document.querySelectorAll('#project-detail [data-project-environment-cards] > li')]
   .find(el => el.querySelector('[data-project-environment-name]')?.textContent === %q);
 card.querySelector('a.project-env-version').click();
 return true;
})()`, f.environment.Name))
		b.wait(t, fmt.Sprintf(
			`location.pathname === %q && !!document.querySelector('[data-project-subnav]')`,
			attemptPath,
		))
		b.screenshot(t, "project-panel-attempt-deployment-1280")
		b.navigateBackTest(
			t,
			fmt.Sprintf("%s/projects/%d", f.baseURL, f.project.ID),
		)
		b.evaluate(t, fmt.Sprintf(`(() => {
 const card = [...document.querySelectorAll('#project-detail [data-project-environment-cards] > li')]
   .find(el => el.querySelector('[data-project-environment-name]')?.textContent === %q);
 card.querySelector('.project-env-footer a[href]').click();
 return true;
})()`, f.environment.Name))
		b.wait(t, fmt.Sprintf(
			`location.pathname === %q && !!document.querySelector('[data-project-subnav]')`,
			livePath,
		))
		b.screenshot(t, "project-panel-live-deployment-1280")
	}
}

func TestProjectPanelLastDeploymentVisualBrowserE2E(t *testing.T) {
	f := newProjectGroupsE2E(t)
	var proj struct{ ID int64 }
	decodeLifecycleTest(
		t,
		f.api(t, "POST", "/api/v1/projects", map[string]string{
			"name":        "Homelab App",
			"description": "Core homelab services deployment",
		}, 201),
		&proj,
	)
	f.project.ID = proj.ID
	f.project.Name = "Homelab App"

	createEnv := func(name string) db.Environment {
		t.Helper()
		var env db.Environment
		decodeLifecycleTest(
			t,
			f.api(
				t,
				"POST",
				"/api/v1/environments",
				map[string]string{"name": name},
				201,
			),
			&env,
		)
		return env
	}
	passEnv := createEnv("Dev")
	failEnv := createEnv("Test")
	idleEnv := createEnv("Prod")
	var lifecycle struct{ ID int64 }
	decodeLifecycleTest(t, f.api(t, "POST", "/api/v1/lifecycles",
		map[string]string{"name": "Standard Lifecycle"}, 201), &lifecycle)
	for _, envID := range []int64{passEnv.ID, failEnv.ID, idleEnv.ID} {
		f.api(
			t,
			"POST",
			fmt.Sprintf("/api/v1/lifecycles/%d/stages", lifecycle.ID),
			map[string]int64{"environment_id": envID},
			201,
		)
	}
	f.api(t, "PUT", f.base(), map[string]any{
		"name": f.project.Name, "lifecycle_id": lifecycle.ID,
	}, 200)
	createRelease := func(version string) db.Release {
		t.Helper()
		var rel db.Release
		decodeLifecycleTest(
			t,
			f.api(
				t,
				"POST",
				f.base()+"/releases",
				map[string]string{"version": version},
				201,
			),
			&rel,
		)
		return rel
	}
	r1 := createRelease("v1.2.0")
	r2 := createRelease("v1.3.0")
	seedDeployment(t, f.h.repo, r1.ID, passEnv.ID, "succeeded")
	passDep := seedDeployment(t, f.h.repo, r2.ID, passEnv.ID, "succeeded")
	seedDeployment(t, f.h.repo, r1.ID, failEnv.ID, "succeeded")
	failDep := seedDeployment(t, f.h.repo, r2.ID, failEnv.ID, "failed")
	if _, err := f.h.repo.DB.Exec(
		"UPDATE deployments SET finished_at = created_at + 12 WHERE id IN (?, ?)",
		passDep.ID, failDep.ID,
	); err != nil {
		t.Fatal(err)
	}

	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)
	for _, width := range []int{375, 1280} {
		f.api(
			t,
			"PUT",
			"/api/v1/users/me/preferences",
			map[string]string{"theme": "mocha", "ui_density": "relaxed"},
			200,
		)
		b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": width, "height": 900, "deviceScaleFactor": 1,
			"mobile": false,
		}, &struct{}{})
		b.navigateBackTest(
			t,
			fmt.Sprintf("%s/projects/%d", f.baseURL, f.project.ID),
		)
		b.wait(
			t,
			`document.querySelectorAll('#project-detail [data-project-environment-cards] > li').length === 3`,
		)
		if string(b.evaluate(t, fmt.Sprintf(`(() => {
 const section = document.querySelector('#project-environments');
 const cards = [...document.querySelectorAll('#project-detail [data-project-environment-cards] > li')];
 const byName = name => cards.find(c => c.querySelector('[data-project-environment-name]')?.textContent === name);
 const pass = byName(%q);
 const fail = byName(%q);
 const idle = byName(%q);
 if (!section || !pass || !fail || !idle) return false;
 const passColor = getComputedStyle(pass.querySelector('[data-project-status-indicator]')).backgroundColor;
 const failColor = getComputedStyle(fail.querySelector('[data-project-status-indicator]')).backgroundColor;
 const nameColor = getComputedStyle(pass.querySelector('[data-project-environment-name]')).color;
 const cardBg = getComputedStyle(pass.querySelector('.project-env-body')).backgroundColor;
 const connector = pass.querySelector('.project-env-connector');
 return document.documentElement.dataset.theme === 'mocha' &&
  !document.querySelector('#app-navbar [aria-label="Toggle theme"]') &&
  !section.querySelector('[data-project-environment-density]') &&
  !section.classList.contains('project-env-compact') &&
  !!connector && getComputedStyle(connector).display !== 'none' &&
  pass.dataset.statusTone === 'success' &&
  fail.dataset.statusTone === 'error' &&
  idle.dataset.statusTone === 'idle' &&
  passColor !== failColor &&
  nameColor !== cardBg &&
  nameColor !== 'rgb(30, 30, 46)' &&
  !!pass.querySelector('[data-project-status-indicator="succeeded"] svg') &&
  !!fail.querySelector('[data-project-status-indicator="failed"] svg') &&
  !pass.innerText.toLowerCase().includes('succeeded') &&
  !fail.innerText.toLowerCase().includes('failed') &&
  !!pass.querySelector('time[data-project-deployment-time]')?.innerText.trim() &&
  !!fail.querySelector('time[data-project-deployment-time]')?.innerText.trim() &&
  !idle.querySelector('time[data-project-deployment-time]') &&
  document.documentElement.scrollWidth <= innerWidth;
})()`, passEnv.Name, failEnv.Name, idleEnv.Name))) != "true" {
			t.Fatalf("relaxed pipeline cards failed checks at width %d", width)
		}
		b.screenshot(
			t,
			fmt.Sprintf("project-panel-relaxed-%d", width),
		)

		// Open Profile page, verify controls, save Compact + Light, then Mocha + Compact.
		b.navigateBackTest(t, f.baseURL+"/settings/profile")
		b.wait(
			t,
			`document.querySelector('#profile-settings input[name="theme"][value="mocha"]')?.checked && document.querySelector('#profile-settings input[name="ui_density"][value="relaxed"]')?.checked`,
		)
		b.screenshot(t, fmt.Sprintf("profile-settings-%d", width))
		b.evaluate(t, `(() => {
 const form = document.querySelector('#profile-settings form');
 form.querySelector('input[name="theme"][value="light"]').click();
 form.querySelector('input[name="ui_density"][value="compact"]').click();
 form.requestSubmit();
 return true;
})()`)
		b.wait(
			t,
			`document.documentElement.dataset.theme === 'light' && document.querySelector('#profile-settings')?.dataset.savedDensity === 'compact'`,
		)
		// Clear localStorage to prove preferences come from DB, not browser storage.
		b.evaluate(t, `localStorage.clear(); true`)
		b.navigateBackTest(
			t,
			fmt.Sprintf("%s/projects/%d", f.baseURL, f.project.ID),
		)
		b.wait(
			t,
			`document.documentElement.dataset.theme === 'light' && document.querySelector('#project-environments')?.classList.contains('project-env-compact')`,
		)
		if string(b.evaluate(t, fmt.Sprintf(`(() => {
 const section = document.querySelector('#project-environments');
 const cards = [...document.querySelectorAll('#project-detail [data-project-environment-cards] > li')];
 const byName = name => cards.find(c => c.querySelector('[data-project-environment-name]')?.textContent === name);
 const pass = byName(%q);
 const fail = byName(%q);
 if (!section || !pass || !fail) return false;
 const connector = pass.querySelector('.project-env-connector');
 return getComputedStyle(connector).display === 'none' &&
  getComputedStyle(pass).borderInlineStartColor !== getComputedStyle(fail).borderInlineStartColor &&
  document.documentElement.scrollWidth <= innerWidth;
})()`, passEnv.Name, failEnv.Name))) != "true" {
			t.Fatalf("compact status strips failed checks at width %d", width)
		}
		b.screenshot(
			t,
			fmt.Sprintf("project-panel-compact-light-%d", width),
		)
	}
}
