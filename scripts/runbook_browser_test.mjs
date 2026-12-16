import assert from "node:assert/strict";
import { chromium } from "playwright";

const base = process.env.DURPDEPLOY_RUNBOOK_BROWSER_BASE;
const projectID = process.env.DURPDEPLOY_RUNBOOK_BROWSER_PROJECT_ID;
const runbookID = process.env.DURPDEPLOY_RUNBOOK_BROWSER_RUNBOOK_ID;
const scheduleID = process.env.DURPDEPLOY_RUNBOOK_BROWSER_SCHEDULE_ID;
const environmentID = process.env.DURPDEPLOY_RUNBOOK_BROWSER_ENVIRONMENT_ID;
const approvalProjectID = process.env.DURPDEPLOY_RUNBOOK_BROWSER_APPROVAL_PROJECT_ID;
const approvalEnvironments = [
  process.env.DURPDEPLOY_RUNBOOK_BROWSER_APPROVAL_DEV_ID,
  process.env.DURPDEPLOY_RUNBOOK_BROWSER_APPROVAL_STAGING_ID,
  process.env.DURPDEPLOY_RUNBOOK_BROWSER_APPROVAL_PROD_ID,
];
const apiToken = process.env.DURPDEPLOY_RUNBOOK_BROWSER_API_TOKEN;
const email = process.env.DURPDEPLOY_RUNBOOK_BROWSER_EMAIL;
const password = process.env.DURPDEPLOY_RUNBOOK_BROWSER_PASSWORD;
const dockerHubPrefix = (process.env.DURPDEPLOY_DOCKERHUB_MIRROR || "docker.io").replace(/\/+$/, "");
const bashImage = process.env.DURPDEPLOY_RUNBOOK_BROWSER_BASH_IMAGE
  || process.env.DURPDEPLOY_E2E_BASH_IMAGE
  || `${dockerHubPrefix}/library/bash:5.2`;

assert.ok(base && projectID && runbookID && scheduleID && environmentID && approvalProjectID && approvalEnvironments.every(Boolean) && apiToken && email && password);

