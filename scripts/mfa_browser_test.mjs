import { createHmac } from "node:crypto";
import { chromium } from "playwright";
import { mkdir, writeFile } from "node:fs/promises";
import { basename, join } from "node:path";
import { navigationLoadingContract } from "./navigation_browser_contract.mjs";

import {
	addAuthenticator,
	check,
	createUser,
	mintToken,
	passwordLogin,
	startApp,
	stopApp,
} from "./mfa_browser_support.mjs";

const root = new URL("..", import.meta.url).pathname;
const passwords = {
	admin: "admin-password-1234",
	deployer: "deployer-password-1234",
	viewer: "viewer-password-1234",
};
const longDeployerName = "Deployer With An Intentionally Long Display Name For Navbar Regression Coverage";

function emitScenario(id) {
	console.log(JSON.stringify({ scenario_id: id, engine: "sqlite", result: "pass" }));
}

async function visibleAccountSummary(page, role) {
	const summary = page.locator("details[data-account-menu] > summary:visible").filter({ hasText: `(${role})` });
	await summary.waitFor();
	return summary;
}

async function revealMobileAccountMenu(page) {
	const mobileNav = page.locator("details[data-mobile-nav]");
	if (
		(await mobileNav.isVisible()) &&
		!(await mobileNav.evaluate((element) => element.open))
	) {
		await mobileNav.locator(":scope > summary").click();
		await mobileNav.locator(":scope > ul").waitFor({ state: "visible" });
	}
}

function monitorBrowserErrors(page, errors) {
	page.on("console", (message) => {
		if (message.type() === "error") errors.push(message.text());
	});
	page.on("pageerror", (error) => errors.push(error.message));
}

async function accountContract(page, url, role, tokensVisible, artifactDir) {
	for (const width of [375, 768, 1280]) {
		await page.setViewportSize({ height: 900, width });
		await page.goto(`${url}/`);
		await revealMobileAccountMenu(page);
		const summary = await visibleAccountSummary(page, role);
		const summaryElement = await summary.elementHandle();
		check(summaryElement !== null, `${role} account summary is missing`);
		if (role === "deployer") {
			const label = `${longDeployerName} (${role})`;
			check(
				await summary.evaluate((element, expected) =>
					element.title === expected &&
					element.getAttribute("aria-label") === expected &&
					element.textContent?.trim() === expected &&
					element.scrollWidth <= element.clientWidth,
				label,
			),
				`long account name is not fully visible at ${width}px`,
			);
		}
		await summary.focus();
		await page.keyboard.press("Enter");
		const menu = summary.locator("xpath=following-sibling::ul");
		if (width === 375 && role === "deployer") {
			check(
				await summary.evaluate((element) =>
					element.scrollWidth <= element.clientWidth &&
					element.scrollHeight <= element.clientHeight,
				),
				`${role} account summary fits horizontally and vertically at ${width}px`,
			);
		}
		await menu.locator('a[href="/settings/profile"]').waitFor({ state: "visible" });
		await menu.locator('a[href="/settings/security"]').waitFor({ state: "visible" });
		await menu.locator('a[href="/settings/version"]').waitFor({ state: "visible" });
		await check((await menu.locator('a[href="/settings/tokens"]').count()) === (tokensVisible ? 1 : 0), `${role} token visibility is wrong`);
		await check(await menu.locator('button[type="submit"]', { hasText: "Logout" }).isVisible(), `${role} lacks Logout`);
		const labels = await menu.locator("a, button").allTextContents();
		const expected = ["Documentation", "API documentation", "Profile", "Security", "Version"];
		if (tokensVisible) expected.push("Tokens");
		expected.push("Logout");
		check(labels.join("|") === expected.join("|"), `${role} account order is wrong`);
		await page.keyboard.press("Escape");
		await page.waitForFunction((element) => !element.parentElement?.open, summaryElement);
		await page.waitForFunction((element) => document.activeElement === element, summaryElement);
		await check(await summaryElement.evaluate((element) => document.activeElement === element), `${role} escape did not return focus`);
		await revealMobileAccountMenu(page);
		await summary.focus();
		await page.keyboard.press("Space");
		await page.locator("body").click({ position: { x: 1, y: 1 } });
		await page.waitForFunction((element) => !element.parentElement?.open, summaryElement);
		await page.waitForFunction((element) => document.activeElement === element, summaryElement);
		await check(!(await summaryElement.evaluate((element) => element.parentElement?.open)), `${role} outside click did not close menu`);
		await check(await summaryElement.evaluate((element) => document.activeElement === element), `${role} outside click did not return focus`);
		const mobileNav = page.locator("details[data-mobile-nav]");
		if (await mobileNav.isVisible()) {
			const mobileSummary = mobileNav.locator(":scope > summary");
			const mobileSummaryElement = await mobileSummary.elementHandle();
			check(mobileSummaryElement !== null, "mobile navigation summary is missing");
			await mobileSummary.focus();
			await page.keyboard.press("Escape");
			await page.waitForFunction((element) => !element.parentElement?.open, mobileSummaryElement);
			await page.waitForFunction((element) => document.activeElement === element, mobileSummaryElement);
			await check(await mobileSummaryElement.evaluate((element) => document.activeElement === element), "mobile navigation escape did not return focus");
			await mobileSummary.focus();
			await page.keyboard.press("Space");
			await page.locator("body").click({ position: { x: 1, y: 1 } });
			await page.waitForFunction((element) => !element.parentElement?.open, mobileSummaryElement);
			await page.waitForFunction((element) => document.activeElement === element, mobileSummaryElement);
			await check(await mobileSummaryElement.evaluate((element) => document.activeElement === element), "mobile navigation outside click did not return focus");
		}
		const clipped = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth);
		check(!clipped, `${role} clips at ${width}px`);
		await page.screenshot({ path: join(artifactDir, `${role}-${width}.png`) });
	}
	await page.goto(`${url}/settings/security`);
	const active = await (await visibleAccountSummary(page, role)).getAttribute("class");
	check(active?.includes("active"), `${role} security path is not active`);
	const topLevelTokens = await page.locator('a[href="/settings/tokens"]').evaluateAll((links) => links.some((link) => !link.closest("details[data-account-menu]")));
	check(!topLevelTokens, "Tokens escaped the account dropdown");
}

