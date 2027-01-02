# Manual checks after `make e2e-test`

## Project promotion and release rollouts

Select a project with a Dev, Staging, and Production lifecycle.
Set Production to require approval.
Disable automatic deployment on Dev.
Create two releases.

Open the project.
Check that the header shows the newest release.
Select a different release beside **Deploy**.
Select **Deploy to Dev** and confirm the target.
Check that the deployment page opens for Dev.
After Dev succeeds, return to the project and select the same release.
Select **Deploy to Staging** and confirm the target.
After Staging succeeds, repeat the check for Production.
Check that Production waits for approval.
Check that the project has no new rollout.
For ArgoCD, check the target on the review page before you confirm the sync.

Open **Rollouts** in the project sub-navigation bar.
If the project has more than 50 rollouts, use **Older** and **Newer** to inspect the other pages.
Select the other release.
Select **Start manual rollout**.
Check the timeline at `/projects/{id}/rollouts/{rolloutId}`.

| Scenario | Repeat action | Expected result |
| --- | --- | --- |
| Manual rollout | After Dev succeeds, select **Continue to Staging**. After Staging succeeds, select **Continue to Production**. | Each action advances one stage on the same timeline. Production waits for approval. |
| Separate deployment | Pause a manual rollout after Dev. Open the project. Select the same release. Select **Deploy to Staging** and confirm. | A separate Staging deployment starts. The rollout stays paused with its original inputs. |
| Redeploy Staging | While Production awaits approval, select **Redeploy** on Staging. Confirm the restart. | Dev keeps its result. Staging runs again on the same rollout. Production needs a new approval after promotion. |
| Redeploy Dev | Cancel a rollout that awaits Production approval. Start a new manual rollout for the same release. Select **Redeploy** on the skipped Dev stage. Confirm the restart. | The old Production request is canceled. Dev runs again. Staging and Production wait for new promotions. |
| Automatic promotion | Enable automatic deployment on Dev. In the project settings, select **Automatically promote successful deployments**. Save the project. Create a release. | Dev starts automatically. Staging starts after Dev succeeds. Production waits for approval. |
| Manual start | Disable automatic deployment on Dev. Leave automatic promotion enabled. Create a release. Select **Deploy to Dev**. | Dev runs once. Staging waits for **Deploy to Staging**. No rollout starts. |
| Page refresh | Reload `/projects/{id}/rollouts/{rolloutId}` while the rollout is running or waiting for approval. | Rollout progress and stage links persist without losing state. |
| Approval gate | Sign in as a global admin and click **Approve** on the pending `prod` stage. | The rollout transitions from `awaiting_approval` to `running`, completes `prod`, and reaches `succeeded`. |
| Rollback after delayed approval | While release A waits for approval, deploy release B to `prod`. Approve A. After A succeeds, open its rollback preview. | The preview selects B. The rollback preview API for B returns `409`. |
| Skip matching prefix | After `dev` succeeds, start another manual rollout for the same release before `staging` succeeds. | `dev` is marked `Skipped (prior success)` with a link to the prior deployment; execution starts at `staging`. |
| Pause and resume | During an automatic rollout, select **Pause**. After the stage succeeds, select **Resume**. | Pause prevents the next stage from starting after the active stage finishes; Resume continues promotion. |
| Failure or cancel stop | Cancel a rollout or run a failing stage. | Later `waiting` stages are cancelled and never start. |
| Viewer boundary | Sign in as a `viewer` and open `/projects/{id}/rollouts/{rolloutId}`. | The page shows the rollout state. It hides write controls, including **Redeploy**. The server blocks writes. |

Run `TestReleaseRolloutAcrossDatabases`, `TestReleaseRolloutAPIWebE2E`, and `TestReleaseRolloutBrowserE2E` to verify all paths automatically.

## Shared ArgoCD instances

Open **Admin → ArgoCD instances** and expand **Register an instance**.
Select **Token setup guide** to open the local account and token instructions in a new tab.
Open `/docs` in a signed-out browser.
Select **Set up an ArgoCD API token** to open the guide at `/docs/argocd/api-token`.
Enter the instance details and scoped token.
Select **Trust invalid cert** for a test server with a self-signed certificate.
Select **Register instance**.
Check that **Certificate trust** shows a pinned certificate after registration.
As a global administrator, open **More → ArgoCD → Connect existing Application** in each test project.
Select the environment and the shared instance.
Enter the AppProject, Application name, cluster, and workload namespace.
Select **Connect Application** to save each project's target.
Check that each project shows its own Application and workload namespace.
Run `TestArgoSharedInstanceAPIE2E` to verify the project and environment boundaries.
Run `TestArgoSharedInstancePackageAPIE2E` to verify a package deployment through the shared instance.
Use **Unlink Application** in each project to detach a disposable target.
Open the instance settings.
Select **Delete instance** and confirm to clear its unused grants.
Run `TestArgoInstanceAdministrationBrowserE2E` to verify this workflow in Chromium.

## Package-driven ArgoCD Applications

