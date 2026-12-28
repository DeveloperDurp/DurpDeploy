//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"testing"

	"durpdeploy/internal/db"
)

func TestProjectExecutionHistoryBrowserE2E(t *testing.T) {
	f, d, x := projectHistoryFixture(t)
	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)
	path := fmt.Sprintf("%s/projects/%d/deployments", f.baseURL, f.project.ID)
	b.navigateBackTest(t, path+"?limit=1")
	clickArgoDeployBrowser(t, b, "#load-more-region button")
	b.wait(
		t,
		`document.querySelectorAll('#deployments-tbody article').length === 2`,
	)
	for _, width := range []int{1440, 390} {
		assertNoHorizontalOverflow(t, b, "Execution history", width)
		b.screenshot(t, fmt.Sprintf("history-all-%d", width))
	}
	clickArgoDeployBrowser(t, b, `[aria-controls="deployment-filters"]`)
	b.wait(
		t,
		`document.querySelector('#deployment-filters select[name=type]').offsetHeight > 0`,
	)
	for _, tc := range []struct {
		kind, selector string
	}{
		{"runbook", fmt.Sprintf("[data-runbook-execution-id='%d']", x.ID)},
		{"deployment", fmt.Sprintf("[data-deployment-id='%d']", d.ID)},
	} {
		b.evaluate(t, fmt.Sprintf(`
			document.querySelector('#deployment-filters select[name=type]').value = %q;
			document.querySelector('#deployment-filters select[name=type]').dispatchEvent(new Event('input', {bubbles:true}))
		`, tc.kind))
		b.wait(
			t,
			fmt.Sprintf(
				`new URL(location.href).searchParams.get('type') === %q && document.querySelector(%q) && document.querySelectorAll('#deployments-tbody article').length === 1`,
				tc.kind,
				tc.selector,
			),
		)
		assertNoHorizontalOverflow(t, b, tc.kind, 390)
		b.screenshot(t, "history-"+tc.kind+"-390")
	}
	clickArgoDeployBrowser(t, b, "#deployment-filters a")
	b.waitBackTestURL(t, path)
	b.wait(
		t,
		`document.querySelectorAll('#deployments-tbody article').length === 2`,
	)
	clickArgoDeployBrowser(t, b, ".page-header button")
	b.wait(t, `!document.querySelector('.deployments-compact')`)
	assertNoHorizontalOverflow(t, b, "Expanded history", 1280)
	b.screenshot(t, "history-expanded-1280")
	clickArgoDeployBrowser(t, b, "[data-runbook-execution-id] a")
	b.waitBackTestURL(
		t,
		fmt.Sprintf(
			"%s/projects/%d/runbooks/executions/%d",
			f.baseURL,
			f.project.ID,
			x.ID,
		),
	)

	// Finishing a run on page one must not skip the next running deployment.
	older := seedDeployment(
		t,
		f.h.repo,
		d.ReleaseID,
		d.EnvironmentID,
		"running",
	)
	newer := seedDeployment(
		t,
		f.h.repo,
		d.ReleaseID,
		d.EnvironmentID,
		"running",
	)
	b.navigateBackTest(t, path+"?type=deployment&status=running&limit=1")
	b.wait(t, fmt.Sprintf(
		`document.querySelector("[data-deployment-id='%d']") && document.querySelector('#load-more-region button')`,
		newer.ID,
	))
	if err := f.h.repo.Queries.UpdateDeploymentStatus(t.Context(),
		db.UpdateDeploymentStatusParams{ID: newer.ID, Status: "succeeded"},
	); err != nil {
		t.Fatal(err)
	}
	clickArgoDeployBrowser(t, b, "#load-more-region button")
	b.wait(t, fmt.Sprintf(
		`!!document.querySelector("[data-deployment-id='%d']") && !document.querySelector('#load-more-region button')`,
		older.ID,
	))
}