async function reauthenticate(page, url) {
	await page.goto(`${url}/settings/security/reauth`);
	await page.locator('input[name="password"]').fill(passwords.deployer);
	await page.getByRole("button", { name: "Continue" }).click();
	const security = page.getByRole("heading", { name: "Security", exact: true });
	const factor = page.getByRole("heading", { name: "Verify your factor", exact: true });
	await security.or(factor).waitFor();
	if (await factor.isVisible()) {
		await page.getByRole("button", { name: "Use a passkey" }).click();
	}
	await security.waitFor();
}

function totpCode(seed, at = Date.now()) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
	let buffer = 0;
	let bits = 0;
	const bytes = [];
	for (const character of seed) {
		if (character === "=") break;
		buffer = (buffer << 5) | alphabet.indexOf(character);
		bits += 5;
		if (bits >= 8) {
			bytes.push((buffer >>> (bits - 8)) & 0xff);
			bits -= 8;
		}
	}
	const counter = Buffer.alloc(8);
	counter.writeBigUInt64BE(BigInt(Math.floor(at / 30_000)));
	const digest = createHmac("sha1", Buffer.from(bytes)).update(counter).digest();
	const offset = digest[digest.length - 1] & 0x0f;
	const value = ((digest[offset] & 0x7f) << 24) |
		(digest[offset + 1] << 16) |
		(digest[offset + 2] << 8) |
		digest[offset + 3];
	return String(value % 1_000_000).padStart(6, "0");
}

async function enrollTOTP(page, url) {
	await reauthenticate(page, url);
	await page.getByRole("button", { name: "Set up authenticator" }).click();
	await page.getByRole("heading", { name: "Set up authenticator" }).waitFor();
	check(await page.getByAltText("Authenticator setup QR code").evaluate(async (image) => {
		try {
			await image.decode();
			return image.naturalWidth > 0 && image.naturalHeight > 0;
		} catch {
			return false;
		}
	}), "TOTP enrollment QR code did not load");
	const seed = (await page.locator("#totp-manual-key").textContent())?.trim();
	check(seed, "TOTP enrollment did not show a manual key");
	await page.locator("#totp-confirm-code").fill(totpCode(seed));
	await Promise.all([
		page.waitForURL(`${url}/login`),
		page.getByRole("button", { name: "Confirm authenticator" }).click(),
	]);
	await passkeyLogin(page, url);
	return seed;
}

async function confirmationReplacementContract(form, opener, dialog) {
	for (let replacement = 0; replacement < 3; replacement += 1) {
		await form.evaluate((element) => element.replaceWith(element.cloneNode(true)));
		await dialog.evaluate((element) => element.replaceWith(element.cloneNode(true)));
	}
	for (const support of ["missing-constructor", "missing-showModal", "missing-dialog"]) {
		check(await form.evaluate((element, support) => {
			const attribute = element.getAttributeNames().find((name) => /^data-.*-dialog$/.test(name));
			const dialog = document.getElementById(element.getAttribute(attribute));
			const constructor = window.HTMLDialogElement;
			const showModal = dialog.showModal;
			if (support === "missing-constructor") window.HTMLDialogElement = undefined;
			if (support === "missing-showModal") dialog.showModal = undefined;
			if (support === "missing-dialog") dialog.remove();
			try {
				const event = new SubmitEvent("submit", { bubbles: true, cancelable: true });
				element.dispatchEvent(event);
				return !event.defaultPrevented;
			} finally {
				window.HTMLDialogElement = constructor;
				dialog.showModal = showModal;
				if (support === "missing-dialog") element.after(dialog);
			}
		}, support), `${support} blocked ordinary confirmation form submission`);
	}
	await opener.click();
	await dialog.waitFor({ state: "visible" });
	await dialog.locator("h2").click();
	check(await dialog.evaluate((element) => element.open), "dialog content click dismissed confirmation");
	const openerHTML = await opener.evaluate((element) => {
		const html = element.outerHTML;
		element.focus = () => { throw new Error("disconnected opener received focus"); };
		element.remove();
		return html;
	});
	await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
	await dialog.waitFor({ state: "hidden" });
	await form.evaluate((element, html) => element.insertAdjacentHTML("beforeend", html), openerHTML);
}

