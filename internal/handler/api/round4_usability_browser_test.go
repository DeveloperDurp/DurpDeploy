//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"testing"

	"durpdeploy/internal/db"
)

func TestRound4UsabilityBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	var release db.Release
	decodeStepLogTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/releases",
			map[string]string{"version": "round4"},
			201,
		),
		&release,
	)
	var succeeded db.Deployment
	for range 12 {
		succeeded = seedDeployment(
			t,
			f.h.repo,
			release.ID,
			f.environment.ID,
			"succeeded",
		)
	}
	artifact := seedDeployment(
		t,
		f.h.repo,
		release.ID,
		f.environment.ID,
		"awaiting_artifact_approval",
	)
	var apiPage struct{ Total int }
	decodeStepLogTest(
		t,
		f.api(t, "GET", "/api/v1/deployments", nil, 200),
		&apiPage,
	)
	if apiPage.Total != 13 {
		t.Fatal("API total does not match fixtures")
	}
	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)
	b.navigateBackTest(t, f.baseURL+"/deployments")
	b.wait(
		t,
		`document.querySelector('.deployments-compact') && document.querySelector('.page-header button').textContent === 'Show expanded' && document.querySelector('#deployment-match-count').textContent.includes('13')`,
	)
	b.evaluate(t, `document.querySelector('.page-header button').click(); true`)
	b.wait(
		t,
		`!document.querySelector('.deployments-compact') && document.querySelector('.page-header button').textContent === 'Show compact'`,
	)
	b.navigateBackTest(t, f.baseURL+"/deployments")
	b.wait(
		t,
		`!document.querySelector('.deployments-compact') && localStorage.getItem('deployment-density') === 'comfortable'`,
	)
	b.evaluate(t, `document.querySelector('.page-header button').click(); true`)
	b.wait(t, `document.querySelector('.deployments-compact')`)
	b.navigateBackTest(t, f.baseURL+"/deployments")
	b.wait(
		t,
		`document.querySelector('.deployments-compact') && document.querySelector('.page-header button').textContent === 'Show expanded'`,
	)
	b.evaluate(
		t,
		`document.querySelector('#load-more-region button').click(); true`,
	)
	b.wait(
		t,
		`document.querySelectorAll('[data-deployment-id]').length === 13 && document.querySelectorAll('#deployment-match-count').length === 1 && document.querySelector('#deployment-match-count').textContent.includes('13')`,
	)
	b.evaluate(
		t,
		`(() => {const input=document.querySelector('#deployment-filters [name=q]');input.value='no-match-round4';input.dispatchEvent(new Event('input',{bubbles:true}));return true;})()`,
	)
	b.wait(
		t,
		`document.querySelector('#deployment-match-count').textContent.includes('Matching deployments: 0.')`,
	)
	b.evaluate(
		t,
		fmt.Sprintf(
			`(() => {const input=document.querySelector('#deployment-filters [name=q]');input.value=%q;input.dispatchEvent(new Event('input',{bubbles:true}));return true;})()`,
			f.project.Name,
		),
	)
	b.wait(
		t,
		`document.querySelector('#deployment-match-count').textContent.includes('Matching deployments: 13.') && !document.querySelector('.htmx-request')`,
	)
	var historyURL string
	decodeStepLogTest(t, b.evaluate(t, `location.href`), &historyURL)
	b.evaluate(
		t,
		fmt.Sprintf(
			`document.querySelector('a[href="/projects/%d/deployments/%d"]').click(); true`,
			f.project.ID,
			succeeded.ID,
		),
	)
	b.waitBackTestURL(
		t,
		fmt.Sprintf(
			"%s/projects/%d/deployments/%d",
			f.baseURL,
			f.project.ID,
			succeeded.ID,
		),
	)
	b.evaluate(t, "history.back(); true")
	b.waitBackTestURL(t, historyURL)
	b.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('#deployment-filters [name=q]')?.value === %q`,
			f.project.Name,
		),
	)
	b.captureNavigation(t, "round4-density-and-totals")
	b.navigateBackTest(t, f.baseURL+"/")
	b.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('#home-attention a.btn[href="/projects/%d/deployments/%d"]')?.textContent === 'Review artifact'`,
			f.project.ID,
			artifact.ID,
		),
	)
	b.call(
		t,
		"Page.navigate",
		map[string]string{
			"url": fmt.Sprintf("%s/projects/%d/steps", f.baseURL, f.project.ID),
		},
		&struct{}{},
	)
	b.waitBackTestURL(
		t,
		fmt.Sprintf("%s/projects/%d/steps-page", f.baseURL, f.project.ID),
	)
	b.wait(
		t,
		`document.querySelector('#app-navbar') && document.querySelector('link[href*="tailwind"]')`,
	)
	if string(
		b.evaluate(
			t,
			fmt.Sprintf(
				`(async () => {const r=await fetch('/projects/%d/steps',{headers:{'HX-Request':'true'}});const text=await r.text();return r.status===200 && text.includes('id="step-list"') && !text.includes('<html');})()`,
				f.project.ID,
			),
		),
	) != "true" {
		t.Fatal("HTMX steps request lost its fragment contract")
	}
	for i := range 9 {
		f.api(
			t,
			"POST",
			"/api/v1/environments",
			map[string]string{"name": fmt.Sprintf("R4 candidate %d", i)},
			201,
		)
	}
	b.navigateBackTest(
		t,
		fmt.Sprintf(
			"%s/projects/%d/deploy?release_id=%d",
			f.baseURL,
			f.project.ID,
			release.ID,
		),
	)
	b.evaluate(
		t,
		`(() => {const input=document.querySelector('[aria-label="Search deployment environments"]');input.value='R4 candidate';input.dispatchEvent(new Event('input',{bubbles:true}));return true;})()`,
	)
	b.wait(
		t,
		`document.querySelector('[x-text="environmentSearchSummary()"]').textContent === '9 of 10 match'`,
	)
	b.evaluate(
		t,
		`(() => {const select=document.querySelector('#deploy-environment');select.value=[...select.options].find(o=>o.textContent.includes('R4 candidate 0')).value;select.dispatchEvent(new Event('change',{bubbles:true}));const input=document.querySelector('[aria-label="Search deployment environments"]');input.value='zero matches';input.dispatchEvent(new Event('input',{bubbles:true}));return true;})()`,
	)
	b.wait(
		t,
		`document.querySelector('[x-text="environmentSearchSummary()"]').textContent === '0 of 10 match' && document.querySelector('#deploy-environment').selectedOptions[0].textContent.includes('R4 candidate 0')`,
	)
	b.captureNavigation(t, "round4-environment-feedback")
}
