import { randomBytes } from "node:crypto";
import { spawn } from "node:child_process";
import { chmod, copyFile, mkdir, mkdtemp, readlink, rm, writeFile } from "node:fs/promises";
import net from "node:net";
import { tmpdir } from "node:os";
import { basename, dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { chromium } from "playwright";

import { FaultProxy } from "./agent_fault_proxy.mjs";
import { isLifecycleScenario, runLifecycleFault } from "./agent_lifecycle_faults.mjs";

const root = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const defaultAgentRoot = resolve(root, "../durpdeploy-agent-continue-remote-agent-rollout");
const evidenceFlag = process.argv.indexOf("--evidence-dir");
const faultFlag = process.argv.indexOf("--fault-scenario");
const lifecycle = process.argv.includes("--lifecycle");
const mixedInterpreter = process.argv.includes("--mixed-interpreter");
const defaultAgentPort = process.argv.includes("--default-agent-port");
const faultScenario = faultFlag >= 0 ? process.argv[faultFlag + 1] : "";
const pairingScenarios = new Set([
	"crash-before-first-pair-request",
	"lost-first-phase-response",
	"crash-before-server-activation",
	"crash-before-cleanup-ack",
	"lost-cleanup-ack-response",
]);
if (faultFlag >= 0 && !pairingScenarios.has(faultScenario) && !isLifecycleScenario(faultScenario)) {
	throw new Error("unknown or missing fault scenario");
}
if (isLifecycleScenario(faultScenario) && !lifecycle) {
	throw new Error("lifecycle fault scenarios require --lifecycle");
}
if (mixedInterpreter && (!lifecycle || faultFlag >= 0)) {
	throw new Error("--mixed-interpreter requires --lifecycle without a fault scenario");
}
const runDir = await mkdtemp(join(tmpdir(), "durpdeploy-agent-browser-"));
const evidenceDir = resolve(
	evidenceFlag >= 0 ? process.argv[evidenceFlag + 1] :
		join(root, ".omo/evidence/continue-remote-agent-rollout/browser", basename(runDir)),
);
const agentRoot = resolve(process.env.DURPDEPLOY_AGENT_WORKTREE || defaultAgentRoot);
const agentContainer = `durpdeploy-agent-e2e-${process.pid}`;
const agentStateVolume = `${agentContainer}-state`;
const hostAgent = process.env.DURPDEPLOY_AGENT_E2E_HOST_PROCESS === "1";
const prebuiltServer = process.env.DURPDEPLOY_E2E_BINARY;
const serverBinary = prebuiltServer ? resolve(prebuiltServer) : join(runDir, "durpdeploy");
const prebuiltAgent = process.env.DURPDEPLOY_AGENT_E2E_BINARY;
const agentBinary = join(runDir, "durpdeploy-agent");
const agentStateDir = join(runDir, "agent-state");
const database = join(runDir, "durpdeploy.db");
const admin = { email: "admin@agent-proof.test", password: randomBytes(24).toString("hex") };
const viewer = { email: "viewer@agent-proof.test", password: randomBytes(24).toString("hex") };
const consoleErrors = [];
const layout = [];
const network = [];
const cleanup = { agentStopped: false, browserStopped: false, serverStopped: false, temporaryDirectoryRemoved: false };
const reservations = new Set();
let agent;
let agentErrors = "";
let agentRun = 0;
let browser;
let currentAgentContainer = agentContainer;
let lifecycleProxy;
let mixedScenario = null;
let pairingProxy;
let server;
let serverErrors = "";

function check(condition, message) {
	if (!condition) throw new Error(message);
}

function command(commandName, args, options = {}) {
	return new Promise((resolvePromise, reject) => {
		const commandArgs = commandName === "sqlite3" ? ["-cmd", ".timeout 5000", ...args] : args;
		const child = spawn(commandName, commandArgs, { stdio: ["ignore", "pipe", "pipe"], ...options });
		let stdout = "";
		let stderr = "";
		child.stdout.on("data", (chunk) => { stdout += chunk; });
		child.stderr.on("data", (chunk) => { stderr += chunk; });
		child.once("error", reject);
		child.once("exit", (code) => {
			if (code === 0) resolvePromise(stdout);
			else reject(new Error(`${commandName} exited ${code}: ${redact(stderr)}`));
		});
	});
}

function sqliteWriteLock(database) {
	const child = spawn("/usr/bin/sqlite3", [database], { stdio: ["pipe", "pipe", "pipe"] });
	let output = "";
	let errors = "";
	child.stdout.on("data", (chunk) => { output += chunk; });
	child.stderr.on("data", (chunk) => { errors += chunk; });
	child.stdin.write(".bail on\nPRAGMA busy_timeout=5000;\nBEGIN IMMEDIATE;\nSELECT 'LOCKED';\n");
	return waitFor(() => output.includes("LOCKED") ? true :
		(child.exitCode === null ? false : Promise.reject(
			new Error(`SQLite lock failed: ${errors}`))), "SQLite write lock").then(() => ({
		release: async () => {
			const exited = new Promise((resolvePromise) => child.once("exit", resolvePromise));
			child.stdin.end("ROLLBACK;\n");
			await exited;
		},
		trace: ["BEGIN IMMEDIATE", "SELECT 'LOCKED'", "ROLLBACK"],
	}));
}

function redact(value) {
	return value
		.replace(/ddp_pat_[\w-]+/g, "<redacted>")
		.replace(/(password|secret|token|claim|code)[=:]\S+/gi, "$1=<redacted>")
		.replace(/-----BEGIN [^-]+-----[\s\S]*?-----END [^-]+-----/g, "<redacted-pem>");
}

async function stop(child, field) {
	if (child?.exitCode === null && child.signalCode === null) {
		const exited = new Promise((resolvePromise) => child.once("exit", resolvePromise));
		child.kill("SIGTERM");
		let timer;
		const stopped = await Promise.race([
			exited.then(() => true),
			new Promise((resolvePromise) => {
				timer = setTimeout(() => resolvePromise(false), 5000);
			}),
		]);
		clearTimeout(timer);
		if (!stopped) {
			child.kill("SIGKILL");
			await exited;
		}
	}
	cleanup[field] = !child || child.exitCode !== null || child.signalCode !== null;
}

async function reserveAddress(port = 0) {
	const socket = net.createServer((connection) => connection.destroy());
	await new Promise((resolvePromise, reject) => {
		socket.once("error", reject);
		socket.listen(port, "127.0.0.1", resolvePromise);
	});
	reservations.add(socket);
	socket.once("close", () => reservations.delete(socket));
	const address = socket.address();
	check(address && typeof address !== "string", "failed to reserve dynamic address");
	return { address: `127.0.0.1:${address.port}`, socket };
}

async function waitForHealth(baseURL) {
	for (let attempt = 0; attempt < 150; attempt += 1) {
		if (server && server.exitCode !== null) {
			throw new Error(`server exited before health check: ${server.exitCode}: ${redact(serverErrors)}`);
		}
		try {
			if ((await fetch(`${baseURL}/healthz`, { signal: AbortSignal.timeout(1000) })).ok) return;
		} catch (error) {
			if (!(error instanceof Error)) throw error;
		}
		await new Promise((resolvePromise) => setTimeout(resolvePromise, 100));
	}
	throw new Error("server did not become healthy");
}

async function waitFor(checkValue, description, attempts = 300) {
	for (let attempt = 0; attempt < attempts; attempt += 1) {
		const value = await checkValue();
		if (value) return value;
		await new Promise((resolvePromise) => setTimeout(resolvePromise, 20));
	}
	throw new Error(`timed out waiting for ${description}`);
}

function pairingOffer(child) {
	return new Promise((resolvePromise, reject) => {
		let output = "";
		const timer = setTimeout(() => reject(new Error("agent did not print a pairing offer")), 15000);
		child.stdout.on("data", (chunk) => {
			output += chunk;
			const code = output.match(/^Pairing code: (.+)$/m)?.[1];
			const fingerprint = output.match(/^Agent fingerprint: (.+)$/m)?.[1];
			if (code && fingerprint) {
				clearTimeout(timer);
				resolvePromise({ code, fingerprint });
			}
		});
		child.once("error", reject);
		child.once("exit", (code) => reject(new Error(`agent exited before pairing: ${code}`)));
	});
}

async function login(page, baseURL, credentials) {
	await page.goto(`${baseURL}/login`);
	await page.getByLabel("Email").fill(credentials.email);
	await page.getByLabel("Password").fill(credentials.password);
	await Promise.all([
		page.waitForURL(`${baseURL}/`),
		page.getByRole("button", { name: "Login" }).click(),
	]);
}

async function logout(page, baseURL) {
	await Promise.all([
		page.waitForURL(`${baseURL}/login`),
		page.locator('form[action="/logout"]').first().evaluate((form) => form.requestSubmit()),
	]);
}

async function capture(page, name, width) {
	await page.setViewportSize({ width, height: 900 });
	await page.screenshot({ path: join(evidenceDir, `${name}-${width}.png`), fullPage: true });
	await writeFile(join(evidenceDir, `${name}-${width}.accessibility.yml`), `${await page.locator("body").ariaSnapshot()}\n`);
	const dimensions = await page.evaluate(() => ({
		offenders: [...document.querySelectorAll("body *")]
			.map((element) => {
				const rect = element.getBoundingClientRect();
				return { className: element.className, right: rect.right, tagName: element.tagName, text: element.textContent?.trim().slice(0, 80) };
			})
			.filter((element) => element.right > innerWidth)
			.sort((left, right) => right.right - left.right)
			.slice(0, 100),
		overflow: document.documentElement.scrollWidth > innerWidth,
		scrollWidth: document.documentElement.scrollWidth,
	}));
	layout.push({ name, width, ...dimensions });
}

async function main() {
	await rm(evidenceDir, { recursive: true, force: true });
	await mkdir(evidenceDir, { recursive: true });
	const browserReservation = await reserveAddress();
	check(!defaultAgentPort || !faultScenario, "default port proof does not inject proxy faults");
	const listenerReservation = await reserveAddress(defaultAgentPort ? 23187 : 0);
	const bootstrapReservation = await reserveAddress();
	lifecycleProxy = await FaultProxy.start({
		listenHost: hostAgent ? "127.0.0.1" : "0.0.0.0",
		upstreamAddress: listenerReservation.address,
	});
	pairingProxy = await FaultProxy.start({ upstreamAddress: bootstrapReservation.address });
	const baseURL = `http://${browserReservation.address}`;
	const listenerPort = defaultAgentPort ? "23187" :
		lifecycleProxy.address.slice(lifecycleProxy.address.lastIndexOf(":") + 1);
	const lifecycleAddress = `127.0.0.1:${listenerPort}`;
	const listenerURL = hostAgent && defaultAgentPort ? "https://localhost:23187" :
		hostAgent ? `https://127.0.0.1:${listenerPort}` :
		`https://host.containers.internal:${listenerPort}`;
	const bootstrapURL = `https://${pairingProxy.address}`;
	const nonce = randomBytes(12).toString("hex");
	const sentinelDir = join(runDir, "server-path");
	const sentinelMarker = join(runDir, "server-bash-invoked");
	await mkdir(sentinelDir, { mode: 0o700 });
	await writeFile(join(sentinelDir, "bash"), `#!/bin/sh\n: > '${sentinelMarker}'\nexit 97\n`, { mode: 0o700 });
	const serverEnvironment = {
		...process.env,
		TMPDIR: runDir,
		LANG: "ddp-server-execution-sentinel",
		PATH: `${sentinelDir}:${process.env.PATH}`,
		DURPDEPLOY_ADDR: browserReservation.address,
		DURPDEPLOY_CONTAINER_NAMESPACE: `agent_${nonce}`,
		DURPDEPLOY_AGENT_IDENTITY_DIR: join(runDir, "server-identity"),
		DURPDEPLOY_AGENT_LISTEN_ADDR: defaultAgentPort ? "" : listenerReservation.address,
		DURPDEPLOY_AGENT_PUBLIC_URL: hostAgent && defaultAgentPort ? "" : listenerURL,
		DURPDEPLOY_DB: `${database}?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)`,
		DURPDEPLOY_EXECUTION_BOUNDARY: "service",
		DURPDEPLOY_SECRET_KEY: randomBytes(32).toString("base64"),
	};
	const serverIdentity = serverEnvironment.DURPDEPLOY_AGENT_IDENTITY_DIR;
	const startServer = async () => {
		server = spawn(serverBinary, [], {
			cwd: runDir,
			env: serverEnvironment,
			stdio: ["ignore", "pipe", "pipe"],
		});
		server.stdout.on("data", (chunk) => { serverErrors += chunk; });
		server.stderr.on("data", (chunk) => { serverErrors += chunk; });
		cleanup.serverStopped = false;
		await waitForHealth(baseURL);
	};
	const restartServer = async () => {
		await stop(server, "serverStopped");
		await startServer();
	};
	const readOnly = (query) => command("sqlite3", ["-readonly", database, query]);
	const agentEnvironment = {
		...process.env,
		DURPDEPLOY_AGENT_EXECUTION_BOUNDARY: "service",
		DURPDEPLOY_AGENT_E2E_BINARY: agentBinary,
		DURPDEPLOY_EXTRA_SCRUB_PATTERNS: "todo12-secret",
		DURPDEPLOY_AGENT_LISTEN_ADDR: hostAgent ? bootstrapReservation.address :
			`0.0.0.0:${bootstrapReservation.address.slice(bootstrapReservation.address.lastIndexOf(":") + 1)}`,
		DURPDEPLOY_AGENT_STATE_DIR: hostAgent ? agentStateDir :
			"/var/lib/durpdeploy-agent",
		DURPDEPLOY_AGENT_VERSION: "todo12-browser-proof",
		LANG: `ddp-agent-${nonce}`,
	};
	const startAgent = () => {
		agentRun += 1;
		currentAgentContainer = `${agentContainer}-${agentRun}`;
		const executable = hostAgent ? agentBinary : "/bin/bash";
		const args = hostAgent ? [] : [join(root, "scripts/run_agent_e2e_container.sh")];
		agent = spawn(executable, args, {
			cwd: runDir,
			env: {
				...agentEnvironment,
				DURPDEPLOY_AGENT_E2E_CONTAINER: currentAgentContainer,
				DURPDEPLOY_AGENT_E2E_STATE_VOLUME: agentStateVolume,
			},
			stdio: ["ignore", "pipe", "pipe"],
		});
		agent.stderr.on("data", (chunk) => { agentErrors += chunk; });
		cleanup.agentStopped = false;
		return agent;
	};
	const stopAgent = async () => {
		if (!hostAgent) {
			await command("podman", ["rm", "-f", "--ignore", currentAgentContainer]);
		}
		await stop(agent, "agentStopped");
	};
	const restartAgent = async () => {
		await stopAgent();
		startAgent();
	};
	await mkdir(serverIdentity, { recursive: true, mode: 0o700 });
	await command("openssl", ["genpkey", "-algorithm", "ED25519", "-out", join(serverIdentity, "identity.key")]);
	await command("openssl", [
		"req", "-new", "-x509", "-key", join(serverIdentity, "identity.key"),
		"-out", join(serverIdentity, "identity.crt"), "-days", "1",
		"-subj", "/CN=host.containers.internal", "-addext",
		"subjectAltName=DNS:localhost,DNS:host.containers.internal,IP:127.0.0.1",
	]);
	if (!prebuiltServer) {
		await command("go", ["build", "-buildvcs=false", "-o", serverBinary, "./cmd/server"], { cwd: root, env: serverEnvironment });
	}
	if (prebuiltAgent) {
		await copyFile(prebuiltAgent, agentBinary);
	} else {
		await command("go", ["build", "-buildvcs=false", "-o", agentBinary, "./cmd/agent"], {
			cwd: agentRoot,
			env: { ...process.env, CGO_ENABLED: "0" },
		});
	}
	await chmod(agentBinary, 0o755);
	await command(serverBinary, ["admin", "create", "--email", admin.email, "--password", admin.password], { cwd: runDir, env: serverEnvironment });
	await Promise.all([
		new Promise((resolvePromise) => browserReservation.socket.close(resolvePromise)),
		new Promise((resolvePromise) => listenerReservation.socket.close(resolvePromise)),
		new Promise((resolvePromise) => bootstrapReservation.socket.close(resolvePromise)),
	]);
	await startServer();
	startAgent();
	let offer = await pairingOffer(agent);
	browser = await chromium.launch({ headless: true });
	const context = await browser.newContext();
	const page = await context.newPage();
	page.on("console", (message) => { if (message.type() === "error") consoleErrors.push(message.text()); });
	page.on("pageerror", (error) => consoleErrors.push(error.message));
	page.on("response", (response) => {
		const url = new URL(response.url());
		if (url.origin === baseURL && !url.pathname.startsWith("/static/")) {
			network.push({ method: response.request().method(), path: url.pathname, status: response.status() });
		}
	});
	await login(page, baseURL, admin);
	await page.goto(`${baseURL}/admin/agents`);
	for (const width of [375, 768, 1280]) await capture(page, "agents-before-pair", width);
	const fillPairingRequest = async () => {
		const name = page.getByLabel("Agent name");
		if (!await name.isVisible()) {
			await page.locator("summary").filter({ hasText: "Pair a new agent" }).click();
		}
		await name.fill("Browser runner");
		await page.getByLabel("Agent address").fill(bootstrapURL.replace(/^https:\/\//, ""));
		await page.getByLabel("Pairing code").fill(offer.code);
		await Promise.all([
			page.waitForURL(/\/admin\/agents\/pair\/[^/]+$/),
			page.getByRole("button", { name: "Continue" }).click(),
		]);
		check(
			(await page.getByTestId("agent-fingerprint").innerText()).trim() === offer.fingerprint,
			"pairing confirmation fingerprint did not match the agent offer",
		);
	};
	await fillPairingRequest();
	for (const width of [375, 768, 1280]) await capture(page, "agent-pair-confirmation", width);
	const submitPairing = () => Promise.all([
		page.waitForURL(/\/admin\/agents\/[^/]+$/),
		page.getByRole("button", { name: "Approve agent" }).click(),
	]);
	const refillPairing = async () => {
		await page.goto(`${baseURL}/admin/agents`);
		await fillPairingRequest();
	};
	let pairingCheckpoint = null;
	if (pairingScenarios.has(faultScenario)) {
		const rule = faultScenario === "crash-before-first-pair-request" ||
			faultScenario === "crash-before-server-activation" ||
			faultScenario === "crash-before-cleanup-ack" ? {
			direction: "client-to-upstream", action: "gate",
			skip: faultScenario === "crash-before-cleanup-ack" ? 3 : 2,
		} : {
			direction: "upstream-to-client", action: "gate",
			skip: faultScenario === "lost-first-phase-response" ? 1 : 2,
		};
		pairingProxy.arm(rule);
		const firstAttempt = submitPairing().catch((error) => error);
		const gate = await pairingProxy.nextGate();
		const state = await waitFor(async () => {
			const value = (await readOnly(
				"SELECT a.status||'|'||p.state FROM agents a " +
				"JOIN agent_pairings p ON p.agent_id=a.id LIMIT 1;",
			)).trim();
			if (faultScenario === "crash-before-first-pair-request" ||
				faultScenario === "lost-first-phase-response" ||
				faultScenario === "crash-before-server-activation") {
				return value === "pending|committing" ? value : "";
			}
			return value === "active|paired" ? value : "";
		}, "durable pairing checkpoint");
		pairingCheckpoint = { gate, state };
		if (faultScenario === "crash-before-server-activation") {
			const lock = await sqliteWriteLock(database);
			const responseSequence = pairingProxy.transcript.length;
			gate.forward();
			await waitFor(() => pairingProxy.transcript.slice(responseSequence).some(
				(event) => event.direction === "upstream-to-client" &&
					event.action === "forward" && event.bytes >= 100,
			), "forwarded first-phase response");
			const blockedState = (await readOnly(
				"SELECT a.status||'|'||p.state FROM agents a " +
				"JOIN agent_pairings p ON p.agent_id=a.id LIMIT 1;",
			)).trim();
			check(blockedState === "pending|committing",
				`activation escaped lock: ${blockedState}`);
			await stop(server, "serverStopped");
			await lock.release();
			pairingCheckpoint.barrier = lock.trace;
			await startServer();
		} else {
			if (faultScenario.startsWith("crash-")) await restartServer();
			gate.drop();
		}
		await firstAttempt;
		if (faultScenario !== "lost-cleanup-ack-response") {
			await refillPairing();
			await submitPairing();
		} else {
			await page.goto(`${baseURL}/admin/agents`);
			await page.getByText("active", { exact: true }).first().waitFor();
		}
	} else {
		await submitPairing();
	}
	const agentID = new URL(page.url()).pathname.split("/").at(-1);
	const durableAgentID = (await readOnly("SELECT id FROM agents LIMIT 1;")).trim();
	check((await readOnly("SELECT server_pull_endpoint FROM agent_pairings LIMIT 1;")).trim() === listenerURL,
		"pairing did not persist the advertised agent endpoint");
	check(durableAgentID, "paired agent ID was not durable");
	let pairedAgentID = pairingScenarios.has(faultScenario) ? durableAgentID : agentID;
	check(pairedAgentID, "paired agent ID was not present in redirect");
	await page.goto(`${baseURL}/environments/new`);
	await page.locator('input[name="name"]').fill("Todo 12 browser environment");
	await Promise.all([
		page.waitForURL(`${baseURL}/environments`),
		page.getByRole("button", { name: "Save", exact: true }).click(),
	]);
	for (let attempt = 0; attempt < 100; attempt += 1) {
		await page.goto(`${baseURL}/admin/agents/${pairedAgentID}`);
		const pageText = await page.locator("body").innerText();
		if (pageText.includes("active") && pageText.includes("bash")) break;
		await new Promise((resolvePromise) => setTimeout(resolvePromise, 100));
	}
	check((await page.locator("body").innerText()).includes("bash"),
		"agent page did not show reported Bash capability");
	await page.locator('input[name="label"]').fill("linux");
	await Promise.all([
		page.waitForURL(`${baseURL}/admin/agents/${pairedAgentID}`),
		page.getByRole("button", { name: "Add label" }).click(),
	]);
	for (const width of [375, 768, 1280]) await capture(page, "agent-labeled", width);
	const state = await command("sqlite3", ["-readonly", database,
		`SELECT a.status||'|'||p.state||'|'||l.label FROM agents a JOIN agent_pairings p ON p.agent_id=a.id JOIN agent_labels l ON l.agent_id=a.id WHERE a.id='${pairedAgentID}';`]);
	check(state.trim() === "active|paired|linux", `unexpected read-only label state: ${state.trim()}`);
	const environmentID = (await readOnly("SELECT id FROM environments WHERE name='Todo 12 browser environment';")).trim();
	check(environmentID, "browser environment ID was not durable");
	await command("sqlite3", [database,
		`INSERT INTO agent_environment_labels(agent_id,environment_id) ` +
		`VALUES('${pairedAgentID}',${environmentID});`]);
	let lifecycleCheckpoint = null;
	if (lifecycle) {
		const agentIdentity = join(runDir, "agent-identity");
		await mkdir(agentIdentity, { mode: 0o700 });
		for (const file of ["identity.crt", "identity.key"]) {
			if (hostAgent) {
				await copyFile(join(agentStateDir, file), join(agentIdentity, file));
			} else {
				await command("podman", ["cp",
					`${currentAgentContainer}:/var/lib/durpdeploy-agent/${file}`,
					join(agentIdentity, file)]);
			}
		}
		const token = (await command(serverBinary, ["tokens", "create", "--user", admin.email, "--name", "todo12-e2e"], { cwd: runDir, env: serverEnvironment })).trim();
		const api = async (method, path, body) => {
			const response = await fetch(`${baseURL}/api/v1${path}`, {
				method,
				headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
				body: body === undefined ? undefined : JSON.stringify(body),
				signal: AbortSignal.timeout(30000),
			});
			const text = await response.text();
			check(response.ok, `${method} ${path} returned ${response.status}: ${redact(text)}`);
			return text ? JSON.parse(text) : null;
		};
		const agentDetail = await api("GET", `/admin/agents/${pairedAgentID}`);
		check(agentDetail.agent.interpreters.includes("bash"),
			`agent API omitted capabilities: ${JSON.stringify(agentDetail)}`);
		const attribution = ` agent_id=${JSON.stringify(pairedAgentID)}`;
		const streamLogs = async (deploymentID) => {
			const controller = new AbortController();
			const timer = setTimeout(() => controller.abort(), 30000);
			const streamed = [];
			try {
				const response = await fetch(
					`${baseURL}/api/v1/deployments/${deploymentID}/logs/stream?format=ndjson`,
					{ headers: { Authorization: `Bearer ${token}` }, signal: controller.signal },
				);
				check(response.ok && response.body, `log stream returned ${response.status}`);
				const reader = response.body.getReader();
				const decoder = new TextDecoder();
				let pending = "";
				while (streamed.length < 100) {
					const chunk = await reader.read();
					if (chunk.done) break;
					pending += decoder.decode(chunk.value, { stream: true });
					let newline;
					while ((newline = pending.indexOf("\n")) >= 0) {
						const line = pending.slice(0, newline);
						pending = pending.slice(newline + 1);
						if (line) streamed.push(JSON.parse(line).line);
					}
					if (streamed.includes(`remote-agent-ok${attribution}`)) {
						await reader.cancel();
						return streamed;
					}
				}
				throw new Error(`log stream ended before marker: ${JSON.stringify(streamed)}`);
			} finally {
				clearTimeout(timer);
			}
		};
		if (isLifecycleScenario(faultScenario)) {
			lifecycleCheckpoint = await runLifecycleFault({
				agentStateDir: agentIdentity,
				api,
				command,
				environmentID,
				lifecycleAddress,
				lifecycleProxy,
				readOnly,
				restartAgent,
				scenario: faultScenario,
				serverIdentity,
				stopAgent,
			});
		} else {
		const project = await api("POST", "/projects", { name: "Todo 12 remote project" });
		await api("POST", `/projects/${project.id}/steps`, {
			agent_selectors: ["linux"],
			execution_target: "agent",
			name: "agent-only", sort_order: 1, timeout_seconds: 30, max_retries: 0,
			script_body: `if [ "$LANG" != "ddp-agent-${nonce}" ]; then echo SERVER_EXECUTION_MARKER; exit 91; fi\nprintf '%s\\n' 'AGENT_EXECUTION_MARKER:${nonce}' 'todo12-secret' 'remote-agent-ok'`,
		});
		const release = await api("POST", `/projects/${project.id}/releases`, { version: "todo12-v1" });
		const deployment = await api("POST", `/projects/${project.id}/deployments`, {
			release_id: release.id,
			environment_id: Number(environmentID),
		});
		const waitForStatus = async (deploymentID, expected) => {
			for (let attempt = 0; attempt < 300; attempt += 1) {
				if (agent.exitCode !== null) throw new Error(`agent exited ${agent.exitCode}: ${redact(agentErrors)}`);
				const status = await api("GET", `/deployments/${deploymentID}/status`);
				if (status.status === expected) return;
				if (["failed", "cancelled"].includes(status.status)) {
					const failedLogs = await command("sqlite3", ["-readonly", database,
						`SELECT 'claim|'||state||'|'||COALESCE(reason,'') FROM remote_deployment_claims WHERE deployment_id=${deploymentID} UNION ALL SELECT 'log|'||COALESCE(step_name,'')||'|'||line FROM deployment_logs WHERE deployment_id=${deploymentID};`]);
					throw new Error(`deployment ${deploymentID} became ${status.status}: ${redact(JSON.stringify(failedLogs))}`);
				}
				await new Promise((resolvePromise) => setTimeout(resolvePromise, 100));
			}
			throw new Error(`deployment ${deploymentID} did not finish`);
		};
		const [streamed] = await Promise.all([
			streamLogs(deployment.id),
			waitForStatus(deployment.id, "succeeded"),
		]);
		const logs = await api("GET", `/deployments/${deployment.id}/logs`);
		const lines = logs.map((entry) => entry.line);
		const markerIndex = streamed.indexOf(`AGENT_EXECUTION_MARKER:${nonce}${attribution}`);
		const redactedIndex = streamed.indexOf(`[REDACTED]${attribution}`);
		const successIndex = streamed.indexOf(`remote-agent-ok${attribution}`);
		check(markerIndex >= 0 && markerIndex < redactedIndex &&
			redactedIndex < successIndex,
		`ordered redacted stream was ${JSON.stringify(streamed)}`);
		check(![...streamed, ...lines].some((line) =>
			line.includes("SERVER_EXECUTION_MARKER") || line.includes("todo12-secret")),
		"execution or secret marker leaked");
		const failedProject = await api("POST", "/projects", { name: "Todo 12 retry project" });
		await api("POST", `/projects/${failedProject.id}/steps`, {
			agent_selectors: ["linux"],
			execution_target: "agent",
			name: "expected-failure", sort_order: 1, timeout_seconds: 30, max_retries: 0,
			script_body: "exit 23",
		});
		const failedRelease = await api("POST", `/projects/${failedProject.id}/releases`, { version: "todo12-fail-v1" });
		const failedDeployment = await api("POST", `/projects/${failedProject.id}/deployments`, {
			release_id: failedRelease.id,
			environment_id: Number(environmentID),
		});
		await waitForStatus(failedDeployment.id, "failed");
		const retry = await api("POST", `/deployments/${failedDeployment.id}/retry`);
		check(retry.id !== failedDeployment.id, "retry reused the source deployment ID");
		await waitForStatus(retry.id, "failed");
		const remoteState = await command("sqlite3", ["-readonly", database,
			`SELECT COUNT(*)||'|'||COUNT(DISTINCT agent_id) FROM remote_step_runs WHERE deployment_id IN (${failedDeployment.id},${retry.id}) AND state='failed';`]);
		check(remoteState.trim() === "2|1", `retry claims were ${remoteState.trim()}`);
		if (mixedInterpreter) {
			const interpreters = (await readOnly(
				`SELECT interpreter FROM agent_interpreters WHERE agent_id='${pairedAgentID}' ORDER BY interpreter;`,
			)).trim().split("\n").filter(Boolean);
			check(interpreters.includes("bash") && interpreters.includes("python3"),
				`agent must report bash and python3: ${JSON.stringify(interpreters)}`);
			const mixedProject = await api("POST", "/projects", { name: "Todo 12 mixed interpreter project" });
			await api("POST", `/projects/${mixedProject.id}/steps`, {
				agent_selectors: ["linux"],
				execution_target: "agent",
				name: "mixed-bash", sort_order: 1, timeout_seconds: 30, max_retries: 0,
				script_body: `printf '%s\\n' 'MIXED_BASH_MARKER:${nonce}' 'remote-agent-ok'`,
			});
			await api("POST", `/projects/${mixedProject.id}/steps`, {
				agent_selectors: ["linux"],
				execution_target: "agent",
				interpreter: "python3",
				name: "mixed-python", sort_order: 2,
				timeout_seconds: 30, max_retries: 0,
				script_body: "print('MIXED_PYTHON_MARKER')",
			});
			const mixedRelease = await api("POST", `/projects/${mixedProject.id}/releases`, { version: "todo12-mixed-v1" });
			const mixedDeployment = await api("POST", `/projects/${mixedProject.id}/deployments`, {
				release_id: mixedRelease.id,
				environment_id: Number(environmentID),
			});
			const [mixedStreamed] = await Promise.all([
				streamLogs(mixedDeployment.id),
				waitForStatus(mixedDeployment.id, "succeeded"),
			]);
			const mixedLogs = await api("GET", `/deployments/${mixedDeployment.id}/logs`);
			const mixedLines = mixedLogs.map((entry) => entry.line);
			check(mixedStreamed.some((line) => line.includes(`MIXED_BASH_MARKER:${nonce}`)) &&
				mixedLines.some((line) => line.includes("MIXED_PYTHON_MARKER")),
			`mixed-interpreter logs were ${JSON.stringify(mixedLines)}`);
			const dispatched = await readOnly(
				`SELECT COUNT(*)||'|'||COUNT(DISTINCT agent_id) FROM remote_step_runs ` +
				`WHERE deployment_id=${mixedDeployment.id} AND state='succeeded';`);
			check(dispatched.trim() === "2|1",
				`mixed dispatch claims were ${dispatched.trim()}`);
			mixedScenario = {
				deploymentID: mixedDeployment.id,
				interpreters,
				outcome: "succeeded",
				remoteStepRuns: dispatched.trim(),
			};
		}
		try {
			await command("test", ["!", "-e", sentinelMarker]);
		} catch (error) {
			throw new Error(`server Bash sentinel was invoked: ${error instanceof Error ? error.message : String(error)}`);
		}
		await writeFile(join(evidenceDir, "lifecycle.json"), `${JSON.stringify({
			agentMarker: `AGENT_EXECUTION_MARKER:${nonce}`,
			deploymentID: deployment.id,
			logs: streamed,
			remoteClaims: remoteState.trim(),
			retryDeploymentID: retry.id,
			serverBashInvoked: false,
			mixedInterpreter: mixedScenario,
		}, null, 2)}\n`);
		}
	}
	await page.goto(`${baseURL}/admin/users/new`);
	await page.locator('input[name="email"]').fill(viewer.email);
	await page.locator('input[name="name"]').fill("Todo 12 Viewer");
	await page.locator('select[name="role"]').selectOption("viewer");
	await page.locator('input[name="password"]').fill(viewer.password);
	await page.locator('input[name="password_confirmation"]').fill(viewer.password);
	await Promise.all([
		page.waitForURL(`${baseURL}/admin/users`),
		page.getByRole("button", { name: "Create user" }).click(),
	]);
	await logout(page, baseURL);
	await login(page, baseURL, viewer);
	await page.goto(`${baseURL}/environments`);
	check(await page.getByRole("button", { name: /Assign|Unassign/ }).count() === 0, "environment assignment controls are visible");
	for (const width of [375, 768, 1280]) await capture(page, "viewer-environments", width);
	const csrf = await page.locator('meta[name="csrf-token"]').getAttribute("content");
	check(csrf, "viewer page lacks CSRF token");
	const denied = await page.evaluate(async ({ agentID, csrf }) => {
		const response = await fetch(`/admin/agents/${agentID}/labels`, {
			method: "POST",
			headers: { "HX-Request": "true", "X-CSRF-Token": csrf, "Content-Type": "application/x-www-form-urlencoded" },
			body: new URLSearchParams({ label: "viewer-denied" }),
		});
		return { status: response.status, trigger: response.headers.get("HX-Trigger") };
	}, { agentID: pairedAgentID, csrf });
	check(denied.status === 200 && denied.trigger?.includes("makeToast"), `viewer HTMX denial was ${JSON.stringify(denied)}`);
	await logout(page, baseURL);
	await login(page, baseURL, admin);
	await page.goto(`${baseURL}/admin/agents/${pairedAgentID}`);
	const revokeStatus = await page.evaluate(async (agentID) => {
		const csrf = document.querySelector('meta[name="csrf-token"]').content;
		const response = await fetch(`/admin/agents/${agentID}/revoke`, {
			method: "POST", headers: { "X-CSRF-Token": csrf },
		});
		return response.status;
	}, pairedAgentID);
	check(revokeStatus === 200, `legacy revocation returned ${revokeStatus}`);
	await page.goto(`${baseURL}/admin/agents`);
	check((await page.locator("body").innerText()).includes("revoked"), "revoked agent is not visible");
	if (!faultScenario) {
		await page.goto(`${baseURL}/admin/agents/${pairedAgentID}`);
		page.once("dialog", (dialog) => dialog.accept());
		await Promise.all([
			page.waitForURL(`${baseURL}/admin/agents`),
			page.getByRole("button", { name: "Delete agent" }).click(),
		]);
		check(await page.locator(`[hx-post="/admin/agents/${pairedAgentID}/delete"]`).count() === 0,
			"deleted agent remains in inventory");
		const freshOffer = async () => {
			await stopAgent();
			const directory = hostAgent ? agentStateDir : (await command("podman", [
				"volume", "inspect", "--format", "{{.Mountpoint}}", agentStateVolume,
			])).trim();
			await rm(join(directory, "state.json"));
			startAgent();
			const next = await pairingOffer(agent);
			check(next.fingerprint === offer.fingerprint && next.code !== offer.code,
				"fresh pairing changed identity or reused the old code");
			return next;
		};
		const next = await freshOffer();
		const token = (await command(serverBinary, ["tokens", "create", "--user", admin.email,
			"--name", "rejoin-e2e"], { cwd: runDir, env: serverEnvironment })).trim();
		const pairRequest = { address: bootstrapURL, code: offer.code, fingerprint: next.fingerprint };
		const headers = { Authorization: `Bearer ${token}` };
		const stale = await context.request.post(`${baseURL}/api/v1/admin/agents/pair`,
			{ headers, data: pairRequest });
		check(stale.status() === 409, `old pairing code returned ${stale.status()}, expected 409`);
		pairRequest.code = randomBytes(32).toString("base64url");
		const wrong = await context.request.post(`${baseURL}/api/v1/admin/agents/pair`,
			{ headers, data: pairRequest });
		check(wrong.status() === 409, `incorrect pairing code returned ${wrong.status()}, expected 409`);
		const hidden = await context.request.get(`${baseURL}/api/v1/admin/agents/${pairedAgentID}`, { headers });
		check(hidden.status() === 404, "failed pairing made a deleted agent visible");
		pairRequest.code = next.code;
		const rejoined = await context.request.post(`${baseURL}/api/v1/admin/agents/pair`,
			{ headers, data: pairRequest });
		check(rejoined.status() === 201, `API re-pairing returned ${rejoined.status()}, expected 201`);
		const previousAgentID = pairedAgentID;
		pairedAgentID = (await rejoined.json()).agent_id;
		check(pairedAgentID && pairedAgentID !== previousAgentID,
			"API pairing reused the deleted registration");
		offer = next;
		await page.goto(`${baseURL}/admin/agents/${pairedAgentID}`);
		page.once("dialog", (dialog) => dialog.accept());
		await Promise.all([
			page.waitForURL(`${baseURL}/admin/agents`),
			page.getByRole("button", { name: "Delete agent" }).click(),
		]);
		offer = await freshOffer();
		const deletedRejoinID = pairedAgentID;
		await fillPairingRequest();
		await submitPairing();
		pairedAgentID = page.url().split("/").at(-1);
		check(page.url() === `${baseURL}/admin/agents/${pairedAgentID}` &&
			pairedAgentID !== deletedRejoinID,
			"web pairing reused the deleted registration");
		for (const width of [375, 768, 1280]) await capture(page, "agent-rejoined", width);
	}
	const unexpectedConsoleErrors = consoleErrors.filter((message) =>
		!pairingScenarios.has(faultScenario) ||
		(!message.includes("422") && !message.includes("ERR_CONNECTION")));
	check(unexpectedConsoleErrors.length === 0,
		`browser console errors: ${unexpectedConsoleErrors.join("; ")}`);
	await writeFile(join(evidenceDir, "console.json"), `${JSON.stringify({ errors: unexpectedConsoleErrors }, null, 2)}\n`);
	await writeFile(join(evidenceDir, "network.filtered.json"), `${JSON.stringify(network, null, 2)}\n`);
	await writeFile(join(evidenceDir, "layout.json"), `${JSON.stringify(layout, null, 2)}\n`);
	await writeFile(join(evidenceDir, "proxy-transcript.json"), `${JSON.stringify({
		lifecycle: lifecycleProxy.transcript,
		pairing: pairingProxy.transcript,
	}, null, 2)}\n`);
	await writeFile(join(evidenceDir, "proof.json"), `${JSON.stringify({
		adminPairing: true,
		defaultAgentPort,
		listenerURL,
		directAssignment: true,
		processes: {
			agent: await (async () => {
				if (agent.exitCode !== null || agent.signalCode !== null) {
					return { stopped: true };
				}
				const pid = hostAgent ? agent.pid : Number((await command(
					"podman",
					["inspect", "--format", "{{.State.Pid}}", currentAgentContainer],
				)).trim());
				return { exe: await readlink(`/proc/${pid}/exe`), pid };
			})(),
			server: { exe: await readlink(`/proc/${server.pid}/exe`), pid: server.pid },
		},
		readOnlyState: state.trim(),
		revoked: true,
		deleted: !faultScenario,
		rejoined: !faultScenario,
		viewerControlsHidden: true,
		viewerHTMXToast: true,
		viewports: [375, 768, 1280],
	}, null, 2)}\n`);
	if (faultScenario) {
		await writeFile(join(evidenceDir, "fault.json"), `${JSON.stringify({
			lifecycle: lifecycleCheckpoint,
			checkpoint: pairingCheckpoint && {
				barrier: pairingCheckpoint.barrier,
				bytes: pairingCheckpoint.gate.bytes,
				direction: pairingCheckpoint.gate.direction,
				state: pairingCheckpoint.state,
			},
			scenario: faultScenario,
		}, null, 2)}\n`);
		console.log(`PASS ${faultScenario}`);
	} else if (mixedInterpreter) {
		console.log("PASS mixed-interpreter");
	} else if (lifecycle) {
		console.log(defaultAgentPort ? "PASS default-agent-port" : "PASS lifecycle");
	}
}

try {
	await main();
} catch (error) {
	await mkdir(evidenceDir, { recursive: true });
	let durableState = "";
	try {
		durableState = await command("sqlite3", ["-readonly", database,
			"SELECT 'pairing|'||state FROM agent_pairings " +
			"UNION ALL SELECT 'run|'||state FROM remote_step_runs " +
			"UNION ALL SELECT 'log|'||COALESCE(step_name,'')||'|'||line FROM deployment_logs;"]);
	} catch (stateError) {
		durableState = `unavailable: ${stateError instanceof Error ? stateError.message : String(stateError)}`;
	}
	await writeFile(join(evidenceDir, "failure.json"), `${JSON.stringify({
		agentErrors: redact(agentErrors),
		durableState: redact(durableState),
		error: redact(error instanceof Error ? error.message : String(error)),
		proxies: {
			lifecycle: lifecycleProxy?.transcript,
			pairing: pairingProxy?.transcript,
		},
		serverErrors: redact(serverErrors),
	}, null, 2)}\n`);
	throw error;
} finally {
	await Promise.all([...reservations].map((socket) =>
		new Promise((resolvePromise) => socket.close(resolvePromise))));
	if (browser) {
		await browser.close();
		cleanup.browserStopped = true;
	}
	if (!hostAgent && agent) {
		await command("podman", ["rm", "-f", "--ignore", currentAgentContainer]);
	}
	if (!hostAgent) {
		await command("podman", ["volume", "rm", "-f", agentStateVolume]);
	}
	await stop(agent, "agentStopped");
	await stop(server, "serverStopped");
	if (lifecycleProxy) await lifecycleProxy.close();
	if (pairingProxy) await pairingProxy.close();
	await rm(runDir, { recursive: true, force: true });
	cleanup.temporaryDirectoryRemoved = true;
	await mkdir(evidenceDir, { recursive: true });
	await writeFile(join(evidenceDir, "cleanup.json"), `${JSON.stringify(cleanup, null, 2)}\n`);
}