async function noJSConfirmationContract(page, prefix, dialogID) {
	const context = await page.context().browser().newContext({ javaScriptEnabled: false });
	try {
		await context.addCookies(await page.context().cookies());
		const fallbackPage = await context.newPage();
		await fallbackPage.goto(page.url());
		const form = fallbackPage.locator(`form[data-${prefix}-dialog="${dialogID}"]`);
		const expected = await form.evaluate((element) => ({
			action: element.action,
			fields: new URLSearchParams(new FormData(element)).toString(),
		}));
		check(new URLSearchParams(expected.fields).get("csrf_token"), "no-JS confirmation lacks CSRF protection");
		let posts = 0;
		// Capture the browser contract without consuming the factors needed by the real confirmation below.
		await fallbackPage.route(expected.action, async (route) => {
			check(route.request().method() === "POST", "no-JS confirmation did not POST");
			check(route.request().postData() === expected.fields, "no-JS confirmation changed form fields");
			posts += 1;
			await route.fulfill({ status: 204 });
		});
		await Promise.all([
			fallbackPage.waitForResponse(expected.action),
			form.locator('button[type="submit"]').evaluate((button) => button.click()),
		]);
		check(posts === 1, "no-JS confirmation did not submit exactly once");
	} finally {
		await context.close();
	}
}

async function repeatConfirmation(button) {
	await button.evaluate((element) => {
		const form = element.form;
		for (let click = 0; click < 3; click += 1) {
			element.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
		}
		form.requestSubmit();
		form.requestSubmit();
	});
}

async function passkeyDeleteConfirmationContract(page, url, token, artifactDir) {
	await reauthenticate(page, url);
	await page.goto(`${url}/settings/security`);
	const form = page.locator('form[data-passkey-delete-dialog]').first();
	const opener = form.getByRole("button", { name: "Delete" });
	const dialogID = await form.getAttribute("data-passkey-delete-dialog");
	check(dialogID !== null, "passkey delete form is missing its dialog target");
	const dialog = page.locator(`#${dialogID}`);
	let posts = 0;
	const countDeletePost = (request) => {
		if (
			request.method() === "POST" &&
			new URL(request.url()).pathname === "/settings/security/passkeys/delete"
		) {
			posts += 1;
		}
	};
	page.on("request", countDeletePost);
	try {
		await noJSConfirmationContract(page, "passkey-delete", dialogID);
		await confirmationReplacementContract(form, opener, dialog);
		for (const [width, dismiss] of [
			[375, async () => dialog.getByRole("button", { name: "Cancel", exact: true }).press("Escape")],
			[768, async () => dialog.getByRole("button", { name: "Cancel", exact: true }).click()],
			[1280, async () => dialog.click({ position: { x: 1, y: 1 } })],
		]) {
			await page.setViewportSize({ height: 900, width });
			await dialog.evaluate((element) => {
				element.replaceWith(element.cloneNode(true));
			});
			await opener.click();
			await dialog.waitFor({ state: "visible" });
			await dialog.evaluate((element) => Promise.all(element.getAnimations({ subtree: true }).map((animation) => animation.finished)));
			await page.screenshot({ path: join(artifactDir, `passkey-delete-dialog-${width}.png`) });
			await dialog.getByRole("button", { name: "Cancel", exact: true }).focus();
			await dismiss();
			check(!(await dialog.evaluate((element) => element.open)), "passkey delete dismissal did not close the dialog");
			await check(
				await opener.evaluate((element) => document.activeElement === element),
				"passkey delete dismissal did not restore opener focus",
			);
			check(!(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth)), `passkey delete dialog clips at ${width}px`);
		}
		check(posts === 0, "passkey delete dismissal submitted a request");
		await opener.click();
		await dialog.waitFor({ state: "visible" });
		await Promise.all([
			page.waitForResponse((response) =>
				response.status() === 303 &&
				new URL(response.url()).pathname === "/settings/security/passkeys/delete",
			),
			page.waitForNavigation({ url: `${url}/settings/security` }),
			repeatConfirmation(dialog.getByRole("button", { name: "Confirm delete" })),
		]);
		check(posts === 1, "passkey delete confirm did not submit exactly once");
		check(await form.count() === 0, "confirmed passkey deletion retained the credential");
		await page.goto(`${url}/`);
		check(new URL(page.url()).pathname === "/", "passkey deletion ended the current browser session");
		const tokenResponse = await fetch(`${url}/api/v1/users/me`, {
			headers: { Authorization: `Bearer ${token}` },
		});
		check(tokenResponse.ok, "passkey deletion revoked bearer API token");
	} finally {
		page.off("request", countDeletePost);
	}
}