const browser = await chromium.launch({ headless: true });
try {
  const page = await browser.newPage({ viewport: { width: 375, height: 812 } });
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.goto(`${base}/login`);
  await page.getByLabel("Email").fill(email);
  await page.getByLabel("Password").fill(password);
  await page.getByRole("button", { name: "Login" }).click();
  await page.goto(`${base}/projects/${projectID}/runbooks/${runbookID}`);

  const api = async (method, path, data, expectedStatus = 201) => {
    const response = await page.request.fetch(`${base}/api/v1${path}`, {
      method,
      headers: { Authorization: `Bearer ${apiToken}` },
      data,
    });
    assert.equal(response.status(), expectedStatus, await response.text());
    return response.json();
  };

  const mobile = page.locator(".md\\:hidden").filter({ hasText: "Next run:" });
  assert.equal(await mobile.isVisible(), true);
  assert.equal(await mobile.getByText("Cron:").count(), 1);
  assert.equal(await mobile.getByText("Version:").count(), 1);
  assert.equal(await mobile.getByText("Environment:").count(), 1);
  assert.match(await mobile.innerText(), /Pinned version 1/);
  assert.equal(await mobile.getByText("Next run:").count(), 1);
  assert.equal(await mobile.locator(`form[action$="/schedules/${scheduleID}/disable"]`).count(), 1);
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth), true);

  await page.setViewportSize({ width: 1440, height: 900 });
  assert.equal(await mobile.isVisible(), false);
  const table = page.locator(".md\\:block table").filter({ hasText: "Next run" });
  assert.equal(await table.isVisible(), true);
  assert.equal(await table.locator(`form[action$="/schedules/${scheduleID}/disable"]`).count(), 1);
  await page.goto(`${base}/projects/${projectID}/runbooks/${runbookID}/edit`);
  await page.locator('#runbook-version-form button').filter({ hasText: /^Edit$/ }).first().click();
  const editor = page.locator('dialog[open]');
  await editor.locator('select[name="step_target"]').selectOption("agent");
  await editor.locator('input[name="step_variable_names"]').fill("REMOTE_TOKEN");
  await editor.locator('input[name="step_selectors"]:not([type="hidden"])').fill("canary, production");
  await editor.getByRole("button", { name: "Save", exact: true }).click();
  await page.getByRole("button", { name: "Add step", exact: true }).click();
  await editor.locator('input[name="step_name"]').fill("browser check");
  await editor.locator('textarea[name="step_script"]').fill("printf 'browser-runbook-step\\n'; sleep 5");
  await editor.locator('input[name="step_image"]:not([type="hidden"])').fill(bashImage);
  await editor.getByRole("button", { name: "Save", exact: true }).click();
  await page.getByRole("button", { name: "Move step down" }).first().click();
  assert.equal(await page.locator('#runbook-version-form input[name="step_selectors"]').nth(1).inputValue(), "canary, production");
  assert.equal(await page.locator('#runbook-version-form input[name="step_variable_names"]').nth(1).inputValue(), "REMOTE_TOKEN");
  await page.locator('#runbook-version-form button').filter({ hasText: /^Edit$/ }).nth(1).click();
  await editor.locator('select[name="step_target"]').selectOption("local");
  await editor.locator('input[name="step_variable_names"]').fill("BARE_PATH_VAR");
  await editor.locator('input[name="step_image"]:not([type="hidden"])').fill(bashImage);
  await editor.getByRole("button", { name: "Save", exact: true }).click();
  await page.getByRole("button", { name: "Create new version", exact: true }).click();
  await page.waitForURL(new RegExp(`/projects/${projectID}/runbooks/${runbookID}$`));
  assert.match(await page.locator("h2").allTextContents().then((values) => values.join(" ")), /Version 3 steps/);

  const stepProject = await api("POST", "/projects", { name: "browser-agent-variables" });
  const step = await api("POST", `/projects/${stepProject.id}/steps`, {
    name: "agent variables",
    script_body: "printf agent",
    container_image: bashImage,
  });
  await page.goto(`${base}/projects/${stepProject.id}/steps-page`);
  await page.locator('[data-step-action="edit"]').first().click();
  const stepEdit = page.locator('form[hx-put*="/steps/"]').first();
  await stepEdit.waitFor();
  await page.waitForFunction(() => document.querySelector('#step-edit-dialog')?.matches(':modal') && !document.querySelector('.htmx-settling, .htmx-request'));
  await stepEdit.locator('select[name="execution_target"]').selectOption("agent");
  assert.equal(await stepEdit.locator('input[name="container_image"]').isDisabled(), true);
  assert.equal(await stepEdit.locator('input[name="variable_names"]').isEnabled(), true);
  await stepEdit.locator('input[name="variable_names"]').fill("REMOTE_TOKEN");
  const stepRequest = page.waitForRequest(request => request.method() === "PUT" && new URL(request.url()).pathname === `/projects/${stepProject.id}/steps/${step.id}`);
  await page.locator('#step-edit-dialog').getByRole("button", { name: "Save", exact: true }).click();
  assert.equal(new URLSearchParams((await stepRequest).postData()).get("variable_names"), "REMOTE_TOKEN");
  await stepEdit.waitFor({ state: "detached" });
  await page.waitForFunction(() => !document.querySelector('#step-edit-dialog').open && !document.querySelector('.htmx-settling, .htmx-request'));
  const agentStep = await api("GET", `/projects/${stepProject.id}/steps/${step.id}`, undefined, 200);
  assert.equal(agentStep.execution_target, "agent");
  assert.deepEqual(agentStep.variable_names, ["REMOTE_TOKEN"]);

  page.once("dialog", (dialog) => dialog.accept());
  await Promise.all([
    page.waitForResponse((response) =>
      response.request().method() === "POST" &&
      response.url().endsWith(`/projects/${stepProject.id}/steps/${step.id}/save-as-template`)),
    page.locator(`#step-row-${step.id}`).getByRole("button", { name: "Save Template" }).click(),
  ]);
  const templates = await api("GET", "/templates?limit=1000", undefined, 200);
  const agentTemplate = templates.items.find((template) => template.name === "agent variables");
  assert.ok(agentTemplate);
  await page.goto(`${base}/templates/${agentTemplate.id}/edit`);
  assert.equal(await page.locator('input[name="container_image"]').isVisible(), false);
  assert.equal(await page.locator('input[name="container_image"]').isDisabled(), true);
  const templateVariables = page.locator('input[name="variable_names"]');
  assert.equal(await templateVariables.isEnabled(), true);
  assert.equal(await templateVariables.inputValue(), "REMOTE_TOKEN");
  await page.locator('textarea[name="script_body"]').fill("printf updated-agent-template");
  await Promise.all([
    page.waitForResponse((response) =>
      response.request().method() === "PUT" &&
      response.url().endsWith(`/templates/${agentTemplate.id}`)),
    page.getByRole("button", { name: "Save", exact: true }).click(),
  ]);
  const updatedTemplate = await api("GET", `/templates/${agentTemplate.id}`, undefined, 200);
  assert.equal(updatedTemplate.execution_target, "agent");
  assert.deepEqual(updatedTemplate.variable_names, ["REMOTE_TOKEN"]);
  await page.goto(`${base}/projects/${projectID}/runbooks/${runbookID}`);

  const executeForm = page.locator(`form[action$="/runbooks/${runbookID}/execute"]`);
  await executeForm.locator('select[name="environment_id"]').selectOption(environmentID);
  await executeForm.getByRole("button", { name: "Run book" }).click();
  await page.waitForURL(/\/runbooks\/executions\/\d+$/);
  const originalPath = new URL(page.url()).pathname;
  const retry = page.getByRole("button", { name: "Retry" });
  await page.getByText("browser-runbook-step", { exact: true }).waitFor({ timeout: 30000 });
  assert.equal(await retry.count(), 0);
  await retry.waitFor({ timeout: 60000 });
  assert.equal(await page.locator("#status-badge").getAttribute("data-deployment-status"), "succeeded");
  page.once("dialog", (dialog) => dialog.accept());
  await retry.click();
  await page.waitForURL(url => url.pathname !== originalPath && /\/runbooks\/executions\/\d+$/.test(url.pathname));
  await page.goto(`${base}/projects/${projectID}/runbooks?offset=1`);
  const savedBook = page.locator(`[data-resource-card] a[href="/projects/${projectID}/runbooks/${runbookID}"]`);
  assert.equal(await savedBook.isVisible(), true);
  const executionCards = page.locator("[data-runbook-execution-id] [data-resource-card]");
  assert.ok(await executionCards.count() > 0);
  for (const card of await executionCards.all()) {
    assert.equal(await card.locator("[data-execution-created]").isVisible(), true);
    assert.ok((await card.locator("[data-execution-created]").innerText()).trim());
    assert.match(await card.locator("a").getAttribute("href"), /\/runbooks\/executions\/\d+$/);
  }
  await page.getByRole("link", { name: "Previous" }).click();
  await page.waitForURL(new RegExp(`/projects/${projectID}/runbooks\\?offset=0$`));
  await page.goto(`${base}/projects/${projectID}/runbooks/${runbookID}`);

  const scheduleForm = page.locator(`form[action$="/runbooks/${runbookID}/schedules"]`);
  await scheduleForm.locator('select[name="environment_id"]').selectOption(environmentID);
  await scheduleForm.locator('input[name="cron"]').fill("0 4 * * *");
  await scheduleForm.getByRole("button", { name: "Create schedule" }).click();
  await page.waitForURL(new RegExp(`/projects/${projectID}/runbooks/${runbookID}$`));
  const newSchedule = page.locator(".md\\:block tr").filter({ hasText: "0 4 * * *" });
  await newSchedule.getByRole("button", { name: "Disable" }).click();
  await page.waitForURL(new RegExp(`/projects/${projectID}/runbooks/${runbookID}$`));
  assert.match(await page.locator(".md\\:block tr").filter({ hasText: "0 4 * * *" }).innerText(), /Disabled/);

  const waitForExecution = async (pid, id, desiredStatus) => {
    const deadline = Date.now() + 60000;
    let status;
    while (Date.now() < deadline) {
      const execution = await api("GET", `/projects/${pid}/runbook-executions/${id}`, undefined, 200);
      status = execution.status;
      if (status === desiredStatus) return;
      await new Promise((resolve) => setTimeout(resolve, 100));
    }
    assert.fail(`Runbook execution ${id} did not reach ${desiredStatus}; last status=${status}`);
  };

  const longBook = await api("POST", `/projects/${projectID}/runbooks`, {
    name: "browser-cancel-check",
    steps: [{ name: "wait", script_body: "printf 'browser-runbook-cancel-ready\\n'; sleep 60", interpreter: "bash", container_image: bashImage }],
  });
  await page.goto(`${base}/projects/${projectID}/runbooks/${longBook.runbook.id}`);
  const longForm = page.locator(`form[action$="/runbooks/${longBook.runbook.id}/execute"]`);
  await longForm.locator('select[name="environment_id"]').selectOption(environmentID);
  await longForm.getByRole("button", { name: "Run book" }).click();
  await page.waitForURL(/\/runbooks\/executions\/\d+$/);
  const longExecutionID = Number(page.url().match(/\/executions\/(\d+)$/)?.[1]);
  await page.getByText("browser-runbook-cancel-ready", { exact: true }).waitFor({ timeout: 30000 });
  await page.goto(`${base}/projects/${projectID}/edit`);
  await page.locator("#project-danger-zone > summary").click();
  page.once("dialog", (dialog) => dialog.accept());
  const blockedDelete = page.waitForResponse((response) =>
    response.url().endsWith(`/projects/${projectID}`) && response.request().method() === "DELETE");
  await page.getByRole("button", { name: "Delete project" }).click();
  assert.equal((await blockedDelete).status(), 409);
  await page.goto(`${base}/projects/${projectID}/runbooks/executions/${longExecutionID}`);
  await page.getByRole("button", { name: "Cancel" }).waitFor({ timeout: 10000 });
  await page.getByRole("button", { name: "Cancel" }).click();
  await waitForExecution(projectID, longExecutionID, "cancelled");
  await page.reload();
  assert.match(await page.locator("#status-badge").innerText(), /cancelled/);

  const approvalBook = await api("POST", `/projects/${approvalProjectID}/runbooks`, {
    name: "browser-approval-check",
    steps: [{ name: "check", script_body: "true", interpreter: "bash", container_image: bashImage }],
  });
  for (const envID of approvalEnvironments.slice(0, 2)) {
    const execution = await api("POST", `/projects/${approvalProjectID}/runbooks/${approvalBook.runbook.id}/executions`, { environment_id: Number(envID) });
    await waitForExecution(approvalProjectID, execution.id, "succeeded");
  }
  const approvalExecution = await api("POST", `/projects/${approvalProjectID}/runbooks/${approvalBook.runbook.id}/executions`, { environment_id: Number(approvalEnvironments[2]) });
  await page.goto(`${base}/projects/${approvalProjectID}/runbooks/executions/${approvalExecution.id}`);
  await page.getByRole("button", { name: "Approve" }).click();
  await waitForExecution(approvalProjectID, approvalExecution.id, "succeeded");
  assert.deepEqual(errors, []);
  console.log("Runbook browser save, execute, retry, schedule, disable, cancel and approve E2E: OK");
} finally {
  await browser.close();
}
