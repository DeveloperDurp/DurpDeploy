//go:build e2e && packagebrowser

package api_test

import "testing"

func TestSecurityRecoveryRegenerationBrowserE2E(t *testing.T) {
	f, _, source := newRecoveryRegenerationFixture(t)
	browser := startPackageBrowser(t)
	browser.setBackTestSession(t, f.server.URL, source)
	browser.navigateBackTest(t, f.server.URL+"/settings/security")
	browser.evaluate(t, `
		document.querySelector('[aria-label="Regenerate recovery codes"]').click();
		true
	`)
	browser.wait(t, `(() => {
		const codes = [...document.querySelectorAll('.recovery-code')];
		return document.querySelector('h1')?.textContent === 'Save your recovery codes' &&
			codes.length === 10 && codes.every(code =>
				code.getClientRects().length && /^[0-9A-F]{4}(-[0-9A-F]{4}){7}$/.test(code.textContent));
	})()`)
	// Remove credential values from the document before capturing evidence.
	browser.evaluate(t, `
		for (const code of document.querySelectorAll('.recovery-code')) {
			code.textContent = code.textContent.replace(/[0-9A-F]/g, '•');
		}
		true
	`)
	browser.screenshot(t, "recovery-regeneration-redacted")
	browser.evaluate(t, `
		[...document.querySelectorAll('a[href="/settings/security"]')]
			.find(link => link.textContent.trim() === 'Back to Security').click();
		true
	`)
	browser.waitBackTestURL(t, f.server.URL+"/settings/security")
	browser.wait(
		t,
		`document.querySelector('[aria-label="Regenerate recovery codes"]') &&
		!document.querySelector('.recovery-code')`,
	)
}