async function securityDisableConfirmationContract(page, url, token, artifactDir) {
	await page.goto(`${url}/settings/security`);
	const form = page.locator('form[data-security-disable-dialog]');
	const opener = form.getByRole("button", { name: "Disable MFA" });
	const dialogID = await form.getAttribute("data-security-disable-dialog");
	check(dialogID !== null, "security disable form is missing its dialog target");
	const dialog = page.locator(`#${dialogID}`);
	let posts = 0;
	const countDisablePost = (request) => {
		if (
			request.method() === "POST" &&
			new URL(request.url()).pathname === "/settings/security/disable"
		) {
			posts += 1;
		}
	};
	page.on("request", countDisablePost);
	try {
		await noJSConfirmationContract(page, "security-disable", dialogID);
		await confirmationReplacementContract(form, opener, dialog);
		for (const [width, dismiss] of [
			[375, async () => dialog.getByRole("button", { name: "Cancel", exact: true }).press("Escape")],
			[768, async () => dialog.getByRole("button", { name: "Cancel", exact: true }).click()],
			[1280, async () => dialog.click({ position: { x: 1, y: 1 }})],
		]) {
			await page.setViewportSize({ height: 900, width });
			await opener.click();
			await dialog.waitFor({ state: "visible" });
			await dialog.evaluate((element) => Promise.all(element.getAnimations({ subtree: true }).map((animation) => animation.finished)));
			await page.screenshot({ path: join(artifactDir, `security-disable-dialog-${width}.png`) });
			await dialog.getByRole("button", { name: "Cancel", exact: true }).focus();
			await dismiss();
			check(!(await dialog.evaluate((element) => element.open)), "security disable dismissal did not close the dialog");
			await check(
				await opener.evaluate((element) => document.activeElement === element),
				"security disable dismissal did not restore opener focus",
			);
			check(!(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth)), `security disable dialog clips at ${width}px`);
		}
		check(posts === 0, "security disable dismissal submitted a request");
		await opener.click();
		await dialog.waitFor({ state: "visible" });
		await Promise.all([
			page.waitForResponse((response) =>
				response.status() === 303 &&
				new URL(response.url()).pathname === "/settings/security/disable",
			),
			page.waitForURL(`${url}/login`),
			repeatConfirmation(dialog.getByRole("button", { name: "Confirm disable" })),
		]);
		check(posts === 1, "security disable confirm did not submit exactly once");
		const tokenResponse = await fetch(`${url}/api/v1/users/me`, {
			headers: { Authorization: `Bearer ${token}` },
		});
		check(tokenResponse.ok, "security disable revoked bearer API token");
	} finally {
		page.off("request", countDisablePost);
	}
}

async function enrollPasskey(page, url, name, authenticator, artifactDir) {
	await reauthenticate(page, url);
	const nameInput = page.locator("#passkey-name");
	check(await nameInput.getAttribute("maxlength") === "255", "passkey name lacks the shared browser limit");
	await nameInput.fill("a".repeat(256));
	check((await nameInput.inputValue()).length === 255, "passkey name accepts excess typed characters");
	const csrf = await page.locator('meta[name="csrf-token"]').getAttribute("content");
	for (const invalidName of ["a".repeat(256), "🔑".repeat(128)]) {
		const response = await page.request.post(url + "/settings/security/passkeys/begin", {
			form: { name: invalidName, csrf_token: csrf },
		});
		check(response.status() === 422, "passkey enrollment API accepts an oversized name");
		check((await response.text()).includes("1 to 255"), "passkey enrollment API hides the name error");
	}
	if (authenticator) {
		// Chrome allows one internal virtual authenticator; remove its first
		// credential after reauthentication to model enrolling a second device.
		const { credentials } = await authenticator.cdp.send(
			"WebAuthn.getCredentials",
			{ authenticatorId: authenticator.authenticatorId },
		);
		check(credentials.length === 1, "virtual authenticator credential count is wrong");
		await authenticator.cdp.send("WebAuthn.removeCredential", {
			authenticatorId: authenticator.authenticatorId,
			credentialId: credentials[0].credentialId,
		});
	}
	let registrationBegins = 0;
	const countRegistrationBegin = (request) => {
		if (
			request.method() === "POST" &&
			new URL(request.url()).pathname === "/settings/security/passkeys/begin"
		) {
			registrationBegins += 1;
		}
	};
	page.on("request", countRegistrationBegin);
	try {
		await page.locator("[data-webauthn-register]").evaluate((form) => {
			for (let replacement = 0; replacement < 3; replacement += 1) {
				form.replaceWith(form.cloneNode(true));
				form = document.querySelector("[data-webauthn-register]");
			}
		});
		await page.locator("#passkey-name").fill(name);
		await page.getByRole("button", { name: "Add passkey" }).click();
		await page.getByRole("heading", { name: "Test your passkey" }).waitFor();
		check(registrationBegins === 1, "replacement passkey form did not begin exactly once");
	} finally {
		page.off("request", countRegistrationBegin);
	}
	for (const width of [375, 768, 1280]) {
		await page.setViewportSize({ height: 900, width });
		await page.screenshot({ path: join(artifactDir, `passkey-test-${width}.png`) });
	}
	await page.getByRole("button", { name: "Verify passkey" }).click();
	const recoveryCodes = page.locator(".recovery-code");
	await Promise.race([
		recoveryCodes.first().waitFor({ state: "visible" }),
		page.waitForURL(`${url}/login`),
	]);
	if (await recoveryCodes.count()) {
		check(await recoveryCodes.count() === 10, "first passkey verification did not reveal ten recovery codes");
		await Promise.all([
			page.waitForURL(`${url}/login`),
			page.getByRole("button", { name: "Continue" }).click(),
		]);
	}
	await passwordLogin(page, url, "deployer@mfa.test", passwords.deployer);
	await page.getByRole("button", { name: "Use a passkey" }).click();
	await page.waitForURL(`${url}/`);
}

async function passkeyLogin(page, url) {
	await passwordLogin(page, url, "deployer@mfa.test", passwords.deployer);
	check(new URL(page.url()).pathname === "/login/mfa", "enrolled password reached a full session");
	await page.getByRole("button", { name: "Use a passkey" }).click();
	await page.waitForURL(`${url}/`);
}

