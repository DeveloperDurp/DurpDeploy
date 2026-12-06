//go:build e2e && packagebrowser

package api_test

import (
	"fmt"
	"testing"
)

func TestArgoPackageOwnedAppProjectUpdateBrowserE2E(t *testing.T) {
	fixture := newArgoOwnedProjectFixture(t)
	f := fixture.f
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.baseURL, f.session)
	path := fmt.Sprintf("/projects/%d/deploy", f.project.ID)
	releaseID := fixture.release.ID
	environmentID := fixture.second.Connection.EnvironmentID
	browser.navigateBackTest(t, fmt.Sprintf(
		"%s%s?operation=argocd&release_id=%d", f.baseURL, path, releaseID,
	))
	waitArgoDeployBrowserForm(t, browser, path, releaseID)
	selectArgoDeployBrowserField(
		t,
		browser,
		argoDeployEnvironment,
		environmentID,
	)
	clickArgoDeployBrowser(t, browser, argoDeploySubmit)
	waitArgoDeployBrowserReview(t, browser, path, releaseID, environmentID,
		fmt.Sprintf(`(() => {
			const review = document.querySelector('[data-argocd-package-review]');
			return review?.innerText.includes('AppProject to update') &&
				review.innerText.includes(%q) &&
				review.innerText.includes(%q) &&
				review.innerText.includes('application-tst (create if missing)') &&
				review.querySelector('button[type=submit]')?.innerText.trim() === 'Request Approval';
		})()`, fixture.argo.Config.Project, fixture.second.SourceURL),
	)
	fixture.requireNoExtensionWrites(t)
	browser.screenshot(t, "argocd-app-project-update-review")

	deployment := confirmArgoDeployBrowser(
		t,
		f,
		browser,
		releaseID,
		environmentID,
	)
	if deployment.Status != "pending_approval" {
		t.Fatalf("AppProject update skipped approval: %s", deployment.Status)
	}
	browser.wait(t, fmt.Sprintf(
		`document.querySelector('#argocd-operation')?.innerText.includes(%q)`,
		"Update AppProject "+fixture.argo.Config.Project,
	))
	fixture.requireNoExtensionWrites(t)
	browser.screenshot(t, "argocd-app-project-update-approval")
	f.web(t, "POST", fmt.Sprintf("/deployments/%d/approve", deployment.ID),
		nil, 303)
	settleArgoPackage(t, f, deployment, "succeeded")
	fixture.requireSharedPolicy(t)
}
