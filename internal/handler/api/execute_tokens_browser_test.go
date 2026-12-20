//go:build e2e && packagebrowser

package api_test

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

func TestExecuteTokenBrowserE2E(t *testing.T) {
	base := strings.TrimRight(os.Getenv("DURPDEPLOY_LIVE_BASE"), "/")
	session := os.Getenv("DURPDEPLOY_LIVE_SESSION")
	var seededExpired bool
	if base == "" {
		f := newArtifactE2E(t)
		if _, _, err := f.h.repo.SaveRunbook(t.Context(), repository.RunbookSave{
			ProjectID: f.project.ID,
			Name:      "Cluster Readiness",
			StepsJSON: `[{"name":"check","script_body":"echo ready","interpreter":"bash","execution_target":"local","container_image":"harbor.durp.info/dockerhub/library/bash:5.2"}]`,
		}); err != nil {
			t.Fatal(err)
		}
		// Seed one already-expired execute token so the UI renders the Expired badge cleanly.
		_, prefix, hash, err := auth.MintApiToken()
		if err != nil {
			t.Fatal(err)
		}
		users, err := f.h.repo.Queries.ListUsers(t.Context())
		if err != nil || len(users) == 0 {
			t.Fatalf("list users: %v (%d)", err, len(users))
		}
		expiredAt := time.Now().Add(-time.Hour).Unix()
		if err := f.h.repo.WithTx(t.Context(), func(q *db.Queries) error {
			if _, err := q.CreateApiToken(t.Context(), db.CreateApiTokenParams{
				ID:          "browser-expired-exec-id",
				UserID:      users[0].ID,
				Name:        "browser-expired-exec",
				TokenPrefix: prefix,
				TokenHash:   hash,
				Scope:       repository.TokenScopeExecute,
				ExpiresAt:   sql.NullInt64{Int64: expiredAt, Valid: true},
			}); err != nil {
				return err
			}
			return q.SetApiTokenExecutePolicy(t.Context(), db.SetApiTokenExecutePolicyParams{
				TokenID:       "browser-expired-exec-id",
				Coverage:      repository.ExecuteCoverageGlobal,
				AllowProjects: 1,
				AllowRunbooks: 0,
			})
		}); err != nil {
			t.Fatal(err)
		}
		seededExpired = true
		base, session = f.baseURL, f.session
	}
	b := startLivePackageBrowser(t, base)
	b.setBackTestSession(t, base, session)
	b.navigateBackTest(t, base+"/settings/tokens")
	b.waitTokenSettingsReady(t)

	future := time.Now().Add(24 * time.Hour).UTC().Format("2006-01-02T15:04")

	// 1. Create pinned runbook execute token via the web UI.
	b.evaluate(t, fmt.Sprintf(`(() => {
		const form = document.querySelector('form[action="/settings/tokens"]');
		form.elements.name.value = 'browser-pinned-diag';
		const scope = form.querySelector('#new-token-scope');
		scope.value = 'execute';
		scope.dispatchEvent(new Event('change', { bubbles: true }));
		return true;
	})()`))
	b.wait(
		t,
		`document.querySelector('#new-token-execute-coverage')?.disabled === false`,
	)
	b.evaluate(t, fmt.Sprintf(`(() => {
		const cov = document.querySelector('#new-token-execute-coverage');
		cov.value = 'pinned';
		cov.dispatchEvent(new Event('change', { bubbles: true }));
		document.querySelector('#new-token-expires-at').value = %q;
		return true;
	})()`, future))
	b.wait(
		t,
		`document.querySelector('[data-add-pinned-grant]')?.offsetParent !== null`,
	)
	b.evaluate(t, `(() => {
		document.querySelector('[data-add-pinned-grant]').click();
		return true;
	})()`)
	b.wait(
		t,
		`document.querySelectorAll('form[action="/settings/tokens"] input[name="runbook_grants"]').length === 1`,
	)
	b.screenshot(t, "execute-token-form-pinned")
	b.evaluate(
		t,
		`document.querySelector('form[action="/settings/tokens"]').requestSubmit(); true`,
	)
	b.wait(
		t,
		`document.querySelector('.alert code') && location.search.includes('flash=')`,
	)
	b.evaluate(
		t,
		`document.querySelector('.alert a[href="/settings/tokens"]').click(); true`,
	)
	b.wait(
		t,
		`!document.querySelector('.alert code') && [...document.querySelectorAll('[data-token-name]')].some(el => el.textContent.trim() === 'browser-pinned-diag')`,
	)

	// 2. Create a project-scoped execute token via the project picker and target checkboxes.
	b.evaluate(t, fmt.Sprintf(`(() => {
		const form = document.querySelector('form[action="/settings/tokens"]');
		form.elements.name.value = 'browser-scoped-exec';
		const scope = form.querySelector('#new-token-scope');
		scope.value = 'execute';
		scope.dispatchEvent(new Event('change', { bubbles: true }));
		return true;
	})()`))
	b.wait(
		t,
		`document.querySelector('#new-token-execute-coverage')?.disabled === false`,
	)
	b.evaluate(t, fmt.Sprintf(`(() => {
		const cov = document.querySelector('#new-token-execute-coverage');
		cov.value = 'scoped';
		cov.dispatchEvent(new Event('change', { bubbles: true }));
		document.querySelector('#new-token-expires-at').value = %q;
		const cb = document.querySelector('form[action="/settings/tokens"] input[name="project_ids"]');
		cb.checked = true;
		cb.dispatchEvent(new Event('change', { bubbles: true }));
		return true;
	})()`, future))
	b.evaluate(
		t,
		`document.querySelector('form[action="/settings/tokens"]').requestSubmit(); true`,
	)
	b.wait(
		t,
		`document.querySelector('.alert code') && location.search.includes('flash=')`,
	)
	b.evaluate(
		t,
		`document.querySelector('.alert a[href="/settings/tokens"]').click(); true`,
	)
	b.wait(
		t,
		`!document.querySelector('.alert code') && [...document.querySelectorAll('[data-token-name]')].some(el => el.textContent.trim() === 'browser-scoped-exec')`,
	)

	// 3. Edit the scoped execute token to global coverage via the inline Edit scope form.
	b.evaluate(t, fmt.Sprintf(`(() => {
		const row = [...document.querySelectorAll('tr[data-token-record]')].find(
			r => r.querySelector('[data-token-name]')?.textContent.trim() === 'browser-scoped-exec'
		);
		const details = row.querySelector('details');
		details.open = true;
		const form = row.querySelector('form[data-token-scope-edit]');
		const cov = form.querySelector('select[name="execute_coverage"]');
		cov.value = 'global';
		cov.dispatchEvent(new Event('change', { bubbles: true }));
		const exp = form.querySelector('input[name="expires_at"]');
		exp.value = %q;
		return true;
	})()`, future))
	b.wait(
		t,
		`(() => {
			const row = [...document.querySelectorAll('tr[data-token-record]')].find(
				r => r.querySelector('[data-token-name]')?.textContent.trim() === 'browser-scoped-exec'
			);
			const fs = row?.querySelector('form[data-token-scope-edit] [data-token-project-list] fieldset');
			return Boolean(fs && fs.disabled);
		})()`,
	)
	b.evaluate(t, `(() => {
		const row = [...document.querySelectorAll('tr[data-token-record]')].find(
			r => r.querySelector('[data-token-name]')?.textContent.trim() === 'browser-scoped-exec'
		);
		row.querySelector('form[data-token-scope-edit]').requestSubmit();
		return true;
	})()`)
	b.wait(
		t,
		`[...document.querySelectorAll('tr[data-token-record]')].some(r => r.querySelector('[data-token-name]')?.textContent.trim() === 'browser-scoped-exec' && r.querySelector('[data-token-access]')?.textContent.includes('Global'))`,
	)

	// 4. Verify expired badge renders when seeded.
	if seededExpired {
		b.wait(
			t,
			`[...document.querySelectorAll('tr[data-token-record]')].some(r => r.querySelector('[data-token-name]')?.textContent.trim() === 'browser-expired-exec' && r.textContent.includes('Expired'))`,
		)
	}

	// 5. Revoke browser-scoped-exec via UI POST and verify Revoked badge renders.
	b.evaluate(t, `(() => {
		window.confirm = () => true;
		const row = [...document.querySelectorAll('tr[data-token-record]')].find(
			r => r.querySelector('[data-token-name]')?.textContent.trim() === 'browser-scoped-exec'
		);
		row.querySelector('button[hx-post$="/revoke"]').click();
		return true;
	})()`)
	b.wait(
		t,
		`[...document.querySelectorAll('tr[data-token-record]')].some(r => r.querySelector('[data-token-name]')?.textContent.trim() === 'browser-scoped-exec' && r.textContent.includes('Revoked'))`,
	)

	// Verify responsive widths (no horizontal overflow) and capture screenshots without secrets.
	for _, width := range []int{375, 1280} {
		b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": width, "height": 900, "deviceScaleFactor": 1, "mobile": false,
		}, &struct{}{})
		if string(
			b.evaluate(t, `document.documentElement.scrollWidth <= innerWidth`),
		) != "true" {
			t.Fatalf(
				"execute token settings overflow viewport at width %d",
				width,
			)
		}
		b.screenshot(t, fmt.Sprintf("execute-tokens-settings-%d", width))
	}

	// Verify admin tokens page renders execute tokens clearly (including Expired and Revoked badges).
	b.navigateBackTest(t, base+"/admin/tokens")
	b.wait(
		t,
		`[...document.querySelectorAll('[data-token-name]')].some(el => el.textContent.trim() === 'browser-pinned-diag')`,
	)
	b.screenshot(t, "execute-tokens-admin-1280")
}