async function passkeyCounterWarningContract(page, adminPage, app, authenticator, ownerToken, adminToken, artifactDir) {
	const { credentials } = await authenticator.cdp.send("WebAuthn.getCredentials", {
		authenticatorId: authenticator.authenticatorId,
	});
	check(credentials.length === 1 && credentials[0].signCount > 0, "counter fixture lacks one active credential");
	const credential = credentials[0];
	await authenticator.cdp.send("WebAuthn.removeCredential", {
		authenticatorId: authenticator.authenticatorId, credentialId: credential.credentialId,
	});
	// Chrome increments before signing. Rewind once to sign a fresh challenge
	// with the same nonzero count as the server's last successful assertion.
	await authenticator.cdp.send("WebAuthn.addCredential", {
		authenticatorId: authenticator.authenticatorId,
		credential: { ...credential, signCount: credential.signCount - 1 },
	});
	await passkeyLogin(page, app.url);
	await page.goto(`${app.url}/settings/security`);
	await page.locator("[data-passkey-counter-warning]").waitFor({ state: "visible" });
	await page.screenshot({ path: join(artifactDir, "passkey-counter-warning.png") });
	const rows = await page.evaluate(async (token) => {
		const response = await fetch("/api/v1/security/passkeys", { headers: { Authorization: `Bearer ${token}` } });
		if (response.status !== 200) throw new Error("owner passkey API failed");
		return response.json();
	}, ownerToken);
	check(rows.length === 1 && rows[0].clone_warning === true, "owner API lost warning state");
	const events = await adminPage.evaluate(async (token) => {
		const response = await fetch("/api/v1/admin/audit?action=mfa_passkey_clone_warning", { headers: { Authorization: `Bearer ${token}` } });
		if (response.status !== 200) throw new Error("warning audit API failed");
		return response.json();
	}, adminToken);
	check(events.items.length === 1, "equal-counter login did not emit exactly one warning event");
	check(JSON.parse(events.items[0].details.String).purpose === "login", "warning event lost ceremony attribution");
	await adminPage.goto(`${app.url}/admin/audit?action=mfa_passkey_clone_warning`);
	const details = adminPage.locator('[data-disclosure="audit-details"]:visible').first();
	await details.locator(":scope > summary").click();
	await details.getByText("mfa_passkey_clone_warning", { exact: true }).waitFor({ state: "visible" });
	await adminPage.screenshot({ path: join(artifactDir, "passkey-counter-audit.png") });
	await passkeyLogin(page, app.url);
	await page.goto(`${app.url}/settings/security`);
	await page.locator("[data-passkey-counter-warning]").waitFor({ state: "visible" });
	emitScenario("passkey-counter-warning");
}

async function configuredPasskeyContract(page, url, artifactDir) {
	await reauthenticate(page, url);
	const rename = page.locator('form[action="/settings/security/passkeys/rename"]').first();
	const nameInput = rename.locator('[name="name"]');
	const originalName = await nameInput.inputValue();
	check(await nameInput.getAttribute("maxlength") === "255", "passkey rename lacks the shared browser limit");
	const credentialID = await rename.locator('[name="credential_id"]').inputValue();
	const csrf = await page.locator('meta[name="csrf-token"]').getAttribute("content");
	const rejected = await page.request.post(url + "/settings/security/passkeys/rename", {
		form: { credential_id: credentialID, name: "🔑".repeat(128), csrf_token: csrf },
	});
	check(rejected.status() === 422, "passkey rename API accepts an oversized name");
	await page.reload();
	check(await nameInput.inputValue() === originalName, "invalid rename changed the credential");
	const boundaryName = "🔑".repeat(127) + "a";
	await nameInput.fill(boundaryName);
	await Promise.all([
		page.waitForResponse(response => response.status() === 303 &&
			new URL(response.url()).pathname === "/settings/security/passkeys/rename"),
		page.waitForURL(url + "/login"),
		rename.getByRole("button", { name: "Rename" }).click(),
	]);
	await passkeyLogin(page, url);
	await page.goto(url + "/settings/security");
	check(await nameInput.inputValue() === boundaryName, "valid boundary name was not saved");
	for (const width of [375, 768, 1280]) {
		await page.setViewportSize({ height: 900, width });
		await page.goto(`${url}/settings/security`);
		await check(
			await page.getByRole("heading", { name: "Authenticator app" }).isVisible(),
			`authenticator enrollment card is missing at ${width}px`,
		);
		await check(
			await page.getByRole("heading", { name: "Passkeys", exact: true }).isVisible(),
			`passkey section is missing at ${width}px`,
		);
		await check(
			!(await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth)),
			`security page clips at ${width}px`,
		);
		const mfa = page.getByRole("region", { name: "MFA & recovery" });
		check(await mfa.getByText("Not set up", { exact: true }).isVisible(), "authenticator setup state is missing");
		check(await mfa.getByRole("button", { name: "Regenerate recovery codes" }).isVisible(), "recovery action is outside the MFA panel");
		await page.screenshot({ path: join(artifactDir, `security-mfa-unconfigured-${width}.png`), fullPage: true });
	}
	await check(
		await page.getByRole("heading", { name: "Authenticator app" }).isVisible(),
		"authenticator enrollment card is missing",
	);
	await check(
		await page.getByRole("heading", { name: "Passkeys", exact: true }).isVisible(),
		"passkey section is missing",
	);
	await check(
		!(await page.getByRole("button", { name: "Set up authenticator" }).isDisabled()),
		"unconfigured authenticator enrollment is disabled",
	);
	await check(
		await page.getByRole("button", { name: "Add passkey" }).isDisabled(),
		"configured passkey enrollment is enabled",
	);
	await check(
		await page
			.locator('form[action="/settings/security/passkeys/delete"]')
			.getByRole("button", { name: "Delete" })
			.isDisabled(),
		"last passkey deletion is enabled",
	);
	await check(
		await page.getByText(
			"Keep another factor configured before deleting this passkey.",
		).isVisible(),
		"last passkey protection is missing",
	);
}

