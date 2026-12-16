//go:build e2e && packagebrowser

package api_test

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/testutil/gitfixture"
)

func TestArgoGitBrowserE2E(t *testing.T) {
	const (
		gitUser = "argo-browser-user"
		gitPass = "argo-browser-token"
	)
	remote := gitfixture.StartPrivate(t, gitUser, gitPass)
	remoteURL, err := url.Parse(remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	wantMR := "https://" + remoteURL.Host + "/team/workloads/-/merge_requests/91"
	remote.EnableMergeRequestPushOptions(t, wantMR)
	sha := remote.Commit(t, gitArgoWorkloadFiles(3, "browser-secret-val"))

	f, h := newGitArgoAPI(t, remote)
	upstream := argocdtest.NewManaged(t)

	server := httptest.NewServer(f.router)
	t.Cleanup(server.Close)

	admin := seedAPIUser(
		t,
		h.repo,
		"git-argo-browser-admin@example.com",
		"admin",
	)
	adminSession := rand.Text()
	if _, err := h.repo.Queries.CreateSession(t.Context(), db.CreateSessionParams{
		ID: adminSession, UserID: admin.ID, CsrfToken: rand.Text(),
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}); err != nil {
		t.Fatal(err)
	}

	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, server.URL, adminSession)

	// Verify the ArgoCD empty state links straight to unified Project Settings -> Git.
	argoURL := fmt.Sprintf("%s/projects/%d/argocd", server.URL, f.projectID)
	browser.navigateBackTest(t, argoURL)
	browser.wait(
		t,
		`document.body.textContent.includes('From Git or ZIP package') &&
		!!document.querySelector('a[href$="/edit?section=git#git-steps"]')`,
	)

	// Verify Set up new Application opens directly (no forced ZIP redirect)
	// and shows links for both Git source and ZIP package repository setup.
	browser.evaluate(
		t,
		`document.querySelector('a[href$="/argocd/application"]').click(); true`,
	)
	browser.wait(
		t,
		`!!document.querySelector('[data-argocd-package-form]') &&
		!!document.querySelector('a[href$="/edit?section=git#git-steps"]') &&
		!!document.querySelector('a[href$="/package-repository/edit?from=argocd"]')`,
	)

	// Configure a managed ArgoCD target.
	var settings repository.ArgoPackageSettings
	f.expect(t, "PUT", "/argocd/application", repository.ArgoPackageInput{
		Config:        upstream.Config,
		EnvironmentID: f.envID,
		ManifestPath:  ".",
		Destination: argocd.Destination{
			Server:    "https://kubernetes.default.svc",
			Namespace: "application-dev",
		},
	}, 200, &settings)

	// Configure the unified Project Settings -> Git source.
	gitURL := fmt.Sprintf(
		"%s/projects/%d/edit?section=git#git-steps",
		server.URL,
		f.projectID,
	)
	browser.navigateBackTest(t, gitURL)
	browser.wait(t, `document.querySelector('#git-steps')?.open === true`)

	repoJSON, err := json.Marshal(remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	browser.evaluate(t, fmt.Sprintf(`(() => {
		const field = document.querySelector('#git-steps [name=repository_url]');
		field.value = %s;
		field.form.elements.branch.value = 'main';
		field.form.querySelector('details summary').click();
		field.form.elements.username.value = %q;
		field.form.elements.password.value = %q;
		document.querySelector('button[form="git-source-form"]').click();
		return true;
	})()`, repoJSON, gitUser, gitPass))

	browser.wait(
		t,
		`location.pathname.endsWith('/edit') && document.querySelector('#git-steps')?.open &&
		!!document.querySelector('#git-steps form[action$="/steps/git-source/disconnect"]')`,
	)
	browser.wait(t, fmt.Sprintf(`(() => {
		const form = document.querySelector('#git-source-form');
		return form.textContent.includes('Credentials saved') &&
			!form.outerHTML.includes(%q) && !form.outerHTML.includes(%q);
	})()`, gitUser, gitPass))

	// Verify the initial check runs immediately and the status panel
	// auto-refreshes into the pending preview without a manual refresh click.
	browser.wait(
		t,
		`document.querySelector('#git-steps')?.textContent.includes('Pending Git Preview') &&
		document.querySelector('[data-git-argocd-preview]')?.textContent.includes('overlays/dev') &&
		document.querySelector('#git-steps')?.textContent.includes('ExistingStep') &&
		!document.querySelector('#git-steps')?.textContent.includes('browser-secret-val') &&
		!document.querySelector('#git-status-panel')?.hasAttribute('hx-trigger')`,
	)

	// Expand diffs and verify Secret redaction.
	browser.evaluate(
		t,
		`document.querySelectorAll('#git-steps li details summary').forEach(s => s.click()); true`,
	)
	browser.wait(
		t,
		`document.querySelector('[data-git-argocd-preview]')?.textContent.includes('Diff redacted for Kubernetes Secret manifest')`,
	)
	browser.screenshot(t, "argocd-git-pending-preview")

	// Approve pending unified revision (steps + ArgoCD workloads atomically).
	browser.evaluate(t, `(() => {
		const cb = document.querySelector('#git-steps [name=confirm_replacement]');
		cb.checked = true;
		cb.form.submit();
		return true;
	})()`)
	browser.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('#git-steps')?.textContent.includes('Applied commit') &&
		document.querySelector('#git-steps')?.textContent.includes(%q)`,
			sha,
		),
	)

	// Verify ArgoCD page displays the compact Project Git source banner.
	browser.navigateBackTest(t, argoURL)
	browser.wait(
		t,
		fmt.Sprintf(
			`!!document.querySelector('[data-argocd-git-status]') &&
		document.querySelector('[data-argocd-git-status]').textContent.includes(%q) &&
		!!document.querySelector('[data-argocd-git-status] a[href$="/edit?section=git#git-steps"]')`,
			sha,
		),
	)

	// Create a release from the approved Git revision and verify Web UI
	// deployment/review works without a ZIP package repository.
	var rel struct{ ID int64 }
	f.expect(
		t,
		"POST",
		"/releases",
		map[string]any{"version": "1.0.0"},
		201,
		&rel,
	)
	deployURL := fmt.Sprintf(
		"%s/projects/%d/deploy?operation=argocd&release_id=%d&environment_id=%d",
		server.URL,
		f.projectID,
		rel.ID,
		f.envID,
	)
	browser.evaluate(t, fmt.Sprintf("location.href = %q; true", deployURL))
	browser.wait(
		t,
		`location.pathname.endsWith('/deploy') &&
		document.readyState === 'complete' &&
		document.body.textContent.includes('Review deployment') &&
		!document.body.textContent.includes('This release has no package to deploy')`,
	)
	browser.evaluate(t, `(() => {
		const btn = Array.from(document.querySelectorAll('button')).find(
			b => b.textContent.includes('Review deployment')
		);
		btn.click();
		return true;
	})()`)
	browser.wait(
		t,
		fmt.Sprintf(
			`document.body.textContent.includes(%q) &&
		!document.body.textContent.includes('This release has no package to deploy') &&
		!!document.querySelector('form[action="/projects/%d/argocd/sync"] button[type="submit"]')`,
			sha,
			f.projectID,
		),
	)

	// Push a second commit and review/approve it directly from New Release.
	sha2 := remote.Commit(t, gitArgoWorkloadFiles(4, "browser-secret-val-2"))
	newRelURL := fmt.Sprintf(
		"%s/projects/%d/releases/new",
		server.URL,
		f.projectID,
	)
	browser.navigateBackTest(t, newRelURL)
	browser.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('#release-create-form')?.textContent.includes('For Git workloads, choose a release version.') &&
		document.querySelector('#release-git-review')?.textContent.includes(%q) &&
		!!document.querySelector('#release-git-review [name=approve_git_revision]') &&
		document.querySelector('#release-git-review [name=approve_git_revision]').checked === false &&
		!document.querySelector('#release-git-review')?.textContent.includes('browser-secret-val-2')`,
			sha2,
		),
	)
	// Verify hx-preserve keeps the user's live checkbox toggle even when
	// changed while a delayed HTMX refresh is in flight.
	browser.evaluate(t, `(() => {
		window.__delayedSwapDone = false;
		const origSend = XMLHttpRequest.prototype.send;
		XMLHttpRequest.prototype.send = function(...args) {
			XMLHttpRequest.prototype.send = origSend;
			const xhr = this;
			const origOnLoad = xhr.onload;
			xhr.onload = function(...largs) {
				setTimeout(() => {
					if (origOnLoad) origOnLoad.apply(xhr, largs);
				}, 250);
			};
			return origSend.apply(xhr, args);
		};
		document.body.addEventListener('htmx:afterSettle', () => {
			window.__delayedSwapDone = true;
		}, { once: true });
		const cb = document.querySelector('#release-git-review [name=approve_git_revision]');
		cb.checked = true;
		document.querySelector('#release-check-git-now').click();
		// Immediately uncheck while the HTMX POST is in flight.
		cb.checked = false;
		return true;
	})()`)
	browser.wait(t, `window.__delayedSwapDone === true`)
	browser.wait(
		t,
		`document.querySelector('#release-git-review [name=approve_git_revision]')?.checked === false`,
	)
	// Verify overlapping real git_poll=1 GET + manual Check Git Now POST do
	// not drop checked approvals through colliding hx-preserve swaps.
	browser.evaluate(t, `(() => {
		window.__overlapDone = false;
		window.__overlapTriggered = false;
		const origSend = XMLHttpRequest.prototype.send;
		let delayed = 2;
		XMLHttpRequest.prototype.send = function(...args) {
			if (delayed-- <= 1) XMLHttpRequest.prototype.send = origSend;
			const xhr = this;
			const origOnLoad = xhr.onload;
			xhr.onload = function(...largs) {
				setTimeout(() => {
					if (origOnLoad) origOnLoad.apply(xhr, largs);
				}, 200);
			};
			return origSend.apply(xhr, args);
		};
		const form = document.querySelector('#release-create-form');
		form.elements.approve_git_revision.checked = true;
		if (form.elements.confirm_git_replacement) {
			form.elements.confirm_git_replacement.checked = true;
		}
		const onBefore = (ev) => {
			const path = ev.detail?.requestConfig?.path || '';
			if (path.includes('git_poll=1') && !window.__overlapTriggered) {
				window.__overlapTriggered = true;
				document.body.removeEventListener('htmx:beforeRequest', onBefore);
				setTimeout(() => {
					document.querySelector('#release-check-git-now')?.click();
					setTimeout(() => { window.__overlapDone = true; }, 450);
				}, 20);
			}
		};
		document.body.addEventListener('htmx:beforeRequest', onBefore);
		if (!document.querySelector('#release-git-review[hx-get]')) {
			document.querySelector('#release-check-git-now')?.click();
		}
		return true;
	})()`)
	browser.wait(
		t,
		`window.__overlapTriggered === true && window.__overlapDone === true`,
	)
	browser.wait(t, `(() => {
		const form = document.querySelector('#release-create-form');
		return form.elements.approve_git_revision?.checked === true &&
			(!form.elements.confirm_git_replacement || form.elements.confirm_git_replacement.checked === true);
	})()`)
	// Verify a delayed refresh is aborted by form submit and cannot remove
	// approval checkboxes after a 422 validation failure before retry.
	browser.evaluate(t, `(() => {
		window.__retryReady = false;
		const origOpen = XMLHttpRequest.prototype.open;
		const origSend = XMLHttpRequest.prototype.send;
		XMLHttpRequest.prototype.open = function(method, url, ...rest) {
			this.__url = String(url);
			return origOpen.call(this, method, url, ...rest);
		};
		XMLHttpRequest.prototype.send = function(...args) {
			const xhr = this;
			if (xhr.__url && (xhr.__url.includes('git-check') || xhr.__url.includes('git_poll=1'))) {
				const origOnLoad = xhr.onload;
				xhr.onload = function(...largs) {
					setTimeout(() => {
						if (origOnLoad) origOnLoad.apply(xhr, largs);
					}, 300);
				};
			}
			return origSend.apply(xhr, args);
		};
		const form = document.querySelector('#release-create-form');
		form.elements.version.value = '1.0.0'; // duplicate -> 422
		form.elements.approve_git_revision.checked = true;
		if (form.elements.confirm_git_replacement) {
			form.elements.confirm_git_replacement.checked = true;
		}
		document.querySelector('#release-check-git-now').click();
		// Submit duplicate version while refresh is in flight.
		setTimeout(() => {
			document.querySelector('#release-create-form button[type="submit"]').click();
			setTimeout(() => {
				XMLHttpRequest.prototype.open = origOpen;
				XMLHttpRequest.prototype.send = origSend;
				window.__retryReady = true;
			}, 500);
		}, 30);
		return true;
	})()`)
	browser.wait(t, `window.__retryReady === true`)
	browser.wait(t, `(() => {
		const form = document.querySelector('#release-create-form');
		return !!document.querySelector('#release-create-error') &&
			form.elements.approve_git_revision?.checked === true &&
			(!form.elements.confirm_git_replacement || form.elements.confirm_git_replacement.checked === true);
	})()`)
	browser.screenshot(t, "argocd-git-release-review")
	browser.evaluate(t, `(() => {
		const form = document.querySelector('#release-create-form');
		form.elements.version.value = '2.0.0';
		form.querySelector('button[type="submit"]').click();
		return true;
	})()`)
	browser.wait(
		t,
		`location.pathname.endsWith('/releases') && document.body.textContent.includes('2.0.0')`,
	)
	var afterRelStatus gitArgoSourceResponse
	f.expect(t, "GET", "/steps/git-source", nil, 200, &afterRelStatus)
	if afterRelStatus.AppliedSHA != sha2 || afterRelStatus.PendingSHA != "" {
		t.Fatalf(
			"browser atomic release did not apply sha2: %+v",
			afterRelStatus,
		)
	}
	releases, err := h.repo.Queries.ListReleasesByProject(
		t.Context(),
		f.projectID,
	)
	if err != nil {
		t.Fatal(err)
	}
	var rel2ID int64
	for _, rel := range releases {
		if rel.Version == "2.0.0" {
			rel2ID = rel.ID
		}
	}
	snap2, err := h.repo.Queries.GetReleaseArgoGitSnapshot(t.Context(), rel2ID)
	if err != nil || snap2.CommitSha != sha2 {
		t.Fatalf("release 2.0.0 snapshot = %+v, err=%v", snap2, err)
	}

	// Trigger ArgoCD drift via manual manifest_path edit and verify warning in Project Settings -> Git.
	browser.navigateBackTest(t, gitURL)
	browser.wait(t, `document.querySelector('#git-steps')?.open === true &&
		document.querySelectorAll('#git-status-panel').length === 1`)
	f.expect(t, "GET", "/argocd/application", nil, 200, &settings)
	f.expect(t, "PUT", "/argocd/application", repository.ArgoPackageInput{
		Config:        upstream.Config,
		Revision:      settings.Connection.Revision,
		EnvironmentID: f.envID,
		ManifestPath:  "overlays/manual",
		Destination: argocd.Destination{
			Server:    "https://kubernetes.default.svc",
			Namespace: "application-dev",
		},
	}, 200, &settings)
	browser.evaluate(
		t,
		`document.querySelector('#refresh-git-status').click(); true`,
	)
	// Let the release review's queued Git check finish before the export
	// starts a second Git operation against the same fixture.
	browser.wait(t, `!!document.querySelector('[data-git-argocd-drift]') &&
		!!document.querySelector('#git-status-panel:not([hx-trigger])') &&
		!document.querySelector('.htmx-settling, .htmx-request, .htmx-added')`)
	browser.screenshot(t, "argocd-git-drift-warning")

	// Open Export dropdown -> Push to Git repository modal -> push branch with auto-MR.
	browser.evaluate(
		t,
		`document.querySelector('[data-git-export-menu] summary').click(); true`,
	)
	browser.wait(
		t,
		`document.querySelector('[data-git-export-menu]')?.open === true`,
	)
	browser.evaluate(
		t,
		`document.querySelector('[data-git-export-push-trigger]').click(); true`,
	)
	browser.wait(
		t,
		`document.querySelector('#git-export-push-dialog')?.open === true`,
	)
	browser.screenshot(t, "argocd-git-export-push-modal")
	browser.evaluate(t, `(() => {
		const form = document.querySelector('#git-export-push-form');
		form.elements.branch.value = 'durpdeploy/browser-argo-export';
		form.addEventListener('htmx:afterRequest', event => {
			window.gitExportStatus = event.detail.xhr.status;
		}, {once: true});
		form.querySelector('button[type="submit"]').click();
		return true;
	})()`)
	browser.wait(t, `window.gitExportStatus !== undefined`)
	status := string(browser.evaluate(t, `window.gitExportStatus`))
	if status != "200" {
		t.Fatalf("Git export returned HTTP %s, want 200", status)
	}
	browser.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('#git-steps')?.textContent.includes('durpdeploy/browser-argo-export') &&
		!!document.querySelector('#git-steps a[href=%q]')`,
			wantMR,
		),
	)
	browser.screenshot(t, "argocd-git-push-success")

	// Verify Viewer sees read-only panel with zero write affordances.
	viewer := seedAPIUser(
		t,
		h.repo,
		"git-argo-browser-viewer@example.com",
		"viewer",
	)
	if err := h.repo.Queries.AddProjectMember(t.Context(), db.AddProjectMemberParams{
		ProjectID: f.projectID, UserID: viewer.ID, Role: "viewer",
	}); err != nil {
		t.Fatal(err)
	}
	viewerSession := rand.Text()
	if _, err := h.repo.Queries.CreateSession(t.Context(), db.CreateSessionParams{
		ID: viewerSession, UserID: viewer.ID, CsrfToken: rand.Text(),
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	browser.setBackTestSession(t, server.URL, viewerSession)
	// Navigate off gitURL first so Chrome performs a full document load as
	// Viewer instead of treating #git-steps as a same-document hash scroll.
	browser.navigateBackTest(t, argoURL)
	browser.navigateBackTest(t, gitURL)
	browser.wait(t, `document.querySelector('#git-steps')?.open === true &&
		!document.querySelector('#git-source-form') &&
		!document.querySelector('#check-git-now') &&
		!document.querySelector('[data-git-export-menu]')`)
}