Open the [retained package Application](https://citadel.durp.loc:42183/projects/38/argocd).
Read the review login from `/home/user/.local/state/durpdeploy/argocd-79-25331819-sonar-final/login.json`.
Use a separate browser profile with this fixture's certificate trust.
Read its `public/connection.json` for the CA path and stop command.
The demo retains its original history and only the shared `dev`, `tst`, and `prod` environments.

The owned Kind AppProject is `durpdeploy-packages-25331819`.
The main Application is `argocd/package-demo-25331819`.
Its destination namespace is `durpdeploy-package-demo-25331819`.
The DevOps, developer, and nontechnical trial projects retain separate Applications and namespaces.
They use the same three DurpDeploy environments.
The ZIP repository contains rendered workload YAML below `manifests`.

| Scenario | Repeat action | Expected result |
| --- | --- | --- |
| Configure | Open **Configure Application** | Saved destination and YAML directory appear without the stored token |
| Prepare | On the project page, select **Deploy**. Select a release, an environment, and **Review deployment** | The inventory, destination, package version, and checksums appear before external writes |
| Another version | Create a release from the **Releases** page. Open **Deploy** for that release | The shared form selects the new release |
| Duplicate version | Enter an existing version | The form retains the version and shows a correction message |
| Missing directory | Use an absent directory in a disposable trial project | Preparation reports that no workload YAML was found |
| First deployment | Deploy a new trial Application | DurpDeploy creates the Application. ArgoCD applies the four resources. |
| Cancel first deployment | Use an isolated ArgoCD fixture that drops the first Application create response. Select **Cancel** on the deployment. | The deployment becomes cancelled and releases its queue slot. ArgoCD receives no sync request. |
| Missing AppProject and namespace | Select an unused AppProject and workload namespace on isolated ArgoCD 3.3 or later. Review and approve the first deployment. | Preparation creates nothing. Approval creates the AppProject and Application. ArgoCD creates the configured namespace before applying workloads. |
| Namespace creation denied | Use an AppProject that permits namespace setup and a destination credential that denies Namespace creation. | Deployment messages identify the namespace and the permission to check. |
| Pre-created namespace | Deploy with an existing AppProject and a credential limited to namespaced resources. | The plan omits namespace creation. ArgoCD applies the workload in the existing namespace. |
| Shared AppProject | Configure two environments on one ArgoCD instance with the same AppProject. Allow their exact sources, destinations, and named Namespaces. Set the namespace creation annotation to `"shared"`. | Both environments can deploy the same release and create their own missing namespaces. |
| Update | Deploy another package version | The same Application UID receives the new immutable source version |
| Recreate a deleted Application | Delete a disposable package-managed Application in ArgoCD. Select **Deploy** for the same release and environment. | Review shows Application creation. Submit the fresh plan and complete any required approvals. The Application receives a new UID. |
| Resource values | Inspect the main deployment and ConfigMap in the owned namespace | Version 1.0.0 uses one replica, and 2.0.0 uses two replicas |
| Helm values | Select a ZIP with a [Helm chart](argocd.md#use-durpdeploy-variables-in-a-helm-chart). Define a scoped variable. Create a release and review it for that environment | The review lists resources rendered with the selected environment's values |
| Helm value path | In **Project Variables**, add a variable named `image.tag`. Create a release. Review the same chart release for each eligible environment. | Each review uses its scoped value. A release captures the path when you create or refresh it. |
| Literal template | Read ConfigMap `package-site` | `{{ this.must.not.execute }}` remains literal text |
| Automatic status | Keep the Application page open during a deployment | Status updates without reloading and shows the completed request |
| Status refresh | Select **Refresh status** | Configuration and health badges update without navigating or starting a deployment |
| Deployment details | Select the running Deployment under **Application components**. Inspect **Rollout**, **Containers**, and **Pods**. Select **Back to components**. | The page shows the selected target's replica counts, images, and owned pods. Back returns to the same environment. |
| Component details | Select the Service under **Application components**. Inspect **Ports**. Select **Back to components**. Open the ConfigMap. | The Service shows its address and port mappings. The ConfigMap shows its key names. Both pages use the selected environment. |
| YAML comparison | Open a synced Deployment as a Maintainer. Select **Compare YAML**. Open **Live YAML** and **Desired YAML**. Select **Back to component**. | **Diff** shows no drift. **Live YAML** retains Kubernetes defaults. Back returns to the same stage. |
| Status actions | Read the Application status section | Plain status labels and the deployment link appear without a status glossary |
| Package setup | Start package setup with no repository. Save a repository and select **Continue ArgoCD setup** | The Application configuration form opens |
| YAML folder recovery | Prepare a release with an empty YAML folder. Select **Edit YAML folder**, then correct it and save | The original package release stays selected. Prepare it again without creating a release |
| Deployment result | Watch the Application while ArgoCD deploys | The deployment card shows progress beside Application health. It shows the final result after completion |
| Phone review | Set the viewport to 390×844 | Resource cards and the single destination remain readable without horizontal overflow |
| Private source | Request the source index without its generated credential | The server returns `401` |
| Source retention | Read an earlier published chart with its source credential | The exact chart bytes and digest remain unchanged |
| Promotion | Configure `dev`, `tst`, and `prod` targets on one project. Open its release and select **Deploy** | The form preserves the release. A stage becomes available after the preceding stage deploys that package generation |
| All resource types | Prepare a package with an IngressRoute, its Middleware, and a ClusterRole in an isolated test cluster. | Check all three resources in the plan. Confirm the wildcard grants before approval. Verify that the route references the Middleware. |
| Shared AppProject update | Use the AppProject DurpDeploy created for `dev` when setting up a new `tst` target. Review and approve the deployment | The review shows the update. ArgoCD adds the exact source and destination after approval. Both Applications use the same AppProject |
| Production approval | Select `prod` after `tst` succeeds. Review the production namespace and submit | The deployment waits for approval before ArgoCD creates or changes the production Application |
| Ordinary refresh | Refresh the owned Application in ArgoCD | The approved package source and workload configuration remain |

Use the [package API contract](argocd.md#public-api) for the configuration and plan fields.
Use `POST /api/v1/projects/{id}/argocd/application-plan` before package deployment.
Send its plan identity to the existing `/argocd/sync` endpoint.
Deployment approval and environment verification still apply.
Keep schedules disabled after testing.
Do not change the existing-source smoke Application for destructive checks.

API tests cover queued approvals, immutable packages, stale plans, ownership changes, cancellation, and rejected writes.
Recovery tests restart the runner after lost repository, Application, and synchronization responses.
They verify one external write per intent.
The package browser test covers creation, duplicate-version correction, review, update, and automatic status completion.
Run `TestArgoEnvironmentPromotionAPIWebE2E` and `TestArgoEnvironmentPromotionBrowserE2E` for the one-project promotion flow.

The first retained test encountered a broken Kind Service route before Application creation.
The operator repaired the owned test cluster and applied the frozen definition after confirming absence.
DurpDeploy retained its uncertain intent and did not replay that write.
The three persona trials then created their Applications normally through DurpDeploy.
Read `.opencode/artifacts/argocd/package-real/` for the operator recovery and browser evidence.
Read `.opencode/artifacts/argocd/package-personas/` for each trial's original reports and later assessments.

The separate regression demo at `https://citadel.durp.loc:45669` passed the full running-server suite.
Its data directory is `tmp/demo.yVSjEI` in this worktree.
Read its private `login.txt` for the generated `admin@durp.info` login.
Read `agent-capabilities.json` and `agent-deployment-logs.json` for `agent/3` and container execution evidence.
Stop it with `bash scripts/demo.sh stop "$PWD/tmp/demo.yVSjEI"` after manual review.

## ArgoCD Application connections

Open the [retained ArgoCD project](https://durpdeploy-dev-b694430e51e9f967638e53f1.localhost:35335/projects/1/argocd) on Citadel.
Use the generated review login in the private state directory.
Read `/home/user/.local/state/durpdeploy/argocd-79-25331819-proof/login.json` for that login.
Trust only this fixture's certificate in a separate browser profile.
Read `connection.json` for the CA path and runtime identities.
This retained stack stays outside automatic thread teardown.

The linked Application is `argocd/durpdeploy-smoke` in ArgoCD project `durpdeploy-79`.
Its destination namespace is `argocd-smoke`.
Its destination cluster is `https://kubernetes.default.svc`.
Its existing source uses commit `b8d53912f62fd6bb75a03414ea686857523cac11`.
ArgoCD owns synchronization.
DurpDeploy does not upload manifests or execute release scripts for this operation.

| Scenario | Repeat action | Expected result |
| --- | --- | --- |
| Destination link | Open project 1 | The project shows destination namespace `argocd-smoke` |
| Approval binding | Request sync with another `environment_id` | The API returns `422` before admission |
| Credential edit | Open connection settings and save with a blank token | The same endpoint retains the encrypted token |
| Status | Open the ArgoCD page | Synchronization and Application health appear separately |
| Sync | On the project page, select **Deploy**. Select a release and environment. Review the revision | ArgoCD receives the approved revision with pruning disabled after submission |
| Approval | Approve the pending sync deployment | The bound environment's approval gate permits submission |
| Permanent invalidation | Rebind a pending request away and back, then approve it | The old request fails; a fresh approved request can proceed |
| Stale confirmation | Keep a sync form open, unlink, reconnect, and submit the old form | The server returns `409` before admission |
| Operation history | Open the resulting deployment | The frozen Application identity and matching ArgoCD acknowledgement appear |
| Release isolation | Read the deployment logs | `ARGO_RELEASE_SCRIPT_MUST_NOT_RUN` does not appear |
| API replay | Repeat `/argocd/sync` with the same body and `Idempotency-Key` | The API returns the original deployment |
| Retention | Try deleting a referenced release or project | The API returns `409` and retains history |
| Unlink | Cancel the unlink confirmation, then confirm it | Cancellation keeps the connection; confirmation retains sync history |
| Viewer | Open connection settings as a project Viewer | The page shows a forbidden message without credential inputs |
| Disconnected status | Block the fixture connection, then reload its ArgoCD page | Synchronization and health show `Unknown` |
| Changed destination | Change a disposable Application destination after planning | Submission is blocked before another sync request |

Use the API contract in [ArgoCD connections](argocd.md#public-api) for request fields.
Use an isolated Application for destination changes and disconnection checks.
Do not change the retained smoke Application for destructive tests.
ArgoCD hooks can run during synchronization.
Cancellation waits for the matching submitted operation to stop.
Cancellation does not undo applied changes.
An unconfirmed submission keeps the queue blocked and does not trigger another submission.

The API and browser fixtures cover stale observations, role limits, approval, cancellation, and restart recovery.
Run their retained capture command from the worktree:

```bash
DURPDEPLOY_PACKAGE_UI_EVIDENCE="$PWD/.opencode/artifacts/argocd/browser" \
  bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 \
  -timeout=20m -run '^TestArgo.*E2E$' ./internal/handler/api
```

If the scoped ArgoCD credential expires, replace it before testing.
Package-owned test databases are temporary.
The linked running-server example and its operation history remain available.
The broader E2E suite retains its [regression projects](https://durpdeploy-dev-f0815060d62676d279f98c66.localhost:46555/projects) in a separate stack.
Keep schedules disabled after running the broader E2E suite.
Enable a retained schedule only for a deliberate manual check.
Disable that schedule after the check.

Before stopping the stack, export its database and matching encryption key if you need its history.
Stop only this stack with the following command:

```bash
make dev-stack ACTION=down \
  STATE=/home/user/.local/state/durpdeploy/argocd-79-25331819-proof
```

That command deletes the stack's database volumes.
The separate Kind cluster and ArgoCD Application remain running.
Read the ArgoCD state's `README.md` before stopping that cluster.

## Notification and package destination validation (#193)

Create a disposable project named `Notification validation 193`.
Open its notification settings as a project administrator.
Save `a@example.com, b@example.com` as email recipients.

Submit `invalid` as a recipient.
Repeat with `ops:a@example.com;` and `a@ example.com`.
Expect `422`, an error toast, and unchanged saved settings.
Repeat these steps on `/admin/notifications/settings` as a global administrator.

Submit `http://2130706433/hook` as each notification URL.
Repeat with `http://LOCALHOST./hook` and `http://host.containers.internal/hook`.
Expect `422` and unchanged saved settings.
Use the public API to submit escaped CR/LF or tab characters in `notify_emails`.
Expect `422` without saving changes.
Expect `400` for rejected notification URLs through the API.
Email recipients and Gotify server URLs remain readable after saving.

Open the project's package repository settings.
Save `https://host.containers.internal/{version}.zip` with `noauth`.
Expect a successful save without a connection attempt.
Submit `https://127.0.0.1/{version}.zip` and `https://0x7f.0.0.1/{version}.zip`.
Expect `422` through web forms and the public API.
Confirm the previously saved package source remains unchanged.
Retain the disposable project for manual review.
Keep its stack outside the thread teardown registration.
Keep deployment and runbook schedules disabled.

Run `TestNotificationDestinationValidationAPIWebE2E` and `TestPackageDestinationValidationAPIWebE2E` with the `e2e` tag for the HTTP matrix.
Run `TestNotificationRecipientValidationBrowserE2E` with `e2e,packagebrowser` for the recipient form checks.

## Persona usability checks

Start a populated demo before these checks.
Use a separate browser context for each persona.
Keep created projects, releases, and deployments for manual review.

1. As a DevOps operator, open Agents and inspect container runtimes and interpreters.
2. Open agent Details and verify health.
3. Deploy a retained release and inspect its step logs.
4. As a developer, create a project with its labeled Name field.
5. Select **Steps** in the project sub-navigation bar and add a script.
6. Select **Releases** in the project sub-navigation bar and create a release.
7. Select Deploy release and verify the selected release.
8. Open API documentation from the account menu.
9. Open deployment history from the main menu.
10. Filter failed deployments and expand a failed step.
11. Confirm or cancel Re-run in its confirmation dialog.

Expect readable approval statuses, working project sub-navigation links, and accessible form labels.
Expect log limits and package details inside expandable disclosures.
Record task results and separate scores for usability, cleanliness, ease of use, and aesthetics.

Type a project name in the Projects and Deployments search fields.
Expect filtered results without pressing Enter or losing keyboard focus.
Type an environment name on the Environments page.
Expect the matching environment cards and an updated URL.
Create a project and confirm that its detail page opens.
Confirm that step positions start at 1, including release snapshots.

Open Deployments in a fresh browser context.
Expect compact rows and a matching deployment count.
Select Expanded view and reload the page.
Expect the expanded layout and a Compact view button.
Search environments in Deploy after selecting a release.
Expect the match count before opening the environment list.
Open a project's `/steps` URL without HTMX headers.
Expect a redirect to its styled `/steps-page` page.

For more than eight environments, search names on the project and deploy pages.
Confirm that the selected environment remains selected when the search changes.
Confirm that force and approval gates still apply after a search.

## Project release availability

1. Open a project with two lifecycle stages.
2. Create a release.
3. Open Projects.
4. Confirm that the project shows New release.
5. Select Updates available.
6. Confirm that the project remains visible.
7. Open the project.
8. Confirm that the first environment shows Ready to deploy.
9. Confirm that the second environment shows Waiting for preceding stage.
10. Deploy the release successfully to the first environment.
11. Confirm that the second environment shows Ready to deploy.
12. If approval is required, confirm that Approval required also appears.
13. Deploy the release successfully to the second environment.
14. Confirm that the project disappears from the filtered list.
15. Create another release and confirm that the badge returns.

Failed deployments and check runs do not clear the badge.
Creation time determines release order.
Release ID resolves equal creation times.
Version labels do not determine release order.
Use `GET /api/v1/projects?updates_available=true` to check the same filter.
Read `release_availability` from GET project responses for environment details.
Keep the project and releases for repeat checks.

## Server listener identity replacement (#181)

Use a dedicated disposable instance with two test agents and isolated private identity directories.
Keep this retained instance outside the thread teardown registration.
Do not replace another demo's identity.
Keep all deployment and runbook schedules disabled.

Freeze deployment and runbook submissions from UI, API, CI, and external automation during identity replacement.
Allow only controlled verification deployments that target repaired agents during the freeze.
Finish or cancel unfinished work before draining agents.
Confirm that no active, queued, or approval-pending execution remains before replacement.

1. Pair both agents through the administrator pairing flow.
2. Add test routing labels to each agent.
3. Confirm successful polling and a harmless remote deployment.
4. Record each Agent ID and deployment history link.
5. Follow the [server identity replacement procedure](agents.md#replace-the-server-listener-identity) through server restart.
6. Attempt a connection with an agent that still trusts the old server identity.
7. Expect certificate rejection before an authenticated heartbeat can deliver a replacement pin.
8. Restart that agent with its original state directory.
9. Confirm that the restart does not repair its server trust.
10. Before revoking either agent, restore the uncompromised old server identity.
11. Confirm that both unchanged pairings can poll again.
12. Restore the new server identity and stop both agents.
13. Revoke one agent and re-pair it with a fresh private state directory.
14. Confirm that its Agent ID, labels, and deployment history remain available.
15. Confirm automatic polling, the cleared drain flag, and a harmless deployment that targets only the repaired agent.
16. Confirm that the second agent still cannot connect with its old pins.
17. Restart the server and repaired agent without changing their identity directories.
18. Confirm that the repaired agent still polls successfully.
19. Complete controlled re-pairing for the second agent.
20. Confirm automatic polling and harmless verification deployments that target only repaired agents.

For API checks, use an administrator bearer token with the existing agent endpoints.
Revoke through `POST /api/v1/admin/agents/{id}/revoke`.
Submit `address`, `code`, and the independently verified agent `fingerprint` to `POST /api/v1/admin/agents/{id}/retry-pair`.
Expect HTTP `204` for revocation and HTTP `201` with the same Agent ID for successful re-pairing.
Use `GET /api/v1/admin/agents/{id}` to check status, labels, and health.
Do not save bearer tokens or pairing codes in captured HTTP artifacts.

Retain both repaired agents, private identity backups, and deployment history for manual review.
Record the instance URL, agent links, certificate path, and stop command in private local evidence.
Leave schedules disabled after testing.
After fleet verification, use each schedule's enable control to restore only the schedules required for normal operation.

## Shared environment execution (#183)

Environments are shared execution resources without project ownership or separate caller memberships.
Effective Deployer permission permits existing-release deployment from a free-floating project to every existing environment.
This includes environments used by inaccessible projects.
Lifecycle stages constrain lifecycle-bound projects, including forced web submissions and scheduled execution.
Environment selection does not import another project's variables.

Use the retained fixture at `/home/user/.local/state/durpdeploy/retained-183`.
Read its URL and CA path from `connection.json`.
Read administrator and operator credentials from `review-login.json` and `operator-login.json` in that private directory.
Keep this fixture outside the thread teardown registration.

1. Sign in as the project operator.
2. Open **183 Source free-floating** and its **Deploy** page.
3. Confirm that **183 Shared execution** and **183 Lifecycle stage** are selectable.
4. Deploy release `183-shared-trust` to **183 Shared execution**.
5. Confirm that the logs contain `source=source-selected foreign=unset`.
6. Confirm that **183 Inaccessible project** remains inaccessible to the operator.
7. Open **183 Lifecycle-bound** and select release `183-bound` on its **Deploy** page.
8. Confirm that only **183 Lifecycle stage** is selectable.
9. Submit **183 Shared execution** through the deployment API for the lifecycle-bound project.
10. Confirm that the API returns `422` without creating a deployment.
11. Submit the same selection through the web endpoint with and without `force=true`.
12. Confirm that both web requests return `422` without creating deployments.

Use `POST /api/v1/projects/{id}/deployments` with the source project's `release_id` and target `environment_id`.
Expect `201` for authorized free-floating deployment and `403` for Viewer permission or missing source-project membership.
A project-scoped Deployer token retains shared target eligibility within its authorized source project.
A Viewer token ceiling blocks deployment without changing the owner's browser permissions.

The retained source schedule is disabled.
To test scheduling manually, enable that schedule in **Scheduled Deployments** and wait for its next occurrence.
Disable the schedule after the check.
Keep all projects, environments, releases, accounts, and deployment history for repeat checks.

Run `TestSharedEnvironment.*E2E` with the `e2e,packagebrowser` tags for automated API, web, and browser coverage.
Run `TestTick_SharedEnvironmentEligibility` for scheduler execution eligibility.
Existing remote fan-out tests cover environment and capability label matching.
Existing deployment identity and variable tests cover snapshot behavior across supported database backends.

Stop the retained fixture with `make dev-stack ACTION=down STATE=/home/user/.local/state/durpdeploy/retained-183`.

## Foreign key validation (#189)

Run `make e2e-test` against a running instance.
Use the printed foreign key validation project links.
Keep this retained stack outside the thread teardown registration.
The regression creates no schedules.

Use the shared `test` environment and the retained `LC` lifecycle for the blocked-deletion check.
Open the shared environment edit page.
Select `Delete environment` and confirm deletion.
Expect a toast with the lifecycle stage count.
Confirm that the environment remains available.

For successful deletion, create a disposable environment and a disposable lifecycle stage that references it.
Remove that stage through its lifecycle page.
Delete the disposable environment.
Expect successful deletion.
Delete the disposable lifecycle after the check.
The automated deletion tests remove their own environments and lifecycles, including after failures.

Post a project variable with an unused positive `environment_id`.
Expect `422` with an environment validation message.
Post a deployment with a valid release and an unused environment ID.
Expect `404` from the API and `422` from the web form.

## Passkey counter warnings (#190)

Create a dedicated stack outside the thread teardown registration.
Run the live browser check against its connection record.

```bash
make dev-stack STATE=/absolute/path/to/retained-stack
node scripts/passkey_warning_live_test.mjs /absolute/path/to/retained-stack/connection.json artifacts/passkey-warning
```

The check retains the account, enrolled virtual passkey, warning, and audit history.
The stack directory contains `passkey-warning-identity.json` with the account password and private virtual passkey.
Keep that file private.
Do not upload it with screenshots.
The check creates no schedules.

Repeat the browser command to authenticate against a fresh challenge with an equal nonzero counter.
Confirm that authentication succeeds.
Open the retained `/settings/security` page with the test account.
Confirm that the affected passkey shows `Counter warning` and explains that this does not prove cloning.
As an administrator, open `/admin/audit?action=mfa_passkey_clone_warning`.
Confirm that each successful flagged ceremony adds one attributed warning event.
Use the owner API and audit API responses in `api.json` to repeat the read checks.
Confirm that a later successful assertion keeps the warning visible.

Use the printed URL and generated identity file for account details.
Use the stack's `tls/ca.pem` for scoped certificate trust.
After manual review, stop the retained stack with `make dev-stack ACTION=down STATE=/absolute/path/to/retained-stack`.

## Token mint ceilings (#186)

Run `make e2e-test` against the thread-owned stack.
Use the retained `e2e-mint-<run>@test.local` account and project links from the output.
Reset this account's password through administrator settings before manual sign-in.
Keep the account, projects, and token metadata for repeat checks.
This scenario creates no schedules.

Sign in as the retained Maintainer.
Open `/settings/tokens`.
Create a global token with an `admin` ceiling.
Confirm HTTP 422 and `Token role exceeds owner permissions`.
Confirm that the list contains no new token.
Repeat with `maintainer`, `deployer`, and `viewer` ceilings.
Confirm that each token succeeds.
Dismiss each plaintext token banner before capturing screenshots.

Create a scoped `admin` token for the retained project with Admin membership.
Confirm that creation succeeds.
Add the retained project with Viewer membership to the selection.
Confirm that creation returns HTTP 422 and stores no token.
Repeat through `POST /api/v1/tokens` with an unrestricted global owner token.
Confirm the JSON error `token role exceeds owner permissions`.

Existing tokens retain their stored ceilings.
The owner's current permissions continue to limit token use.
Token scope edits retain their existing validation.

## Project name limits and referrer policy (#194)

Sign in and open New Project.
Submit a name containing 256 ASCII characters.
Confirm that the form shows the 255 UTF-16 code unit limit.
Confirm that the form keeps the submitted description.
Correct the name and create the project.
Open **More**, then select **Edit Project**.
Repeat the rejection and correction on the edit page.

Create and update projects through `POST /api/v1/projects` and `PUT /api/v1/projects/{id}`.
Confirm that 255 ASCII characters or 255 accented characters succeed.
Confirm that 128 emoji or a 100 KB name returns `422`.
Confirm that rejected updates preserve the stored name and description.
Repeat the name checks when creating a project from a project template.

Inspect authenticated responses for Projects, API Tokens, and Security Settings.
Confirm that each response has `Referrer-Policy: no-referrer` and `Cache-Control: no-store`.
Keep the corrected projects for repeat checks.
Leave schedules disabled.

Run `TestProjectNamesAPIWebE2E` with the `e2e` build tag for HTTP coverage.
Run `TestProjectNamesBrowserE2E` with the `e2e packagebrowser` build tags for browser coverage.
Run `TestProjectNameBackendParity` for SQLite, PostgreSQL, and SQL Server coverage.

## Navigation loading feedback

Sign in and open the home page.
Select a slow network profile in browser developer tools.
Select Projects in the navigation bar.
Confirm that a loading bar moves from left to right directly below the navigation bar.
Confirm that open navigation menus close before the destination page loads.
Confirm that the current page remains visible without a layout shift.

Confirm that the indicator disappears when the Projects page loads.
Confirm that the tab icon shows a rotating loading ring during navigation.
Confirm that the DurpDeploy tab icon returns after completion or failure.
Repeat with the mobile navigation menu and both themes.
Open a project and repeat with **Variables** in the project sub-navigation bar.
Enable reduced motion and confirm that the loading bar remains visible without animation.

Confirm that the tab loading ring does not rotate with reduced motion enabled.
Block the Projects request and confirm that the indicator clears after failure.
Unblock requests and select Environments to confirm that navigation still works.

The MFA browser suite runs these checks through `scripts/navigation_browser_contract.mjs`.
The checks retain screenshots and do not delete application data.

## Bearer script warnings (#177)

Use an isolated development stack and task-owned PATs.
Keep synthetic scripts and request evidence in private task storage.
Repeat each case with global and scoped viewer, deployer, maintainer, and admin tokens.
Send only caller text to `POST /api/v1/lint`.
Do not run the submitted text as a command.
For the stalled-upload HTTP/1 capacity check, configure the owned proxy for early responses.
The default development Caddy proxy does not enable full duplex.
Use Caddy's `enable_full_duplex` only with tested clients.
Check the [proxy boundary](bearer-lint.md#limits-and-completion) before this test.
Record the actual proxy configuration with the wire evidence.

| Case | Expected |
| --- | --- |
| Missing, invalid, expired, revoked, or cookie-only credentials | JSON `401` before analysis |
| Supported profile with a quoted `$name` | Fixed code `2086` warning without the identifier |
| Shebang followed by invalid shell syntax | Complete empty warnings without a safety claim |
| Exactly 100 versus 101 findings | 100 warnings with false versus true truncation |
| Unknown, duplicate, null, malformed, or invalid Unicode fields | Bounded `400` without source |
| Encoded or decoded ceiling exceeded | `413` |
| Four occupied requests and a fifth request | Fail-fast `503` without buffering the fifth body |
| Canceled request or partial delivery | No complete result |
| Owned file, callback, substitution, include, and shebang canaries | No execution or resource mutation |

Inspect responses, application logs, and audit rows for synthetic source disclosure.
Allow normal token last-use telemetry.
Keep the [body, output, and deadline limits](bearer-lint.md) unchanged.
Retain actual stack connection and cleanup records with the evidence.
Keep schedules disabled after manual checks.

## Local container argument regression (#158)

The retained example runs Bash, Python, PowerShell, and Bash verification through the public API.
The state directory is `/home/user/.local/state/durpdeploy/issue158-retained`.
This standalone stack is outside thread teardown.
No schedules are configured.

1. Read `url` and `ca_file` from `connection.json` in the state directory.
2. Open `/deployments/1` at that URL.
3. Sign in with `admin@stack.test` and the development password `e2e-admin-password-1234`.
4. Expand each step panel.
5. Confirm `bash-158`, `python-158`, and `powershell-158` in the saved logs.
6. Confirm successful verification and execution locations.
7. Select **Re-run** to repeat the release.

Stop this example with `make dev-stack ACTION=down STATE=/home/user/.local/state/durpdeploy/issue158-retained`.
This command deletes its database and volumes.
Keep the example running during manual review.

## Native Ansible

### Local container connections

Create an Ansible step with Connection set to Local (server container).
Use `all: {hosts: {localhost: {}}}` as its inventory.
Leave both SSH fields empty.
Select Preview targets.
Confirm that the preview lists `localhost`.
Save and reopen the step.
Confirm that Connection remains Local (server container).
Enter an SSH credential reference.
Confirm that saving rejects the mixed configuration.
Clear the reference before saving again.

Follow the packaged-playbook example in [Ansible documentation](ansible.md#packaged-playbooks-and-staging-output).
Run the release in apply mode.
Confirm that the subsequent step reads the staged kubeconfig.
Run the release with Ansible check mode selected.
Confirm that the history records check mode and the playbook skips the file write.
Keep subsequent steps compatible with absent output during check mode.
Leave all test schedules disabled.

Run the isolated API and browser regressions:

```bash
bash scripts/go_test.sh -tags='e2e packagebrowser' -run TestAnsibleLocal -v -count=1 ./internal/handler/api
```

These package tests remove their isolated databases and containers.
Retain running-server examples for manual checks.

### SSH container connections

Read [native Ansible steps](ansible.md) before changing SSH targets or credentials.
Use a disposable SSH target and a dedicated test key.
Keep the target, project, environment, releases, and deployments available after testing.
Keep schedules disabled.

Open the populated [Native Ansible test project](https://citadel.durp.loc:43415/projects/50).
Deployment [52](https://citadel.durp.loc:43415/deployments/52) captures check mode.
Deployment [53](https://citadel.durp.loc:43415/deployments/53) applies the same release.
Both executions use release `36`.

Expand the Ansible step logs on deployment `53`.
Confirm that play, task, and recap headings have no star banners.
Confirm that status words use colors and remain readable.
Confirm that recap counts use green for nonzero `ok` and amber for nonzero `changed`, `rescued`, or `ignored`.
Confirm that nonzero `failed` or `unreachable` counts use red and nonzero `skipped` counts use blue.
Confirm that zero counts stay muted.

Confirm that timestamps use a separate compact column on mobile.
Point to a timestamp to read its full date and time.
Reload the page and confirm that formatting stays the same.
Select **Export all logs** and confirm that the raw banners remain present.
Repeat these checks during a new deployment or manual runbook execution.

Open the [saved runbook](https://citadel.durp.loc:43415/projects/50/runbooks/5) to test manual execution options.

Read the generated login from `tmp/demo.F0Q48G/login.txt` in this worktree.
Use `tmp/demo.F0Q48G/tls/cert.pem` for scoped certificate trust.
The data and logs remain in `tmp/demo.F0Q48G`.
Before stopping the demo, finish or cancel active executions and confirm cleanup.
Run `bash tmp/demo.F0Q48G/stop-ansible-demo.sh` to stop its server, agent, proxy, and SSH target.

1. Open the retained Native Ansible project.
2. Open Steps.
3. Edit the Ansible step.
4. Confirm that the YAML playbook, static inventory, image, and network selection are present.
5. Confirm that Extra variable mappings contains variable references without resolved values.
6. Confirm that SSH credential reference contains a name without private key bytes.
7. Select Preview targets.
8. Confirm that the preview lists only the selected inventory host.
9. Confirm that the step editor has no Check mode option.
10. Save the step.
11. Create a release.
12. Open Deploy, select the Ansible release, and select **Ansible check mode**.
13. Deploy to the disposable environment and confirm success without the example file.
14. Open a fresh deployment of the same release and confirm that check mode defaults off.
15. Confirm that the disposable target contains the expected example file.
16. Edit the project playbook after both deployments finish.
17. Confirm that both saved releases and deployment captures retain their original configuration.

Redeploy the check execution and confirm its check-mode badge.
Retry a failed check execution and confirm that it retains check mode.
Run an Ansible runbook with check mode, then retry it.
Confirm that the retry retains check mode.
Open Run now again and confirm that check mode defaults off.
Open Deploy without a selected release and confirm that check mode is hidden.
Select a script-only release and confirm that check mode stays hidden.
Select an Ansible or mixed release and confirm that check mode appears unchecked.
Switch back to a script-only release and confirm that check mode disappears.
Confirm that a successful check deployment does not unlock the next lifecycle stage.

Use a separate release for each failure check.
Replace a known host key and confirm an SSH verification failure.
Select an image without Ansible and confirm an executable failure.
Use a missing collection and confirm an Ansible dependency failure.
Use an unreachable address and confirm failure within the saved timeout.
Run a sleeping task and cancel the deployment.
Confirm that process and private staging cleanup completes before another execution starts.

Submit invalid YAML from the active editor.
Confirm one inline error and preserved input.
Repeat with unknown variable mappings, conflicting script fields, and unsupported remote-agent execution through the public API.
Confirm validation errors without creating or changing the step.
Use another project's credential name and confirm rejection.
Use a nonmember token and confirm rejection for step reads, writes, previews, and credential metadata.

Run a secret task with `no_log` and confirm censored task output.
Run the fixture's direct secret-output task and confirm that the log scrubber removes the captured secret value.
Confirm that public responses, process arguments, and retained staging contain no private key bytes.
Keep playbooks trusted because transformed output can disclose selected values.

Run the automated API and browser scenarios with these commands:

```bash
DURPDEPLOY_CONTAINER_RUNTIME=podman bash scripts/go_test.sh \
  -tags=e2e -race -count=1 -timeout=8m \
  -run '^TestAnsible.*APIE2E$' ./internal/handler/api
DURPDEPLOY_CONTAINER_RUNTIME=podman bash scripts/ci_browser_shard.sh -- \
  bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 \
  -timeout=10m -run '^TestAnsibleBrowserE2E$' ./internal/handler/api
```

The API tests build the pinned AMD64 fixture image from `testdata/ansible`.
The isolated Go fixtures remove their SSH containers and databases after testing.
Retain a separate running-instance example for manual review.

## Agent policy handshake

Use a disposable paired agent with its scoped mTLS identity and server certificate trust.
Keep the existing demo and runtime socket unchanged.

1. Set different scratch limits on the server and the disposable agent.
2. Queue a disposable remote deployment through the public API.
3. Send a poll with an unknown `X-DurpDeploy-Resource-Policy` version.
4. Confirm `409`, no acknowledgement header, and no echoed value.
5. Confirm that the waiting claim, agent heartbeat, and capabilities remain unchanged.
6. Repeat with repeated, empty, and comma-joined policy header values.
7. Send a poll with the agent's `resourcepolicy.Limits.Advertisement()` value.
8. Confirm `200`, one matching acknowledgement header, and the expected encrypted claim.
9. Poll again while the first claim remains active.
10. Confirm `204` with one matching acknowledgement header.
11. Repeat with a legacy poll that omits the header.
12. Confirm that the legacy response omits the acknowledgement header.

Set the server's workload scratch to 364 MiB.
Set the two agent workload sizes to 4 MiB and 512 MiB.
Use the public API to create a deployment with a server step and a remote fan-out step.
Use `df -Pk /tmp` in both steps.
Confirm that the logs show 372736, 4096, and 524288 KiB.
Confirm that the 4 MiB agent fails a step that fills its scratch above its local limit.
Restart one agent with a different scratch size and the same identity directory.
Deploy again and check the new capacity in the logs.

Set one agent's retry ceiling to zero.
Deploy a step with one retry to that agent.
Confirm that its log reports the local validation error.
Confirm that DurpDeploy reports a failed deployment after the repeated claim expires.
Confirm that its logs identify the agent that failed to start.

Run `TestIndependentAgentLimitsAPIE2E` and `TestLegacyAgentWithoutResourcePolicyAPIE2E` with the documented agent binary and Podman setup.
Retain the disposable instances, databases, identities, and HTTP transcripts for manual review.

## Captured resource policy

Use a global administrator bearer token for these API checks.
Keep tokens and configuration credentials private.

1. Call `GET /api/v1/admin/resource-config`.
2. Confirm `200`, JSON resource groups, and `Cache-Control: no-store`.
3. Compare the response with the resolved startup settings in [configuration](configuration.md).
4. Confirm that the response excludes credentials, database paths, and other startup settings.
5. Repeat with a viewer, deployer, maintainer, or project-scoped administrator token.
6. Confirm `403` for each restricted token.
7. Repeat without a bearer token or with an invalid token.
8. Confirm `401` for both requests.
9. Send `POST` to the same path with the administrator token.
10. Confirm `405` and an unchanged policy on the next `GET`.

Environment changes require a server restart before the response changes.
The endpoint does not verify an agent's policy or external runtime enforcement.

Artifact fetch timeouts apply to the saved package repository's test endpoint and package retrieval.
Use a disposable project and a trusted HTTPS fixture with harmless credentials.
Retain the project and repository after testing.

1. Set the artifact header timeout to one second before startup.
2. Configure the fixture to delay response headers for two seconds.
3. Call `POST /api/v1/projects/{id}/package-repository/test` with the fixture version.
4. Confirm `502` without credentials in the response.
5. Repeat from **Package repository** with **Test package**.
6. Confirm a visible validation error.
7. Test a fast fixture version.
8. Confirm ZIP validation succeeds and the temporary download is removed.
9. Restart with a three-second header timeout.
10. Confirm the delayed version succeeds.
11. Repeat with a delayed response body and the total fetch timeout.

Run the API and web regression with this command:

```bash
bash scripts/go_test.sh -tags=e2e -run '^TestConfiguredArtifactTimeoutsAPIWebE2E$' ./internal/handler/api
```

## Secret variable exports

Use a disposable project and lifecycle with harmless secret values.
Retain these examples for repeat checks.
Keep schedules disabled.

1. Sign in as an instance administrator.
2. Open the project's **Variables** page.
3. Select **Export secrets**.
4. Verify the displayed project name.
5. Select **Confirm identity**.
6. Enter an incorrect password.
7. Verify that no download starts.
8. Enter the correct password.
9. If MFA is enabled, complete the factor check.
10. Select **Download JSON**.
11. Verify that the file contains only secret-marked project variables and their environment scopes.
12. Repeat the export with **Use single sign-on**.
13. Verify that the identity provider requests fresh authentication.
14. Repeat these checks from the lifecycle's **Shared variables** section.
15. Cancel a pending export.
16. Verify that its download endpoint returns `404`.
17. Leave another export pending for five minutes.
18. Verify that it expires without returning values.
19. Sign in as a project administrator without the global `admin` role.
20. Verify that export controls are hidden and direct export requests return `403`.

For Authentik 2026.2.7, repeat the SSO export after an earlier SSO confirmation.
Use an SSO-only account without a local password.
Keep the Authentik session active.
Verify that a new sign-in permits the export without an Authentik logout.
If the previous sign-in just completed, wait two seconds before you start the confirmation.

For API checks, follow **Export secret variables** in the shipped agent skill.
Verify that a bearer token without browser approval cannot download secrets.
Verify that the original claim permits one download after password or OAuth/OIDC confirmation.
Verify that logout invalidates an approved API export.
Inspect **Admin → Audit log** for `export_secrets` events without secret values.

Run the automated API and browser cases with these commands:

```bash
bash scripts/go_test.sh -tags=e2e -run '^TestSecretExport' ./internal/handler/api
DURPDEPLOY_CONTAINER_RUNTIME=podman bash scripts/ci_browser_shard.sh -- \
  bash scripts/go_test.sh -tags=e2e,packagebrowser \
  -run '^TestSecretExportBrowserE2E$' ./internal/handler/api
```

## Curated template library

The running suite retains 19 projects named `e2e-library-<slug>-<run-id>`.
It prints each project and configuration-preview URL.
The offline agent label exists only for configuration checks.
It has no paired identity and cannot execute work.
Replace it with paired Linux host labels before testing a real deployment.
These checks create no schedules or deployments.

1. Open **Templates → Template Library**.
2. Confirm that 12 individual steps and seven complete workflows appear.
3. Open **Deploy a Linux service**.
4. Inspect all four ordered scripts, required variables, execution target, dependencies, and permissions.
5. Choose a writable disposable project.
6. Submit the form without a required value.
7. Confirm that the form reports the missing value without changing project steps or variables.
8. Supply the required values and registered agent labels.
9. Supply a fresh optional artifact token through its secret input.
10. Confirm review and apply the template.
11. Confirm that four editable steps append in order and no deployment starts.
12. Apply the same template again.
13. Confirm a conflict message and unchanged project configuration.
14. Confirm that the token input stays empty after the rejected request.
15. Sign in as a Viewer or Deployer.
16. Confirm that previews remain readable and no application form appears.

Repeat the preview and application checks for **Deploy a Compose application** and an individual step.
Repeat the checks for the PowerShell 7 and Python 3 variants.
Confirm that each card and preview shows its actual interpreter.
At phone width, confirm readable scripts, scrolling forms, visible feedback, and no page overflow.
Use the existing step and variable editors to customize a retained copy.
Confirm that the library preview and an earlier release snapshot remain unchanged.

Use `GET /api/v1/projects/{id}/template-library/{slug}` to compare public configuration with the preview.
Use `POST /api/v1/projects/{id}/template-library/{slug}/apply` with the preview's version and variable keys.
Expect `201` for successful creation, `422` for invalid configuration, and `409` for stale versions or variable conflicts.
Expect `403` for Viewer, Deployer, cross-project, or insufficient token permissions.
Inspect **Admin → Audit** for `apply_library_template` with the destination and library version.
Confirm that audit and variable API responses omit secret values.

For `terraform-plan-apply`, inspect both scripts and the plan approval paths.
Supply a reviewed toolchain image and its configuration directory.
Confirm that the form has no agent-label input.
Supply fresh optional HTTP backend credentials through the secret input.
Apply the template and confirm that both copied steps use the selected image.
Confirm that copying starts no deployment.
For execution checks, use a disposable backend and configuration with built-in `terraform_data` only.
Create a release and deploy it separately.
Confirm that the deployment pauses after the saved plan and before any state write.
Approve the exact artifact and confirm one state update with locking.
Repeat with rejection and confirm no state update.
Repeat with changed remote state and confirm that apply fails without changing state.
In a disposable deployment, create `terraform-context` in staging before the plan step.
Confirm failure before backend access or artifact approval.
For Bash download, create an `artifact` directory in staging before the download step.
Confirm failure and unchanged directory contents.
Retain the projects, releases, decisions, and deployment history.
Do not use production infrastructure for these checks.

See [template library](template-library.md) for host prerequisites and supported deployment boundaries.

## Agent revocation navigation

Use disposable agents without production work.
Retain each revoked agent for inspection.
These checks create no schedules.

1. Open **Admin > Agents** as an administrator.
2. Select **Revoke** for a disposable agent.
3. Cancel the confirmation and confirm that the agent status stays unchanged.
4. Select **Revoke** again and accept the confirmation.
5. Confirm that the Agents list shows **revoked** and hides that agent's **Revoke** button.
6. Confirm that the page has one navigation bar and no page content inside an action button.
7. Repeat from another disposable agent's detail page with **Revoke agent**.
8. Confirm that revocation returns to `/admin/agents`.
9. Call `POST /api/v1/admin/agents/{id}/revoke` with an administrator bearer token.
10. Confirm a `204` response and a **revoked** status from `GET /api/v1/admin/agents/{id}`.

Run the API and browser regressions:

```sh
bash scripts/go_test.sh -count=1 -run '^TestAgentRevokeEndToEnd$' ./internal/server
bash scripts/go_test.sh -tags=e2e,agentbrowser -count=1 -run '^TestAgentDeleteBrowserE2E$' ./internal/handler/api
```

## Isolated development stacks

Run `make dev-stack-test` with the selected local container socket active.
For Docker, set `DEV_STACK_RUNTIME=docker` and `DEV_STACK_SOCKET`.
The regression starts stacks from two detached worktrees.
It builds the app once before it starts both stacks concurrently.
Each stack receives its own labelled image layer and resources.
Set `DEV_STACK_IMAGE` to reuse a previously built app image.

The regression checks authenticated API and browser access through verified HTTPS.
It checks hostname validation, separate cookies, separate keys, and separate agent identities.
It checks deployment containers and staging volumes while another stack restarts.
It removes stack A while stack B runs a deployment.
The test releases B's waiting workload after it verifies A's removal.
It checks successful deployment in B after removal.
It checks partial startup failure, interrupted startup, and rejected foreign ownership.
It also checks inspection errors after cleanup starts and while an app is stopped.
Expect cleanup to remain unconfirmed when an existing resource cannot be inspected.
Expect a later cleanup retry to succeed without affecting B.
The regression also invokes the configured T3 settle command from a worktree.
It checks copied registrations, missing records, repeated settlement, and cleanup retry.
It checks that edited JSON records cannot bypass the resource worktree label.
Expect the registered stack and its database volumes to disappear.
Expect the standalone B fixture and its authenticated API to remain available.

Read the printed state directory for retained examples.
Stack B retains its project, environment, release, and deployment history.
The recreated stack A retains a fresh administrator for manual testing.
Read each private `login.json` file for its test login.
Use separate browser profiles and the CA file from each connection record.
Keep certificate trust inside those profiles.
Use separate cookie jars for CLI checks.
Do not enable schedules for this test.

Repeat the health check with the resolver and CA arguments in [development](development.md#isolated-development-stacks).
Open B's retained project and the `stack-v1` release through its API or browser.
Deploy the retained release to the retained environment.
Expect `succeeded` and `stack-deployment-ok` in its logs.

Use `bash scripts/dev_stack.sh status STATE_DIRECTORY` to inspect a retained stack.
Use `bash scripts/dev_stack.sh logs STATE_DIRECTORY caddy` to inspect its proxy.
Use `bash scripts/dev_stack.sh down STATE_DIRECTORY` to delete one stack's resources and database.
Repeat `down` for the other retained stack when manual testing is complete.
Keep the state directories when you need diagnostic logs.
These retained fixtures are not registered with the thread wrapper.
Settling the coding thread does not remove them.

## New releases, source defaults, and CI retries (#18, #179)

1. Set **Default repository URL** on a disposable project as a Maintainer or administrator.
2. Open **Releases** and confirm that the page shows release history and **New Release**.
3. Select **New Release** and confirm that the dialog opens over release history.
4. Confirm that **Source details (optional)** starts collapsed.
5. Press Tab from **Version**, then press Enter to open source details.
6. Press Escape and confirm that focus returns to **New Release**.
7. Open the dialog again and select **Cancel**.
8. Open the direct form URL and confirm that it shows the project and releases breadcrumbs.
9. Create a release with a unique version and no source values.
10. Open the release and confirm the repository URL matches the project default.
11. Create another release with an explicit HTTPS repository URL and the remaining source identifiers.
12. Open that release and confirm all four source identifiers.
13. Change the project default and refresh both releases.
14. Confirm that both releases still show their original provenance.
15. Deploy the explicit release and compare provenance on its deployment page, notification, and creation audit entry.
16. Create a release through the API without `repository_url` and with an `Idempotency-Key` header.
17. Change the project default and restart the server.
18. Repeat the request and confirm the original `201` response, release ID, and repository URL.
19. Confirm the `Idempotency-Replayed: true` response header.
20. Change one request field and confirm a `409` response.
21. Submit a credential-bearing repository URL with a valid artifact reference in the dialog.
22. Confirm that validation opens source details, clears the rejected URL, and keeps the artifact reference.
23. Check that the response excludes the rejected credentials.
24. Sign in as a Viewer and confirm release history shows no **New Release** button.
25. Open `/projects/{id}/releases/new` directly and confirm that the forbidden message appears.
26. Check the dialog and release detail at phone and desktop widths.

These checks create no schedules.
Keep the project, releases, and deployment history for repeat checks.
Use the release and form links printed by the running-server suite.
Use the [GitLab CI example](deploy.md#record-release-provenance-from-gitlab-ci) to supply all source fields.

Run the backend, API, web, and browser checks:

```sh
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -timeout=6m -v -run '^TestReleaseProvenance.*E2E$' ./internal/handler/api
```

## Change your own password (#141)

Use a disposable local-password account for each role.
Retain the accounts for repeat checks.
This check creates no schedules.

1. Sign in and open **Security** from the account menu.
2. If required, select **Confirm identity** and complete the password and configured factor checks.
3. Expand **Password** in **Sign-in methods**.
4. Enter an incorrect current password and matching new passwords.
5. Select **Change password**.
6. Confirm that the form stays expanded, shows an inline error, and clears every password field.
7. Select **Cancel** and confirm that the form closes and clears its error.
8. Expand **Password** again.
9. Repeat with mismatched confirmation and confirm that the password remains unchanged.
10. Enter the correct current password and matching new passwords with at least eight characters.
11. Select **Change password** and confirm that the login page opens.
12. Confirm that all previous browser sessions require a new sign-in.
13. Confirm that the old password fails and the new password succeeds.
14. Repeat as Viewer, Deployer, Maintainer, and Admin.
15. Check labels, Tab order, scrolling, and error focus at phone and desktop widths.
16. At tablet and desktop widths, confirm that **Sign-in methods** and **MFA & recovery** appear in separate columns.
17. At phone width, confirm that the groups stack without horizontal scrolling.
18. For an SSO-only account, confirm that Security shows identity-provider guidance instead of the password form.
19. Send the same credentials to `POST /api/v1/users/me/password` with an unrestricted global bearer token.
20. Confirm a `204` response and confirm that the bearer token remains valid.
21. Confirm that project-scoped tokens and tokens with permission ceilings receive `403`.
22. Confirm that invalid credentials receive `422` and cannot change another account.

### Password changes with MFA (#169)

Use a disposable local-password account with an enrolled factor.

1. Change the password through `POST /api/v1/users/me/password`.
2. Open the login page in a fresh browser profile.
3. Submit the old password and confirm that the login page rejects it.
4. Submit the new password and confirm that the factor prompt opens.
5. Open a protected page before completing MFA.
6. Confirm that the login page opens.
7. Sign in with the new password and complete the factor prompt.
8. Confirm that the protected page opens.

Run the focused API and browser regressions:

```sh
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -timeout=4m -v -run '^TestSelfPasswordChange' ./internal/handler/api
```

## Regenerate recovery codes (#168)

Use a disposable local account with MFA enabled and an unrestricted global API token.
Keep recovery codes and session credentials out of evidence and logs.

1. Sign in to the account in two separate browser profiles.
2. Open **Security** in the first profile.
3. If required, select **Confirm identity** and complete the configured checks.
4. Select **Regenerate codes** under **MFA & recovery**.
5. Confirm that **Save your recovery codes** displays ten codes.
6. Select **Back to Security** and confirm that the first profile remains signed in.
7. Reload **Security** in the second profile and expect the login page.
8. Change the account password through `POST /api/v1/users/me/password` as described above.
9. Reload **Security** in the first profile and expect the login page.
10. Call `GET /api/v1/users/me` with the same bearer token and expect `200`.

The backend regression checks expired, stale, foreign, and retired source sessions with synthetic records.
The factor-store rollback tests confirm that original credentials survive a failed write.

```sh
bash scripts/go_test.sh -race -count=1 -run '^TestSecurityRecoveryBackendParity$' ./internal/handler
bash scripts/go_test.sh -race -count=1 -run '^TestFactorStore_RegenerateRecovery' ./internal/mfa
DURPDEPLOY_CONTAINER_RUNTIME=podman bash scripts/ci_browser_shard.sh -- \
  bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 \
    -run '^TestSecurityRecoveryRegeneration(APIWeb|Browser)E2E$' ./internal/handler/api
```

## Reusable project templates (#76)

The running-server suite retains a source project, template, destination project, frozen release, and restricted token metadata.
The suite prints links to each project, template preview, and release.
It creates no schedules or deployments for this scenario.

Both template types share the **Create template** menu.
Select **New step template** to open the step template form.
Select **Save from project** to choose a source project.
Select its card to open the **Save as Template** form directly.
After saving, confirm that this route returns to **Project Templates**.
After saving from a project's **More** menu, confirm that the form returns to that project.
Select **How templates work** to open the help dialog.
Switch between template types and confirm that the header and cards keep their vertical positions.

1. Open the retained source project as a Maintainer or administrator.
2. Open **More** and select **Save as Template**.
3. Review the ordered steps, scripts, execution settings, variable definitions, and copied non-secret defaults.
4. Confirm that secret values and package credentials are absent.
5. Enter a unique template name and description.
6. Select **Save Template**.
7. Open **Templates** and select **Project Templates**.
8. Select the saved template card.
9. Enter a new project name.
10. Map each source environment to an existing environment.
11. Supply a fresh value for each secret definition.
12. If a package source exists, review its settings and supply fresh credentials.
13. Review the agent selectors.
14. If a selector is unavailable, replace it or clear it explicitly.
15. If you are a global administrator, select an authorized lifecycle or **No lifecycle**.
16. Confirm the review checkbox.
17. Select **Create Project**.

Leave **Use replacement value** clear to copy a non-secret default exactly, including line breaks.
To replace a default, select **Use replacement value** and enter its replacement value.

Expect new project, step, variable, and package identities.
Expect copied scripts, interpreters, ordering, restrictions, timeouts, retries, images, modes, network settings, and approval settings.
Expect only the creator membership in the new project.
Expect no copied history, notification settings, schedules, tokens, or runbooks.

Change a source step and variable after saving the template.
Confirm that the saved template and destination project keep their previous configuration.
Change a destination step after creating a release.
Confirm that the release keeps its snapshot.

Submit missing secrets or invalid environment mappings through the public API.
Expect `422` and no partial project.
Repeat a creation request with an existing name.
Expect `409`.
Check both creation audit events through `/api/v1/admin/audit`.

Remove source-project membership from a test user.
Confirm that template lists and previews no longer expose the source template.
Confirm that Viewers and Deployers see no save or apply controls.
Confirm that their API writes return `403`.
Confirm that scoped tokens cannot create a project from a template.

Templates use current source-project access and disappear when the source project is deleted.
Created projects remain independent.
Runbooks and shared lifecycle configuration are excluded from this initial feature.

## Preceding stages for promotion (A18)

As an Admin, force a release to production before test succeeds.
Confirm that production still names test as its prerequisite for normal deployment.

1. Create a lifecycle with dev, test, and prod in that order.
2. Assign the lifecycle to a project with an executable release.
3. Open its deploy form and select the release.
4. Confirm that the environment guidance requires dev before test and test before prod.
5. Attempt early production deployment through the public API and confirm a 422 response.
6. Deploy the release successfully to dev.
7. Reload the form and confirm that test is available while prod still requires test.
8. Deploy successfully to test and confirm that prod becomes available.
9. Deploy successfully to prod.
10. Repeat the guidance checks at 375, 390, 768, and 1280 pixels as a project Deployer.
11. Confirm that a Deployer cannot use Force to bypass the restriction.
12. Select a different release and confirm that its promotion sequence starts again.
13. Retain the lifecycle, project, release, environments, and deployments.

This check creates no schedules.

```sh
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -timeout=4m -v -run '^TestPromotionGuidance(APIWeb|Browser)E2E$' ./internal/handler/api
```

## Saved version for runbook Retry (A17)

1. Execute a failing runbook version 1.
2. Save version 2 with a different marker and a successful exit.
3. Execute version 2 and wait for success.
4. Open the original failed execution at 375, 390, 768, and 1280 pixels.
5. Select **Retry**.
6. Confirm that the prompt names saved runbook version 1 and excludes later edits.
7. Cancel the prompt and confirm that no execution was created.
8. Select **Retry** again and accept the prompt.
9. Read the new execution through the public API.
10. Confirm that version 1 runs with its original marker and fails.
11. Confirm that the original execution and logs remain unchanged.
12. Repeat the read check as a project Viewer and confirm that Retry is absent.
13. Retain both versions and all executions for repeat checks.

This check creates no schedules.

```sh
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -timeout=4m -v -run '^TestRunbookRetryVersion(APIWeb|Browser)E2E$' ./internal/handler/api
```

## Phone runbook execution history (A16)

1. Create a runbook with a step that exits with an error.
2. Execute the runbook and wait for failure.
3. Retry the execution and wait for failure.
4. Save another version and execute it in a different environment.
5. Open the project runbook history at 375 and 390 pixels.
6. Confirm that each card shows its execution ID, runbook name, version, environment, status, and creation date.
7. Confirm that long names wrap without horizontal scrolling or overlapping fields.
8. Select the environment or date area of an execution card.
9. Confirm that the correct execution opens, then repeat with Tab and Enter.
10. Repeat the history check at 768 and 1280 pixels.
11. Repeat the checks as a project Viewer.
12. Read `/api/v1/projects/{id}/runbook-executions` and compare the execution identities.
13. Retain the runbook, versions, environments, and executions for repeat checks.

This check creates no schedules.

Run the focused API and browser regressions with:

```sh
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -timeout=4m -v -run '^TestRunbookHistoryPhone(APIWeb|Browser)E2E$' ./internal/handler/api
```

## Add Step ordering (A15 follow-up)

Open a disposable project's Steps page at phone and desktop widths.
Add two steps through the modal.
Confirm that their order values are 0 and 1.
Submit an empty name before saving the second step.
Confirm that validation retains the form and does not create a step.
Move the second step up and down.

Create a release before adding another step.
Add a step through the API with `sort_order: 0`.
Confirm that it appends after the current steps.
Confirm that the saved release retains its original steps.
Run a disposable release whose first step fails.
Confirm that later steps have no execution output.

The saved deployment shows State unavailable when a step has no recorded state event.
This label does not claim that the step ran or succeeded.
Existing deployment snapshots and logs must stay unchanged.

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestStep(AddOrderAPIWeb|AddPreservesSavedFailureAPIWeb|AddModalBrowser|EditModalBrowser)E2E$' ./internal/handler/api
```

## Bounded queue reconciliation (#192)

Use an isolated stack and a disposable project for this check.
Keep retained examples outside the thread teardown registration.
Keep all schedules disabled.

1. Create an administrator API token.
2. Call `POST /api/v1/admin/maintenance` with an empty body.
3. Confirm that `slots` reports persisted queue owners and blockers.
4. Select a deployment that still owns unresolved work.
5. Call `POST /api/v1/admin/maintenance/deployments/{id}/reconcile` with `{}`.
6. Expect `409` while execution, cleanup, or buffered logs remain unresolved.
7. Restore the same paired agent, private state directory, and runtime.
8. Let the agent reconcile processes, managed staging, terminal reports, and cleanup readiness.
9. Repeat the diagnostic request.
10. If a stale slot remains after confirmed cleanup, repeat its reconciliation request.
11. Expect `changed: true` only when that request releases the selected slot.
12. Repeat the request and expect `changed: false`.
13. Inspect the audit log for one operator-attributed `reconcile_deployment_queue` event per explicit release.
14. Confirm that the original terminal outcome remains unchanged.
15. Repeat both operations with a deployer token and expect `403`.

Normal lifecycle reconciliation can release the slot before the explicit request.
In that case, `changed: false` is the expected response.
A missing deployment returns `404`.
An audit storage failure must leave the slot and queued work unchanged.
Repository tests inject stale state and audit failures into disposable databases.
Do not modify retained production or demo records to create these conditions.

Run the focused HTTP, repository, CLI, and browser regressions:

```sh
bash scripts/go_test.sh -race -count=1 -timeout=8m -run 'TestQueueRecovery' ./internal/repository ./internal/server ./cmd/server
bash scripts/go_test.sh -tags=e2e,agentbrowser -race -count=1 -timeout=8m -run 'TestQueueMaintenanceBrowserE2E' ./internal/handler/api
```

## Orphaned remote queue resolution (#192)

Use an isolated stack and a disposable project, environment, and agent for this check.
Keep all schedules disabled.

1. Start a remote deployment on a disposable paired agent and queue a second deployment behind it.
2. Revoke the agent mid-run through `POST /api/v1/admin/agents/{id}/revoke` or **Admin, Agents**.
3. Confirm that the deployment fails and the queued deployment stays pinned behind it.
4. Confirm that `POST /api/v1/admin/maintenance/deployments/{id}/reconcile`, `retry-pair`, and agent deletion return `409`.
5. Call `POST /api/v1/admin/maintenance` and confirm that the slot reports `can_resolve_orphaned: true`.
6. Open `/admin/maintenance` as an administrator and inspect the blocked slot and revoked agent badge.
7. Submit the override form without checking acknowledgment or without a reason and expect `422`.
8. Submit the override with `acknowledge_unconfirmed_cleanup: true` and a clear reason through the UI, API, or `durpdeploy admin queue resolve`.
9. Confirm that the queued deployment advances to `pending` and `cleanup_confirmed_at` remains unset.
10. Inspect `/admin/audit?action=resolve_queue_slot` for one operator-attributed event containing the reason and agent ID.
11. Confirm that `retry-pair` or `DELETE /api/v1/admin/agents/{id}` now succeeds for the revoked agent.
12. Repeat the resolve request and expect `changed: false`.

If a blocking agent is still active, expect `409` from `POST /api/v1/admin/maintenance/deployments/{id}/resolve`.
The historical delete-mid-run sequence does not reproduce through current deletion routes.
Deletion returns a conflict while remote work or logs remain unresolved.
Permanent identity loss without cleanup evidence remains outside this bounded recovery path.
Reverting this change removes diagnostics and explicit reconciliation.
Reverting cannot undo work admitted by a successful release.

## Queued cancellation step explanations (A15)

1. Create a release with at least two steps.
2. Start a slow deployment in its project and environment.
3. Start a second deployment in the same project and environment.
4. Confirm that the second deployment shows `queued`.
5. Open the second deployment at 375, 768, and 1280 pixels.
6. Select **Cancel** while its step panels remain collapsed.
7. Confirm that each step shows `Not run: cancelled while queued` without reloading.
8. Open a step with Enter or its summary control.
9. Confirm that its log explains why no output exists.
10. Reload the page and repeat the panel check.
11. Read `/api/v1/deployments/{id}/logs` and its structured stream.
12. Confirm that each frozen step has a `cancelled` record with the explanation.
13. Confirm that the first deployment remains active.
14. Cancel the first deployment and wait for confirmed cleanup.
15. Read the second deployment as a project Viewer.
16. Retain both deployments and their release for repeat checks.

The cancelled queued steps must never print script output.
Cancellation after execution starts must retain its existing states and output.
This check creates no schedules.

Run the focused API and browser regression with:

```sh
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -timeout=4m -v -run '^TestQueuedCancellation(APIWeb|Browser)E2E$' ./internal/handler/api
```

### Deployment cancellation responses (#155)

1. Open the retained cancellation project and its release.
2. Deploy the release to the same environment twice.
3. Cancel the queued deployment through the deployment API or the web page.
4. Confirm the queued step explanations and the first deployment's running state.
5. Cancel the running deployment and wait until its status is `cancelled`.
6. Repeat the cancel request on the local terminal deployment.
7. Confirm that the API returns `422` and the web URL returns `400`.

Use the retained Terraform approval release for artifact cancellation.
Cancel a deployment while it shows `awaiting_artifact_approval`.
Confirm that the deployment and its gate show `cancelled`.
Use the same release to create a fresh approval when the retained approval expires.

## Dedicated agent port

Run `make agent-e2e-sqlite` to check explicit ports and the default dedicated port `23187`.
Keep port `23187` available before running this isolated suite.
The suite checks web pairing, API deployments, polling, and streamed logs with the pinned standalone agent source.
Browser screenshots and request results appear under `.omo/evidence/continue-remote-agent-rollout/`.
The isolated suite removes its temporary servers and databases.

For an existing installation, follow the [port migration](agents.md#migrate-the-dedicated-agent-port) instructions.
Open **Admin, Agents** and confirm that the existing agent returns to healthy status.
Run a deployment against its environment through the web UI.
Confirm that streamed logs arrive and the deployment succeeds.
Repeat deployment through `POST /api/v1/projects/{id}/deployments`.
Confirm that `GET /api/v1/deployments/{id}/status` reports success.
Keep the deployment links for repeat checks.
This port check creates no schedules.

## Four permission levels

Keep the printed **Permission role project**, release link, and four account logins.
The suite retains deployment history and creates no schedules for these examples.
Sign in with each printed account.
Confirm that Viewer cannot deploy or edit content.
Confirm that Deployer can deploy the existing release and read its logs.
Confirm that Deployer cannot edit, delete, refresh, or create project content.
Confirm that Maintainer can author content and execute runbooks.
Confirm that Maintainer cannot approve deployments or manage global users.
Retry and cancel a deployment with the Deployer account.
Confirm that the retry retains the original deployment snapshots.
Open each forbidden form through its direct URL.
Confirm that it shows a permission message.
Submit a forged configuration request through the browser or API.
Expect a browser HTMX toast, a native browser `403`, or an API JSON `403`.
Read [roles](roles.md) for membership ceilings and upgrade behavior.

## Project deployment summaries

Create two projects that share one environment.
Deploy a release from the first project through `POST /api/v1/projects/{id}/deployments`.
Wait for the deployment to succeed.
Deploy six releases from the second project into the same environment.

Read `GET /api/v1/projects/{id}/deployments?env_id={environment_id}` for the first project.
Confirm that the API lists only that project's deployments, newest first.
When creation times match, confirm that larger deployment IDs come first.

Open the dashboard, project card, project environment table, and successful deployment detail.
Confirm that each view shows the first project's own release and status.
Repeat at desktop and phone widths.
Repeat with a Viewer and a Deployer.
Repeat with a lifecycle assigned to the project.

Create another project without deployments.
When an environment is available, expect **No deployments yet** on its card.
When no environments are available, expect **No environments**.
After a failed attempt, confirm that the environment table retains the earlier successful release.
These checks require no schedules.

```bash
bash scripts/go_test.sh -race -count=1 -run '^TestProjectEnvironmentDeploymentHistory$' ./internal/repository
bash scripts/go_test.sh -tags=e2e -race -count=1 -run '^TestProjectPanelScopeAPIWebE2E$' ./internal/handler/api
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestProjectPanelScopeBrowserE2E$' ./internal/handler/api
```

## Full release content (A14)

Create a release with long scripts, long variable names, and a secret variable.
Change the project's current script and variable name after creating the release.
Open the release at 375, 390, 768, and 1280 pixels.
Select View full script below each step.
Confirm that the full saved script wraps within the page.
Confirm that each complete saved variable name appears once in its table cell.

Confirm that long names wrap without horizontal scrolling.
Confirm that variable names have no disclosure controls.
Press Tab to focus each script disclosure control.
Press Enter to close and reopen each script disclosure.
Repeat these checks with a Viewer account.
Confirm that secret values remain masked.

Read the same release through the public API.
Confirm that scripts and names match the saved release content.
Keep the release for repeat checks.
These checks require no deployment or schedule.

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestReleaseContent(APIWeb|Browser)E2E$' ./internal/handler/api
```

## Variable identifier guidance (A13)

Open a disposable project's variable forms at 375, 768, and 1280 pixels.
Select **Add variable** to open the creation form.
Confirm that Name guidance explains the ASCII format, 255-character limit, first character, and reserved names.
Enter `bad name` and attempt to submit.
Confirm that validation retains the draft and explains the required format.
Confirm that a red invalid-name message stays below Name until the input is corrected.
Create `Mixed_2` with an empty value.
Open the variable's **Actions** menu and select **Edit**.
Attempt to rename the variable to `1BAD`.
Confirm that the edit form and guidance fit within the viewport.
Confirm that rejection leaves the saved variable unchanged.
Correct the name and save again.
Repeat invalid creation and updates through the public variable API.
Expect `422` for NUL, equals signs, embedded whitespace, leading digits, hyphens, Unicode, and names longer than 255 characters.
Confirm that invalid requests store no changes.
Confirm that empty values, masked secrets, and environment overrides still work.
Keep all examples for repeat checks.
These checks require no schedules.

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^Test(VariableNames(APIWeb|Browser)E2E|ProjectVariableNamesRejectInvalidWrites)$' ./internal/repository ./internal/handler/api
```

## Grouped variable values

Create two environment overrides with the same variable name.
Mark one override as secret.
Open **Actions**, then select **Edit** in the variable group heading.
Confirm that each displayed value becomes an input in its row or card.
Confirm that the Variables page URL stays the same.
Change the values for both environments.
Select **Save values**.
Confirm that the editor closes, both values change, and the secret stays masked.
Open **Edit** again and change a value.
Select **Cancel** and confirm that the group still shows the saved values.
Leave a secret field blank to keep its saved value.
Select **Manage individually** for name, scope, secret settings, and deletion.
Repeat on desktop and phone.

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestVariableGroupEdit(APIWeb|Browser)E2E$' ./internal/handler/api
```

## Cancel variable edits

Open a project's Variables page at phone and desktop widths.
Edit an existing variable.
Change Name, Value, Environment, and Secret.
Select Cancel.
Select Edit again.
Confirm that all fields show their saved settings.
Repeat with a secret variable.
Confirm that Value stays empty and uses a password field.
Repeat Cancel and Edit twice.
Read the variable through the public API.
Confirm that Cancel stores no changes.
Change Name and select Save.
Confirm that the public API returns the new name and the original scope and Secret setting.
Keep the variables for repeat checks.
These checks require no schedules.

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestVariableCancelBrowserE2E$' ./internal/handler/api
```

## Duplicate release recovery (A12)

Create a disposable project and a release named `edge-v1`.
Open the releases page at phone and desktop widths.
Select **New Release**.
Submit `edge-v1` again.
Confirm that the error retains `edge-v1` and instructs you to enter a different version.
Confirm that the page shows error feedback and creates no duplicate release.
Change the version and submit again.
Confirm that the new release appears beside the original release.
Post the original version through `POST /api/v1/projects/{id}/releases`.
Expect `409` with the same recovery instruction.
Change the API version before retrying.
Expect `201` and a new release ID.
Confirm that the original release snapshot remains unchanged.
Keep all examples for repeat checks.
These checks require no schedules.

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestReleaseDuplicateRecovery(APIWeb|Browser)E2E$' ./internal/handler/api
```

## Connected project variable previews (A11 follow-up)

Open a project with local variables and inherited lifecycle variables.
Confirm that both sections share one card.
Confirm that a divider separates the inherited section.
Repeat at 375, 390, 768, and 1280 pixels.
Repeat with a Viewer account.
Confirm that secret values stay masked.

Select Manage to open the project Variables page.
With more than six local variables, confirm that the preview shows a count and only one Manage link.
Confirm that inherited variables retain their separate card and permitted actions.
Repeat with a project that has only inherited variables.
Repeat with a project that has only local variables.
Repeat with an empty project.
Confirm that no empty inherited section or divider appears without inherited variables.

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestLifecycleVariables(APIWeb|Browser)E2E$' ./internal/handler/api
bash scripts/go_test.sh -race -count=1 -run '^TestVariablesPreview_' ./internal/handler
```

## Release variable guidance (A11)

Create a disposable project with a lifecycle and a stage environment.
Create a project variable named `VALUE` with value `old`.
Create a lifecycle variable named `SHARED` with value `initial`.
Create a step that prints both variables.
Create a release.
Change the project value to `new` and the lifecycle value to `current`.
Open the release at phone and desktop widths.
Confirm that separate Project variables and Lifecycle variables instructions explain their refresh behavior.
Confirm that the table retains the saved project value `old`.
When secret variables exist, confirm that their values remain masked.
Deploy the existing release without Refresh.
Expect `project=old shared=current` in its logs.
Select Refresh on the release.
Accept the confirmation.
Confirm that the table shows `new`.
Deploy the refreshed release.
Expect `project=new shared=current`.
Read the release through `GET /api/v1/projects/{id}/releases/{relId}` before and after Refresh.
Confirm that its project variable values agree with the visible table.
Keep all examples for repeat checks.
These checks require no schedules.

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestReleaseVariableGuidance(APIWeb|Browser)E2E$' ./internal/handler/api
```

## Deployment re-run inputs (A10)

Create a disposable project with a non-secret variable named `RERUN_VALUE` set to `base-one`.
Create a step that prints the variable with an identifying script marker.
Create a release, then deploy it in a disposable environment.
Keep the original deployment link and logs.
Change the project variable to `base-two`.
Change the step marker, then refresh the release.
Change the project variable to `base-three` without another refresh.
Open the original deployment, then select Re-run.
Confirm that the message identifies current release and lifecycle variables, original steps, and unchanged original logs.
Select Cancel, then confirm that no deployment was created.
Select Re-run again, then accept the confirmation.
Confirm that the new deployment prints `base-two` with the original script marker.
Read the original logs, then confirm that they remain unchanged.
Repeat at phone and desktop widths.
Repeat through `POST /api/v1/deployments/{id}/redeploy`.
For retry, make the original script fail only when `RERUN_VALUE` equals `base-one`.
Repeat through `POST /api/v1/deployments/{id}/retry` after the failure and release refresh.
Confirm that the retry succeeds and shows `Retry of #` with the original deployment ID.
Change a lifecycle variable before retrying and confirm that the retry uses its current value.
Keep all deployment examples for repeat checks.
These checks require no schedules.

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestRerunInputs(APIWeb|Browser)E2E$' ./internal/handler/api
```

## Reachable Step form actions (A09)

Open a disposable project's Steps page at 375 × 844.
Select Edit for a retained step.
Scroll through the form.
Confirm that Save and Cancel remain visible above the scrolling fields.
Focus Container image, then scroll it toward the top of the fields.
Confirm that the action header does not cover the field or its focus indicator.
Repeat with a shortened viewport at 375 × 420.
Repeat at desktop width and through Add Step.
Change Timeout and Max retries, then select Cancel.
Confirm that the API still returns the original values.
Submit an empty Name with changed Timeout and Max retries.
Confirm that validation keeps both lower fields.
Correct Name, then select Save.
Confirm that `GET /api/v1/projects/{id}/steps/{stepId}` returns the saved values.
Keep the project and step for repeat checks.
These checks create no executions or schedules.

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestStepFormActionsBrowserE2E$' ./internal/handler/api
```

## Deployment history and review

Search Deployments for `#ID` using a deployment number from a result card.
Confirm that the result shows the exact run.
Enter an impossible calendar date, such as `2026-02-30`.
Confirm that the date field reports the error and keeps the last valid results.
Open a run with verification output from a filtered result.
Select View verification output and confirm that Deployment messages opens.
Select Back once and confirm that the original filter remains applied.

### Project execution history

Open **Deployments** in a project with a deployment and a runbook execution.
Confirm that the newest entry appears first.
Check the type badge, version, environment, status, and date on each card.
Select **Runbooks** in **Type**.
Search for a runbook name.
Open the result.
Confirm that the execution details and logs match the selected runbook.

Select **Deployments** in **Type** after you return to the list.
Clear the search field.
Confirm that only deployments appear.
Select **Clear**.
Confirm that **All** shows both types.
If more results exist, select **Load more**.
Check for duplicate entries with the same type and ID.
Repeat the checks at phone width.

## Swagger request target

Open API documentation from the account menu.
Confirm that the shared navigation, account menu, and theme control remain available.
Use the shared menu to open Projects and return to API documentation.
Repeat the check with a phone viewport.
Search for `GET /healthz` and expand the result.
Select Try it out, then select Execute.
Confirm that the URL, command, headers, and response remain readable in both themes.
At phone width, confirm that Copy and Download do not cover the response.
Sign out and open API documentation again.
Confirm that the documentation remains public and the navigation offers Sign in.

### Scoped-token verification (V01)

Retained example: [project B](http://127.0.0.1:53987/projects/21), [deployment45](http://127.0.0.1:53987/deployments/45).
Projects20 and22 retain the removed and unselected examples. Environment37 and release29 remain available.
The disposable token is revoked. No schedules were created.

1. Create a disposable Viewer token with selected projects A and B.
2. Open `/api/swagger/` and verify the displayed API target.
3. Enter the raw token through **Authorize**. Keep its value out of saved output.
4. Execute `GET /projects`. Expect only A and B, with total2.
5. Execute `GET /projects/{id}` for unselected project C. Expect403.
6. Execute `POST /projects/{id}/deployments` for B with a valid release and environment. Expect403 and no new deployment.
7. Change the same token to Deployer access for B only through its owner settings or API.
8. Keep the original Swagger authorization. Execute `GET /projects`. Expect only B, with total1.
9. Execute `GET /projects/{id}` for removed project A. Expect403.
10. Execute the same valid deployment request for B. Expect201 and one new deployment.
11. Execute `GET /deployments/{id}` after completion. Expect200 and status `succeeded`.
12. Revoke the token through its owner settings or API.
13. Repeat the project list and deployment requests with the cached Swagger authorization. Expect401 and no additional deployment.
14. Clear Swagger authorization. Redact generated curl credentials before saving screenshots.

The native check used the backend on port53987. A02 separately verifies HTTPS and a non-default proxy port.
Some denied operations show `Undocumented` beside the actual403 response. Read the numeric status and returned JSON.
The auxiliary global deployment-list operation currently requests an unused required `id` in Swagger.
That auxiliary check did not send an HTTP request. It is outside the V01 project-list and deployment-creation checks.

Run the focused regression:

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -timeout=4m -v -run '^TestSwaggerTokensBrowserE2E$' ./internal/handler/api
```

### Request-target verification (A02)

Open `/api/swagger/` through the instance's HTTPS proxy on a non-default port.
Before authorization, confirm that **API target** shows the current HTTPS origin and `/api/v1`.
Expand `GET /healthz` in Swagger.
Select **Try it out** and **Execute**.
Expect status `200` and `{"ok":true}` from the current instance.
Confirm that **Request URL** uses the proxy's HTTPS host and port.

Repeat through the direct HTTP listener.
Confirm that the request uses its HTTP host and port.
Before authorization, execute `GET /projects` and expect `401`.
Authorize a valid token and repeat the request.
Expect the token's permitted projects.
Clear authorization after the check.

Run the focused API and browser regressions:

```bash
bash scripts/go_test.sh -count=1 -run '^TestSwaggerInstanceAPIE2E$' ./internal/handler/api
bash scripts/go_test.sh -tags=e2e,packagebrowser -count=1 -run '^TestSwaggerInstanceBrowserE2E$' ./internal/handler/api
```

## Project saves after permission changes

Use a project Maintainer and an administrator in separate browser sessions.
As the Maintainer, open **More** in the project sub-navigation bar.
Select **Edit Project**.
Enter an unsaved description.

In the administrator session, change the Maintainer's project membership to Viewer.
Submit the open project form.
Expect an error toast and an inline message.
Confirm that no success toast appears.
Confirm that the form, description, and page URL remain unchanged.

Read `GET /api/v1/projects/{id}` as the administrator.
Confirm that the saved description remains unchanged.

Restore the project membership to Maintainer.
Save the retained form.
Confirm that the description now appears on the project page and through the API.

Repeat the check with a project Deployer downgrade.
Restore the project role after each check.

Repeat with global Viewer and Deployer downgrades.
Submit the stale form and expect the login page.
Confirm that the saved description remains unchanged.
Restore the global role to Maintainer.
Sign in again and reopen the project editor.
Enter the description again and save it.
Confirm that the saved description appears through the API.
These checks create no schedules.

Run the focused API and browser regressions:

```bash
bash scripts/go_test.sh -count=1 -run '^TestProjectStaleSaveAPIWebE2E$' ./internal/handler/api
bash scripts/go_test.sh -tags=e2e,packagebrowser -count=1 -run '^TestProjectStaleSaveBrowserE2E$' ./internal/handler/api
```

## Project-scoped API tokens

Run `make e2e-test` against the running server.
Keep the printed selected-project, denied-project, and token management links.
The suite retains `e2e-token-a-*`, `e2e-token-b-*`, and `e2e-token-foreign-*` projects.
It also retains token metadata for all four roles and a revoked token.
These scenarios create no schedules.

Open `/settings/tokens` as an administrator.
Confirm that a new token defaults to **All accessible projects**.
Confirm that the permission selector defaults to `viewer` for either scope.
Create an all-project token for each role and check the same permission limits.
Confirm that permission-limited tokens cannot create or edit tokens through the API.
Select **Selected projects**.
Select **Choose projects**.
Search for each printed selected project and select its checkbox.
Confirm that filtering preserves checked projects outside the current results.
Select **Done** and confirm that both names appear below the picker button.
Create a token for each supported role.
Copy each bearer value from its one-time banner.
Return to the list and confirm that the bearer value disappears.

Submit a selected-project token without any projects.
Expect a validation message and no new token.
Use **Edit scope** to change a token's role and project selection.
Confirm that the list shows the saved role and projects.
Confirm that editing scope does not display the bearer value again.

Check the page at widths of 375, 430, 540, 768, 980, and 1280 pixels.
Confirm that each form control fills its row without overlap.
Confirm that Projects appears directly below Scope and above Token role in the new and edit forms.
Below 1280 pixels, confirm that token cards show names, access details, and actions.
Open **Edit scope** on a phone and save a changed selection.
Confirm that **Choose projects** opens a full-screen picker on the phone.
Confirm that long project names wrap and each project row is easy to tap.
Confirm that the selection count, **Clear selection**, and **Done** remain visible while scrolling.
Search for an unmatched name and confirm that the picker shows an empty result message.
Press Enter in the search field and confirm that the token form does not submit.
Close the picker and confirm that focus returns to **Choose projects**.
Select **All accessible projects** in the new token form.
Confirm that the project control disappears and the permission selector stays visible.
Select **Selected projects** and confirm that the project control returns.
Enter a token name and leave the project selection empty.
Select **Create token**.
Confirm that `Select at least one project` appears beside **Choose projects**.
Confirm that the name, scope, and role remain selected.
Select an accessible project and submit again.
Confirm that the bearer value appears once.
Reload the page and confirm that the bearer value disappears.
Edit the token scope and clear its project selection.
Select **Save scope**.
Confirm that the same error appears beside that token's **Choose projects** control.
Confirm that the edit stays open and retains the submitted role.
Confirm that `GET /api/v1/tokens` shows unchanged saved grants after the rejected edit.
Repeat empty selections with `POST /api/v1/tokens` and `PATCH /api/v1/tokens/{token_id}`.
Expect `422` with `select at least one project` for an otherwise valid scoped request.

Call `GET /api/v1/projects` with each token.
Expect only selected projects and matching pagination totals.
Request the denied project and its deployments, variables, releases, runbooks, packages, artifacts, and logs.
Expect denial without unrelated metadata.
Attempt project creation, editing, and deletion with Viewer and Deployer tokens.
Expect `403`.

Deploy with the deployer token in a selected project.
Expect the owner's existing membership and approval rules to apply.
Request `/api/v1/admin/stats` or create another token with any scoped token.
Expect `403`, including for administrator-owned tokens.
Remove the owner's project membership and repeat the request.
Expect denial unless the owner remains a global administrator.

Open a log stream with a scoped token.
Change its selection to remove that project through the owner's browser session or a global token.
Expect the stream to close within the existing authorization recheck interval.
Revoke the token and repeat an API request.
Expect `401`.

Run the isolated API and browser regressions with these commands:

```bash
bash scripts/go_test.sh -tags=e2e -race -count=1 -timeout=5m -run '^TestProjectTokens.*APIE2E$' ./internal/handler/api
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -timeout=5m -run '^TestProjectTokensBrowserE2E$' ./internal/handler/api
```

## Project member roles

Open the printed **Member role editor** link as the global administrator or printed project administrator.
Select **Edit role** for an existing member.
Confirm that the selector shows the current project role.
Select another role, then select **Cancel**.
Open the editor again and confirm that the saved role remains selected.

Select `admin`, then select **Save**.
Confirm that the role changes and a success message appears.
Repeat with `viewer`, `deployer`, and `maintainer`.
Open the project overview, then open **More** in the project sub-navigation bar.
Select **Edit Project** and confirm that the editor opens as a page.
Repeat at a phone viewport width.
Confirm that unsaved project settings remain unchanged.

Read `GET /api/v1/projects/{id}/members` after each change.
Use `PUT /api/v1/projects/{id}/members/{userId}` with a JSON `role` to repeat API changes.
Confirm that the membership creation time, global application role, and second project membership remain unchanged.

Use a project deployer, viewer, and user outside the project to repeat denied attempts.
Confirm that role controls remain hidden and forged API or web requests cannot change the role.
Use the printed viewer account from the retained checks.
Keep all test accounts and project memberships for repeat checks.

Run `bash scripts/go_test.sh -run '^TestProjectMemberRolesAPIWebE2E$' ./internal/handler/api` for API and web contracts.
Run `bash scripts/go_test.sh -tags=e2e,packagebrowser -run '^TestProjectMemberRolesBrowserE2E$' ./internal/handler/api` for rendered browser coverage.

## Agent custom labels

Use a retained stack outside automatic thread teardown.
Keep its agent, administrator account, and audit records for repeat checks.
Keep schedules disabled.

Open `/admin/agents` as an administrator.
Open a disposable agent.
Add `  Manual label  ` with **Add label**.
Confirm that `Manual label` appears.
Add the same label again.
Confirm that the audit log contains one `add_agent_label` event.
Select **Remove** beside the label.
Confirm that the label disappears and one `delete_agent_label` event appears.

Repeat additions and deletions through `/api/v1/admin/agents/{id}/labels` with a bearer token.
Use `POST` to add labels.
Use `DELETE` to remove labels.
Confirm that successful API mutations return `204`.
Confirm that 64 ASCII bytes and 32 copies of `é` succeed.
Confirm that blank labels, 65 ASCII bytes, and 33 copies of `é` return API `400` or web `422`.
Confirm that missing-agent additions and absent-label deletions return `404` through both transports.
Read the agent detail and `/api/v1/admin/audit` after each action.
Confirm that rejected requests and duplicate additions create no audit event.

Run `TestAgentFleetBrowserE2E` with `-tags=e2e,agentbrowser` for rendered label forms and public API checks.
Run `TestAdminAgentManagementFlow` and `TestAgents_AdminManagementFlow` for transport boundary checks.

## Software build identity

Run `durpdeploy version`, `durpdeploy --version`, and `durpdeploy -v` without runtime configuration.
Confirm that each command exits successfully with the same version, build number, and source commit.
Call `GET /api/v1/version` with a bearer token.
Confirm that the response matches the executable identity.
Open **Version** in the account menu as an administrator and a viewer.
Confirm that both users can read the same build information at `/settings/version`.
Repeat at a mobile viewport width.

Open the Agents list and an agent detail page.
Confirm that the reported software version matches the fleet API.
For an agent without a reported version, confirm that the page shows **Not reported**.
Keep protocol identifiers separate from software versions.
Retain the agents and accounts for repeat checks.

Run `bash scripts/build_version_test.sh` to verify tagged and development executable output.
Run `bash scripts/go_test.sh -run '^TestBuildInfoAPIWebE2E$' ./internal/handler/api` for API and web permissions.
Run `bash scripts/go_test.sh -tags=e2e,agentbrowser -run '^TestBuildInfoBrowserE2E$' ./internal/handler/api` for rendered browser coverage.

## Manual deployment step panels

Open running, waiting, failed, and completed deployments.
Confirm that each step panel starts collapsed.
Confirm that step names, status badges, and the current-step summary remain visible.
Select a step heading to expand its panel.
Select the heading again to collapse its panel.
Repeat with a keyboard and a phone.

Keep one panel open and another panel closed while live logs arrive.
Confirm that each panel keeps your selection through step changes, failure, and completion.
Open the closed panel and confirm that it shows retained live output.
Reload the page and confirm that each step panel starts collapsed again.
Manual selections apply while the current page remains open.

Retain the deployments and releases for repeat checks.
Run `TestDeploymentStepPanelsBrowserE2E` for automated browser coverage.
Run `TestDeploymentStepLogsAPIWebE2E` and `TestDeploymentStepLogOutcomesAPIWebE2E` for the existing API contracts.

## Follow live logs

Start a deployment with two steps that print log lines for at least 30 seconds.
Open the deployment page.
Expand the step panels that you want to watch.
Scroll to the latest visible log line.
Expect **Follow logs** to show **On**.
Confirm that new output stays visible through step changes and completion.
Confirm that each step panel keeps your open or closed selection.

Close the next step panel while its logs arrive.
Select **Follow logs**.
Confirm that the page follows output in the panel you left open.
Confirm that the closed panel stays closed.

Scroll up to read earlier output.
Expect **Follow logs** to show **Paused**.
Confirm that retained lines keep their screen position when older lines leave the preview window.
If the preview removes the line you read, use **Older logs** to read it again.
Select **Follow logs** with the mouse or keyboard.
Confirm that the page returns to the latest visible output.
Scroll up again, then return to the live end to resume following.

Print a single wrapped log line that is taller than the viewport.
Scroll to the middle of that line.
Select **Follow logs**.
Confirm that the end of the line becomes visible.

Switch to another browser tab while logs arrive.
Return to the log page.
Confirm that background updates did not force the page to the latest output.
Select **Older logs**.
Confirm that historical pages have no **Follow logs** control and receive no live updates.

Repeat these checks for a runbook execution and a phone viewport.
Run `TestLogFollowingBrowserE2E` for API deployment, log API, and browser coverage.
The browser test checks the visibility handler with real SSE output and an injected visibility event.
Use two browser tabs for the manual background check.
The running-server suite retains both log examples and prints their links.
Retain the project, release, environment, runbook, and execution history for repeat checks.
Keep schedules disabled.

### Diagnose missing live log lines

For the original failure, use the reproduction command in [issue #146](https://gitlab.durp.info/durfy/apps/durpdeploy/-/work_items/146).
Use the original application revision, images, and Chromium version when available.
Use the commands below on a current checkout with the independent API diagnostics.
Start Docker and verify access to the fixture image registry.

```bash
make templ-generate swagger-ui-copy
evidence_dir=$(mktemp -d "${TMPDIR:-/tmp}/durpdeploy-log-following.XXXXXX")
env -u DURPDEPLOY_LIVE_BASE -u DURPDEPLOY_LIVE_ENV_ID \
  DURPDEPLOY_CONTAINER_RUNTIME=docker \
  DURPDEPLOY_PACKAGE_UI_EVIDENCE="$evidence_dir" \
  bash scripts/ci_browser_shard.sh -- \
  bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 \
  -timeout=4m -v -run '^TestLogFollowingBrowserE2E$' ./internal/handler/api
```

Record the deployment ID for both the deployment and the runbook execution.
Check the logged API execution status, log cursor, and expected marker rows after a failure.
Check the DOM marker, pending render, and layout-visible row at the same failure.
If the marker is unseen in a complete, untruncated API history scan, inspect execution and log persistence first.
If the API history contains the marker, compare its row ID with the browser cursor.
Keep the first failed run and its sanitized evidence.

Check the logged failure classification, CDP diagnostics, and failure screenshot path after a failure.
The classification separates `missing_in_api`, `persisted_not_streamed`, `streamed_not_rendered`, and `rendered_not_followed`.
The CDP summary records received SSE event IDs, console error counts, and sanitized exception locations without response bodies.
A failed assertion saves `step-logs-deployment-failure.png` or `step-logs-runbook-failure.png` inside `DURPDEPLOY_PACKAGE_UI_EVIDENCE`.
Run `TestLogFollowingDiagnosticsNegativeControls` to verify the diagnostic classifications against controlled failures.

[MR !291](https://gitlab.durp.info/durfy/apps/durpdeploy/-/merge_requests/291)
added independent API diagnostics.
[MR !304](https://gitlab.durp.info/durfy/apps/durpdeploy/-/merge_requests/304)
fixed follow state during a pending log batch and synchronized the wrapped-row check.

## Step execution locations

Create a release with a server container step, an agent host step, and an agent container step.
Assign the agents to the deployment environment.
Use distinct step names and a short delay to inspect live output.
Deploy the release through the public API or web form.

Check the execution location entry before each step's script output.
Confirm that the physical hostname matches the machine that runs the step.
Confirm that server steps identify their container name and image.
Confirm that agent steps identify the selected agent and distinguish `container` from `host/shell`.

Configure one retry.
Repeat the deployment.
Confirm that each attempt has its own location entry and container name.
Assign two matching agents to one remote step.
Confirm that the fan-out logs identify both agents and execution locations.

Reload the deployment page after completion.
Read `GET /api/v1/deployments/{id}/logs`.
Download `/deployments/{id}/logs.txt`.
Confirm that both surfaces retain the same execution locations.
Repeat the check with a viewer account.

Compare `/deployments/{id}/logs.txt` with `GET /api/v1/deployments/{id}/logs.txt` byte for byte.
Repeat with the web and API `logs.txt` links for one runbook execution.
Confirm that both downloads use `deployment-{deploymentId}.log` and the same attachment headers.
Check empty history, unnamed steps, cancelled deployments, and history with more than 256 rows.
Confirm that timestamps use the server time zone and the complete file ends with a blank line.
Use `TestTextLogExportAPIWebE2E` and `TestTextLogExportBrowserE2E` for the automated checks.

See [large log export costs](#large-log-export-costs) before changing export pagination.

For a containerized host agent without runtime information, set `DURPDEPLOY_AGENT_HOSTNAME` before starting the agent.
Confirm that the configured physical hostname appears in its logs.
Without this setting, an unavailable physical hostname appears as `unknown`.

Retain the project, release, environment, deployments, and agent assignments for repeat checks.
Keep schedules disabled.
Automated API and web coverage uses `TestExecutionLocationAPIWebE2E`.
Rendered browser coverage uses `TestDeploymentStepLogsBrowserE2E`.

```bash
AGENT_TEST_SOCKET=unix:///run/user/1000/podman/podman.sock DURPDEPLOY_AGENT_E2E_BINARY=/absolute/path/to/durpdeploy-agent bash scripts/go_test.sh -tags 'e2e agentstaging' -race -count=1 -timeout=5m -run '^TestExecutionLocationAPIWebE2E$' ./internal/agentserver
```

## Deployment staging transfer

For a deployment with `cleanup_unconfirmed`, open its deployment page.
Expand **Deployment messages**.
Check the cleanup operation and runtime error.
Download the logs through `/deployments/{id}/logs.txt` and `/api/v1/deployments/{id}/logs.txt`.
Confirm that secret variable values are redacted on all three surfaces.
If the server cannot load its redaction policy, expect a generic diagnostic without runtime output.
Restore the runtime before retrying cleanup.

Run the isolated cleanup diagnostic checks:

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -timeout=5m -run '^TestDeploymentStaging(CleanupDiagnosticAPIWeb|FailureBrowser)E2E$' ./internal/handler/api
```

Run the staging encryption cancellation checks:

```bash
AGENT_TEST_SOCKET=unix:///run/user/1000/podman/podman.sock DURPDEPLOY_AGENT_E2E_BINARY=/absolute/path/to/durpdeploy-agent bash scripts/go_test.sh -tags 'e2e agentstaging' -race -count=1 -timeout=3m -v -run '^TestDeploymentStagingEncryptionCancellationAPIE2E$' ./internal/agentserver
```

The Linux fixture pauses a real agent upload after its first encrypted chunk.
Cancel the deployment through the public API.
Confirm that the request stops, staging metadata is empty, and agent and server cleanup completes.
Deploy the same release again without cancellation.
Confirm that its complete 32 MiB snapshot reaches the downstream step.

Run the staging merge budget checks:

```bash
AGENT_TEST_SOCKET=unix:///run/user/1000/podman/podman.sock DURPDEPLOY_AGENT_E2E_BINARY=/absolute/path/to/durpdeploy-agent bash scripts/go_test.sh -tags 'e2e agentstaging' -race -count=1 -timeout=6m -v -run '^TestDeploymentStagingMergeBudgetAPIE2E$' ./internal/agentserver
```

The fixture uses two real agents and additional successful output records to exceed each fixed per-step budget.
The entry-work fixture copies a real published 20,000-entry archive.
The archive-byte fixture uses metadata without chunks to verify rejection before decryption.
Confirm that the public deployment API reports failure and logs contain `staging merge budget exceeded`.
Confirm that the downstream marker is absent and the staging API returns an empty list after cleanup.
Repeat normal identical, disjoint, conflicting, and canceled fanout deployments through the existing transfer checks.

Run the staging admission API checks with the current server and agent builds:

```bash
AGENT_TEST_SOCKET=unix:///run/user/1000/podman/podman.sock DURPDEPLOY_AGENT_E2E_BINARY=/absolute/path/to/durpdeploy-agent bash scripts/go_test.sh -tags 'e2e agentstaging' -count=1 -timeout=3m -v -run '^TestDeploymentStagingAdmissionAPIE2E$' ./internal/agentserver
```

Staging uploads, staging downloads, and agent package downloads share one admission budget per server process.
By default, the server permits four concurrent transfers and one active transfer per authenticated agent.
The checks occupy capacity before a real agent transfer.
Verify that the agent receives `429` with `Retry-After: 1`.
Verify that the deployment succeeds after capacity returns.
Confirm that staging cleanup completes and transfer metadata remains available through the public API.
The archive limits remain unchanged.
Keep retained schedules disabled.

Run the configured transfer checks through the pinned mTLS API:

```bash
bash scripts/go_test.sh -race -count=1 -timeout=3m -v -run '^TestConfigured(Staging(Admission|Idle)|TransferDeadlines)APIE2E$' ./internal/agentserver
```

The checks lower concurrency to two globally and one per agent, then raise it to six globally and three per agent.
Confirm `429` with `Retry-After: 1` at each configured bound.
Confirm that disconnects release permits and valid upload and download requests succeed afterward.
The idle check sets a one-second server deadline and stalls an upload.
Confirm `400` after the inactivity deadline and a successful upload afterward.
The deadline checks inspect forwarded one-second and ten-minute socket deadlines during staging and package API transfers.
Use `DURPDEPLOY_LIMITS_TRANSFER_GLOBAL`, `DURPDEPLOY_LIMITS_TRANSFER_PER_AGENT`, and `DURPDEPLOY_LIMITS_TRANSFER_IDLE_TIMEOUT_SECONDS` to repeat with a disposable server.
Inspect the resolved values through `GET /api/v1/admin/resource-config` with a global administrator token.
Restart the server after changing its environment or YAML file.

Run the transfer timeout API checks with the current server and agent builds:

```bash
AGENT_TEST_SOCKET=unix:///run/user/1000/podman/podman.sock DURPDEPLOY_AGENT_E2E_BINARY=/absolute/path/to/durpdeploy-agent bash scripts/go_test.sh -tags 'e2e agentstaging' -count=1 -timeout=5m -v -run '^TestDeploymentStagingTransferPausesStepTimeoutAPIE2E$' ./internal/agentserver
```

The download and upload checks delay transfers beyond the three-second step timeout.
Both deployments must succeed. The slow script must fail. All three checks must confirm staging cleanup.

Build both the server and a staging-capable agent.
Assign two agents to the test environment.
Give each agent a distinct selector label.
Create a deployment with a server container step that writes a file under `DURPDEPLOY_STAGE_DIR`.
Add an agent host step that reads this file and writes another file.
Add a container step on the second agent that reads both files.
Add a server container step that reads the final staging files.
Deploy the release and confirm that every step succeeds.

Create a parallel agent step that changes the same file differently on each agent.
Deploy this release and confirm that the deployment fails with `conflicting staging changes` in its logs.
Repeat with identical changes and confirm that the deployment succeeds.
Repeat with different file names and confirm that the next step receives both files.

After success, failure, or cancellation, request `GET /api/v1/deployments/{id}/staging`.
Confirm that the endpoint returns `[]`.
Request `GET /api/v1/admin/audit?action=publish_staging` with an administrator token.
Read `details.String` as JSON.
Check its `agent_id` for each agent that published staging.
Confirm that agent staging directories and deployment staging volumes are empty.
Start another deployment and confirm that its staging directory contains no previous files.

Use the isolated API suite in `docs/deploy.md` to repeat these checks automatically.

Add a host step that starts a detached writer with `setsid` and then exits.
Log the detached child's process ID before the step exits.
Deploy the release and confirm that the detached process stops before the next step starts.
Repeat with a double-forked child and with deployment cancellation.
Confirm that all logged child process IDs are absent after completion.

Add a host step that moves its workspace outside the staging root.
Confirm that publication fails and the moved directory contains no files.
Repeat with a step that moves the entire staging root.
If supervisor confirmation fails, restart the agent through its service manager.
Confirm that restart cleanup purges moved staging directories before it sends the saved failed result.

## Releases with a deferred package pull

Repeat the staging transfer checks with an HTTPS ZIP repository attached to the project.
Read the package through `ARTIFACT_PATH` in each server and agent job.
Copy its files into `DURPDEPLOY_STAGE_DIR` before modifying them.
Confirm that agent host jobs and agent container jobs receive the same pinned package.
Confirm that containers reject writes to `/artifacts`.
Confirm that later jobs receive staging outputs from each execution location.

Check cleanup after success, failure, cancellation, and conflicting parallel changes.
Replace the upstream ZIP after pinning and confirm that the deployment fails.

Run the package transfer API checks against the current agent binary:

```bash
AGENT_TEST_SOCKET=unix:///run/user/1000/podman/podman.sock DURPDEPLOY_AGENT_E2E_BINARY=/absolute/path/to/durpdeploy-agent bash scripts/go_test.sh -tags 'e2e agentstaging' -count=1 -timeout=5m -v -run '^TestDeploymentStagingPackageAPIE2E$' ./internal/agentserver
```

Run the package admission API checks:

```bash
AGENT_TEST_SOCKET=unix:///run/user/1000/podman/podman.sock DURPDEPLOY_AGENT_E2E_BINARY=/absolute/path/to/durpdeploy-agent bash scripts/go_test.sh -tags 'e2e agentstaging' -race -count=1 -timeout=5m -v -run '^TestDeploymentPackageAdmissionAPIE2E$' ./internal/agentserver
```

The checks occupy the global budget and the authenticated agent budget before a real package request.
Expect `429` with `Retry-After: 1` before another upstream fetch or temporary ZIP creation.
After capacity becomes available, confirm automatic retry, successful execution, and complete cleanup.

For a bounded manual check, hold one package response at its first write in an owned HTTPS fixture.
Send another package request with the same live claim.
Expect `429` before package work starts.
Release the held response and repeat the request.
Expect verified ZIP bytes and removal of temporary files after response completion.
Keep the synthetic project, environment assignment, release, and deployment history for manual review.

The retained #172 fixture uses this separate stack:

- Project: `https://durpdeploy-dev-8f06f137d6e5f3cb2a33c1d8.localhost:43249/projects/1`.
- Successful package deployment: `https://durpdeploy-dev-8f06f137d6e5f3cb2a33c1d8.localhost:43249/deployments/3`.
- Stack state: `/home/user/.local/state/durpdeploy/security-172-retained`.
- CA certificate: `/home/user/.local/state/durpdeploy/security-172-retained/tls/ca.pem`.
- HTTPS source container: `security172-package-source`.

Use release `v2` with environment `security-172` for repeat deployments.
Expect the log marker `security-172-package-ok`, a pinned SHA-256, and an empty staging list after cleanup.
The source serves synthetic ZIPs inside the retained stack network.
This fixture has no schedules.
Its state remains outside the thread cleanup registration.

The complete running-server suite also has a retained snapshot:

- Origin: `https://durpdeploy-dev-1a013c4444852274fbd5e91f.localhost:33153`.
- State: `/home/user/.local/state/durpdeploy/security-172-e2e-retained`.
- CA certificate: `/home/user/.local/state/durpdeploy/security-172-e2e-retained/tls/ca.pem`.

Use this origin with the paths printed by the suite.
The snapshot retains 46 projects and 48 original deployment and runbook execution records.
It also retains releases, templates, test accounts, and disabled schedules.
Deployment `/deployments/52` verifies a new execution from the retained release snapshot.

1. Attach a package repository to a disposable project. Use a missing version
   or an unreachable repository such as `https://asdf/{version}`.
2. Select **New Release** from the releases list.
3. Enter a version and click **Create Release**. Creation succeeds without a
   network request. Release detail shows **Package awaiting first pull**.
4. Deploy the release. A missing package, DNS/TLS/authentication failure or
   invalid ZIP fails the deployment before any steps execute. Inspect its logs.
5. Repeat via `POST /api/v1/projects/{id}/releases` with
   `{"version":"missing"}`: expect `201`, with the package still attached.
   `GET /api/v1/projects/{id}/releases/{releaseId}/artifact` returns
   `pending: true`, empty `sha256`, and `size: 0`.
6. Publish the package and deploy again. The first valid pull locks its
   checksum and size before steps start; the artifact API reports
   `pending: false`. Repeated pulls reject different bytes at that URL.
7. Replace the package bytes and click **Refresh** (or
   `POST /api/v1/projects/{id}/releases/{releaseId}/refresh`).
   Refresh validates and replaces the release checksum, updates steps/variables,
   and refuses active/unconfirmed deployments. New deployments use the refreshed
   pin; re-runs and rollback retain the original deployment pin.
8. Save a runbook from a pending release to check shared first-pull pinning.
   Refreshing or deleting the source release preserves the copied generation.

Retain the project, releases, runbooks and deployment history for repeat checks.
Keep schedules disabled. Automated API/web/container coverage is
`TestReleaseDeferredPackageAPIWebE2E`; rendered browser coverage is
`TestReleaseDeferredPackageBrowserE2E`. Run `scripts/e2e_artifacts.sh` for API checks.


## Bounded log history

Use the default log settings for the following historical boundary checks.
For configured budgets, use the additional checks below.

Startup indexes step metadata and backfills existing log history once.
Allow extra startup time for databases with large log histories.

Create a disposable project with a Bash container step.
Use this script to produce more than two pages of output:

```bash
for i in $(seq 1 4200); do
    printf 'history-%04d\n' "$i"
done
```

Deploy the release and open its deployment page.
Expand the step panel.
Confirm that the panel loads up to 2000 recent entries for that step.
Confirm that the panel retains at most 4 MiB of previews.
Select **Older logs** inside the step panel and confirm that earlier entries prepend in place without reloading.
Confirm that the page keeps completed step states visible.
Select **Export all logs** and confirm that both `history-0001` and `history-4200` appear.
Repeat these checks with a runbook containing the same step (runbook **Older logs** navigates to `?before=` with live updates paused; **Latest logs** resumes).
Repeat navigation with the keyboard and a narrow browser window.

Request `GET /api/v1/deployments/{id}/logs/page`.
Confirm that `items` contains at most 2000 entries with increasing IDs.
Confirm that the JSON response contains at most 4 MiB, including its envelope.
Check `byte_limit` and `line_byte_limit` for the documented limits.
Pass `next_before` as `?before=ID` to read an older page.
Confirm that pages do not overlap.
Repeat with `/api/v1/projects/{id}/runbook-executions/{executionId}/logs/page`.
Confirm that the existing `/logs` endpoint still returns complete history.
Use a nonmember account and confirm that page and export requests return `403`.

Repeat the deployment and runbook checks with oversized lines:

```bash
line=$(printf '%020000d' 0)
for i in $(seq 1 300); do
    printf 'long-%03d:%s:complete-tail-%03d\n' "$i" "$line" "$i"
done
```

Confirm that oversized lines show a truncation marker.
Confirm that the viewer can retain fewer than 2000 entries because of the byte budget.
Check that previews contain at most 16 KiB per text field, including their markers.
Confirm that shortened API entries contain `truncated: true`.
Page through the history and confirm that each persisted ID appears once.
Export all logs and confirm that every `complete-tail-*` marker remains present.
Use `format=structured&preview=true` to request bounded live previews through the public API.
Omit `preview` and confirm that the full stream preserves complete lines.

Retain the project, release, runbook, and execution history.
Keep schedules disabled.
Automated checks include `TestDeploymentLogHistoryPagesAPIWebE2E` and `TestRunbookLogHistoryPagesAPIWebE2E`.
Browser checks include `TestDeploymentLogHistoryBrowserE2E` and `TestRunbookLogHistoryBrowserE2E`.
`TestOpenLogStreamRevocationAPIWebE2E` checks open streams after session or token revocation.
`TestRunbookLogRevocationBrowserE2E` checks browser access after project membership removal.

### Configured log budgets

Start a separate retained instance with these environment variables:

```bash
export DURPDEPLOY_LIMITS_LOGS_PAGE_BYTES=8192
export DURPDEPLOY_LIMITS_LOGS_LINE_BYTES=256
export DURPDEPLOY_LIMITS_LOGS_PREVIEW_BATCH=2
export DURPDEPLOY_LIMITS_LOGS_PENDING_BYTES=1048576
export DURPDEPLOY_LIMITS_LOGS_EXPORT_BATCH=3
export DURPDEPLOY_LIMITS_LOGS_PAGE_ROWS=4
```

Alternatively, set these fields in `limits.logs` in the optional startup YAML file.
Set one different environment value and confirm that it overrides the YAML value.
Read `GET /api/v1/admin/resource-config` as an admin.
Confirm that its `logs` object contains the captured settings.

Repeat the deployment and runbook history scenarios above.
Confirm that pages contain at most four rows and 8192 JSON bytes.
Confirm that previews contain at most 256 UTF-8 bytes per text field.
Confirm that the web explanation and live retention use the captured budgets.
Navigate older pages and confirm that each persisted ID appears once.
Export all logs and confirm that all complete lines remain available.
Request structured preview and full streams and compare their text.
Confirm that preview streams shorten long lines while full streams retain them.

Restart with 2097152 page bytes, 32768 line bytes, 65 preview rows, 257 export rows, and 501 page rows.
Confirm that the history exceeds the previous row and line defaults when sufficient output exists.
Restart with `DURPDEPLOY_LIMITS_LOGS_PENDING_BYTES=4096`.
Deploy a disposable step that prints a start marker, then writes 8192 bytes without a newline.
Make the step wait after writing. Start a waiting child process before writing.
Confirm that the start marker appears before the limit diagnostic.
Confirm that the step fails with `pending log output exceeded safety limit` and cleans up owned resources.
Confirm that ambiguous output does not appear in logs.
Restart with `DURPDEPLOY_LIMITS_LOGS_PENDING_BYTES=1048577` and repeat the step.
Confirm that complete output succeeds and remains available in exports.
Keep all examples and history. Keep schedules disabled.

Automated checks include `TestConfiguredLogsAPIWebE2E`, `TestConfiguredPendingLogsAPIE2E`, and `TestConfiguredLogsBrowserE2E`.
`TestConfiguredLogsRemoteAPIE2E` checks remote execution with custom server log budgets.

### Runbook deletion

Use disposable runbooks for deletion checks.
Retain the corresponding project, completed executions, and logs.
Retain a second runbook with the same steps for repeat checks.
Keep schedules disabled after testing.

1. Create a runbook with two saved versions.
2. Execute the first version and wait for completion.
3. Create a schedule for the runbook.
4. Open the runbook detail page and select **Delete runbook**.
5. Check the runbook identity and deletion effects in the confirmation.
6. Cancel confirmation and check that the runbook remains available.
7. Repeat confirmation and accept deletion.
8. Check that the runbook leaves the active list.
9. Open the retained execution and check its original logs.
10. Check that Retry is absent.

Repeat deletion with `DELETE /api/v1/projects/{id}/runbooks/{runbookId}` and an empty body.
Expect `204` without a response body.
Expect `404` for repeated deletion and inaccessible runbooks.
Expect `409` while executions or cleanup remain unfinished.
Expect `403` for viewer API writes.
Check that viewer pages omit the Delete action.
Check that web writes without valid CSRF tokens fail.

Deletion retains saved versions, backing releases, artifact pins, completed executions, and logs.
Deletion disables schedules and prevents future execution, retry, version saving, and schedule creation.
Deleted names remain reserved within the project.
Existing project and environment deletion policies still apply to retained history.

Automated checks include `TestRunbookDeletionAPIWebE2E` and `TestRunbookDeletionBrowserE2E`.

## Server step resource policy

Server-side deployment steps have no DurpDeploy-imposed RAM ceiling or CPU
quota. PID limits, temporary-filesystem bounds, and other isolation remain.
Helper/infrastructure containers and remote agents retain their existing
resource policy; the agent follow-up is
[issue #14](https://github.com/DeveloperDurp/durpdeploy-agent/issues/14).

For a manual check on a running instance, create a disposable project through
`POST /api/v1/projects`, add a local Bash step using
`harbor.durp.info/dockerhub/library/bash:5.2` through `POST /api/v1/projects/$PID/steps`, and use
`printf payload > "$DURPDEPLOY_STAGE_DIR/data"; sleep 120` as its script.
Create its release and deployment through the corresponding project API
endpoints. During execution, inspect its `durpdeploy-$DID-*` step container:

```bash
podman inspect --format '{{json .HostConfig}}' STEP_CONTAINER
```

Use `docker inspect` on Docker hosts. Expect `Memory` and `NanoCpus` to be `0`,
`CpuQuota` to be `0` or `-1`, `PidsLimit` to be `128`, and `ReadonlyRootfs` to
be `true`. Check step containers rather than the staging keeper. External
host/cgroup limits can still constrain execution. Add a second step that reads
`"$DURPDEPLOY_STAGE_DIR/data"` to repeat the check with artifact handoff.
Let each deployment finish, or cancel through
`POST /api/v1/deployments/$DID/cancel` and wait for confirmed cleanup. Retain
the project, release, and history for repeat checks; no schedule is needed.

The isolated API regression check exercises live containers and both steps:

```bash
go tool templ generate
make swagger-ui-copy
DURPDEPLOY_CONTAINER_RUNTIME=podman \
DURPDEPLOY_CONTAINER_URL="unix://${XDG_RUNTIME_DIR}/podman/podman.sock" \
go test -tags=e2e -race -count=1 -run '^TestDeploymentStepResourcesE2E$' ./internal/handler/api
```

## Phase 1 regression checks

Create two projects with different members.
Sign in as each member and inspect `/` and `/dashboard/deployments`.
Verify every deployment section and count excludes the other project.
Sign in as an administrator and verify both projects remain visible.

Open deployment and runbook log streams with browser sessions and API tokens.
Remove the stream user's project membership through the API.
Verify responsive streams close within approximately two seconds.
Verify reconnect requests fail and new output does not appear.
With default settings, a stalled consumer can delay closure up to 62 seconds.
Custom stream-write timeouts change this bound to their event budget plus approximately two seconds for authorization checks.

Configure project and global notification credentials through their API endpoints.
Inspect GET and PUT responses and both settings pages.
Verify credential fields remain empty and configured indicators remain visible.
Save blank fields to preserve credentials.
Enter replacements to update credentials.
Use clear flags or **Clear credential** controls to remove credentials.
Verify delivery history does not expose provider credential URLs or tokens.

On each settings page, enter a Gotify URL without `http://` or `https://`.
Select **Save**.
Verify an error toast appears and all entered values remain.
Correct the URL.
Select **Save**.
Verify the **Notification settings saved** toast appears.

Enter an invalid Slack or Discord webhook URL.
Select its **Clear credential** control.
Select **Save**.
Verify the credential shows **not configured**.

Deploy a trusted disposable script that exceeds one MiB of output without a newline.
Verify the attempt fails, reports its pending-output limit, and removes its container.
Verify raw pending output does not appear in stored or streamed logs.

Keep retained schedule examples disabled after checks.
Enable a disposable schedule through its existing toggle control to repeat scheduling checks.

## List and authentication checks

Open a protected project URL in a separate signed-out browser session.
Confirm that the login URL contains the requested local destination.
Enter an incorrect password and submit the form.
Confirm that the email remains visible and the password field is empty.
Confirm that the error remains generic.
Enter the correct password and submit again.
Confirm that the requested project opens with its original query parameters.
Repeat at phone and desktop widths.
Repeat with an MFA-enrolled account and through configured SSO.
Confirm that completion returns to the requested page.
Use an account without project access and repeat the login.
Confirm that the project still denies access.
Open `/login?next=//example.invalid` and complete login.
Confirm that the dashboard opens on the same instance.
Keep the test project and accounts available for repeat checks.

Run the public login and browser regressions:

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -timeout=4m -run '^TestLoginDestination(APIWeb|HTMXAPIWeb|Browser)E2E$' ./internal/handler/api
```

Use disposable accounts to check password login origin protection.
Serve an ordinary login form from a separate site, such as `localhost` when the application uses `127.0.0.1`.
Set the form action to the application's HTTPS `/login` endpoint.
Use valid credentials for a password-only test account.
Submit the form in a signed-out browser context.
Expect a generic 403 and no browser session.
Sign in as a different account and repeat the cross-site submission.
Expect a generic 403 and the original account identity.
Inspect the request headers and confirm `Sec-Fetch-Site: cross-site`.
Confirm that rejection creates no session, MFA challenge, or successful-login audit record.
Submit the real login form and confirm successful password login.
Repeat with MFA and confirm successful completion.
Repeat through Caddy and direct TLS.
Keep the disposable accounts available for manual review.
Keep schedules disabled.

Run the origin and HTTPS regressions:

```sh
bash scripts/go_test.sh -race -count=1 -run '^TestLoginCrossOrigin' ./internal/handler
bash scripts/go_test.sh -tags=e2e -race -count=1 -run '^TestLoginCrossOriginAPIWebE2E$' ./internal/handler/api
DURPDEPLOY_CONTAINER_RUNTIME=podman bash scripts/ci_browser_shard.sh -- bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -timeout=15m -run '^TestLoginCrossOriginBrowserE2E$' ./internal/handler/api
```

Schedules show 50 entries per page.
Create 51 disabled schedules in a disposable project.
Open the second page with **Next**.
Select **New Schedule**.
Select **Cancel**.
Confirm that the second page remains selected.
Edit one schedule and select **Save**.
Confirm that the second page remains selected.
Repeat the quick edit at desktop and phone widths.
Compare cron, note, enabled state, release, and environment with `GET /api/v1/projects/{id}/schedules/{schedId}`.
Confirm that the quick edit preserves the note, release, and environment.
Toggle the schedule twice to leave it disabled.
Delete the last entry on the last page.
Confirm that the list shows the preceding page.
Compare the list with `GET /api/v1/projects/{id}/schedules?limit=50&offset=50`.

Create a disabled schedule with a note through **New Schedule**.
At desktop width, select **Edit**.
Change the cron.
Select **Save**.
At phone width, repeat the edit through the schedule card.
Confirm that both edits preserve the note and keep the schedule disabled.

Read `GET /api/v1/projects/{id}/schedules/{schedId}` after each edit.
Confirm that `cron`, `note`, and `enabled` match the saved values.
Submit an invalid cron through **New Schedule**.
Confirm that the form preserves the release, environment, cron, note, and enabled state.
Keep the schedule disabled after these checks.

Run the schedule page browser regression:

```bash
DURPDEPLOY_CONTAINER_RUNTIME=podman bash scripts/ci_browser_shard.sh -- \
  bash scripts/go_test.sh -tags=e2e,packagebrowser -count=1 -timeout=10m \
  -run '^TestSchedulePagesBrowserE2E$' ./internal/handler/api
```

Concurrent schedule edits preserve the saved target, cron, enabled state, and next execution time.
The scheduler discards stale skip, park, and disable writes.
Transient storage failures leave the occurrence due for a later tick.
Intentional lifecycle gate skips advance the cursor without changing `last_fired_at`.
Run the focused race checks with these commands:

```bash
bash scripts/go_test.sh -race -tags=e2e -run 'TestSchedule(TransitionsPreserveEditsAPIWeb|TransientReadsRetainDueOccurrence)E2E' ./internal/handler/api
bash scripts/go_test.sh -tags=e2e,packagebrowser -run '^TestScheduleTransitionsBrowserE2E$' ./internal/handler/api
```

These isolated checks pause a due occurrence before its conditional write.
They save public API or browser edits before resuming the scheduler.
They verify that stale writes leave the saved schedule unchanged.
Keep retained schedules disabled after manual checks.
Enable a disposable schedule with **Enable** to repeat normal minute-tick checks.

Home deployment panels refresh every five seconds.
Home charts refresh every 30 seconds.
Open browser network tools and filter requests by `/dashboard/activity`.
Confirm that deployment panel refreshes do not send extra chart requests.
Open **Projects** and confirm that chart requests stop.
Return to Home and confirm that chart requests resume.

Passkey names use a limit of 255 UTF-16 code units after whitespace trimming.
Most characters use one unit.
Some symbols, including many emoji, use two units.
Open **Security** and enter a passkey name.
Confirm that the field limits input to 255 units.
Submit an oversized name through the session-authenticated registration or rename endpoint.
Confirm that the response is `422` and the credential remains unchanged.

Open navigation at phone, tablet, and desktop widths.
Check **Security**, role-dependent **Tokens**, theme switching, and **Logout**.
Open a lifecycle with multiple stages.
Move a stage and confirm that keyboard focus remains usable.
Confirm that boundary stages show only their available move controls.
Use a viewer account and confirm that write controls remain hidden.

## Git step import

Use a disposable smart HTTPS Git server with the manifest and scripts from [Git step import](git-steps.md).
To use the test server, provide a checkout named `repo.git` and a TLS certificate in the fixture directory.
Start `python3 scripts/git_steps_fixture.py FIXTURE_DIRECTORY --bind IP_ADDRESS`.
Trust its `cert.pem` on the DurpDeploy server before server startup.
The server writes the repository URL to `url` in the fixture directory.

Set `GIT_STEPS_FIXTURE_DIR` to enable this scenario in `make e2e-test`.
Provide an `approved` branch with these two steps in `.durpdeploy/steps.yaml`.

```yaml
version: 1
steps:
  - name: Git Bash
    script: scripts/first.sh
    interpreter: bash
    container_image: harbor.durp.info/dockerhub/library/bash:5.2
  - name: Git Python
    script: scripts/second.py
    interpreter: python3
    container_image: harbor.durp.info/dockerhub/library/python:3.12-alpine
```

Set `scripts/first.sh` to `echo git-steps-original-bash`.
Set `scripts/second.py` to `print("git-steps-original-python")`.
Open the printed Git steps, Git release, and Git deployment links.
Check that the project Bash step contains `git-steps-later-edit`.
Open **More** in the project sub-navigation bar.
Under **Settings**, select **Edit Project**.
Expand **Git**.
Check that the Git source opens inside **Edit Project**.
Check the saved repository and branch.
If the repository requires authentication, expand **HTTPS credentials** and enter a username and password or access token.
Leave both credential fields blank to keep saved credentials for the same repository URL.
Select **Remove saved credentials** and save to delete stored credentials.
Select **Check Git Now** to schedule an immediate check.
Select **Refresh Git Status** to read the check result.
If a preview is pending, check the commit, listed changes, and **View diff** details before approval.
If project steps were edited after the applied commit, check that the non-blocking drift warning appears.
As a Project Administrator, expand **Export**.
Select **Export ZIP**.
For the API check, download the printed Git export URL with a Project Administrator bearer token.
Extract the ZIP and open `.durpdeploy/steps.yaml`.
Check that it lists Git Bash before Git Python.
Check that the Git Bash script contains `git-steps-later-edit`.
To test direct Git export, select **Push to Git repository** under **Export**.
Leave the branch blank for an auto-generated branch name, or enter a new branch name.
Keep **Create merge request automatically** checked and optionally expand **One-time HTTPS credentials** for a write-capable token.
Select **Push branch** and check that DurpDeploy reports the new branch name, commit SHA, and merge request status or link.
Check that the approved release and deployment show the same full commit SHA.
Check that the logs show `git-steps-original-bash` before `git-steps-original-python`.
To repeat the snapshot check, deploy the same release again.
To repeat periodic checks, commit a change on the retained Git branch.
Select **Check Git Now** or wait for the new commit to appear in the source status. Then review the preview.

### Create a release after a Git update

Use a test project with approved Git steps and no Git ArgoCD workloads.
Change a script or add a file to an Ansible project directory.
Push the commit to the configured branch.
Open **Releases**.
Select **New Release**.
Enter a unique version.
Select **Create Release** without a separate Git import.
Check the repository URL and commit SHA on the release.
Check the new content on the release and the project **Steps** page.
Check that an earlier release still contains its original files.

Repeat with `POST /api/v1/projects/{id}/releases` and a new `version`.
Check `steps_json`, `repository_url`, and `commit_sha` in the response.
Remove a step in Git and push the commit.
Repeat the API request with another version.
Expect `409` until you review and confirm the removal.
Check that the project still contains the step.

Use a project with approved Git steps and no pending changes.
Edit one script on the **Steps** page.
Submit a new release without changing Git.
Check that the form shows the manual edit for review.
Confirm the replacement and create the release.
Check that the project and release contain the Git version of the script.

## Git runbook import

Use a disposable project with an environment named `Staging`.
Commit the [runbook example](git-steps.md#runbooks-and-schedules) to a private test branch without `steps.yaml`.
As a Project Administrator, configure the branch in **Edit Project** → **Git**.
Select **Check Git Now**.
Select **Refresh Git Status**.

1. Expand **Check disk space** under **Runbooks and schedules**.
2. Verify the script, disabled schedule, and pending SHA.
3. Check that the runbook list is empty before approval.
4. Select **Approve runbook revision**.
5. Verify the **Git managed** label, version 1, commit SHA, and **Disabled in Git** state.
6. Verify that the page hides the edit, delete, and schedule creation controls.
7. Under **Export**, select **Export runbooks ZIP**.
8. Verify the manifest and referenced script in the archive.

For the pause check, use a future cron time outside the test window.
Set `enabled: true` in Git.
Commit the change and review the next preview.
Approve the revision and select **Pause** on the runbook.
Change the cron time in Git and approve the new revision.
Verify **Enabled in Git** and **Paused locally** together.
Check that version 1 remains the only version.
Select **Resume** and verify the next run time.
Set `enabled: false` in Git and approve that revision before leaving the example.

In a mixed repository, change both manifests in one commit.
Approve only the deployment steps.
Verify that the runbook preview remains pending.
If you remove the runbook manifest, verify that the saved runbook remains available.
Restore the manifest and retain the disabled example.

`TestGitRunbooksParityAPIWebE2E` checks restart, deletion, and transaction rollback on all three databases.
`TestGitRunbooksBrowserE2E` checks the approval, export, and schedule controls.

## Populated demo

### Deployment speed benchmark

The [Citadel baseline](deployment-benchmarks.md) lists the original and clean-store measurements for each deployment type.

Start a populated demo and wait for the retained checks to finish.
Use the same demo, images, releases, and runtime for each server build.
Run this command before the first server refresh:

```bash
python3 scripts/deployment_benchmark.py /absolute/demo/path baseline.jsonl \
  --ansible-image registry.example/ansible@sha256:REPLACE_WITH_DIGEST
```

Select a compatible Ansible image to include the local Ansible case.
The benchmark includes the interpreters that the demo agent reports for host execution.
The mixed case transfers files across server containers, agent host execution, and agent containers.
Each case runs two warmups and eleven timed deployments by default.
The script rotates the order of cases in each round.

Refresh the server and run the command again with a new output path.
The script reuses the saved release IDs and leaves the deployments available for inspection.
To benchmark another paired agent, give it the `deployment-benchmark` label and pass `--agent UUID`.
Use the same pairing for both agent builds.
Time starts before the deployment request and ends when the API reports success.
Compare the median elapsed time for each case.
A 2× speedup requires the new median to be half the baseline median or less.

### Remote log receipt regression

Run the synthetic receipt and existing split-secret checks from the worktree:

```bash
bash scripts/go_test.sh -race -count=1 -timeout=10m -run 'TestRemoteLogAcknowledgmentsIndependentOfHiddenSecretsAPIE2E|TestSplitCredentialRedactionAPIWebE2E' ./internal/agentserver
bash scripts/go_test.sh -race -count=1 -timeout=20m -run 'RemoteLogReceipt|DispatchDatabaseParity|AgentTerminal|AgentDelete' ./internal/repository ./internal/agentserver
```

The HTTP fixture provisions resources through public APIs with a harmless variable allowlist.
It reconstructs durable legacy claims to test the older ingestion path.
The dispatched payload must exclude the synthetic hidden secret.
Matched and unmatched hidden literals must produce identical acknowledgment status, body, and relevant headers.
The checks cover raw count, byte, and sequence-gap limits.
Retries and restarts must preserve receipt progress and suppression.
Terminal completion must clear encrypted receipt state.
Public logs must retain ordering, masking, and authenticated attribution.
PostgreSQL and SQL Server fixtures must pass without skipped backend checks.

Use the retained demo deployment links for manual log replay and exports.
Expect masked placeholders after retention overflow, including for later safe text.
Keep test schedules disabled.
Do not run mixed server versions.
Drain active claims before downgrade.
Older binaries reject retained version 2 buffers and restore the vulnerability.

### Launch the populated demo

Run `make demo` to start a populated demo.
The launcher serves `https://localhost:<random-port>` through Caddy with a certificate for `localhost`.
It pairs a containerized agent and verifies a remote deployment.
It runs `make e2e-test` against the same server and leaves the app and agent running.
Sign in as `admin@durp.info` with the generated password.
Find the login details in the private `login.txt` in the printed data directory.

Each invocation uses its own database, server identity, encryption key, agent
state volume and container names, so multiple demos can run together. The
browser HTTPS port listens on IPv4 loopback. The plaintext backend stays on loopback
(Podman) or Docker's private bridge. The agent's authenticated TLS listener
also has a random port and is reachable by the local container runtime.
The exact HTTPS origin configures secure cookies and passkeys; TOTP and
password login remain available. Each demo uses a temporary self-signed
certificate in its private `tls/cert.pem`; browsers may require trusting it.
The script validates that certificate and hostname on its API calls without
disabling TLS verification, and passes the certificate to `make e2e-test`
through `DURPDEPLOY_E2E_CA_FILE`. Requirements: Linux with `setsid`, Go, Node/npm,
make, OpenSSL,
Python 3, SQLite CLI, curl, and working local Podman or Docker.
The `make dev-agent` target pulls `ghcr.io/developerdurp/durpdeploy-agent:4110429` by default.
Caddy uses `docker.io/library/caddy:2-alpine@sha256:eb4d35b7452d1ab6171fbdbe8d9275b2301dad6dad92115d91e19fb9b24d510f` by default.
Downloaded step and E2E images default to public Docker Hub and Microsoft Container Registry images.
The Terraform fixture build uses `harbor.durp.info` for its base images by default.
Set `DURPDEPLOY_DOCKERHUB_MIRROR`, `DURPDEPLOY_MCR_MIRROR`, `DEV_AGENT_IMAGE`, `DURPDEPLOY_HTTPS_PROXY_IMAGE`, or `DURPDEPLOY_E2E_*_IMAGE` to use private mirrors or custom images.

### LAN demo

To allow LAN access, set `DEMO_HOSTNAME` to a DNS name that resolves to the demo computer.
Run `DEMO_HOSTNAME=demo.example.test make demo` with your DNS name.
The launcher uses that name in the HTTPS URL and certificate.
It publishes the HTTPS port on the computer's network interfaces.
It starts the firewall watcher when its helper is installed.
Set the same `DEMO_HOSTNAME` when you run `make demo-refresh-full`.

### Loopback-only demo

Start the rootless Podman socket before launch.
Run `DEMO_LOCAL_ONLY=1 DURPDEPLOY_CONTAINER_RUNTIME=podman make demo` to bind the agent listener to loopback.
The HTTPS URL uses `https://127.0.0.1:<random-port>`.
The HTTPS proxy, HTTP backend, and agent listeners bind to loopback.
The certificate includes the `127.0.0.1` IP address and `localhost` name.
The launcher skips the firewall watcher, even when its helper is installed.
Docker and rootful Podman are unsupported in this mode.
Set `DEMO_LOCAL_ONLY` to `0` or `1`.
Server-only refresh preserves the listener addresses and URL.
For full refresh, use `DEMO_LOCAL_ONLY=1 DURPDEPLOY_CONTAINER_RUNTIME=podman make demo-refresh-full DEMO_DIR=/absolute/demo/path`.

### Deployment access acceptance test

Use a separate loopback-only demo for the deployment access review.
Use local rootless Podman with cgroup v2, OpenSSL, and the demo's existing Caddy image.
Run the following command after the demo launcher completes:

```bash
python3 scripts/deployment_access_e2e.py /absolute/demo/path
```

The test creates a project, an environment, approved authors, and execution-only users through the public API.
The private `inventory.json` records project authors, global administrators, execution resources, and the host's single trusted author domain.
The inventory check rejects multiple trust levels on one host.
All scripts on this demo host require the same operator trust.
Containers share the host kernel.
Use separate execution hosts before adding another trust level.

The test creates a separate loopback Caddy gateway with client certificate authentication.
It verifies access with the approved certificate and TLS rejection without a certificate or with an untrusted certificate.
The API and browser-form requests then pass through that gateway.
The original demo proxy and backend remain on loopback.

It verifies that Deployer permission permits existing-release execution and blocks content authoring and membership changes.
It verifies browser write rejection and immediate enforcement of a membership downgrade.
The workload checks its non-root identity, capabilities, read-only root, disabled network, and absence of private agent paths.
The trusted workload waits while the test operator applies a 0.5 CPU quota and a 128 MiB memory limit.
The test updates only the container with its deployment identifier and the selected demo's namespace label.
The workload then reports its actual cgroup limits.
The test rejects unlimited values or limits above 0.5 CPU, 128 MiB memory, or 128 processes.
The workload verifies its 64 MiB `/tmp` filesystem and confirms that a 65 MiB write fails.
It checks the specific out-of-space error and rejects writable disk-backed mounts.
Other writable data files use memory-backed filesystems within the 128 MiB memory limit.
The runtime policy disables swap for this workload.
The fixture has no staging volume or writable host mounts.
These limits apply to the test workload, not other demo jobs or application defaults.

The test retains its project, release, successful deployment, accounts, and private evidence directory.
Open the printed project and deployment links for manual checks.
Read `login.json` in the private evidence directory for test account credentials.
The test revokes its API tokens and creates no schedules.
It retains the healthy gateway for manual checks.
Use `gateway/client.pem` and `gateway/client.key` from the private evidence directory for gateway requests.
Run the printed gateway stop command after manual checks.
Stop the original demo separately with its documented stop command.

Exit status `0` and `issue110_complete: true` mean all four controls passed for this configured demo fixture.
A failed assertion or cleanup operation returns a nonzero status.
The result does not certify another deployment or an internet exposure assessment.
Use the [deployment access review](security.md#deployment-access-review) for each additional deployment.

### Optional firewall access

The helper trusts the authorized local operator to select ports.
This scope intentionally permits any TCP port from 32768 through 60999.
The helper does not maintain an administrator-approved list of demo ports.
Grant this permission only to operators trusted to expose services in that range.
Leases expire after 120 seconds without renewal.

Optional firewalld access: install `scripts/demo-firewall-helper.sh` root-owned
at `/usr/local/libexec/durpdeploy-demo-firewall` (mode 0755), and authorize only
that executable through a passwordless sudoers entry for your account. Run
`bash scripts/install-demo-firewall.sh` once as your regular account; it asks
for sudo authentication and validates its sudoers file before installing it.
To undo authorization, remove `/etc/sudoers.d/durpdeploy-demo` with sudo;
existing leases expire within 120 seconds when renewal fails.
If you set `DEMO_HOSTNAME` for LAN access, the launcher starts an unprivileged watcher.
For an existing LAN demo, start the watcher with this command.

```bash
nohup setsid bash scripts/demo-firewall-watch.sh DEMO_DIRECTORY >DEMO_DIRECTORY/firewall.log 2>&1 </dev/null &
```

The helper grants TCP ports
32768-60999 in the `public` zone using a tagged runtime rich rule. It removes
only that tagged rule before renewing its fixed 120-second lease every 30
seconds; this briefly interrupts permission for new connections during renewal.
The watcher checks the original HTTPS container identity every second and
releases the rule when it stops. If the watcher dies, the last lease expires
within 120 seconds. Existing port/service permissions remain intact. This
permission allows the authorized account to lease any port in that range;
it does not verify that an individual port belongs to a demo. No permanent
firewall permissions are changed. Rule logging is limited to one per minute.
If setup or renewal fails, inspect `firewall.log`; initial failure aborts a new
demo instead of reporting a reachable URL. Ports outside the allowed range
require a new demo or administrator adjustment of the installed helper.

The demo agent enables `agent/3` container execution through the same local
Docker/Podman Unix socket used by the server. Start that socket before launch
(on Citadel: `systemctl --user start podman.socket`). It verifies Bash, Python
and PowerShell container capabilities, then retains a deployment that runs
all three interpreters remotely as well as a host step. Inspect the printed
agent deployment and `agent-capabilities.json` / `agent-deployment-logs.json`
in its data directory. The rootless Podman agent maps the operator to its
service UID/GID using `keep-id`; `:U` adjusts only the private named state
volume's ownership. Host socket permissions and labels stay unchanged. The
supervisor's SELinux label separation is disabled for socket access; each
container-mode workload retains its seccomp, non-root user, resource limits,
read-only root and no-network boundary, with no socket or host directory mounted. The agent
supervisor has the operator's runtime API authority, as does the server.
Host-mode scripts run inside that supervisor and inherit its socket access;
use only scripts trusted with the operator's account.

For server/template/asset changes, finish script edits first, then run
`make demo-refresh DEMO_DIR=/absolute/demo/path`. It rebuilds the server and
CSS/JS, then restarts only the server on the same ports. URL, login, database,
encryption key, server identity, paired agent, proxy, firewall watcher and
certificate remain in place. No re-pairing or E2E repopulation occurs. Wait for
deployments to finish and confirm cleanup; unfinished or lost remote work blocks
refresh.
The final idle check and old-server shutdown hold a database write barrier;
new deployments cannot be admitted until the replacement is ready to start.
The existing server must be running so its configuration can be retained.
Startup settings are preserved rather than taken from the caller's environment.
Inspect `server-refresh-build.log` and `server.log` if refresh fails.
Replacement startup/health failure restores the previous server when idle and
retains `server-refresh-failed.log` and `bin/durpdeploy.failed` for inspection.
Fix the source and retry the same server-only refresh command.

Database query/schema/migration changes require
`make demo-refresh-full DEMO_DIR=/absolute/old/demo/path`. Also use full refresh
for agent version/configuration or demo startup configuration changes.
It stops the old demo and builds/populates a new one. Return the new URL,
login, data directory and certificate path; the old data remains on disk.

Let active deployments finish or cancel them and wait for confirmed cleanup.
Use the printed stop command, or `make demo-stop DEMO_DIR=/absolute/demo/path`.
Stopping stops the HTTPS proxy, server and agent, and retains the database,
certificate, logs, encryption key and agent identity for
inspection. It does not stop other demos or your development server. Startup
failure stops the resources started by that invocation and retains logs.
`build.log`, `bootstrap.log`, `server.log`, `agent.log`, and `e2e.log` are in
the private data directory. The retained `Demo agent execution` project has
a successful remote deployment and can be run again. All E2E schedules stay
disabled; the table below explains how to enable one for a manual check.

Run `make e2e-test` against your running server. Use the printed project links.
Projects, lifecycles, and templates use stable names with no run ID. Each run
replaces the previous E2E fixtures and their test history. Projects carry a
`Managed by make e2e-test.` description; unmanaged name collisions stop the
suite. The template names `python-template` and `python-step` are reserved
for the interpreter example. Unrelated records are preserved. All projects
reuse the shared `dev`, `test`, and `prod` environments. Environment CRUD
checks create temporary fixtures and delete them. Existing environments from
older runs are left in place. Log in as the
configured `E2E_ADMIN_EMAIL` (default `e2e-admin@test.local`); use the password
you configured, or the default test password `e2e-admin-password-1234`.
The command also ensures the test admin `admin@durp.info` exists.

For concurrent agent work, use a separate worktree and isolated server per
agent. `make e2e-test-isolated` chooses its own browser port, agent listener,
SQLite database, identity directory, and container namespace. Ordinary Go
test processes also replace inherited container namespaces before constructing
runners. Keep generated assets current in each worktree before Go tests.
Startup cleanup can only affect containers belonging to that test process.

Run `DURPDEPLOY_CONTAINER_RUNTIME=podman bash scripts/e2e_parallel_test.sh`
to exercise two simultaneous API/web staging and retry suites. It also checks
valid passkey registration and assertion against each allocated origin,
that an occupied explicit port fails, and that a neighboring container survives
Go test startup. It requires the installed Playwright Chromium browser.
CI runs the same regression with Docker.

The isolated suite prints its chosen URL and namespace. Set
`DURPDEPLOY_E2E_PORT` or `DURPDEPLOY_CONTAINER_NAMESPACE` only when you own
that port or namespace; explicit overrides must be unique across concurrent
runs. Browser and HTTP failure evidence uses a separate run directory by
default. Explicit evidence-directory overrides must also belong to one run.
`make e2e-test` intentionally changes its configured running instance and
retains examples; concurrent agents must each point it at their own instance.

Projects, environments, lifecycle stages, release snapshots, deployment logs,
templates, and test users remain in the database. Steps removed during tests
remain in immutable release snapshots: deploy the named release to repeat
them. Temporary cookies and plaintext API tokens are removed. Stage files
are temporary execution data; rerun the release to reproduce file handoff.

The variable-scope browser checks run in isolated CI fixtures.
The populated demo does not run these checks or create their `variable-before-deploy-*` projects.

For manual variable-scope checks, create a disposable project with zero deployments.
Test direct links and the project's Variables menu.
For lifecycle-bound projects, select a stage environment.
Create `first-scoped-release` after you set the variable scopes.
Inspect the release through `GET /projects/{id}/releases/{release_id}`.

For API checks, create your own token at `/settings/tokens`. Open
`/api/swagger/index.html`, use **Authorize**, and use **Try it out** with IDs
from the printed projects. API paths below start with `/api/v1`. Web checks
use the browser forms; for invalid values excluded by a form, edit the request
in browser developer tools and retain its session cookie and CSRF token.
Use only the disposable E2E examples for edits and deletion checks.

| Scenario | Retained example and manual action | Expected result |
|---|---|---|
| Releases list | Open `TestProject` → Releases. Create a new release and open its version link. Repeat on a phone. Use the project’s Deploy action to start a deployment. | The list has Version, Created At, and Actions columns, with no environment selector or Deploy/Force controls. Creation, snapshot details, and deletion still work. Deployment choices remain on the Deploy page. |
| Mobile form focus | On a phone, open New Project, Environment and Template forms, New Lifecycle, project steps, runbook steps, and the fullscreen script editor. Open Variables and add a variable. Tap a field, then dismiss and reopen the form. Repeat with a desktop mouse and keyboard. | Modals open with a header control focused, and variable forms do not select a field on load or refresh. The phone keyboard stays closed until a field is tapped. Desktop forms retain initial field focus, Tab navigation works, and dismissal restores focus to the opener. |
| Project sub-navigation and deployment history | Open `TestProject` and select Deployments in the project sub-navigation bar. Open `More`, navigate with Tab, Enter, Space, and Escape, and dismiss with an outside click. Repeat as a project viewer and on a phone (`375 px`, `768 px`, `1280 px`). Open Runbooks from `More` and return via Overview. | The horizontal sub-navigation bar persists across project sub-pages with `aria-current="page"` on the active section. Escape closes `More` and restores focus to the trigger. Selection opens `/projects/{id}/deployments` under Projects without the project filter. Viewers have no Deploy, Schedules, Save as Template, or Edit Project control and keep Members and read-only guidance. Project tabs omit breadcrumbs and Back buttons and show only the project name in the header. |
| Delete agent (#143) | In Admin > Agents, pair a disposable idle agent. Cancel Delete once on its detail page, then confirm. Repeat from the list with a previously revoked disposable agent. Recreate a disposable agent to retain a repeatable example. For the API, call `DELETE /api/v1/admin/agents/{id}` with an admin token. Drain and finish any work and log delivery first. | Cancellation leaves it visible; confirmation returns to the list and removes it. Detail GET and repeated DELETE return 404; successful API delete is 204 and audited as `delete_agent`. Historical deployments remain. Unresolved execution/cleanup or buffered logs block deletion (API 409, web error toast) and leave the agent unchanged. Viewer/deployer access is forbidden. |
| Rejoin deleted agent (#143) | Stop the disposable deleted agent after reconciling work. Move only its private `state.json` aside, keep its identity keys, and restart. Try an incorrect code, then pair from Admin > Agents with the current code and unchanged fingerprint; repeat through `POST /api/v1/admin/agents/pair`. | The listener rejects incorrect codes. Approved pairing creates a new registration and agent ID and allows polling again. The old ID remains absent; historical deployments remain with agent references cleared. |
| Pairing recovery during database contention | Run `bash scripts/go_test.sh -race -run 'TestPrepareAgentPairingRecovery|TestAgentPairingRecoveryContentionAPIWebE2E' ./internal/repository ./internal/agentserver`. Repeat the disposable agent rejoin check above. | Temporary SQLite write contention retries within the existing limit. API pairing returns 201, and web confirmation redirects to the recovered agent. Cancellation preserves the previous pairing. Invalid codes and identity conflicts remain rejected. |
| Login, sessions, and CSRF (F0) | Sign out and request `/` without following redirects; sign in with the E2E admin. Submit POST `/projects` with the session cookie but omit the CSRF token (edit the request in developer tools). | Anonymous GET redirects to login (303); login redirects to the app; protected pages load; missing CSRF rejected (403). |
| Happy path, steps page, scoped variables (F3.1) | `TestProject`, release `1.0.0`, environment `dev`. Deploy it and open Steps and live logs. | Success; logs contain `default-variable=hello`. |
| Variable scopes before deployment (#159) | Create a project with zero deployments. Add a global variable named `DEFAULT`. Create another variable with an environment scope. Edit that variable's environment scope. Select Override on `DEFAULT` to create a scoped override. Repeat on desktop and phone. | Eligible scopes are selectable in all three forms. The API accepts eligible scopes before deployment. For lifecycle-bound projects, the API rejects environments outside the lifecycle. The first release retains scoped values. Later variable edits do not change the release snapshot. |
| Deployment detail without step definitions (#154) | Open a retained deployment on desktop and phone; inspect its step logs, status, actions, and verification results. Reload after completion, then open its release link and project Steps page. GET `/deployments/{id}`, `/deployments/{id}/logs`, and `/projects/{id}/releases/{relId}` through the API. | Deployment detail has no bottom Steps table, script cards, or step-definition empty message. Step log panels and controls remain usable; the release page and API `steps_json` retain the scripts. |
| Live deployment log timestamps (#163) | Deploy a retained slow release, such as `TestProject` `1.0.1`, and keep its deployment page open while new logs arrive. Record a new entry's timestamp, refresh while running, and compare the same entry. Repeat on desktop and phone. Read `/api/v1/deployments/{id}/logs/stream?format=structured` and compare the entry with `/api/v1/deployments/{id}/logs/{logId}`. | Streamed entries immediately show `[YYYY-MM-DD HH:mm:ss]` in the same gray styling and server timezone as historical entries. Refresh/reconnect preserves timestamps and does not duplicate entries. SSE `created_at` matches the stored log; `display_timestamp` matches the page. Highlighting, step/agent labels, and keyboard disclosure controls remain usable. Cancel the slow example if needed and wait for confirmed cleanup. |
| Deployment notes (F3.1b) | Inspect the original and `smoke-test-audit` deployments; submit another `1.0.0` deployment with a note. | Only the deployment given a note shows it. |
| Dashboard deployment navigation | Open `/`. Click a status or date in any deployment entry, then return and use Tab and Enter. Repeat on a phone and resize the page. | Phone entries are separate rounded cards with all fields visible. Desktop entries use the existing table. The whole card or row opens its deployment; hover and keyboard focus highlight it. Text stays plain, with no added buttons. |
| Cancel (F3.2) | Deploy `TestProject` release `1.0.1`; click Cancel while running. | Cancelled; the retained snapshot still contains `LongStep`. |
| Timeout and rerun (F3.2b/c) | Deploy release `1.0.2`. Use Re-run on the failed deployment. | Both fail within 25 seconds and log the five-second step timeout. At least one logs `timeout-fixture-started`. The rerun note identifies the original deployment. |
| Retry (F3.2d) | Deploy release `1.0.4`. | Fails after retries; logs show `attempt 1` and `retrying`. |
| Step execution limits (#95) | Open project step and runbook step editors. Save 10 retries and 86400 timeout seconds. Try 11 and 86401. Repeat through the API. Submit `9223372036854775807` for each field through the API. | Accepted maxima remain in releases and runbook versions. Forms block excessive values. Bypassed forms return 422. Step API writes return 400. Runbook API writes return 422. Rejected writes leave existing data unchanged. Zero retries permits one attempt. Zero timeout uses five minutes. Invalid persisted snapshots fail before execution or dispatch. |
| Empty project validation (F3.3) | Submit an empty name on New Project (edit the request if browser validation blocks it). | Web response 422; no project created. |
| Missing variable (F3.4) | Deploy release `2.0.0` in `TestProject`. | Success; logs contain `missing-variable-empty`. |
| Lifecycle order (F3.5) | Open the printed Lifecycle promotion project link (`LC-Project`, lifecycle `LC`). Inspect dev → test → prod, create a fresh release, deploy to dev, then try prod before test. Then deploy test and prod. | Early prod rejected (422); dev → test → prod succeeds. The suite verifies the retained lifecycle assignment, stage order, and successful `1.0.0` deployment in each stage through the API. Use a fresh release to repeat promotion. |
| Lifecycle approval (F3.5b) | Open the printed pending approval in `AppProject`; approve it. Deploy `1.0.0` to its Prod environment again to repeat. | Waits in `pending_approval`; approval starts execution and succeeds; recorded approver is the signed-in admin. |
| Force deployment (F3.6) | In `LC-Project`, create a fresh release and select Force when deploying directly to Prod. | Deployment accepted without prior stages. |
| Environment restrictions and deploy pages (F3.7–9) | Inspect TestProject and LC-Project deploy forms. Remove prod from the disposable LC lifecycle, then submit an LC release to prod with and without force. Restore the prod stage after the check. | Free project lists dev/test/prod; LC form excludes prod while its stage is absent; outside environment rejected (422) even with force. |
| Cross-project release (F3.10) | Submit an LC-Project release ID to `DP-cross-proj`'s deploy endpoint. | Rejected (400); no deployment created. |
| Scheduler (F3.11) | Open TestProject's Schedules. Enable its retained `* * * * *` schedule, wait for a minute tick, then disable it. | A successful `1.0.0` deployment appears with `Scheduled:` in its note. The harness disables this schedule after checking it, before later queue and browser checks. |
| User management and audit (F3.12) | `/admin/users`: the printed `e2e-newdeployer-…@test.local` is recreated after the deletion test. Its test password is `newdeployer-pass-1234`. Sign in separately; as admin promote/demote it, then delete it and recreate a disposable user for another pass. Try deleting your own admin account. Inspect `/admin/audit`. | Deployer cannot access admin pages; promotion allows access; role change invalidates old sessions; deletion removes the user; self-delete rejected (422); audit records create/update/delete actions. |
| Atomic account update (#96) | Edit a disposable user through `/admin/users/{id}/edit` and `PUT /api/v1/admin/users/{id}`. Change the name, role, and password together. Repeat with only the role or password changed. Keep an existing browser session and API token for comparison. | Each successful request commits all changes. Role or password changes remove browser sessions and pending MFA challenges. API tokens remain valid with current permissions. A failed write preserves the original profile, password, and browser-auth state. |
| Role-change authentication (#97) | Promote and demote a disposable user through `PUT /api/v1/admin/users/{id}`. Repeat through OIDC group synchronization. Keep two existing sessions and pending MFA logins. Change only the name in a separate pass. | Role changes reject old sessions and pending MFA completion. Sign in again to use the new role. Name-only updates preserve browser authentication. Existing API tokens use current permissions. Failed synchronization preserves the original account and browser authentication. |
| Required user role (#98) | Send `PUT /api/v1/admin/users/{id}` with a name and an omitted, empty, null, or unknown role. Include a replacement password. Repeat with each valid role. Inspect `/admin/users/{id}/edit` after a valid update. | Invalid roles return 422 before account writes. Rejected updates preserve the profile, password, sessions, MFA challenges, API tokens, and successful audit count. Each valid role returns 200. The browser form shows the saved role. |
| Final administrator (#105) | Use a disposable instance with one administrator. Submit a demotion through the API and user form. Create a replacement administrator before retrying. Race demotions and mutual deletions without project memberships. Test host recovery separately. | Sole-admin demotion returns 422 and preserves account and authentication state. The form shows the error and retains the draft. Concurrent local mutations leave one usable administrator. Handoff succeeds after creating the replacement. OIDC mappings remain provider-authoritative. Host recovery remains available. |
| Consistent release capture (#104) | Create a release from an agent step. Edit its script and selectors together through the API. Inspect the release through the API and browser. Refresh it and inspect it again. Repeat with selector removal and a Local target. | The original release keeps its complete source version. Refresh captures one complete version. Concurrent edits cannot combine an old script with new selectors. Existing deployment snapshots remain frozen. |
| Modal keyboard scrolling | On a phone, open a user, resource, or runbook step modal. Open the keyboard and scroll to the bottom fields. Repeat in the token project picker and fullscreen script editor. Check notification details, confirmation dialogs, and the project `More` menu. Close the keyboard. | Content scrolls within the visible screen. Fixed controls remain visible. Closing the keyboard restores the modal height. |
| User form validation | Open New user from `/admin/users`. Submit empty fields. Enter an invalid email and submit again. Repeat with an empty Name in Edit. Correct each input. | A red warning remains beside the fixed controls. Red messages identify invalid fields. Correction clears the messages. Rejected submissions do not save. |
| User form modal scrolling | Open New user from `/admin/users`. Set the viewport height to 520 pixels. Scroll to the bottom fields. Submit mismatched passwords. Correct the input and create the account. Repeat with Edit. | The fields scroll inside the modal. Create or Save and Cancel remain visible. Errors stay in the modal. The modal fits the viewport. |
| Modal error feedback | Submit a duplicate project, environment, lifecycle, or template name. Submit an empty step name. Submit mismatched user passwords. Repeat in the Environment and Template edit dialogs. | Each rejected request shows one error inside its modal. No error toast appears behind the modal. Focus moves to the error. Submitted drafts remain available. Corrected submissions still save. |
| Project edit error feedback | Open **More**, then select **Edit Project**. Submit a duplicate project name. Submit an invalid member role. In another admin session, downgrade the editor's project role. Submit the open form. | Errors appear on the edit page. Submitted drafts remain available. Corrected submissions save after permissions are restored. |
| Global role changes during modal edits | Open a new-user or edit-user dialog. Submit mismatched passwords and confirm one focused error. Correct the passwords. In another administrator session, downgrade the editor's global role to Viewer. Submit the open form. Restore the global role and sign in again. | The browser navigates to login. The rejected request creates no user and changes no account fields. The existing API token uses the new role and cannot list users. A fresh login restores permitted access. |
| Audit identities (A08) | Open `/admin/audit` as an admin at 390 and 1280 pixels. Filter by an exact current name or uppercase email. Combine the filter with User ID. Follow an existing user or project target. Inspect a deleted target. Request `/api/v1/admin/audit?user=EMAIL` with an administrator token. | Actor names, emails, and IDs remain visible. Target links open existing records. Deleted targets retain IDs without links. Filters preserve values. The API includes `actor_name`, `actor_email`, and `target_url`. Non-admin access remains forbidden. |
| Ambiguous audit targets (A08) | Create a release in a disposable project. Inspect its `create_release` entry in `/admin/audit` and `/api/v1/admin/audit?action=create_release`. | The entry retains its recorded ID without a target link. Older creation events can contain enclosing project IDs. Release refresh, deployment creation, runbook creation, and runbook execution also suppress ambiguous links. |
| Users on phones (A04) | Open `/admin/users` as an admin. Set the viewport to 390 pixels. Use a disposable account with a long email and name. Open Reset MFA. Check the target email. Select Cancel. Open Edit. Close it with Cancel, Escape, and the backdrop. Submit mismatched passwords. Correct the input and save. | Full identities wrap. Roles and actions do not overlap. Each action stays with its account. Edit opens the correct account in a modal. Dismissal returns focus to Edit. Validation keeps the modal open and focuses the error. Save returns to the updated list. Self-reset and self-delete are absent. |
| New user role (A05) | Open `/admin/users/new` as an admin. Create a disposable user without changing Role. Check the account through `/api/v1/admin/users`. Repeat with Admin selected. Submit mismatched passwords before correcting them. | The initial role is Viewer. The API confirms the saved role. Admin requires an explicit selection. Validation preserves that selection. Role explanations remain visible. Existing edit forms retain their roles. |
| User form accessibility (A06) | Open `/admin/users/new` as an admin at 390 and 1280 pixels. Click Email, then press Tab. Inspect control names in the accessibility tree. Submit mismatched passwords. Correct the passwords and create the account. Repeat validation from its Edit page. Check the saved account through `/api/v1/admin/users`. | Every control has an associated label and accessible name. Email receives focus when its label is clicked. Tab moves to Name. The error summary has the alert role and receives focus. Rejected forms retain non-secret values and clear passwords. Corrected submissions save successfully. Rejected edits do not change the account. |
| Permission guidance (A07) | Open a project as a global Deployer with project Admin membership. Inspect Steps, Releases, the project sub-navigation `More` menu, and the account menu. Repeat as a global Maintainer with project Viewer membership. Follow Project member settings. Compare `/api/v1/users/me` and `/api/v1/projects/{id}/members`. Try a rejected configuration write. | The effective role follows the lower role. The overview has no permission summary. Missing actions have explanations on their relevant pages. Restricted members can read the roster but cannot change roles. API roles remain available. Rejected writes do not persist. |
| Read-only menu explanation (A07 follow-up) | Open `More` in the project sub-navigation bar as a Viewer or Deployer. Hover over the settings explanation. Use Tab to move through links. Select Members. Repeat at 390 px and 1280 px. Repeat as an Admin. | The explanation has no hover highlight or button cursor. It is outside the tab order. Clicking it keeps the menu open. Members opens the member settings. An Admin sees no read-only explanation. |
| Token, health, project/environment/step/release API (A1–6) | Mint a token. GET `/healthz` with and without it. Inspect `e2e-api-project`, environment `dev`, `long-step`, and release `v1` through list/detail endpoints. Create disposable counterparts through POST. | Health 200; create returns IDs; lists and details show matching names. |
| File handoff and retry | Deploy `stage-handoff` release `1` through the web and API. Inspect its producer/consumer scripts and logs. | Both succeed; logs show retry and `stage-handoff-content-and-size-ok`; each deployment starts with fresh staging data. |
| Reserved staging variable validation | In `stage-handoff`, create or rename a variable to `DURPDEPLOY_STAGE_DIR`; try selecting it in a new step's variable list through web and API. | Variable writes rejected (422); step rejected (web 422, API 400). Existing `LIMITED` variable is retained for rename checks. |
| Interpreter forms, containers, variables | `e2e-interpreters`: inspect new/edit step forms, current PowerShell step, releases `mixed-v1` and `powershell-immutable`, and deployment pages. Deploy both releases. | Choices Bash/Python/PowerShell; current interpreter selected; mixed logs show `bash-e2e` and `python-e2e=container-value`; PowerShell logs show `powershell-e2e=container-value` without prompts or escape sequences. |
| Interpreter validation and release refresh | POST a step with `interpreter: "/bin/sh"` (400). Edit the Python step to PowerShell, then refresh the used `mixed-v1` release through the API (200) or its web Refresh button (303). Inspect the release and original deployment, then re-run the original mixed deployment. | Invalid interpreter rejected; refreshed release shows PowerShell; original deployment and its rerun still execute Python. API alias `powershell` normalizes to `pwsh`. Refresh is available after failed or successful deployments. Active or unconfirmed runs and buffered agent logs return 409 until they finish. |
| Template forms, history, save/insert | Open `python-template` in Templates and its History; inspect Python and PowerShell versions. In interpreter project use Save Template and insert an existing template. | Form selections/history preserve interpreters; save/insert preserves `pwsh`; API template GET/PUT/history agree with the web. |
| Agent container placement (#99) | In a disposable project, add a step with Run step on = Agent, Agent execution mode = Container, image `harbor.durp.info/dockerhub/library/alpine:3.20`, and variable limit `DEPLOY_ENV`. Save a template and a release. Change the mutable step to Host, then inspect the template history and the original release through the API. Repeat in a runbook with one container and one host step. | Host is the default; container mode requires an image. Modes, images, and limits survive create/edit and immutable snapshots. Agent-host steps reject images; server-container steps reject agent container mode. |
| Agent/3 execution and cleanup (#99) | Assign a ready agent/3 agent to an environment and deploy the retained container release. Inspect `/admin/agents/{agent-id}` and deployment logs. If the agent reports `cleanup_unconfirmed`, restore its same local engine and let it reconcile before polling again. | Health shows modes, runtimes, and container interpreters. Bash, Python, and PowerShell use their selected images and limits. Unconfirmed cleanup blocks queued work and rerun; readiness confirms cleanup separately and preserves the original result. Agent/1 and agent/2 cannot claim container steps or confirm cleanup. |
| API cancel/status (A7) | POST a deployment of e2e-api-project release `v1`, GET its status, POST `/deployments/{id}/cancel` while running. | Running → cancelled; cancel response 200. |
| API log streaming (A8) | Deploy `v2` in e2e-api-project. After the deployment succeeds, GET `/api/v1/deployments/{id}/logs/stream?format=ndjson`. | Each JSON record has a `line` field. The stream contains `api-line-1`, `api-line-2`, and `api-line-3` once each in order. |
| Project/environment queue isolation | Deploy e2e-api-project `queue-check` to dev, then deploy `v2` to dev. While the first runs, deploy TestProject `1.0.0` to dev and e2e-api-project `queue-check` to test. Cancel both slow deployments after inspection. | Only the second dev job in e2e-api-project queues. The other project and test job run independently. Cancelling the dev head admits its next queued job. Release snapshots and printed deployment links remain available. |
| API failure paths (A9) | POST `/projects` without a token. GET a nonexistent project ID. Sign in as the printed `e2e-viewer-…@test.local` with password `e2e-viewer-pass-1234`. To repeat the API viewer check, promote that user to Maintainer. Mint its token. Demote the user to Viewer before POST `/projects`. | No token returns 401. A missing project returns 404. A Viewer write returns 403. Admin changes invalidate sessions. Sign in again for web checks. |
| Swagger (A10) | Open `/api/swagger/`, `/api/swagger/index.html`, and `/api/swagger/spec` without authentication. Inspect verification/rollback security and environment error responses in the spec. | UI/spec 200; Swagger 2.0; verification and rollback require bearer auth; environment POST/PUT document 403 and 422. |
| Terraform artifact approval | `terraform-approval`: inspect printed approved, rejected, and pending deployments. Open the pending review, download the plan, then approve or reject. Deploy `approval-demo` again to repeat either decision. | Real Terraform summary: one added, one modified, one removed resource, zero reads, unverified review label. Approval applies the saved plan, verifies the resulting state and no remaining changes, then succeeds; rejection prevents the saved-plan apply and ends rejected. Downloaded artifact SHA-256 matches the gate. |
| Refresh Terraform approval settings | Create a release with automatic approval off. Enable **Skip approval when the Terraform plan has no changes** on the project step. Refresh the release. Select **Deploy release**. Check `GET /api/v1/deployments/{id}/artifact-gates`. | The release and deployment form show the updated setting. The new gate reports `skip_approval_when_no_changes: true`. A confirmed no-change plan continues. Earlier deployments retain their original settings. |
| OpenTofu approval | Use the [OpenTofu plan example](artifact-approval.md#opentofu-plans). Enable automatic approval. Deploy an unchanged plan. Repeat with an output change. Repeat without the detailed exit code. | The unchanged plan reports `opentofu_plan_no_changes` and continues. The output change waits for approval. The last deployment waits and explains `missing_status_flags`. |
| Terraform no-change auto-skip (#70) | Create or edit a Terraform gated step and enable **Skip approval when the Terraform plan has no changes**. Deploy a release with a no-change `format_version: "1.2"` plan (`complete: true`, `errored: false`, `applyable: false`), a release with the toggle off, a release with resource or output-only changes, and a release with missing flags or a failed producer. Run `TestArtifactGateNoChangesAPIWebE2E` and `TestArtifactGateNoChangesBrowserE2E`. | The toggle defaults to off and persists through step edits, templates, API responses, and release snapshots. An enabled no-change plan continues automatically, consumes the saved artifact, shows `Approval skipped: no changes` with no human approver, and writes an `artifact_approval_skipped` audit event. Disabled toggles, resource changes, output-only changes, and indeterminate plans pause for manual approval. Failed producer runs fail the deployment without skipping approval. |

Terraform uses only the built-in `terraform_data` resource and creates no cloud resources.
Each deployment first seeds two disposable resources in its local state.
On the deployment page, open **View resource changes** to inspect `approval_demo` (added), `modified_demo` (modified), and `removed_demo` (removed).
Verify that changed attributes appear first with Add, Remove, and Modify indicators, public messages, and `(known after apply)` values.
Verify that masked attributes on `modified_demo` stay visible as `masked — equality unverified` instead of appearing under unchanged attributes.
Expand the unchanged attributes disclosure or click **Show unchanged fields** to inspect confirmed unchanged fields such as `id` and `triggers_replace`.
The same data is available at `GET /api/v1/deployments/{id}/artifact-gates/0/review`, including `attributes`, `changed_count`, `redacted_count`, and `unchanged_count`.
Viewers must receive 403 for this endpoint and must not see the disclosure.
No displayed value may contain the demo's `TF_VAR_demo_secret` project secret.
The release page's Steps table must show normal script previews.
Deployment details show step logs and verification without a Steps definitions section.
Logs must include Terraform's plan output, with green additions, red removals, and yellow modifications, both live and after a reload.
The resource review uses matching Add, Remove, and Modify badges, red/green attribute diff rows, and toolbar toggles for unchanged resources and fields.
Sensitive values remain masked by Terraform and DurpDeploy's project-secret scrubber, including old values of removed resources.
Pending artifact approvals expire after 24 hours. Their release stays
available for a fresh plan. Use the same container runtime and image store as
the server when running the harness. No retained schedule should run unattended
after manual checks.

Decision buttons appear automatically once artifact publication and container
cleanup finish; the review panel polls every three seconds. During publication,
expect a preparing message and no Approve/Reject controls. The public gate
metadata reports `decision_ready: false` until decisions are available.
To check stale-form recovery, open the same pending deployment in two tabs,
approve or reject in one, then submit the older form in the other. The older
submission returns to deployment details with a warning and refreshed gate
state, without recording a second successful decision in the audit log.

The pending Terraform example owns its project's `dev` execution slot. New dev
deployments and runbooks for that project queue until you approve, reject, or
cancel it. Other projects in dev and that project in test/prod can run at the
same time. The suite
creates this example after its execution checks. Approval waits in earlier
projects no longer block the new run's projects; release snapshots,
deployment history, and runbook versions remain available. Each run leaves a
fresh pending example for manual approval checks.
# Notification failure diagnostics

Run the isolated notification diagnostics checks:

```bash
DURPDEPLOY_CONTAINER_RUNTIME=podman DURPDEPLOY_CONTAINER_URL=unix:///run/user/1000/podman/podman.sock bash scripts/go_test.sh -tags=e2e -race -count=1 -timeout=3m -v -run '^TestNotificationDiagnosticsAPIWebE2E$' ./internal/handler/api
```

The fixture fails project-settings, global-settings, and history-insert queries independently.
Confirm that successful and failed deployments retain their execution results.
Confirm that settings lookup failures produce failed history results instead of skipped delivery.
Confirm that API and web history preserve generic failure statuses and show recovery.
Confirm that warnings contain operation and entity identifiers without driver details or credentials.

# Notification settings cards

Run the notification settings browser checks:

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -timeout=4m -v -run '^Test(NotificationCredentialForms|NotificationCardsViewer|NotificationValidationPreservesForm)BrowserE2E$' ./internal/handler/api
```

Open `/projects/{id}/notifications` and `/admin/notifications/settings` as an administrator.
Confirm that both pages show Slack, Email, Gotify, and Discord cards.
Confirm that credential inputs remain blank when credentials are configured.
Save an unrelated setting and confirm that configured credentials remain available.
Replace a credential and confirm that the refreshed input remains blank.
Select **Clear credential** and save to remove a credential.
Submit an invalid endpoint and confirm that the draft remains in the form.
Open the project page as a viewer and confirm that it shows no inputs or Save button.
Confirm that a viewer receives HTTP 403 for global settings and notification writes.
Retain the test project and settings. Keep schedules disabled after testing.

# Notification settings preparation

Run the notification preparation regression:

```bash
bash scripts/go_test.sh -tags=e2e -race -count=1 -timeout=10m -run '^TestNotificationSettingsPreparationAPIWebE2E$' ./internal/handler/api
```

Open the retained project and global notification settings pages listed in the MR evidence.
Enter spaces around an email address, Gotify URL, and synthetic token.
Save each form.
Verify that both forms trim these values and mask credentials after saving.
Repeat through both notification API endpoints.
Verify that only the global API preserves spaces around email addresses and Gotify tokens.
Verify that all four paths trim the Gotify URL.
Enter an invalid webhook URL and save.
Verify that the form retains the draft and the saved settings remain unchanged.
Select **Clear credential** for the invalid webhook and save.
Verify that the credential shows **not configured**.
Keep the retained project and test account available for manual review.
Keep schedules disabled.

# Gotify destination binding

Run the API and web delivery regression:

```bash
bash scripts/go_test.sh -tags=e2e -race -count=1 -timeout=8m -run '^TestGotifyDestinationBindingAPIWebE2E$' ./internal/handler/api
```

The fixture uses public test names with an injected local HTTP client.
It checks project and global settings through API updates and authenticated web forms.
It also checks scoped Maintainer tokens and denied Viewer, Deployer, and foreign-project writes.
Each destination change must prevent the previous token from reaching the new endpoint.

Use disposable Gotify endpoints and tokens for manual checks.
Open `/projects/{id}/notifications` or `/admin/notifications/settings`.
Save the first URL and its token.
Save the same URL with a blank token.
Confirm that delivery still uses the first endpoint.
Change only the URL and save.
Check `gotify_token_configured=false` through the corresponding notification settings API.
Confirm that the new endpoint receives no notification.
Enter the new endpoint's token and save.
Confirm that delivery resumes at the new endpoint.
Remove the URL and save.
Restore the URL without a token and save.
Confirm that the saved token remains absent.
Select **Clear credential** with a replacement token and save.
Confirm that the clear flag takes precedence.
Retain the project, release, deployment history, and disabled settings for manual review.
Keep schedules disabled after testing.

# JSON notification delivery

Run the isolated JSON delivery checks:

```bash
bash scripts/go_test.sh -tags=e2e -race -count=1 -timeout=3m -v -run '^TestJSONNotificationDeliveryAPIWebE2E$' ./internal/handler/api
```

The fixture uses local injected HTTP clients and a fake container runtime.
It checks Slack, Gotify, and Discord without contacting external services.
It covers success, HTTP failure, connection loss, and timeout.
Confirm that each deployment succeeds when notification delivery fails.
Confirm that stored, API, and web history use `failed: delivery failed` without provider credentials.

For manual checks, configure disposable notification endpoints in a test project.
Run a deployment through `POST /api/v1/projects/{id}/deployments`.
Read delivery results through `GET /api/v1/admin/notifications` and `/admin/notifications`.
Retain the project, release, deployments, and notification history.
Keep schedules disabled after testing.

# SMTP delivery warnings

Configure the server to use a disposable SMTP relay without STARTTLS.
Clear `DURPDEPLOY_SMTP_USER` for this unauthenticated relay.
Set the project's email recipients in **Settings → Notifications**.
Run a deployment that publishes a notification.
Open `/admin/notifications` as an administrator.
Expect `email: ok: sent without TLS` with a warning badge.
Open the event details and confirm the same warning.
Request `GET /api/v1/admin/notifications` with an administrator API token.
Expect the email result to contain `ok: sent without TLS`.
If the relay uses verified STARTTLS, expect `ok` instead.
If TLS certificate verification fails, expect `failed: delivery failed` without a plaintext retry.

# Shared lifecycle variables

On a release with a deployment awaiting approval, click **Refresh** and accept
the confirmation. The release page must remain open and show **Unable to
refresh this release**, with the snapshot lock reason, cancellation/completion,
cleanup and log sync guidance, and a **View project deployments** link.
The API refresh must return `409` while that deployment is active. Cancel a
disposable deployment or let it complete, then retry: the API returns `200`
and the web refresh returns to the release page with the error cleared.
The retained demo has a disposable pending-approval case at
`/projects/4/releases/9`, with `/deployments/25` awaiting approval; check its
current status before retrying. Keep its release/history after testing.

`make e2e-test` retains a `shared-lifecycle-<run>` lifecycle and two
`shared-project-<run>` projects. The suite prints their editor, variables,
release and deployment links. On `/lifecycles`, tap the lifecycle card to open
its full page, then find **Shared variables** below **Promotion order**. Existing
lifecycles open the page instead of a settings modal on every screen size.
Open the lifecycle's **Shared variables** section
to add an unscoped value or an override for one of its stages. Secret values
show a mask; leaving an existing secret blank keeps its saved value.

Open the first project's Variables page: REGION shows **Project override**
with its lifecycle default, while the second project inherits the shared value.
Choose **Reset to inherited** in the first project to remove only its override.
Reset removes all local rows with that name and scope, including legacy
unscoped duplicates; other scopes and projects keep their values. The public
API supports the same action with `DELETE /api/v1/projects/{id}/variables/{varId}?reset=inherit`.
After removing a lifecycle stage, edit one of its retained variables: Save
must wait for an explicit **All stages** or current-stage selection. A blank
secret field still preserves the saved secret after choosing the scope.
Choose **Override**, enter a project value and save to recreate the example.
Global administrators manage shared values.
Project Maintainers can override their own values.
Viewers and Deployers see no write controls.
Unassigned projects inherit nothing.

The refreshed demo is `https://citadel.durp.loc:45465`, with data in
`tmp/demo.zU6HfZ` and its temporary certificate at `tls/cert.pem`.
Credentials are in that directory's `login.txt`. Stop only this demo with
`make demo-stop DEMO_DIR=/absolute/path/to/tmp/demo.zU6HfZ`.
Previous `tmp/demo.ugv3mx` and `tmp/demo.pX7hhv` histories are retained on disk.

The hands-on scope-change example is lifecycle
[`Live scope manual`](https://citadel.durp.loc:45465/lifecycles/6), project
[`Live scope manual`](https://citadel.durp.loc:45465/projects/24), and release
[`before-scope-edit`](https://citadel.durp.loc:45465/projects/24/releases/36).
Deployment [42](https://citadel.durp.loc:45465/deployments/42) prints
`LIVE=all-stages` before the shared edit. The same release then prints
`LIVE=unset` in prod in deployment
[43](https://citadel.durp.loc:45465/deployments/43), and `LIVE=dev-only` in dev in
deployment [44](https://citadel.durp.loc:45465/deployments/44).
The TOKEN output is redacted. Repeat by editing LIVE on the lifecycle page and
deploying release 36 to Live scope prod or Live scope dev, without refreshing it.
These examples create no schedules; all retained schedules remain disabled.

Both retained `shared-v1` releases contain only project-owned variables. Their
successful deployments use `shared-updated`, which the suite set after creating
the releases. Change a shared variable from All stages to dev, then deploy the
same release to another stage: the variable must be absent there. Deploy to dev:
its current value must appear. No release refresh is needed. Re-runs, rollbacks
and saved runbook versions also resolve current lifecycle variables when creating
a new execution. Queued and active executions retain their captured values.
Inspect the logs: the shared secret is redacted. To check
environment precedence, add a lifecycle REGION override for the stage; it wins
over an unscoped project override, while a project override for that same stage
wins over the lifecycle value. These examples have no enabled schedules.
Lifecycle assignment grants execution access to shared secrets.
Only global administrators can attach a lifecycle to a project.
Project administrators with global Maintainer permission can retain or remove an existing assignment.
As a Maintainer, create or update a project with a new lifecycle ID.
Confirm a 403 response without a project change.

## Step variable viewer (#142)

Run `make e2e-test` against the selected development instance.
The suite retains a project named `variable-viewer-<run>` and prints its Steps URL.
Use its project, lifecycle, environment, and saved step for these checks.

1. Open the retained project's **Steps** page.
2. Select **View Variables**.
3. Confirm separate configured and predefined groups.
4. Select the retained environment.
5. Confirm `REGION` resolves to the environment-specific lifecycle value.
6. Confirm its unscoped project value is overridden.
7. Search for `SECRET`.
8. Confirm the secret flag appears without a value.
9. Copy the name and reference into a scratch editor.
10. Confirm the clipboard contains a name or reference without the secret value.

Search for `DURPDEPLOY_ENVIRONMENT_NAME` and `DURPDEPLOY_ENVIRONMENT_ID`.
Confirm both predefined variables show available status, interpreter references, and the `variable_names` bypass explanation.
Confirm neither variable shows a secret flag or an authoring value.
Select another environment and repeat these checks.

The running suite also prints a retained environment identity project and two deployment links.
These deployments reuse the shared `dev` and `prod` environments.
Open each deployment and inspect its logs.
Confirm both attempts print the destination environment name and numeric ID.
Confirm both deployments use the same release.

Re-run a deployment after renaming its environment.
Confirm the new deployment prints the new name.
Confirm the original deployment logs keep the accepted name.
These examples have no schedules.

Run `TestDeploymentEnvironmentIdentityAPIE2E` with the `e2e,agentstaging` tags for the isolated execution matrix.
Set `DURPDEPLOY_AGENT_E2E_BINARY` to the pinned agent binary before that test.
Set `AGENT_TEST_SOCKET` to the selected runtime socket before that test.
Provide Bash, Python, and PowerShell on the test host.
The matrix covers all three interpreters on server containers, agent hosts, and agent containers.
It also covers automatic retries, renaming, legacy conflicts, and literal shell metacharacters.
The running-server suite verifies promotion with the same release in different environments.

Repeat these editor checks in **Add Step**, **Edit**, and fullscreen script mode:

1. Change the name, script, interpreter, timeout, retries, and variable selection without saving.
2. Select part of the script and scroll the editor.
3. Open **View Variables**.
4. Confirm references match Bash, PowerShell, or Python, according to the draft interpreter.
5. Confirm selected variables are available and other configured variables are excluded.
6. Close the viewer with **Close**, then repeat with Escape.
7. Confirm every draft field, script selection, scroll position, and parent dialog remains intact.
8. Confirm focus returns to the **View Variables** button.
9. Cancel the step form and confirm the saved step is unchanged.

Check a phone with its software keyboard open:

1. Focus **Search variable names**.
2. Scroll through results while the keyboard remains open.
3. Confirm the search, environment control, copy buttons, and Close button remain reachable.
4. Confirm there is no horizontal overflow.
5. Use Tab and Shift+Tab to verify focus stays in the viewer.
6. Use a screen reader to verify dialog labels, result counts, and copy announcements.

Confirm package and staging variables remain conditional without execution context.
Select the agent target and confirm approved-artifact injection is unsupported.
Inspect `GET /api/v1/projects/{id}/variables/available` with and without `environment_id`.
Repeat with a viewer token scoped to this project.
Confirm another project's endpoint is rejected.
Confirm an unrelated project's step ID returns `404`.

Automated API and browser checks use `TestStepVariablesAPIWebE2E` and `TestStepVariablesBrowserE2E`.
The browser regression includes desktop, phone, reduced-height, fullscreen, copy, draft-preservation, and retry cases.
Reduced-height emulation does not replace the physical keyboard and screen-reader checks above.

## Deployment notes in history

1. Create a deployment with an incident note, such as `incident-failure`.
2. Wait for the deployment to finish.
3. Select Re-run.
4. Confirm the request.
5. Wait for the re-run to finish.
6. Open Deployments or the project's Deployment history link.
7. Confirm the original card shows at most two lines of its incident note.
8. Confirm the re-run card shows `Re-run of #` with the original deployment ID.
9. Use Load more when the original record is on another page.
10. Confirm appended cards show their saved notes.
11. Repeat at phone and desktop widths with a long note containing line breaks and markup.
12. Confirm note previews use at most two lines and display markup as plain text.
13. Confirm deployments without notes have no empty Note field.
14. Open a card with a shortened note.
15. Confirm the deployment details show the complete note with its original line breaks.
16. Repeat with a Viewer assigned to the project.

Public deployment list endpoints include the same saved `note` values.
History does not change notes, deployment statuses, or project access.
Keep the incident and re-run records for manual checks.
These checks create no schedules.

## Project groups

Run `make e2e-test` against the running server.
Use the printed grouped-project and Ungrouped-project links.
The suite retains projects, groups, memberships, and a disposable group for repeated deletion checks.

1. As a global administrator, open `/project-groups`.
2. Select New Group and create a group with a unique name.
3. Open Group actions and select Rename group.
4. Select projects with their checkboxes and select Move to group.
5. Select a destination and confirm the move.
6. Use Select all to select editable projects on the current page.
7. Clear one checkbox and confirm Select all shows a mixed state.
8. Clear the selection and confirm the action toolbar disappears.
9. Change the group, search, or page and confirm the selection resets.
10. Use Group actions to delete the disposable group.
11. Confirm its projects remain accessible under Ungrouped.
12. If a move fails, read the completed count before you reload projects.

Moves run one project at a time.
Successful moves remain saved if a later move fails.
Each move checks current permissions and records its own audit event.

Repeat the browsing checks:

Group panels use faint tints and soft borders.
Project cards use two columns on wider screens and one column on phones.
Group counts show only projects on the current page.

1. Open `/projects`.
2. Select the group heading with Tab.
3. Press Enter to collapse or expand the group.
4. Confirm assistive technology reports the expanded state.
5. Repeat browsing at a viewport width of 375 pixels.
6. Select Filters to expand the mobile filter panel.
7. Search for part of a project name or description.
8. Select a group, Name A–Z, and Per page of 1.
9. Select Filter.
10. Follow Next and Previous.
11. Confirm the filters remain selected and the mobile Filters button shows Active.
12. Select Clear and confirm all filters and pagination reset.
13. Open Manage Groups and repeat the filter checks inside the modal.
14. At desktop widths, confirm the filter controls stay visible.

Projects and Manage Groups default to Name A–Z.
Clear restores this default.
Manage Groups keeps the Projects URL and filters behind the modal.
The modal keeps its size when you select another group.
The project list scrolls below the top Cancel and New Group controls.
The Projects page uses the Catppuccin Mocha text and accent colors in the Mocha theme.
Use New Group to create a group.
Use Cancel or Escape to close the modal.
Changes save when you apply them.
Cancel does not undo changes.
After a change, confirm the Projects list refreshes when you close the modal.

As a Viewer, browse the printed accessible project.
Expect no group-management or project-move controls.
Expect group counts to exclude inaccessible projects.
As a Maintainer, open Manage Groups to move authorized projects between visible groups.
Expect project permissions and deployment links to remain unchanged.

Use `GET /api/v1/project-groups` to inspect authorized groups and counts.

## Access groups (#57)

Keep this check distinct from catalog Project Groups above.
Catalog Project Groups organize `/projects` and grant no access.

1. As a global administrator, open `/admin/access-groups` and create two groups: `payments-team` and `ops-review`.
2. Add a local user to `payments-team` and assign `payments-team` to two projects with `deployer` and `maintainer` roles.
3. Add a direct `viewer` membership for the same user on the first project.
4. Open `/projects/{id}/edit` and call `GET /api/v1/projects/{id}/effective-members`.
5. Confirm that the user shows the highest active role and lists both the `direct` and `local_group` sources.
6. Confirm that an unassigned third project remains inaccessible through both web and API paths.
7. Remove the direct grant and confirm that group-derived access remains effective.
8. Add an exact OIDC mapping on `ops-review` and sign in with matching and non-matching provider groups.
9. Confirm that OIDC synchronization adds and removes only provider-managed memberships while keeping local memberships.
10. Disable or delete the OIDC mapping and confirm that synchronized access stops immediately.
11. Confirm that an open deployment log stream closes after removing the user's last active access source.
Open New Project and select an existing Group.
Save the project and confirm its group through `GET /api/v1/projects/{id}`.
Repeat with Ungrouped and confirm `group_id` is `null`.
Submit a duplicate project name and confirm the selected group and other fields remain.
Cancel the dialog and confirm no project was created.
Repeat these checks at desktop and phone widths.
Open `/projects/new` and confirm the same Group selector appears.

Use `POST /api/v1/projects` with `{"name":"grouped-example","group_id":12}` to create a grouped project.
Replace `12` with a visible group ID.
Omit `group_id` or send `null` to create an ungrouped project.
Expect invalid field types to return `400` and nonpositive IDs to return `422`.
Expect missing or inaccessible groups to return `404` without creating a project.

Use `PUT /api/v1/projects/{id}/group` with `{"group_id":null}` to clear an assignment.
Use `GET /api/v1/projects?group_id=0` to inspect Ungrouped projects.
Use the public Swagger UI for group CRUD and project search, sorting, filtering, and pagination.
Expect invalid names to return `422` and duplicate names to return `409`.
Expect inaccessible assignment destinations to return `404`.
Inspect `/admin/audit` for successful group and assignment changes.

## Empty deployment filters

1. Open Deployments for an account with deployment history.
2. Select a project and a status without matching deployments.
3. Select Filter.
4. Confirm `No deployments match these filters` appears beside a visible Clear link.
5. On a phone, keep the filter panel closed and select the nearby Clear link.
6. Confirm the deployment history returns and the filter fields reset.
7. Use Tab and Enter to activate Clear with the keyboard.
8. Repeat with an unmatched environment and date range.
9. Use an account without accessible deployment history.
10. Open Deployments without filters.
11. Confirm `No deployments yet.` appears.

The public `GET /api/v1/deployments` endpoint returns empty `items` and zero `total` for unmatched filters.
Clear removes the filters and preserves deployment records.
These checks create no schedules.

## Lifecycle stage ordering

Create a lifecycle and at least three disposable environments.
Call `POST /api/v1/lifecycles/{id}/stages` with an `environment_id` and `sort_order: 10`.
Expect `201` with position 10.
Add another environment with position 5.
Expect `201` with position 5, without renumbering position 10.
Add another environment without `sort_order`.
Expect position 11.
Zero and negative positions also append after the highest position.

Add a different environment at an occupied position.
Expect `409` with `sort_order` in the response and no stage change.
Add an environment that already belongs to the lifecycle.
Expect `409` with `environment_id` in the response and no stage change.
Conflicting stage updates also return `409`.

Open the lifecycle page and add an available environment through its form.
Expect an append after the highest position.
If another client adds the selected environment first, submit the stale form.
Expect the existing `400` validation response and no duplicate stage.
Reload the page to see the committed stage.

Call `POST /api/v1/lifecycles/{id}/stages/reorder` with every stage ID in `stage_ids`.
Expect consecutive positions from one in the requested sequence.
Expect each stage to keep its environment and approval requirement.
Expect `404` when the lifecycle does not exist.

Enable approval for one stage and disable approval for its neighbor.
Record their IDs, environments, positions, and approval requirements through `GET /api/v1/lifecycles/{id}`.
Use the browser move controls in both directions.
Expect only the two positions to swap, including gaps.
Repeat the API reorder and compare every field except `sort_order`.
Submit incomplete, duplicate, and foreign stage IDs.
Expect `400` without a stage change.

Move the protected stage first to make it eligible for execution.
As a Deployer, launch a release through `POST /api/v1/projects/{id}/deployments`.
Expect `pending_approval`.
As a Maintainer, launch a runbook through `POST /api/v1/projects/{id}/runbooks/{runbookId}/executions`.
Expect `pending_approval` in the execution details.
As an administrator, approve each execution and confirm success.
Repeat these execution checks after the API reorder.
Keep all schedules disabled during these checks.

Run the isolated backend and browser checks:

```bash
bash scripts/go_test.sh -tags=e2e -race -count=1 -run '^TestLifecycleStageOrderAPIWebE2E$' ./internal/handler
bash scripts/go_test.sh -race -count=1 -run '^TestLifecycleReorder' ./internal/repository
bash scripts/go_test.sh -tags=e2e -race -count=1 -run '^TestLifecycleReorder(Approval|Access)APIWebE2E$' ./internal/handler/api
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestLifecycleStageOrderBrowserE2E$' ./internal/handler/api
```

The backend checks cover reorder and append concurrency on SQLite, PostgreSQL, and SQL Server.
The rollback checks inject failures after temporary positions are written.

Retained #167 examples use [this lifecycle](https://durpdeploy-dev-828746a5d4d124bc2fbbc446.localhost:44567/lifecycles/2).
Inspect the [browser reorder project](https://durpdeploy-dev-828746a5d4d124bc2fbbc446.localhost:44567/projects/1) and [API reorder project](https://durpdeploy-dev-828746a5d4d124bc2fbbc446.localhost:44567/projects/2).
Both projects retain successful deployments and runbook executions after administrator approval.
Use `admin@durp.info` with password `password` on this isolated fixture.
Read `/home/user/.local/state/durpdeploy/security-167-retained/connection.json` for connection details.
Read its `qa/actions.json` and screenshots for the request and browser evidence.

Stop the retained fixture when manual checks are complete:

```bash
make dev-stack ACTION=down STATE=/home/user/.local/state/durpdeploy/security-167-retained
```

## Configured container process and thread limits

Start an isolated demo with `DURPDEPLOY_LIMITS_CONTAINER_PIDS=8` and `DURPDEPLOY_LIMITS_CONTAINER_HELPER_PIDS=8`.
Create a Python server step through the deployment API.
Use bounded process creation and thread creation with cleanup in `finally` blocks.
Expect the container PID controller to reject creation when its total reaches eight tasks.
Inspect the workload and staging helper with the selected runtime.
Expect `HostConfig.PidsLimit` to report eight for both containers.

Complete the deployment and confirm workload and helper removal.
Keep the project, release, deployment logs, and runbook available for manual review.
Restart with workload 160 and helper 48, then repeat the checks.
Expect the runtime limits and bounded creation to use the new values.
Expect startup to reject zero or negative PID settings.

Configure different PID limits on the server and the target agent.
Create an agent step through the deployment API.
Expect successful remote execution with the agent's local PID limits.

Run the focused API and runtime checks:

```bash
bash scripts/go_test.sh -tags=e2e -race -count=1 -timeout=5m -run '^TestConfigured(ContainerPIDs|PIDRemoteAdmission)APIE2E$' ./internal/handler/api
```

### Configured server container resources

Start an isolated server with `DURPDEPLOY_LIMITS_CONTAINER_TMPFS_BYTES=1048576`.
Set `DURPDEPLOY_LIMITS_CONTAINER_HELPER_CPUS=0.5` and `DURPDEPLOY_LIMITS_CONTAINER_HELPER_MEMORY_OVERHEAD_BYTES=8388608`.
Create a Python container step through `POST /api/v1/projects/{id}/steps`.
Read `/tmp` capacity with `os.statvfs('/tmp')`.
Expect 1048576 bytes for ordinary execution.
Fill a disposable `/tmp` file and expect `ENOSPC` at the configured capacity.
Remove that file before continuing.
Inspect the staging helper's CPU and memory controls through the runtime.
Expect 0.5 CPUs and memory equal to staging capacity plus 8388608 bytes.
Cancel the deployment through the API.
Confirm the `cancelled` status and removal of its containers and staging volumes.

Repeat with 134217728 temporary bytes, 1.5 helper CPUs, and 268435456 overhead bytes.
Repeat with an approval-generation step and expect the artifact download budget in addition to temporary bytes.
Deploy to a target agent with different container settings.
Confirm successful completion and cleanup under the agent's local limits.

Run the repeatable API acceptance tests:

```bash
bash scripts/go_test.sh -tags=e2e -race -count=1 -timeout=5m -run '^TestConfiguredContainer(Resources|ResourcesRemoteAdmission)APIE2E$' ./internal/handler/api
```

## Configured HTTP body limits

Start an isolated demo with `DURPDEPLOY_LIMITS_HTTP_JSON_BYTES=1024` and `DURPDEPLOY_LIMITS_HTTP_FORM_BYTES=2048`.
Set `DURPDEPLOY_LIMITS_HTTP_PASSWORD_FORM_BYTES=512` and `DURPDEPLOY_LIMITS_HTTP_REPOSITORY_FORM_BYTES=768`.
Send a valid project JSON request padded to exactly 1024 bytes.
Expect HTTP 201 and a new project.
Add one byte and send the request again.
Expect HTTP 413 without a new project or successful audit event.

Repeat the requests with chunked transfer encoding.
Repeat through `/api/lint`, public API health, and an API empty-body action.
Expect the configured JSON limit on each route.
Use the project creation form with a description longer than 2048 characters.
Expect rejection without a new project.
Shorten the description and submit again.

Repeat login and reauthentication at their configured password form boundary.
Expect existing 400 and 422 responses above that boundary.
Repeat package-repository changes at their separate form boundary.
Restart with larger limits and repeat the checks.
Keep all accepted projects available for manual review.

Run the focused configured API and browser checks:

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -timeout=5m -run '^TestConfigured(RequestBody(APIWeb|Browser|Isolation)|PasswordCompatibility)E2E$' ./internal/handler/api
```

## Configured HTTP timeouts

Start an isolated demo with `DURPDEPLOY_LIMITS_HTTP_READ_HEADER_TIMEOUT_SECONDS=1`.
Set `DURPDEPLOY_LIMITS_HTTP_READ_TIMEOUT_SECONDS=4`.
Send an incomplete HTTP request and leave the headers unfinished.
Expect the server to close the connection after approximately one second.
Restart with a three-second header timeout and repeat the check.
Finish the headers after one second and expect the request to complete.

Set `DURPDEPLOY_LIMITS_HTTP_STREAM_WRITE_TIMEOUT_SECONDS=1` and restart the server.
Open a deployment log stream through its API endpoint or deployment page.
Keep the stream quiet for more than one second, then run a step that emits output.
Expect the new output to arrive without a quiet-stream timeout.
A client that stops reading must still release a blocked event write within the configured deadline.

## API token usage telemetry

Create one token for repeated requests and keep another token unused.
Send concurrent authenticated requests to `GET /api/v1/users/me` with the first token.
Call `GET /api/v1/tokens` with an operator token.
Expect an approximate Unix-second `last_used_at` for the used token.
Expect no `last_used_at` field for the unused token.
Repeat requests within the configured reporting interval, which defaults to one minute.
Expect the recorded timestamp to remain unchanged during that interval.

Open `/settings/tokens` on desktop and phone.
Compare its last-used timestamp with the API response.
Open `/admin/tokens` on desktop and compare the same timestamp.
Revoke a disposable token through the API.
Expect its next authenticated request to return `401` immediately.
Keep the token records for repeated checks.

Usage recording is best effort.
Database errors or full telemetry capacity can delay or omit updates.
Authentication and stream revocation checks continue to read current credentials.

Use [startup configuration](configuration.md) to change telemetry limits before starting an isolated demo.
Set `DURPDEPLOY_LIMITS_TOKEN_TELEMETRY_INTERVAL_SECONDS=10` for a shorter reporting interval.
Repeat token requests after ten seconds and compare the recorded timestamp.
Expect a newer timestamp after the next completed usage write.

Set `DURPDEPLOY_LIMITS_TOKEN_TELEMETRY_CONCURRENCY` to change concurrent usage-write admission.
Set `DURPDEPLOY_LIMITS_TOKEN_TELEMETRY_WRITE_TIMEOUT_SECONDS` to change the independent database-write deadline.
Restart the demo after each configuration change.
Keep its token records and deployment history for repeated checks.

Run the focused checks:

```bash
bash scripts/go_test.sh -race -count=1 -run '^TestAPITokenTelemetryE2E$' ./internal/handler/api
bash scripts/go_test.sh -race -count=1 -run '^TestConfiguredTokenTelemetryE2E$' ./internal/handler/api
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestAPITokenTelemetryBrowserE2E$' ./internal/handler/api
bash scripts/go_test.sh -count=1 -run '^TestAPITokenUsageAcrossDatabases$' ./internal/repository
```

The API checks delay telemetry during request bursts and verify bounded work, deadlines, retry admission, and immediate stream revocation.
The backend checks verify minute boundaries, out-of-order observations, and revoked-token guards on SQLite, PostgreSQL, and SQL Server.
The backend fixtures set revocation state directly to isolate the telemetry update guard.

## Project panel batching

Open two projects that use the same environment.
Keep one successful deployment and at least six later failed attempts in the first project.
Keep newer successful deployments in the second project.
Open the first project list card and detail page.
Expect a failed status badge for the latest attempt.
Expect its older successful version in the detail table.
Expect no version from the second project in the first project panel.

Open a project without deployments.
Expect `No deployments yet` on its list card.
Expect empty environment rows on its detail page.
Repeat with both projects assigned to the same lifecycle.
Repeat as a viewer who has access to only the first project.
Expect the second project to remain hidden.

Call `GET /api/v1/projects/{id}/deployments?env_id={environmentId}`.
Compare the history order and successful deployment with the panel.
Update the environment name through `PUT /api/v1/environments/{id}`.
Reload the list and detail pages.
Expect the updated name in both panels.
Keep the projects, releases, and deployment history for repeated checks.

Run the isolated query-count, history, and browser checks:

```bash
bash scripts/go_test.sh -tags=e2e -race -count=1 -run '^TestProjectPanel(Batch|Scope)APIWebE2E$' ./internal/handler/api
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestProjectPanelScopeBrowserE2E$' ./internal/handler/api
bash scripts/go_test.sh -count=1 -run '^Test(ProjectEnvironmentDeploymentHistory|ProjectPanelBatchEmpty)$' ./internal/repository
```

The query-count check increases project and environment counts within one batch.
The backend checks compare batched results with individual history queries on SQLite, PostgreSQL, and SQL Server.
The backend checks also exercise bind limits and inspect query plans.
These checks use disposable databases and do not change retained examples.

## Deployment panel database failures

Open a project with an environment and no deployments.
Expect an empty deployment history with a successful page response.
Repeat with a lifecycle assigned to the project.
Call `GET /api/v1/projects/{id}/deployments?env_id={environmentId}`.
Expect `200` with an empty `items` array and `total: 0`.

Run the isolated failure checks:

```bash
bash scripts/go_test.sh -tags=e2e -race -count=1 -run '^TestProjectPanelFailureAPIWebE2E$' ./internal/handler/api
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestProjectPanelFailureBrowserE2E$' ./internal/handler/api
```

The checks fail each panel query independently.
Expect `500` from the project list and detail pages during each storage failure.
Expect successful empty pages after storage recovers.
The checks also verify storage failures through the public deployment history API.
These checks use disposable databases and do not change retained examples.

## API token format

Run the focused token and stream checks:

```bash
bash scripts/go_test.sh -race -count=1 -run '^Test(HashApiToken|MintApiToken|ApiTokenMiddleware|ApiTokenFormat)' ./internal/auth
bash scripts/go_test.sh -race -count=1 -run '^Test(HTTPStreams|OpenLogStreams|StreamAccess)' ./cmd/server
bash scripts/go_test.sh -tags=e2e -race -count=1 -run '^TestTokenFormatAPIWebE2E$' ./internal/handler/api
```

Send malformed bearer tokens to `/api/v1/users/me`, a deployment log stream, and a deployment event stream.
Check short values, wrong lengths, and nonhexadecimal suffixes.
Expect HTTP 401 with the existing JSON error envelope before a credential lookup.
Use a complete minted token and confirm normal API access.
Revoke the token through the public API and confirm subsequent requests fail.
Check that an independent browser session still opens Projects.
Confirm open-stream revocation and membership checks still close unauthorized connections.
Keep retained test identities and history. Leave schedules disabled.

## Browser framing policy

Run the isolated HTTP and browser checks:

```bash
bash scripts/go_test.sh -race -count=1 -run '^TestBrowserFramingHTTP$' ./internal/server
bash scripts/go_test.sh -tags=e2e -race -count=1 -run '^TestFramingPolicyAPIWebE2E$' ./internal/handler/api
DURPDEPLOY_CONTAINER_RUNTIME=podman bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestFramingPolicyBrowserE2E$' ./internal/handler/api
```

For a retained authenticated instance, open Projects as a top-level page.
Expect normal navigation and Viewer read access.
Follow a navigation link and confirm that HTMX updates the page without a document reload.
Open Login and confirm that the form remains usable.

Embed Projects in a parent page from the same origin.
Expect the authenticated page to render inside the frame.
Repeat from another port on the same host, then from another site.
Expect both cross-origin frames to fail with a `frame-ancestors` browser diagnostic.
Repeat with Login as the framed page.
Expect the cross-origin login frame to fail.
Check the framed request to distinguish framing enforcement from cookie exclusion.
The same-site request must include its session cookie before the browser blocks rendering.

Repeat requests through the supported Caddy proxy.
Expect one `Content-Security-Policy: frame-ancestors 'self'` header and one `X-Frame-Options: SAMEORIGIN` header.
Check successful pages, login, redirects, errors, HTMX responses, and authenticated API responses.
Expect existing status codes, JSON bodies, authentication, and CSRF checks to remain unchanged.
Keep retained examples and test identities. Leave schedules disabled.

## Proxy request body limits

Run the actual Caddy regression with a local Linux container engine:

```bash
bash scripts/go_test.sh -tags=e2e -race -count=1 -timeout=5m \
  -run '^TestProxyBodyAPIWebE2E$' ./internal/handler/api
```

The demo and development proxies use `scripts/https_proxy_config.sh`.
LAN demos send `Strict-Transport-Security: max-age=86400` without subdomain coverage or preload registration.
Loopback demos and development proxies omit this header.
The bootstrap proxy suppresses `Alt-Svc` until the launcher discovers the published port.
The final proxy advertises that public port, while its internal listener remains `:8443`.
The override preserves HTTP/3 configuration and existing port publications.
Run `make demo-test` for bootstrap, final configuration, and loopback policy checks.
Run `TestDemoProxyHeadersAPIWebE2E` with the `e2e` tag for real-proxy HTTP/1.1 and HTTP/2 header checks.
Set `DEMO_HOSTNAME` and run `make demo` to verify the LAN port mapping.
Use its certificate with `curl --cacert` to inspect `/login`, authenticated `/projects`, and authenticated `/api/v1/projects`.
Expect one HSTS header and one `Alt-Svc` header containing the published HTTPS port.
Compare the final `tls/Caddyfile` with the running Caddy configuration and the runtime port mapping.
Keep schedules disabled and retain the demo examples after verification.
Read [browser security](security.md#browser-framing) before testing HSTS or replacing certificates.
Set the same `DEMO_HOSTNAME` when you replace the proxy with `make demo-refresh-full DEMO_DIR=/absolute/demo/path`.
Restart the development server to load changed proxy settings.
The transport waits one second for a backend continue response before sending a body with `Expect: 100-continue`.
This permits early backend rejections without an upload race.
The application retains its 4 MiB JSON and 16 MiB form limits.

Compare direct and proxied TLS requests at each limit and one byte above it.
Use HTTP/1.1 and HTTP/2, with and without `Expect: 100-continue`.
Confirm the negotiated HTTP version for each request.
Expect valid boundary requests to succeed.
Expect oversized API requests to return `413` with `{"error":"Request body too large"}`.
Expect oversized web forms to return `413` with `Request body too large`.
Confirm rejected requests create no project and add no successful mutation audit record.
After each rejection, request `/healthz` and expect `200`.
Keep retained examples and test identities. Leave schedules disabled.

## Large log export costs

The export iterator reads at most 256 rows per batch.
It closes each database cursor before calling the output function.
A starting ID watermark excludes later log inserts.
The computed sort and OFFSET reads repeat for each batch.

Local samples used commit `b321dca5`, Go 1.26.9, and migrated SQLite with one connection and WAL.
The Linux x86_64 host had 16 logical CPUs.
Each log line contained 256 bytes, with mixed unscoped, global-sequence, and step-attempt rows.
Three sequential iterator samples followed seeding without a database cache flush.
Timing excluded seeding and reference queries.
It included row hashing, connection checks, and heap sampling after each 256 callbacks.
Performance samples used a normal build. Separate correctness checks used race detection.

| Log rows | Line payload | Inferred page reads | Iterator elapsed range | Median cumulative Go allocation |
| --- | --- | --- | --- | --- |
| 1,024 | 0.25 MiB | 5 | 0.011–0.012 s | 0.68 MiB |
| 8,192 | 2 MiB | 33 | 0.568–0.602 s | 5.41 MiB |
| 32,768 | 8 MiB | 129 | 10.969–11.248 s | 21.63 MiB |

Page counts follow the existing loop, including its final empty read for these exact batch multiples.
They exclude the watermark and HTTP metadata queries.
First callbacks arrived within 1.90–22.84 ms across these samples.
SQLite query plans used a temporary B-tree for the computed ordering.
Cumulative allocation measures all allocated Go bytes, rather than simultaneously retained memory.
Sampled Go heap growth ranged from 0.68 to 3.04 MiB above each starting value.
These samples do not bound process memory, database workspace, or operating-system caches.

Authenticated downloads used one administrator and one assigned viewer on the same host.
Each role downloaded each volume once through the API and once through the web route.
Timing covered the HTTP request through complete body reading, before evidence-file writing.
All four downloads per volume matched the independent single-query reference bytes and ordering.

| Log rows | Download bytes | API elapsed range | Web route elapsed range |
| --- | --- | --- | --- |
| 1,024 | 294,025 | 0.013–0.020 s | 0.019–0.020 s |
| 8,192 | 2,351,241 | 0.571–0.578 s | 0.580–0.589 s |
| 32,768 | 9,404,553 | 10.922–10.952 s | 11.022–11.042 s |

Larger local exports cost more than proportional row growth in this sample.
These results establish no production limit, latency guarantee, or performance estimate for another database engine.
Cross-backend correctness checks covered 600 mixed rows on SQLite, PostgreSQL, and SQL Server.
They preserved ordering across batches, watermark exclusion, callback failures, cancellation, and cursor release.
The SQL Server checks executed the unchanged iterator through its query rewriter.
This baseline proposes no query replacement.

Repeat the measurements before changing export queries:

1. Use an isolated deployment and the target database engine.
2. Record software identity, row count, line sizes, scope distribution, concurrency, hardware, and cache conditions.
3. Separate seeding and reference-query costs from export timing.
4. Record complete download time, first-row delay, output bytes, allocation totals, and peak memory separately.
5. Count page queries separately from metadata and watermark queries.
6. Compare the complete output with an independent ordering reference.
7. Confirm that later inserts remain outside the starting watermark.
8. Confirm that callbacks, cancelled requests, and failed writes release database connections.
9. Run the same ordering checks through the SQL Server adapter.
10. Retain the deployment, logs, requests, and measurement settings. Keep schedules disabled.

Run the focused iterator and export checks:

```bash
bash scripts/go_test.sh -race -count=1 -timeout=3m \
  -run '^TestDeploymentLogIteration' ./internal/repository
bash scripts/go_test.sh -race -count=1 -timeout=3m \
  -run '^TestTextLogExport(Cancellation|WriteFailure)$' ./internal/handler
bash scripts/go_test.sh -tags=e2e -race -count=1 -timeout=3m \
  -run '^TestTextLogExportAPIWebE2E$' ./internal/handler/api
```

## Remote step polling capacity

The runner checks each active remote step every 250 ms.
Each check reads one run list containing the selected agents.
Agent fan-out increases row processing and transfer accounting within that check.

Local samples used commit `daeb7e11`, Go 1.26.9, race detection, and migrated SQLite with one database connection.
The Linux x86_64 host had 16 logical CPUs.
Simulated agents isolated runner database work from agent transport and heartbeat costs.
Each steady measurement window lasted approximately three seconds.
Counts include only `ListRemoteStepRunsForRunner` calls during that window.

| Active remote steps | Agents per step | List queries | Approximate queries per second | Approximate agent rows per second |
| --- | --- | --- | --- | --- |
| 1 | 1 | 12 | 4 | 4 |
| 1 | 8 | 12 | 4 | 32 |
| 8 | 1 | 96 | 32 | 32 |
| 8 | 8 | 96 | 32 | 256 |

Row rates use the fixed agent count per returned run list.
All targeted run rows reached `cancel_requested` within 2.18–36.45 ms across these fixtures.
Controller timings cover the cancellation signal and database request transition.
Deployments remained running throughout a controlled 300 ms cleanup acknowledgment delay.
Per-fixture maximum completion delays after acknowledgment ranged from 66.52 to 179.72 ms.

Three public API samples used a real pinned agent over mTLS on the same host.
The agent version was `v0.1.2-0.20261017113854-411042912a65`.
A task-owned script marker confirmed execution before cancellation.
Terminal status checks used a nominal 50 ms interval, plus request and recording overhead.

| Delay after script readiness | Cancellation API response | Cancellation to agent acknowledgment | Cancellation to observed terminal status | Acknowledgment to terminal visibility |
| --- | --- | --- | --- | --- |
| 0 ms | 11.5 ms | 10.113 s | 10.271 s | 158 ms |
| 300 ms | 26.2 ms | 9.766 s | 9.929 s | 162 ms |
| 900 ms | 19.1 ms | 9.210 s | 9.457 s | 247 ms |

All three deployments became `cancelled` after agent acknowledgment and confirmed staging cleanup.
These short local samples depend on request timing, instrumentation, and database load.
Use deployment-specific load and latency targets before proposing an interval or notification change.

Repeat the measurements before changing polling:

1. Use a disposable project, immutable release, and isolated agent.
2. Record database engine, software identity, concurrency, fan-out, hardware, and sample duration.
3. Count matching queries with database statistics or a temporary `db.DBTX.QueryContext` recorder.
4. Measure agent polls, heartbeats, authentication, transfers, and other database work separately.
5. Record cancellation requests, successful agent acknowledgments, terminal visibility, and the observation interval.
6. Confirm that deployment completion waits for cleanup acknowledgment.
7. Confirm that staging transfer time does not consume execution timeout.
8. Confirm that unacknowledged cleanup prevents normal completion.
9. Retain deployments and logs. Leave schedules disabled.

Run the focused cancellation contracts:

```bash
bash scripts/go_test.sh -race -count=1 -timeout=3m \
  -run '^Test(ControllerCancel.*|RunnerRequestsCancellationBeforeTimeoutFailure.*|RunnerPreservesOriginalFailureWhileCancellingSiblings)$' \
  ./internal/runner
```

Run the public API timeout checks with the selected engine and a staging-capable agent binary:

```bash
AGENT_TEST_SOCKET="unix://${XDG_RUNTIME_DIR}/podman/podman.sock" \
DURPDEPLOY_AGENT_E2E_BINARY=/absolute/path/durpdeploy-agent \
bash scripts/go_test.sh -tags 'e2e agentstaging' -race -count=1 \
  -timeout=5m -run '^TestDeploymentStagingTransferPausesStepTimeoutAPIE2E$' \
  ./internal/agentserver
```

## Native Windows environment collisions

Native Windows execution remains future platform work.
See the [agent prerequisite](agents.md#native-windows-environment-prerequisite) and [Windows platform issue](https://github.com/DeveloperDurp/DurpDeploy/issues/72).
The following checks apply when implementing that capability.
They do not describe a current Windows execution guarantee.

Before enabling Windows targets, test the effective variable set after exact-name overrides and selections.
Use safe marker values for these checks.
This matrix covers name collisions. Existing reserved-name restrictions still apply.

| Variable setup | Future Windows target | Unix target |
| --- | --- | --- |
| Global `PATH` and global `Path` | Reject before dispatch | Preserve both names |
| Global `PATH` and selected environment `Path` | Reject before dispatch | Preserve both names |
| Global `PATH` and selected environment `PATH` | Keep the environment override | Keep the environment override |
| Global `PATH` and another environment's `Path` | Ignore the unselected value | Ignore the unselected value |

Repeat with case-colliding names confined to one selected environment.
Repeat through API and web variable editing, immutable releases, and reruns.
Confirm that rejection precedes agent dispatch and script execution.
Confirm that collision errors expose no variable values or secrets.
Repeat across Linux and Windows servers without changing target-specific results.
Repeat with each supported Windows interpreter and host execution mode.
Confirm that Unix targets preserve distinct names and existing reserved-name protections.
Retain the projects, releases, deployments, and safe error examples.
Keep schedules disabled.

## Legacy environment preflight

Run the isolated execution checks with the matching agent binary:

```bash
AGENT_TEST_SOCKET=unix:///run/user/1000/podman/podman.sock \
  DURPDEPLOY_AGENT_E2E_BINARY=/absolute/path/to/agent \
  bash scripts/go_test.sh -tags 'e2e agentstaging' -race -count=1 \
  -run '^TestDeploymentEnvironmentPreflightAPIE2E$' ./internal/agentserver
```

The check creates valid variables through the public API, then injects legacy entries into release snapshots.
Expect malformed names and NUL values to fail before the script starts.
Expect the deployment log to report `invalid execution environment` without private values.
Expect selected variables, environment overrides, empty values, multiline values, and secret masking to remain valid.
The isolated check does not change retained examples or enable schedules.

For a retained legacy failure, open the deployment page and expand Deployment messages.
Expect the validation error and a failed deployment status.
For a retained valid deployment, expand its step logs.
Expect successful script output and redacted secret values.
Keep the projects, environments, releases, and deployment history for repeated checks.
## Stale-form permission navigation (V02)

Use a disposable project with a release, environment, and Maintainer test account.
Keep the deployment history empty before this check.
Use the same account in two browser tabs.

1. In the first tab, open the project Edit dialog.
2. Enter an unsaved description.
3. In the second tab, open the project and select Deploy.
4. Select a release and environment.
5. With a separate administrator session, change the account's project role to Viewer.
6. Submit both stale forms.
7. Expect error messages, a retained description draft, and no deployment.
8. Reload the deployment page.
9. Select Go back and record the URL and page.
10. If the denial repeats, select Go back again.
11. Restore the project role to Maintainer.
12. Repeat with the global role changed to Viewer.
13. Submit the stale forms and expect the login page.
14. Confirm that the saved description and deployment history remain unchanged.
15. Restore both roles to Maintainer.
16. Sign in again and reopen the project editor.
17. Enter the description again and save it.
18. Confirm the saved description through the API.

The verified sequence adds two deployment-form history entries when release selection reloads the page.
The first Go back revisits `/projects/{id}/deploy` and repeats the denial.
The second Go back reaches `/projects/{id}`.
A fresh denial with one deployment-form history entry reaches the project after one Go back.
These checks did not reproduce a persistent navigation loop.

Call `POST /api/v1/projects/{id}/deployments` with the Viewer token and valid release and environment IDs.
Expect `403`.
Call `GET /api/v1/projects/{id}/deployments` with an administrator token.
Expect `total: 0`.
Keep the project, release, environment, account, and deployment history available for repeat checks.

Run the isolated browser and API regression:

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestStaleFormBackBrowserE2E$' ./internal/handler/api
```

## Browser Back after a confirmed re-run (V03)

Use a disposable project with one completed deployment.
Record its ID and the project deployment count through `GET /api/v1/projects/{id}/deployments`.

1. Open the completed deployment in the browser.
2. Select Re-run and dismiss the confirmation.
3. Confirm that the API deployment count has not changed.
4. Select Re-run again and accept once.
5. Wait for the new deployment to complete.
6. Record its ID and confirm that the count increased by one.
7. Confirm that its note identifies the original deployment.
8. Use browser Back and confirm that the original deployment opens.
9. Confirm that the API count has not changed.
10. Use browser Forward and confirm that the re-run opens.
11. Reload the re-run detail.
12. Confirm that the API count has not changed after either action.
13. Confirm that the original deployment logs have not changed.

The verified sequence retains exactly the original deployment and one confirmed re-run.
Browser history traversal and detail reload do not create another execution.
Keep both deployments, their logs, the project, release, and environment available for repeat checks.

Run the isolated browser and API checks:

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 -run '^TestRerunInputs(APIWeb|Browser)E2E$' ./internal/handler/api
```

## Device, certificate, and passkey checks (V04)

Use an isolated HTTPS instance and disposable accounts for these checks.
Use a browser profile that contains no personal credentials.
Keep certificate exceptions disabled.
Trust a test CA only in that isolated profile.
Do not change the system trust store.

1. Open the HTTPS login page before trusting its CA.
2. Expect an untrusted-certificate error.
3. Trust the CA in the isolated profile and reload the matching hostname.
4. Expect the login page without a certificate warning.
5. Call `GET /api/v1/healthz` from that page and expect `200` with `{"ok":true}`.
6. Open the same server through a hostname absent from the certificate.
7. Expect a TLS failure and record its exact error.
8. Sign in with a disposable account and open Security.
9. Reauthenticate and select Add passkey.
10. Complete registration and select Verify passkey.
11. Confirm that ten recovery codes appear without recording their values.
12. Select Continue and sign in again with the password.
13. Confirm that the MFA page appears without a final `session` cookie.
14. Select Use a passkey and complete its assertion.
15. Confirm that the dashboard opens.
16. Confirm that the final session cookie has `Secure`, `HttpOnly`, and `SameSite=Lax`.

Record each device and security result separately.
The isolated Chromium check passed with a trusted test CA and a CTAP2 virtual authenticator.
The untrusted CA failed with `ERR_CERT_AUTHORITY_INVALID`.
The wrong-host request failed with `ERR_SSL_PROTOCOL_ERROR` because the proxy rejected TLS first.
That result does not independently prove browser hostname validation.
These checks do not establish production certificate trust or physical authenticator behavior.

Physical-phone keyboard behavior remains pending because device access is disabled in this environment.
Orca is installed, but no controlled browser session was available to measure spoken announcements.
Screen-reader announcements remain pending.

When suitable tools are available, repeat these checks on a physical phone and with a screen reader.
Check keyboard overlap, focused-field visibility, form submission, validation announcements, toast announcements, and focus after navigation.
Record the device, operating system, browser, screen reader, action, expected result, and observed result.
Keep each unmeasured result pending.

## Database TLS policy

Use a disposable database when changing TLS settings for this check.
Keep the matching application encryption key.
See [connection settings](deploy.md#database-tls-and-permitted-exceptions) for PostgreSQL and SQL Server options.

1. Configure verified TLS with the trusted CA and matching database hostname.
2. Start the application.
3. Call `GET /api/v1/admin/database-security` with an administrator bearer token.
4. Expect `policy: tls_verified` without a `warning` field.
5. Create a disposable project through the API.
6. Confirm that the project appears in the project list.
7. Stop the disposable application.
8. Configure an incorrect CA or hostname.
9. Start the application and expect certificate validation to fail.
10. Restore the correct settings before continuing.

To check the supported exceptions, repeat startup with unverified TLS or plaintext settings.
Expect a `database transport security warning` in the startup log.
Expect `tls_unverified` or `plaintext_allowed` with a `warning` in the administrator API response.
The application must still permit the disposable project operation.
The warning must omit credentials, database addresses, and certificate paths.
The API reports configured policy, not the encryption of each live connection.
The public health endpoints must not expose this information.
Anonymous API access returns `401`.
Viewer and deployer tokens return `403`.

Run the isolated native checks with the local runtime socket:

```bash
DOCKER_HOST=unix:///run/user/1000/podman/podman.sock \
  DURPDEPLOY_TLS_BACKEND=postgres make database-tls-test
DOCKER_HOST=unix:///run/user/1000/podman/podman.sock \
  DURPDEPLOY_TLS_BACKEND=mssql make database-tls-test
```

These isolated checks remove their disposable databases and certificates.
They do not modify retained demo projects or enable schedules.

## Split default credential redaction

Use synthetic credentials for these checks.
Do not configure the synthetic values as secret variables.
Default patterns must detect the credentials independently.

Run the authenticated remote-ingress regression:

```bash
bash scripts/go_test.sh -race -count=1 \
  -run '^TestSplitCredentialRedactionAPIWebE2E$' ./internal/agentserver
```

The test sends `0Bea` and `rer synthetic-proof\n` in separate authenticated requests.
It also checks GitHub, AWS, and all three Slack prefixes.
The first request must not persist or broadcast the unfinished credential.
The continuation must produce `0[REDACTED]`, with the authenticated agent attribution.
Current and legacy claims retain ordering, replay handling, and encrypted pending buffers.
Public API logs, pagination, exports, live streams, replay streams, and web routes must contain no credential value.

Run the browser regression:

```bash
bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 \
  -timeout=4m -run '^TestDeploymentStepLogsBrowserE2E$' ./internal/handler/api
```

For a retained example, create a Bash step in the thread-owned development stack.
Print each synthetic credential with a leading digit.
Split the Bearer prefix across two writes, then end each credential with a newline.
Open the deployment page while the step runs.
Expand its log panel.
Expect six `0[REDACTED]` markers and no synthetic credential values.
Reload the page and repeat the check at desktop and phone widths.
Read the same deployment through the authenticated API and its SSE endpoint.
Keep the project, release, environment, and deployment for manual review.

The bounded `FuzzDefaultPatternStreaming` target covers this default-pattern regression.

```bash
bash scripts/go_test.sh -run '^$' -fuzz '^FuzzDefaultPatternStreaming$' \
  -fuzztime=30s -parallel=1 ./internal/logscrub
```

Issue #48 retains its independent `FuzzScrubberStreaming` target and discovery corpus `4bfe6d6a4ac85117`.
After this fix merges, run that corpus against the merged revision.
An earlier stacked integration requires separate approval.
The invalid-byte alias oracle associated with `3e1a1c989b26e560` is outside this regression.

## Configured artifact download budget

Use the retained `artifact-download/lower-r2` and `artifact-download/higher-r2` fixtures under `.opencode/optimization-roadmap/resource-config/`.
Read each fixture's private `manual/credentials.json` for its generated login.
Open `http://localhost:58111/projects/1/package-repository` for the 1024-byte instance.
Test version `large`.
Expect the ZIP validation error because the package contains 1697 bytes.
Test version `fast`.
Expect successful validation with a 161-byte ZIP.

Open `http://localhost:59979/projects/1/package-repository` for the 2048-byte instance.
Test version `large`.
Expect successful validation of the same package.
Repeat both requests through `POST /api/v1/projects/1/package-repository/test` with an administrator bearer token.
Expect `502` for the lower budget and `200` for the higher budget.
Inspect `GET /api/v1/admin/resource-config` for the captured `artifact.download_bytes` value.
Keep both servers and their private HTTPS upstream running for manual review.

The automated API check also accepts a prefixed ZIP above the old 300 MiB ceiling.
Unit checks cover exact boundaries, streaming bodies, private-file cleanup, and extraction above that ceiling.
The server and agent each enforce their local download budgets.
Other artifact, staging, and execution budgets remain separate.

## Configured artifact safety budgets

Use the retained fixtures under `.opencode/optimization-roadmap/resource-config/artifact-safety/`.
Read each fixture's private `manual/credentials.json` for its generated login.
Open `/projects/1/package-repository` on each instance.
Test version `large` through the form or `POST /api/v1/projects/1/package-repository/test`.
The fixture ZIP contains two entries, four staging nodes, and 64 extracted bytes.

| Budget | Lower instance | Higher instance | Values |
| --- | --- | --- | --- |
| Extracted bytes | `http://localhost:37883` | `http://localhost:46273` | 63 and 64 bytes |
| ZIP entries | `http://localhost:49711` | `http://localhost:39255` | 1 and 2 entries |
| Staging nodes | `http://localhost:44333` | `http://localhost:39111` | 3 and 4 nodes |
| Metadata reads | `http://localhost:52099` | `http://localhost:38059` | 1 and 8192 bytes |

Expect a visible ZIP validation error on each lower-budget instance.
Expect API status `422` on each lower-budget instance.
Expect successful validation and API status `200` on each higher-budget instance.
Inspect `GET /api/v1/admin/resource-config` to confirm each captured policy.
Keep the servers and private HTTPS fixture running for review.

Automated checks also execute the package through a real server container with a custom policy.
They inspect the artifact helper memory limit and Docker volume capacity.
Approval checks reject a three-entry context under two nodes and accept it under three nodes.
The approval test cancels the accepted deployment and confirms its terminal state.
The resume test lowers the node budget before approval and expects failure without a downstream attempt.
The same test verifies successful resume with a matching budget and preserves stored hashes and encrypted chunks.
Raised-limit unit checks exceed the previous byte, entry, node, and metadata defaults.
The server and agent each enforce their local package safety budgets.

## Captured default step timeout

These retained instances use the configured default timeout for saved zero-timeout steps.
The server preserves explicit positive timeouts and stored release snapshots.

| Default | Retained example | Expected result |
| --- | --- | --- |
| 3 seconds | `http://localhost:47961/deployments/1` | The four-second script times out and fails. |
| 6 seconds | `http://localhost:56657/deployments/1` | The same four-second script succeeds. |
| 600 seconds | `http://localhost:40747/deployments/1` | A zero-timeout step uses the raised default and succeeds. |
| Explicit 12 seconds | `http://localhost:47961/deployments/2` | The four-second script succeeds despite the three-second default. |

Keep the credentials private in `.opencode/optimization-roadmap/resource-config/execution/default-<seconds>/credentials.json`.
Open the retained project from each deployment.
Create another deployment from the retained release and environment.
Expect the same terminal status and confirmed cleanup.
Inspect the failed local deployment log for `timed out after 3s`.

Open a step form and inspect the timeout field.
Confirm that its label says `0 = configured default`.
Save a zero timeout and confirm that the API still returns zero.
Inspect `GET /api/v1/admin/resource-config` to confirm the captured default.
Change startup configuration only after stopping the owned instance and confirming workload cleanup.
Restart the server to apply the new default.

The three-second instance overrides a six-second YAML value through its environment variable.
The six-second instance uses YAML without that environment override.
The 600-second instance uses the environment variable without an execution YAML section.
The automated API test also checks unchanged deployment snapshot timeouts and removal of owned containers and volumes.
The repository test rejects queueing, direct claims, and both payload claim paths before encryption.
## Captured retry and timeout maxima

These retained instances use the same startup limits for forms, APIs, snapshots, and execution.

| Policy | Retained example | Expected result |
| --- | --- | --- |
| Zero retries, 3 seconds | `http://localhost:52333/deployments/1` | The failing script runs once. |
| 11 retries, 172800 seconds | `http://localhost:60467/deployments/1` | The failing script runs 12 times. |
| Zero step values | `/deployments/2` on either instance | The script succeeds with one attempt and the captured default timeout. |

Keep credentials private in `.opencode/optimization-roadmap/resource-config/execution-validation/<lower-or-higher>/credentials.json`.
Open `/projects/1/steps-page` on each instance.
Edit the step and enter a timeout or retry count above its policy maximum.
Save the form and expect browser validation to keep it open.
Enter values within the policy and save again.
Inspect the step through `GET /api/v1/projects/1/steps`.
Confirm that the API returns the saved values.

Open `/projects/1/runbooks/1/edit` and edit its step.
Repeat the boundary check for the timeout and retry fields.
Send excessive values through the step API and expect HTTP 400.
Send excessive runbook values and expect HTTP 422.
Confirm that rejected updates preserve the saved step and runbook.

Inspect `GET /api/v1/admin/resource-config` to confirm the captured execution policy.
The lower instance overrides higher YAML maxima through environment variables.
The higher instance uses YAML without those environment overrides.
Create another deployment from the retained first release and environment.
Count `execution-attempt` log lines and expect one or 12 attempts.
Confirm that the runtime removes the owned containers and volumes after completion.

If you lower a maximum, expect incompatible saved releases and runbook versions to fail validation before execution.
Correct the project step and refresh its release through the API or web form.
Expect refresh to replace the release steps while preserving existing deployment snapshots.
With maximum retries `9007199254740993`, create a runbook through the API with that exact retry count.
Open its editor and create another version without changing the step.
Read that version through the API and confirm that `max_retries` remains `9007199254740993`.
Use `http://localhost:44355/projects/1/runbooks/1` for the retained exact-retry example.
Use releases `refresh-api` and `refresh-web` in the same project for the refresh recovery examples.
The server now uses a three-second maximum. Deployment #1 retains its original 600-second timeout and two retries.
Keep that instance's credentials private in `.opencode/optimization-roadmap/resource-config/execution-validation/r2/precision/credentials.json`.
The automated checks also cover schedules, retries, project-template application, frozen snapshots, overflow, and remote compatibility.
The agent checks received steps against its local limits.

## Captured staging payload and entry budgets

Use these retained examples for the server staging configuration.
Keep credentials private under `.opencode/optimization-roadmap/resource-config/staging-payload/<instance>/credentials.json`.

| Instance | Retained example | Expected result |
| --- | --- | --- |
| `lower` | `http://localhost:46579/deployments/2` | A 24-byte approval context exceeds the 23-byte budget and fails. |
| `exact` | `http://localhost:42595/deployments/3` | The 24-byte context with three entries reaches approval before test cancellation. |
| `exact` after restart | `http://localhost:42595/deployments/4` | The saved context exceeds the new two-entry budget and fails before downstream execution. |
| `raised` | `http://localhost:37639/deployments/1` | The script confirms filesystem capacity for 536875008 payload bytes and 20001 entries. |

Inspect `GET /api/v1/admin/resource-config` with an admin token.
Confirm the captured `staging.payload_bytes` and `staging.entries` values.
The lower instance overrides a 24-byte YAML value with a 23-byte environment variable.
The other instances use YAML values.
The exact instance now uses two entries because the restart test lowered its policy.

Open the retained deployment and inspect its step logs.
Expect a policy diagnostic when saved approval context exceeds the current budget.
Confirm that the downstream step has no running attempt after rejection.
Confirm that the runtime removes owned workload containers, staging helpers, and staging volumes.
Keep deployment history, release snapshots, approval data, and test identities.

Open the retained project and select Deploy to repeat the check through the web form.
Select its `staging-1` release and matching environment.
Expect the lower instance to fail and the raised instance to succeed.
With two entries, the exact instance rejects its three-file generation script.
To repeat exact acceptance, restore three entries after stopping the owned server and confirming workload cleanup.
Restart the server and deploy again.
Expect approval at 24 payload bytes and three entries.
Cancel the review after checking it.

The focused API tests cover both deployment surfaces, exact boundaries, current-policy restore, preserved encrypted data, and cleanup.
Repository tests verify that remote queueing and claims accept independently configured agents.
Each process applies its local staging budgets.

## Captured staging archive budgets

Use these retained examples for the server archive configuration.
Keep credentials private under `.opencode/optimization-roadmap/resource-config/staging-archive/<instance>/credentials.json`.

| Instance | Retained example | Expected result |
| --- | --- | --- |
| `lower` | `http://localhost:37035/deployments/3` | The web deployment fails because its 4096-byte context exceeds the 4095-byte archive budget. |
| `exact` | `http://localhost:45291/deployments/3` | The 4096-byte context reaches approval before test cancellation. |
| `exact` after restart | `http://localhost:45291/deployments/4` | Approval returns `409` after the budget decreases to 4095 bytes. Test cancellation follows. |
| `raised` | `http://localhost:48111/deployments/1` | The capacity probe succeeds with a 570426368-byte archive budget above the historical ceiling. |

Inspect `GET /api/v1/admin/resource-config` with an admin token.
Confirm `staging.archive_bytes` and the associated payload and entry budgets.
The lower instance overrides a 4096-byte YAML archive value with a 4095-byte environment variable.
The exact instance now uses 4095 archive bytes because the restart test lowered its budget.

Open the lower project and select Deploy.
Select release `staging-1` and its matching environment.
Expect capture to fail before the downstream step starts.
Open the raised project and repeat its capacity probe.
Expect a successful deployment and confirmed workload cleanup.

To repeat exact acceptance, stop the owned exact server after confirming workload cleanup.
Set `limits.staging.archive_bytes` to `4096` in its `startup.yaml` file.
Restart that server and deploy release `staging-1` in project #2.
Expect approval at exactly 4096 archive bytes, 24 payload bytes, and three entries.
Cancel the deployment after checking approval.

To repeat restart rejection, retain a pending approval at 4096 bytes.
Stop the owned server after confirming workload cleanup.
Lower its archive budget to 4095 bytes and restart it.
Submit approval through the API or web page.
For API approval, expect `409`.
For web approval, expect a `303` redirect with `artifact_decision=conflict`.
Expect an unchanged approval state and no downstream execution.
Raise the budget or cancel the deployment before making another plan.

The focused tests cover oversized uploads, canonical archive growth, sparse archives above the historical ceiling, and bounded merged output.
Database checks cover SQLite, PostgreSQL, SQL Server, preserved hashes and chunks, foreign keys, and guarded rollback.
Rollback refuses saved sizes above the historical ceiling and preserves the current schema and data.

## Captured aggregate merge budgets

Use these retained two-agent examples for the server merge settings.
Keep credentials private under `.opencode/optimization-roadmap/resource-config/merge/<instance>/state.json`.
Keep each instance's database, server identity, agent identities, and logs in the same directory.

| Instance | Retained deployment | Expected result |
| --- | --- | --- |
| `bytes` | `http://127.0.0.1:33939/deployments/1` | Aggregate input is 5120 bytes. The 5119-byte budget rejects the merge. |
| `entries` | `http://127.0.0.1:38377/deployments/1` | Two entry visits exceed the one-visit budget. |
| `outputs` | `http://127.0.0.1:42297/deployments/1` | Two outputs exceed the one-output budget. |
| `exact` | `http://127.0.0.1:40779/deployments/1` | The merge succeeds at exactly 5120 bytes, two visits, and two outputs. |
| `raised` | `http://127.0.0.1:44901/deployments/1` | The same deployment succeeds with budgets above all three historical defaults. |

Inspect `GET /api/v1/admin/resource-config` with the retained admin token.
Confirm the captured `merge.archive_bytes`, `merge.entry_visits`, and `merge.agent_outputs` values.
The bytes instance overrides a 5120-byte YAML value with a 5119-byte environment value.
The other instances use YAML values.

Sign in with the generated login from the instance's private `state.json` file.
Open project #1 and select Deploy.
Select release `merge-1` and environment `Merge budget <instance>`.
Expect the three lower budgets to fail before the Merge consumer step starts.
Expect the exact and raised budgets to succeed with `merged-downstream-ok` in their logs.
Confirm `GET /api/v1/deployments/<id>/staging` returns an empty array after completion.
Confirm both agent staging directories are empty and the runtime retains no owned workload containers or staging volumes.

Create the instance's `stop` file to stop only that fixture and its two agents.
Keep its database, identity files, logs, requests, and deployment history.
The automated checks also cover raised ceilings, cumulative visits, cancellation, invalid startup ranges, and preflight rejection before decryption.

## Credential expiry and rotation

Use synthetic credentials for these checks.
Retain the projects, releases, runbook versions, and deployment history after testing.
Keep schedules disabled.

1. Create `ROTATING_TOKEN` with `POST /api/v1/projects/{id}/credentials` and a nonempty `value`.
2. Create two releases and one runbook version with that secret.
3. Create an environment override and an unrelated project secret with the same name.
4. Open **More → Credentials** in the project sub-navigation bar.
5. Select **Edit credential** and set an expiry date within 30 days.
6. Select **Save** with the replacement field empty.
7. Confirm `due_soon` status and an unchanged secret.
8. Set a past expiry date and confirm `expired` status.
9. Select **Save** without a replacement and confirm that the secret and last rotation time stay unchanged.
10. Enter a replacement and a future expiry date.
11. Select **Save** and confirm success and an updated last rotation time.
12. Deploy both earlier releases and execute the earlier runbook version.
13. Confirm that each execution receives the replacement.
14. Confirm that the environment override and unrelated project keep their values.
15. Confirm that queued deployments and pending approvals keep their captured variables.
16. Re-run a deployment and confirm that it captures the replacement.
17. Submit an earlier `revision` through the API and confirm `409` without changes.
18. Confirm that API responses, forms, logs, and audit details contain no credential values.

For shared lifecycle secrets, repeat rotation through the lifecycle **Credentials** page.
Confirm that new executions of earlier releases use the replacement.
Confirm that project overrides keep their independent values.

For package credentials, remove an authenticated source after creating a pinned release.
Rotate its retained credential without activating the source.
Deploy the earlier release and confirm authenticated package download.
Confirm that its version and checksum remain pinned.

As a Viewer or Deployer, confirm that rotation controls are absent and writes receive permission denial.
As a scoped Maintainer, confirm project rotation and denial of shared lifecycle administration.
Check the forms at 375-pixel and 1280-pixel viewport widths.

Create an ordinary secret through the Variables page.
Confirm that the Credentials page does not list it.
Open **New credential or enroll secret** and enroll that secret individually.
Confirm that its value stays masked and its Variables row disappears.
Repeat these steps for a shared lifecycle secret.
Confirm that existing secrets with dates also require enrollment.

Open the project overview after setting a past credential expiry date.
Confirm that the banner reports the expired credential and links to Credentials.
Set a date within 30 days and confirm the warning count.
Confirm that applicable inherited credentials appear and overridden shared credentials do not appear.
Use an account without lifecycle administration access and confirm that shared management controls are absent.

Create a disposable credential through the dedicated page.
Select **Delete credential** and confirm deletion on its dedicated page.
Confirm that release snapshots and execution history remain available.
Recreate the disposable example for manual checks.

Run the automated checks:

```bash
bash scripts/go_test.sh -run '^TestCredential' ./internal/repository
bash scripts/go_test.sh -tags=e2e -run '^TestCredential' ./internal/handler/api
DURPDEPLOY_CONTAINER_RUNTIME=podman bash scripts/ci_browser_shard.sh -- \
  bash scripts/go_test.sh -tags=e2e,packagebrowser \
  -run '^TestCredential' ./internal/handler/api
```

## Public static assets

Use the thread stack URL from its `connection.json` file.
Request `/static/`, `/static/css/`, and `/static/swagger-ui/` without authentication.
Expect HTTP 404 for each request.
Repeat directory requests without the final slash.
Expect HTTP 404 without a redirect.
Request `/static/css/tailwind.min.css` and `/static/js/app.bundle.js`.
Expect HTTP 200 and `Cache-Control: no-cache`.
Use the versioned asset URLs from the login page.
Expect immutable caching and an ETag.
Send the ETag with `If-None-Match` and expect HTTP 304.
Replace the version query with `v=old-build` and expect HTTP 404 with `Cache-Control: no-store`.
Open the dashboard, projects, environments, and `/api/swagger/` in a browser.
Confirm that styles and scripts load.
These checks create no records or schedules.

## JSON media types and missing project parents

Send an authenticated JSON-body request with `Content-Type: application/json; charset=utf-8`.
Expect the endpoint's normal success response.
Repeat the request without `Content-Type`, with `text/plain`, and with a malformed media type.
Expect HTTP 415 without a record change.
Send an empty-body control action without `Content-Type`.
Expect the action's normal response.

Request variables, steps, runbooks, and project templates for a missing project with a global administrator token.
Expect HTTP 404 for each list.
Repeat with non-administrator global tokens and expect HTTP 404.
Scoped tokens retain HTTP 403 for projects outside their selection.

Run the isolated API contract and parser checks:

```bash
bash scripts/go_test.sh -tags=e2e -run '^TestAPIConsistencyE2E$' ./internal/handler/api
bash scripts/go_test.sh -run '^TestReadJSONContentType' ./internal/handler
```

Run `make e2e-test` against the thread stack for retained API and browser examples.
The media-type checks create and remove a disposable environment.
Repeat the request with a new disposable name to check creation manually.
Delete that disposable environment after the check.
These checks do not create schedules.

## Security consistency checks

Use the thread stack URL from its `connection.json` file.
Sign in with an administrator account.
Create a project with the browser session and a valid CSRF token.
Expect HTTP 303 and a retained project.
Repeat the request with a missing, shortened, or incorrect CSRF token.
Expect HTTP 403 and no new project.
Send a valid `X-CSRF-Token` header without a form token.
Expect HTTP 303 and a retained project.
Send an incorrect form token with a valid header token.
Expect HTTP 403 because the form token takes precedence.

Request `GET /api/v1/admin/stats` with an administrator bearer token.
Compare `users`, `projects`, and `deployments` with the retained example counts.
Repeat the request with a viewer bearer token.
Expect HTTP 403.
Poll with a paired agent.
Inspect its fleet details through the public API.
Compare its heartbeat timestamp with the database clock.
Confirm that artifact generation, approval, download, and staging transfer still complete.
Retain the projects and deployment history for manual review.
These checks do not require schedules.
Keep existing test schedules disabled.

## API token lookup failures

Run the isolated authentication and HTTP regression checks:

```bash
bash scripts/go_test.sh -run '^TestApiTokenMiddleware' ./internal/auth
bash scripts/go_test.sh -tags=e2e -run '^TestToken(InfrastructureAPIE2E|FormatAPIWebE2E)$' ./internal/handler/api
```

The infrastructure check holds an exclusive SQLite lock in a test-owned database.
Valid tokens receive HTTP 503 with `{"error":"internal server error"}` during the lock.
The same tokens succeed after the check releases the lock.
Unknown, revoked, expired, and invalid-scope tokens retain HTTP 401.
The checks do not change a running server or create schedules.

## Restart recovery diagnostics (#196)

### Log ordering and paging

Read `GET /api/v1/deployments/{id}/logs` repeatedly after execution stops.
Expect the same row IDs in the same order.
Unscoped rows appear first by `created_at` descending, then persisted ID descending.
Legacy remote rows follow in producer sequence order.
Scoped step rows follow by `created_at` descending, then persisted ID descending.

Add `?limit=100` to the full-list route.
Expect the same complete array, including more than 100 rows when available.
Use `/logs/page` for configured row and byte limits.
Expect increasing persisted IDs within each page.
Pass `next_before` as `?before=ID` for the preceding page.
Expect an exclusive cursor, no duplicate rows, and zero `next_before` at the oldest page.

### Restart during a local step

Use an owned isolated stack for this check.
Keep retained examples outside the thread teardown registration.
Do not kill a shared demo or production server.

Create a local Bash step through `POST /api/v1/projects/{id}/steps`.
Use a supported container image and a script that prints a marker before `sleep 300`.
Create a release and deploy it through the public API.
Wait for the marker through `GET /api/v1/deployments/{id}/logs/page`.
Confirm that the owned workload container is running.

Kill only the recorded app container with `podman kill --signal=KILL APP`.
Start that container with `podman start APP`.
Read `GET /api/v1/deployments/{id}` after startup.
Expect `failed` after confirmed local cleanup.
Expect the note to contain `Reconciled after server restart: local container cleanup confirmed.`
Expect existing operator note text to remain.

Expect the same reason in deployment logs and one server warning for that transition.
Expect the warning to include `deployment_id`, `status`, and `reason`.
Confirm that the owned workload container was removed.
Restart the app again and confirm that it adds no duplicate event.

If cleanup fails, expect `cleanup_unconfirmed` and an unconfirmed cleanup reason.
Confirm that retries remain blocked until cleanup succeeds.
Do not remove runtime or database state to bypass that block.

The retained issue 196 example is [deployment 4](https://durpdeploy-dev-813cb2a2b60c9dd050f31194.localhost:33601/deployments/4).
Its state directory is `/home/user/.local/state/durpdeploy/issue196-retained-20261109`.
Read `connection.json` for its certificate and runtime resources.
Read the private `issue196-credentials.json` file for its generated test login.
This fixture has no schedules.
Use the retained release to repeat deployment before restarting the app.

Stop it with `make dev-stack ACTION=down STATE=/home/user/.local/state/durpdeploy/issue196-retained-20261109`.

The retained probe also attempted a 70 MiB write to ordinary workload `/tmp`.
The write failed at the default 64 MiB bound.
Supervisor mounts and host-mode scripts have separate resource boundaries.

## Shared step-template visibility

Use the [retained template history](https://durpdeploy-dev-6e1846d6a3a5f78336ddf8fa.localhost:41067/templates/1/history) for manual review.
The retained destination project is `/projects/2` on that instance.
Read `.local/evidence/184/private-live.json` in the task worktree for fixture credentials.
The separate stack state is `/home/user/.local/state/durpdeploy/retained-184-20261109`.
Stop it with `make dev-stack ACTION=down STATE=/home/user/.local/state/durpdeploy/retained-184-20261109`.

Use two disposable projects named Shared template source and Shared template destination.
Retain both projects and the saved template after these checks.
Keep all schedules disabled.

1. As a source Maintainer, create a step with a harmless marker and a secret-variable reference.
2. Select **Save Template** for that step.
3. Edit the saved template and change the harmless marker.
4. As a viewer without source-project membership, open `/templates`.
5. Open the saved template history and expand **View full script** for both versions.
6. Confirm that both markers and the variable reference remain readable.
7. Repeat the history check with a phone viewport.
8. With a global viewer token, request `/api/v1/templates`, `/api/v1/templates/{id}`, and `/api/v1/templates/{id}/history`.
9. Confirm that the API returns full scripts and saved execution settings.
10. With destination membership, request `/api/v1/projects/{id}/templates-picker` with the global viewer token.
11. Confirm that the picker returns the shared definition.
12. Repeat those API reads with a project-scoped token.
13. Confirm that each shared-template request returns `403`.
14. Preview `/api/v1/projects/{id}/template-library/http-health-check` with the scoped token.
15. Confirm that the curated preview returns `200` for an authorized destination project.
16. Remove the original author's source-project membership.
17. Confirm that shared template detail and history reads remain available.
18. As a destination Maintainer, insert the shared template into that project.
19. Confirm that a viewer or Deployer cannot insert it.

Saved step templates have no source-project ownership boundary.
Whole-project templates retain their separate source-project membership controls.
Script literals remain readable without deployment-log redaction, including earlier versions and copies.
Use harmless markers instead of real secret values for this check.
Use **Enable** on a schedule only when you intend to run its deployment or runbook.

## Prometheus metrics

Use an administrator account and an administrator API token for these checks.

1. Request `GET /metrics` on the main HTTP listener without authentication.
2. Confirm that the server returns `404`.
3. Request `GET /api/v1/admin/metrics/settings` with the administrator token.
4. Confirm that `enabled` is `false` on a fresh instance with no dedicated listener configured.
5. Request `GET /api/v1/admin/metrics` with the administrator token and confirm that it returns `404`.
6. Open `/admin/metrics` in the browser as an administrator.
7. Enable **Enable Prometheus metrics exposition** and select **Save settings**.
8. Confirm that the status badge changes to **Enabled** and persists across a reload.
9. Request `GET /api/v1/admin/metrics` with the administrator token.
10. Confirm that the server returns `200` with `durpdeploy_build_info`, `durpdeploy_http_requests_total`, `durpdeploy_deployments_active`, `durpdeploy_agents`, and `go_sql_open_connections`.
11. Repeat the `/admin/metrics` and `/api/v1/admin/metrics` requests as a non-admin user and confirm `403`.
12. Open `/admin/audit` and confirm an `update_metrics_settings` audit entry exists.
13. Disable metrics again on `/admin/metrics` and confirm `GET /api/v1/admin/metrics` returns `404`.

## Single-step retry for failed deployments

This workflow covers SQLite, PostgreSQL, and SQL Server backends with server containers and remote agents.
Retain the project, release, failed source deployment, and successful child retry after verification.
Keep all schedules disabled after testing.

1. Create a project with three digest-pinned steps: step A succeeds, step B succeeds, and step C fails once.
2. Clear **Requires staging files from earlier steps** on step C (`requires_previous_staging: false`).
3. Create a release and deploy it to an environment.
4. Confirm that steps A and B succeed, step C fails, and the deployment status is `failed`.
5. Edit a project variable or rotate a credential after the failure.
6. Select **Retry step** beside **Failed** on step C with the step logs closed.
7. Confirm that the server redirects to a new child deployment linked to the failed source deployment.
8. Confirm that steps A and B show `Skipped (outside retry)` and do not run again.
9. Confirm that step C runs with the original variable capture and succeeds.
10. Return to the source deployment and confirm that its `failed` status and logs remain unchanged.
11. Confirm that the **Step retries** table lists the child deployment with its status and sequence number.
12. Repeat the retry request through `POST /api/v1/deployments/{id}/steps/2/retry` with an `Idempotency-Key` header.
13. Confirm that a concurrent duplicate retry returns `409` while the child deployment is active.
14. Repeat with a step that reads a file from an earlier step and then fails.
15. Retry the failed step and confirm that it receives the original file content.
16. After the 24-hour retention period, confirm that a new retry of the dependent step returns `422`.
17. Confirm that retrying a container step with a floating tag, a runbook execution, or an artifact-gated suffix returns `422`.
18. Confirm that a viewer cannot see **Retry step** and receives `403` on the API endpoint.
19. Open `/admin/audit` and confirm a `retry_deployment_step` event records the source, child, step index, and actor.
20. Repeat with Step 1 failing (and Step 2 failing with a Step 3 excluded by step selection) and confirm that retrying the failed step runs all following scheduled steps while keeping earlier steps skipped as `outside_retry` and excluded steps skipped as `operator_excluded`.

## Deployment step selection

Use a project with at least three ordered steps in a retained release.
Set `requires_previous_staging` to `false` on Step 3 and leave Step 2 at the default `true`.
Keep all schedules disabled.

1. Request `GET /api/v1/projects/{id}/releases/{relId}` and copy `steps_snapshot_sha256`.
2. Send `POST /api/v1/projects/{id}/deployments` without `selection` and confirm that all steps execute.
3. Send `POST /api/v1/projects/{id}/deployments` with `selection` containing `snapshot_sha256` and `step_indices: [0, 2]`.
4. Confirm that Step 1 and Step 3 execute in order and Step 2 does not run.
5. Read `GET /api/v1/deployments/{id}` and confirm `step_selection.partial` is `true` and Step 2 has `skip_reason: "operator_excluded"`.
6. Send `POST /api/v1/projects/{id}/deployments` with `step_indices: [1]` and confirm `422` because Step 2 requires earlier staging.
7. Send `POST /api/v1/projects/{id}/deployments` with `selection: null`, empty `step_indices`, duplicates, out-of-range indices, or a wrong `snapshot_sha256`.
8. Confirm `422` for invalid selections and `409` for a stale or cross-release `snapshot_sha256`.
9. Edit the project steps or refresh the release, then call `POST /api/v1/deployments/{id}/redeploy` on the partial deployment.
10. Confirm that the re-run preserves the original frozen steps and the original partial selection.
11. Open `/projects/{id}/deploy?release_id={relId}` as a Deployer.
12. Confirm that all release steps appear checked by default with dependency explanations and a live summary.
13. Uncheck Step 2, confirm the summary shows Step 2 excluded, and submit the form.
14. Open the resulting deployment detail page and confirm Step 2 displays **Skipped (excluded)** without output.
15. Open `/admin/audit` as an administrator and confirm `create_deployment` records `step_selection` without scripts or secret values.
16. Repeat step selection against a project with an artifact approval step and confirm partial selection inside the protected segment returns `422`.
17. Repeat against a viewer account and confirm the deploy form and deployment API reject writes.

To check refresh conflicts, open the deploy form and exclude a step.
Add a project step and refresh the release in another tab.
Submit the original deploy form.
Confirm that every step appears unchecked, including the new step.
Submit without selecting steps and confirm `422`.
Select the steps you want to run and submit again.

To check rollback, deploy all steps of the first release.
Deploy a subset of the same release, then deploy a different release.
Open the rollback confirmation from the latest deployment.
Confirm that the rollback target is the first full deployment.

## Git-backed ArgoCD configuration and workloads

Use a project with at least one DurpDeploy-managed ArgoCD package target.
Keep existing external ArgoCD Applications outside this workflow.

1. Open **Project Settings** (`/projects/{id}/edit`) and expand **Git**.
2. As a Project Administrator, save an HTTPS Git repository, branch, and optional credentials.
3. Confirm that **HTTPS credentials** reports `(saved)` and never exposes the password in HTML or API output.
4. Commit `.durpdeploy/argocd.yaml` and workload YAML or a Helm chart to the branch.
5. Select **Check Git Now** and then **Refresh Git Status**.
6. Confirm that **Pending Git Preview** shows target `manifest_path` changes, file diffs, and workload inspections.
7. Confirm that Kubernetes Secret manifests show a redaction notice instead of Secret values.
8. Select **Confirm replacements and removals** and then **Approve Git Revision**.
9. Confirm that the applied commit SHA appears and the target `manifest_path` updates.
10. Open **More → ArgoCD** and confirm that the **Project Git source** card links back to **Project Settings → Git**.
11. Create a release and confirm its provenance records the repository URL and applied commit SHA.
12. Push a newer commit to the configured Git branch.
13. Open **New Release** and wait for the new commit to appear under **Git changes**.
14. Select **Approve and import this Git commit with this release**.
15. If the form requests confirmation, select **Confirm replacing manual edits or removed steps/workloads**.
16. Create the release and confirm that its provenance records the new commit SHA.
17. Deploy the earlier release and confirm that it uses the earlier commit SHA.
18. Edit a target `manifest_path` manually and select **Refresh Git Status** under **Project Settings → Git**.
19. Confirm that the ArgoCD drift warning appears under **Git**.
20. Open **Export → Export ZIP** and confirm the archive contains `.durpdeploy/argocd.yaml` and workloads.
21. Open **Export → Push to Git repository**, enter a new branch name, and submit.
22. Confirm that DurpDeploy pushes the branch and returns any auto-created merge request link.
23. Sign in as a Viewer and confirm that **Git** hides all write controls and redacts workload diffs.
24. As a Project Administrator, select **Disconnect Git** and confirm existing targets, releases, and history remain intact.

## Deployment windows

Use an isolated test environment and a project with a working script release.
Use server local time for all checks.

1. As a global administrator, open `/environments/{id}/deployment-windows`.
2. Select **Custom windows**.
3. Select only tomorrow's weekday.
4. Enter `09:00` to `17:00`.
5. Select **Save windows**.
6. As a Deployer, deploy the release to this environment.
7. Check the deployment list and detail page for **Waiting for deployment window** and the next opening.
8. Check that `GET /api/v1/deployments/{id}/status` returns `queued` and a future `window_opens_at`.
9. Confirm that Viewers and Deployers cannot edit windows or use **Run now**.
10. As a Deployer, select **Actions** > **Cancel deployment** in the deployment list.
11. Confirm the cancellation and check that the status changes to `cancelled`.
12. Request another deployment.
13. As a Maintainer, select **More** > **Deployment windows** in the project.
14. Select **Edit** for the test environment.
15. Save **Unrestricted**.
16. Confirm that the queued deployment starts automatically.
17. Save **Inherit environment default** for that environment.
18. Request another deployment.
19. As a global administrator, select **Actions** > **Run now** on the held deployment.
20. Confirm that the deployment starts once.
21. Check `/admin/audit` for `deployment_window_run_now`.

Repeat the request with a stage that requires approval.
Confirm that the status stays `pending_approval` until approval.
Approve the deployment while the window is closed.
Confirm that the deployment waits for the next opening.
Set a one-minute environment window that starts two minutes from now.
Confirm that the deployment starts automatically during the window.
If the deployment is still running when the window closes, confirm that it continues.
Restore the test environment to **Unrestricted**.

## Stage 1 auto-deployment

Use a lifecycle with at least two stages and two assigned scripted projects.

1. Sign in as a global administrator and open the lifecycle detail page (`/lifecycles/{id}`).
2. Confirm that stage 1 shows the **On new release** checkbox under **Auto-deploy** and stage 2 shows **Stage 1 only**.
3. Select **On new release** on stage 1 and confirm the checkbox remains checked after reload.
4. Try to move stage 1 down or stage 2 up and confirm the UI blocks the reorder with an error message.
5. Open the first assigned project and confirm the **Auto-deploy** badge shows the stage 1 environment name.
6. Create a new release from **Releases → New Release** or `POST /api/v1/projects/{id}/releases`.
7. Confirm that a deployment to stage 1 starts automatically with note `Auto-deployed on release creation`.
8. Repeat the same `POST /api/v1/projects/{id}/releases` request with the same `Idempotency-Key` and confirm no second deployment appears.
9. Enable **Requires approval** on stage 1, create another release, and confirm the auto-triggered deployment enters `pending_approval`.
10. Open **Edit Project** (`/projects/{id}/edit`) on the second project and select **Disable automatic deployments for this project**.
11. Save the project, confirm the project page shows **Auto-deploy disabled**, and create a new release.
12. Confirm that no deployment starts automatically for the opted-out project.
13. Open `/admin/audit` as an administrator and confirm `auto_deploy_release` entries appear for the auto-triggered deployments.
14. Sign in as a Viewer and confirm lifecycle and project pages hide the write controls and reject writes.

## Execute-only API tokens

Use a project with a saved diagnostic runbook version, an existing release, and an eligible environment.

1. Sign in as a Maintainer or administrator and open **API tokens** (`/settings/tokens`).
2. Create a token with **Scope** set to **Execute only**, **Execution coverage** set to **Pinned runbook versions**, a future **Expires at (UTC)** value, and one pinned runbook version and environment grant.
3. Copy the plaintext token once and confirm the token table shows the pinned runbook label and expiry timestamp.
4. Call `GET /api/v1/execute-grants` with the execute token and confirm only safe grant metadata appears without scripts or variables.
5. Call `POST /api/v1/projects/{id}/runbooks/{runbookId}/executions` with the approved `environment_id` and `version_id` and confirm `201` without a backing `deployment_id`.
6. Call `GET /api/v1/projects/{id}/runbook-executions/{executionId}` and `/logs` and confirm execution status and logs are returned.
7. Confirm that omitting `version_id` returns `422`, and selecting another version or environment, reading `/steps` or `/variables`, reading `/deployments/{backingId}`, or calling `/api/v1/tokens` returns `403` or `404`.
8. Call `POST .../cancel` on an active token-owned execution and `POST .../retry` on a completed token-owned execution and confirm both succeed.
9. Create a second execute-only token with **Execution coverage** set to **Selected projects** (or **All accessible projects**) and **Project deployments** enabled.
10. Call `GET /api/v1/execute-grants/projects/{id}/releases`, start a deployment with `POST /api/v1/projects/{id}/deployments`, poll `/deployments/{id}/status`, stream logs, cancel, and retry the token-owned deployment.
11. Revoke the token in `/settings/tokens` or `/admin/tokens` and confirm subsequent requests return `401` and active log streams terminate.