async function fallbackContract(browser, url, kind, errors) {
	const context = await browser.newContext();
	if (kind === "cancel") {
		await context.addInitScript(() => { navigator.credentials.get = async () => { throw new DOMException("cancelled", "AbortError"); }; });
	} else {
		await context.addInitScript(() => { Object.defineProperty(window, "PublicKeyCredential", { value: undefined }); });
	}
	const page = await context.newPage();
	monitorBrowserErrors(page, errors);
	await passwordLogin(page, url, "deployer@mfa.test", passwords.deployer);
	let assertionBegins = 0;
	const countAssertionBegin = (request) => {
		if (
			request.method() === "POST" &&
			new URL(request.url()).pathname === "/login/mfa/webauthn/begin"
		) {
			assertionBegins += 1;
		}
	};
	page.on("request", countAssertionBegin);
	if (kind === "cancel") {
		await page.locator("[data-webauthn-authenticate]").evaluate((button) => {
			for (let replacement = 0; replacement < 3; replacement += 1) {
				button.replaceWith(button.cloneNode(true));
				button = document.querySelector("[data-webauthn-authenticate]");
			}
			const target = document.createElement("span");
			target.dataset.webauthnReplacementTarget = "";
			target.textContent = button.textContent;
			button.replaceChildren(target);
		});
		await page.locator("[data-webauthn-replacement-target]").click();
	} else {
		await page.getByRole("button", { name: "Use a passkey" }).click();
	}
	await page.locator("[data-webauthn-status]").waitFor();
	check(new URL(page.url()).pathname === "/login/mfa", `${kind} fallback issued a session`);
	check(
		assertionBegins === (kind === "cancel" ? 1 : 0),
		`${kind} fallback started the wrong number of ceremonies`,
	);
	page.off("request", countAssertionBegin);
	await context.close();
}

async function run() {
	const app = await startApp(root);
	const artifactDir = process.env.DURPDEPLOY_MFA_ARTIFACT_DIR ||
		join(root, ".omo", "evidence", "task-14-browser", basename(app.dir));
	let browser;
	try {
		await mkdir(artifactDir, { recursive: true });
		browser = await chromium.launch({
			executablePath: chromium.executablePath(),
			headless: true,
		});
			const adminContext = await browser.newContext({ viewport: { height: 900, width: 1280 } });
			const adminPage = await adminContext.newPage();
		const browserErrors = [];
		monitorBrowserErrors(adminPage, browserErrors);
		await passwordLogin(adminPage, app.url, "admin@mfa.test", passwords.admin);
		await navigationLoadingContract(adminContext, app.url, artifactDir);
		const adminToken = await mintToken(adminPage, app.url);
		const deployer = await createUser(adminPage, app.url, adminToken, { email: "deployer@mfa.test", name: longDeployerName, password: passwords.deployer, role: "maintainer" });
		const viewer = await createUser(adminPage, app.url, adminToken, { email: "viewer@mfa.test", name: "Viewer", password: passwords.viewer, role: "viewer" });
		await accountContract(adminPage, app.url, "admin", true, artifactDir);

		const deployerContext = await browser.newContext({ viewport: { height: 900, width: 1280 } });
		const deployerPage = await deployerContext.newPage();
		monitorBrowserErrors(deployerPage, browserErrors);
		await passwordLogin(deployerPage, app.url, "deployer@mfa.test", passwords.deployer);
		const deployerToken = await mintToken(deployerPage, app.url);
		await adminPage.evaluate(async ({ url, token, id, name }) => {
			const response = await fetch(`${url}/api/v1/admin/users/${id}`, {
				method: "PUT",
				headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
				body: JSON.stringify({ name, role: "deployer" }),
			});
			if (!response.ok) throw new Error("Deployer role downgrade failed");
		}, { url: app.url, token: adminToken, id: deployer.id, name: longDeployerName });
		await passwordLogin(deployerPage, app.url, "deployer@mfa.test", passwords.deployer);
		await accountContract(deployerPage, app.url, "deployer", false, artifactDir);
		const deployerAuthenticator = await addAuthenticator(deployerContext, deployerPage);
		await enrollPasskey(
			deployerPage,
			app.url,
			"virtual authenticator one",
			null,
			artifactDir,
		);
		await passkeyCounterWarningContract(deployerPage, adminPage, app, deployerAuthenticator, deployerToken, adminToken, artifactDir);
		await fallbackContract(browser, app.url, "cancel", browserErrors);
		await fallbackContract(browser, app.url, "unsupported", browserErrors);
		await passkeyLogin(deployerPage, app.url);
		emitScenario("webauthn-login-ceremony");
		await deployerPage.goto(`${app.url.replace("localhost", "127.0.0.1")}/login`);
		await deployerPage.locator('input[name="email"]').fill("deployer@mfa.test");
		await deployerPage.locator('input[name="password"]').fill(passwords.deployer);
		await deployerPage.getByRole("button", { name: "Login" }).click();
		await deployerPage.getByRole("button", { name: "Use a passkey" }).click();
		await deployerPage.locator("[data-webauthn-status]").waitFor();
		check(new URL(deployerPage.url()).pathname === "/login/mfa", "wrong origin accepted a passkey");
		await passkeyLogin(deployerPage, app.url);
		await configuredPasskeyContract(deployerPage, app.url, artifactDir);
		const deployerTOTPSeed = await enrollTOTP(deployerPage, app.url);
		for (const width of [375, 768, 1280]) {
			await deployerPage.setViewportSize({ height: 900, width });
			await deployerPage.goto(`${app.url}/settings/security`);
			const mfa = deployerPage.getByRole("region", { name: "MFA & recovery" });
			check(await mfa.getByText("Enrolled", { exact: true }).isVisible(), "authenticator enrollment state is missing");
			check(await mfa.getByRole("button", { name: "Configured", exact: true }).isDisabled(), "configured authenticator enrollment is enabled");
			check(await mfa.getByRole("button", { name: "Regenerate recovery codes" }).isVisible(), "recovery action is missing for an enrolled account");
			check(!(await deployerPage.evaluate(() => document.documentElement.scrollWidth > innerWidth)), `enrolled MFA panel clips at ${width}px`);
			await deployerPage.screenshot({ path: join(artifactDir, `security-mfa-enrolled-${width}.png`), fullPage: true });
		}
		await passkeyDeleteConfirmationContract(
			deployerPage,
			app.url,
			deployerToken,
			artifactDir,
		);
		await passwordLogin(
			deployerPage,
			app.url,
			"deployer@mfa.test",
			passwords.deployer,
		);
		await deployerPage.locator("#totp-code").fill(
			totpCode(deployerTOTPSeed, Date.now() + 30_000),
		);
		await Promise.all([
			deployerPage.waitForURL(`${app.url}/`),
			deployerPage.getByRole("button", { name: "Continue" }).click(),
		]);
		await securityDisableConfirmationContract(
			deployerPage,
			app.url,
			deployerToken,
			artifactDir,
		);
		emitScenario("passkey-factor-lifecycle");

		const viewerContext = await browser.newContext({ viewport: { height: 900, width: 1280 } });
		const viewerPage = await viewerContext.newPage();
		monitorBrowserErrors(viewerPage, browserErrors);
		await passwordLogin(viewerPage, app.url, "viewer@mfa.test", passwords.viewer);
		await accountContract(viewerPage, app.url, "viewer", false, artifactDir);
		await viewerPage.goto(`${app.url}/settings/security/reauth`);
		await viewerPage.locator('input[name="password"]').fill(passwords.viewer);
		await viewerPage.getByRole("button", { name: "Continue" }).click();
		await viewerPage.getByRole("heading", { name: "Security" }).waitFor();
		await viewerPage.goto(`${app.url}/`);
		const viewerSummary = await visibleAccountSummary(viewerPage, "viewer");
		await viewerSummary.click();
		const [viewerLogout] = await Promise.all([
			viewerPage.waitForResponse(
				(response) =>
					response.request().method() === "POST" &&
					new URL(response.url()).pathname === "/logout",
			),
			viewerPage.waitForURL(
				(url) => url.origin === app.url && url.pathname === "/login",
			),
			viewerSummary
				.locator("xpath=following-sibling::ul")
				.getByRole("button", { name: "Logout" })
				.click(),
		]);
		check(viewerLogout.status() === 303, "viewer logout did not redirect");
		await Promise.all([
			viewerPage.waitForURL(
				(url) => url.origin === app.url && url.pathname === "/login",
			),
			viewerPage.goto(`${app.url}/`),
		]);
		check(
			new URL(viewerPage.url()).origin === app.url &&
				new URL(viewerPage.url()).pathname === "/login",
			"viewer logout left an authenticated browser session",
		);
		check(browserErrors.length === 0, `browser console errors: ${browserErrors.join(" | ")}`);
		emitScenario("viewer-logout");
		await passwordLogin(viewerPage, app.url, "viewer@mfa.test", passwords.viewer);

		await adminPage.goto(`${app.url}/settings/security/reauth`);
		await adminPage.locator('input[name="password"]').fill(passwords.admin);
		await adminPage.getByRole("button", { name: "Continue" }).click();
		await adminPage.goto(`${app.url}/admin/users`);
		const deployerResetForm = adminPage.locator(
			`form[data-mfa-reset-dialog][action="/admin/users/${deployer.id}/mfa-reset"]`,
		);
		const deployerResetOpener = deployerResetForm.getByRole("button", {
			name: "Reset MFA",
		});
		const deployerResetDialog = adminPage.locator(
			`#mfa-reset-dialog-${deployer.id}`,
		);
		const viewerResetOpener = adminPage
			.locator(`form[action="/admin/users/${viewer.id}/mfa-reset"]`)
			.getByRole("button", { name: "Reset MFA" });
		const viewerResetDialog = adminPage.locator(
			`#mfa-reset-dialog-${viewer.id}`,
		);
		let deployerResetPosts = 0;
		let viewerResetPosts = 0;
		adminPage.on("request", (request) => {
			if (
				request.method() === "POST" &&
				new URL(request.url()).pathname ===
					`/admin/users/${deployer.id}/mfa-reset`
			) {
				deployerResetPosts += 1;
			}
			if (
				request.method() === "POST" &&
				new URL(request.url()).pathname ===
					`/admin/users/${viewer.id}/mfa-reset`
			) {
				viewerResetPosts += 1;
			}
			});
			await viewerResetOpener.click();
			await viewerResetDialog.waitFor({ state: "visible" });
			await viewerResetDialog
				.getByRole("button", { name: "Cancel", exact: true })
				.focus();
			await viewerResetDialog
				.getByRole("button", { name: "Cancel", exact: true })
				.press("Escape");
			check(
				!(await viewerResetDialog.evaluate((dialog) => dialog.open)),
				"viewer MFA reset Escape did not close the dialog",
			);
		await check(
			await viewerResetOpener.evaluate(
				(element) => document.activeElement === element,
			),
			"viewer MFA reset Escape did not restore opener focus",
		);
		check(viewerResetPosts === 0, "viewer MFA reset Escape submitted a request");
		await noJSConfirmationContract(adminPage, "mfa-reset", `mfa-reset-dialog-${deployer.id}`);
		await confirmationReplacementContract(deployerResetForm, deployerResetOpener, deployerResetDialog);
		for (const [width, dismiss] of [
			[375, async () =>
				deployerResetDialog
					.getByRole("button", { name: "Cancel", exact: true })
					.press("Escape")],
			[768, async () =>
				deployerResetDialog
					.getByRole("button", { name: "Cancel", exact: true })
					.click()],
			[1280, async () =>
				deployerResetDialog.click({ position: { x: 1, y: 1 } })],
		]) {
			await adminPage.setViewportSize({ height: 900, width });
			await deployerResetOpener.click();
			await deployerResetDialog.waitFor({ state: "visible" });
			await deployerResetDialog.evaluate((element) => Promise.all(element.getAnimations({ subtree: true }).map((animation) => animation.finished)));
			await adminPage.screenshot({ path: join(artifactDir, `mfa-reset-dialog-${width}.png`) });
				await deployerResetDialog
					.getByRole("button", { name: "Cancel", exact: true })
					.focus();
				await dismiss();
				check(
					!(await deployerResetDialog.evaluate((dialog) => dialog.open)),
					"MFA reset dismissal did not close the dialog",
				);
			await check(
				await deployerResetOpener.evaluate(
					(element) => document.activeElement === element,
				),
				"MFA reset dismissal did not restore opener focus",
			);
		}
		check(deployerResetPosts === 0, "MFA reset dismissal submitted a request");
		await deployerResetOpener.click();
		await deployerResetDialog.waitFor({ state: "visible" });
		await Promise.all([
			adminPage.waitForResponse(
				(response) =>
					response.status() === 303 &&
					new URL(response.url()).pathname ===
						`/admin/users/${deployer.id}/mfa-reset`,
			),
			repeatConfirmation(deployerResetDialog.getByRole("button", { name: "Confirm reset" })),
		]);
		check(deployerResetPosts === 1, "MFA reset confirm did not submit exactly once");
		await deployerPage.goto(`${app.url}/`);
		check(new URL(deployerPage.url()).pathname === "/login", "admin reset did not end target browser session");
		const tokenResponse = await fetch(`${app.url}/api/v1/users/me`, { headers: { Authorization: `Bearer ${deployerToken}` } });
		check(tokenResponse.ok, "admin reset revoked bearer API token");
		const noJSContext = await browser.newContext({ javaScriptEnabled: false });
		await noJSContext.addCookies(await adminContext.cookies());
		const noJSPage = await noJSContext.newPage();
		monitorBrowserErrors(noJSPage, browserErrors);
			await noJSPage.goto(`${app.url}/admin/users`);
			const viewerResetForm = noJSPage.locator(
				`form[data-mfa-reset-dialog][action="/admin/users/${viewer.id}/mfa-reset"]`,
			);
			await check(
				(await viewerResetForm.locator('input[name="csrf_token"]').inputValue()) !== "",
				"no-JS MFA reset is missing its CSRF token",
			);
		await check(
			(await viewerResetForm.locator('input[name="reason"]').inputValue()) ===
				"administrative_reset",
			"no-JS MFA reset has the wrong reason",
		);
			const noJSResetResponse = noJSPage.waitForResponse(
				(response) =>
					new URL(response.url()).pathname ===
						`/admin/users/${viewer.id}/mfa-reset`,
			);
			const noJSResetNavigation = noJSPage.waitForNavigation({
				waitUntil: "domcontentloaded",
			});
			await viewerResetForm
				.getByRole("button", { name: "Reset MFA" })
				.evaluate((button) => button.click());
			await noJSResetNavigation;
			check(
				(await noJSResetResponse).status() === 303,
				"no-JS MFA reset did not redirect",
			);
		await noJSContext.close();
		await viewerPage.goto(`${app.url}/`);
		check(new URL(viewerPage.url()).pathname === "/login", "no-JS reset did not end target browser session");
		check(browserErrors.length === 0, `browser console errors: ${browserErrors.join(" | ")}`);
		await writeFile(join(artifactDir, "trace.redacted.json"), JSON.stringify({
			artifacts: "screenshots contain settings/navigation only; no trace network payload is retained",
			checks: [
				"CDP virtual authenticator with UV",
				"three dynamic registration replacements with one ceremony",
				"three dynamic assertion replacements with a nested click target and one ceremony",
				"dynamic confirmation dialog replacement and cancellation",
				"all security confirmations: replaced forms/dialogs, disconnected openers, unsupported dialog fallback, no-JS form fields, repeated confirmation",
				"passkey lifecycle",
				"role navigation",
				"admin reset bearer survival",
			],
			redacted: true,
		}, null, 2));
		await viewerContext.close();
		await deployerContext.close();
		await adminContext.close();
		console.log("MFA browser journey: OK (no credential, cookie, challenge, assertion, or token output)");
	} finally {
		await browser?.close();
		await stopApp(app);
	}
}

run().catch((error) => {
	console.error(`MFA browser journey failed: ${error instanceof Error ? error.message : "unexpected failure"}`);
	process.exitCode = 1;
});
