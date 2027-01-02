---
name: durpdeploy
description: Operate a running DurpDeploy instance with durpdeployctl, with direct HTTP API calls as a fallback. Covers authentication, project authoring, releases, deployment status, logs, cancellation, approvals, and verification. Not for contributing DurpDeploy source code (see its AGENTS.md).
metadata:
  audience: agents operating a running DurpDeploy server
---

# Operating DurpDeploy

## Choose the client

Prefer [durpdeployctl](https://gitlab.durp.info/durfy/apps/durpdeployctl) for remote operations.
Read its README for installation and its command help for supported flags.
Use `durpdeployctl --help` and the selected command's `--help` before an unfamiliar operation.
Check compatibility with the target server before using a command.
Use the direct HTTP API when the CLI is unavailable or lacks the required operation or server fields.
The endpoint sections below document this fallback and the server rules that apply to both clients.
Keep the same instance, identity, token scope, and approval requirements when changing clients.
Do not switch clients to bypass authorization or validation failures.
After an uncertain write, inspect server state before any retry through either client.
A lost response or timeout does not prove that the server rejected the write.

Send `Content-Type: application/json` to JSON-body endpoints under `/api/v1`.
Valid media-type parameters, including `charset=utf-8`, remain accepted.
Missing, malformed, or non-JSON media types return `415` before mutation.
Empty-body control actions do not require this header.
Missing project parents return `404` from variable, step, runbook, and project-template lists after authorization checks.
Scoped tokens still receive `403` for projects outside their selection.

## ArgoCD project connections

As a global administrator, register an instance at `POST /api/v1/admin/argocd/instances`.
Set `trust_invalid_cert` to `true` to enroll the endpoint's presented certificate without supplying `ca`.
Send `name`, `token`, an HTTPS `url`, and optional `ca`.
Read the credential ID from `GET /api/v1/admin/argocd/instances/{id}` before creating grants.
List cluster names with `GET /api/v1/admin/argocd/instances/{id}/clusters?credential_id={credential_id}`.
Use `POST /api/v1/admin/argocd/instances/{id}/grants` to authorize each project and environment.
Send `project_id`, `environment_id`, `credential_id`, and the exact `application` identity and destination.
If the Application is outside `argocd`, set `application.namespace`.
Set `application.destination.name` and `application.destination.namespace` to use a registered cluster.
Read the selected name from `cluster_name` in the grant response.

Use an unscoped global administrator token to authorize and save with `new_target`.
Send it to `PUT /api/v1/projects/{id}/argocd/application` or `/connection`.
Set `instance_id`, `credential_id`, and `application` inside `new_target`.
Use `application.destination.name` to select the registered cluster.
The successful save creates the grant and binds it to the project environment.
To use an approved grant, send its ID as `instance_target_id`.

Use `/api/v1/projects/{id}/argocd` to list the project's targets.
Add `?environment_id={id}` to read a selected Application and destination namespace.
Read `application.resources` for managed resources.
Follow each optional `children` array to inspect owned resources in the destination namespace.
For Pods, read `status` and `ready` when available.
If `application.tree_incomplete` is true, the response can omit child resources.
Use only managed resources for detail requests.

Use `GET /deployments/{resourceName}?environment_id={id}` to inspect a Kubernetes Deployment listed in the Application.
Read rollout counts, container images and ports, conditions, and the Deployment's pods from the response.
Use `GET /resources?environment_id={id}&group={group}&kind={kind}&name={name}` to inspect other resources listed in the Application.
Omit `group` for core Kubernetes resources such as Services and ConfigMaps.
Read live resource details from `component`.
ConfigMaps and Secrets expose key names only.
As a Maintainer, use `GET /resources/manifest?environment_id={id}&group={group}&kind={kind}&name={name}` to compare YAML.
Read `live_yaml`, `desired_yaml`, and `diff` from `comparison`.
An empty YAML string means that side has no resource.
The diff shows visible changes that ArgoCD reports as drift.
If `diff_unavailable` is true, inspect the live and desired YAML.
Secret and ConfigMap values are masked in both versions and the diff.
ArgoCD performs synchronization through an existing source or a frozen package source.
Save a separate connection for each DurpDeploy `environment_id` inside the same project.
Keep the same release ID when promoting through lifecycle stages.
For a package, deploy the same frozen package generation successfully to the previous stage before promotion.
Changing the connection binding or unlinking permanently invalidates unsubmitted requests.
Restoring the previous binding does not restore those requests.
Do not substitute a weaker lifecycle stage to bypass approval.
Read `GET /instances` to find the grants available for this project.
Use `PUT /connection` with `instance_target_id`, `environment_id`, and `revision` to select a grant.
Use `GET /connection` to read redacted metadata and the current connection revision.
Use `POST /applications?environment_id={id}` with `instance_target_id` to check the granted existing Application.
Maintainers must configure connections.
If certificate verification fails, check the custom CA certificate and server name.
Certificate verification failures return `422`.
If an Application is not readable, check its identity and scoped token permissions.

Read `connection.source_mode` before preparing a deployment.
For `existing_source`, read `GET /sync-plan` before creating a sync request.
Send `release_id`, `environment_id`, `connection_revision`, `fingerprint`, and `revisions` to `POST /sync`.
Use the plan's top-level `fingerprint`, not `snapshot.fingerprint`, for the request proof.
Fetch a new plan after changing, unlinking, or reconnecting the connection.
Send `Idempotency-Key` to prevent duplicate API submissions.
Deployment approval and environment verification still apply.
DurpDeploy release scripts do not run.
ArgoCD can run Application hooks.
Pruning remains disabled.

For `package`, send `instance_target_id`, `environment_id`, `revision`, and `manifest_path` to `PUT /application`.
Use a grant with a new Application name for the first deployment.
Read `GET /application` for redacted settings and the private source URL.
Use the existing ZIP package repository and a release for its package version.
For a Helm package, set `manifest_path` to the folder containing `Chart.yaml`.
Reference non-secret variables in its `values.yaml` with `${NAME}`.
Use the existing Helm value path as the name of a non-secret project variable.
Send `{"name":"image.tag","value":"1.2.3"}` to `POST /api/v1/projects/{id}/variables`.
Prefix a top-level key with a dot, such as `.replicaCount`.
Scope variables to the environment when targets need different values.
Create or refresh the release after editing project variables.
Send `{"release_id":123,"environment_id":1}` to `POST /application-plan`.
If the API returns `422` with `permission`, check its `resource`, `action`, and `object` fields.
Review any `warnings` for prerequisites that ArgoCD could not verify.
If the API returns `422` because no workload YAML was found, check `manifest_path`.
Correct the Application settings, then prepare the same `release_id` again.
Copy `id` as `plan_id`, plus `release_id`, `environment_id`, `connection_revision`, and `fingerprint`, to `POST /sync`.
Review `action`, destination, resource inventory, and checksums before submission.
If ArgoCD confirms deletion of a package-managed Application, prepare a fresh plan for the same target.
Review its `create` action before submission.
If `app_project_to_create` is present, review the AppProject name and the target's source and destination.
AppProject creation requires administrator approval for the deployment.
If `app_project_to_update` is present, review the proposed target permissions.
An administrator approves the update to the AppProject DurpDeploy created.
All Applications in that AppProject share its policy.
An applied policy update stays in place after cancellation.
Do not send package mode to `/sync-plan`.
Package preparation does not write to ArgoCD.
If preparation returns `422` with `yaml_folder_options`, choose a folder from that list.
Update `manifest_path` through the package Application API and prepare the same release again.
Approval controls AppProject changes, source registration, Application writes, and synchronization.
Package scripts do not run.
DurpDeploy renders Helm templates before it freezes a Helm package.

DurpDeploy accepts all Kubernetes resource types in plain YAML and rendered Helm packages, including Git snapshots.
Examples include Traefik Middleware, custom resource definitions, and cluster roles.
ArgoCD and the destination cluster determine which API versions and kinds are available.
DurpDeploy validates and counts each resource in a Kubernetes list separately.
A successful preview does not guarantee that the cluster can apply each resource.

New managed AppProjects allow all namespaced and cluster-scoped resource types with `*/*` rules.
A global administrator must approve creation or expansion of these grants.
Check `app_project_resource_kinds` in the deployment plan.
DurpDeploy does not update external AppProjects.

**Warning** — Cluster-scoped resources can change access and affect workloads outside the destination namespace.
All Applications in the AppProject share these permissions.
Use trusted package sources and authors.
Limit the destination credential to the permissions that the workloads need.
Omit `metadata.namespace` for cluster-scoped resources.
ArgoCD supplies the destination namespace for namespaced resources that omit it.
The inventory namespace identifies the deployment destination and does not establish resource scope.

Do not use annotations under `argocd.argoproj.io/*` or `helm.sh/*`.
The bundle limit is 2 MiB and 500 resources.
Automatic synchronization and pruning remain disabled for managed Applications.
ArgoCD must reach and trust the stable HTTPS `DURPDEPLOY_URL`.
An existing AppProject must allow the destination.
ArgoCD includes the registered scoped Helm source in the effective policy.
Explicit source deny rules still apply.
For a preconfigured external AppProject, `projects, get` is optional.
Without it, ArgoCD enforces the policy during deployment and the plan shows a warning.
If the plan sets `create_namespace`, ArgoCD creates the missing workload namespace during the approved package sync.
The destination cluster credential needs permission to read and create that Namespace.
DurpDeploy tracks automatic namespace creation separately from resource type permissions.
For an existing AppProject, see the namespace setup requirements in `docs/argocd.md`.
For automatic AppProject creation, grant `projects, get` and `projects, create` for the exact name.
Reuse one AppProject across environments on the same ArgoCD instance.
Configure the AppProject to allow each environment's exact chart source and destination.
Use `durpdeploy.io/create-workload-namespace: "shared"` to allow approved creation of the exact workload namespaces.
Grant scoped Application read, create, update, and sync permissions, plus project-scoped repository read and create permissions.
Published sources and their read credentials survive unlinking.
Recover configuration through a new approved deployment of an earlier package version.

Read `GET /syncs/{deploymentId}` for the frozen destination and ArgoCD acknowledgement.
Read release labels and environment names from the dashboard's sync history.
Use the normal deployment status, approval, cancellation, and log endpoints.
Use `POST /api/v1/deployments/{id}/cancel` to stop package setup before synchronization.
Cancellation keeps any setup resources that ArgoCD already created.
Prepare a new deployment to continue after cancellation.
The standard web Deploy form selects the release and environment for a linked project.
Select **Review deployment** to check the ArgoCD destination and frozen source before submission.
The generic deployment API still creates separate script deployments.
Use `POST /argocd/sync` for Application synchronization.
Do not use generic retry, re-run, or rollback for an ArgoCD deployment.
An unconfirmed submission keeps the queue blocked and is never submitted again automatically.
A deployment succeeds only after ArgoCD reports `Healthy` status for the approved revision.
If health does not converge within 10 minutes after the sync operation finishes, the deployment fails.
Cancellation waits for external completion and does not undo cluster changes.
Use `DELETE /connection?environment_id={id}&revision={revision}` to unlink a target and retain its workloads.
Unsettled operations block unlinking.
Read `docs/argocd.md` for the complete contract and recovery steps.

### Manage ArgoCD package projects from Git

ArgoCD workloads, deployment steps, and runbooks share the project Git source under `/api/v1/projects/{id}/steps`.
It applies only to DurpDeploy-managed package Applications.
Existing external Applications reject commits containing `.durpdeploy/argocd.yaml`.

- `GET /steps/git-source` reads the configured HTTPS source, credential status, applied commit SHA, `applied_argocd_revision`, `drifted`, `steps_drifted`, `argocd_drifted`, and `last_error`.
- `PUT /steps/git-source` configures `repository_url`, `branch`, optional `folder` (default `.durpdeploy`), and optional `username`/`password` or `remove_credential` (Project Administrator).
- `DELETE /steps/git-source` disconnects polling and deletes stored credentials while keeping targets, releases, and history (Project Administrator).
- `POST /steps/git-check` schedules a coalesced immediate branch check and returns `202` (Maintainer+).
- `GET /steps/git-preview` returns step changes plus the optional `argocd` block with target `manifest_path` changes, bounded unified diffs with Secret redaction, workload inspections, and `preview_token`.
- `POST /steps/git-import` applies a pinned `preview_token` (with `confirm_replacement: true` when required) atomically for both steps and ArgoCD workloads without issuing ArgoCD writes (Maintainer+).
- `GET /steps/git-export` downloads current steps, `.durpdeploy/argocd.yaml`, and applied workloads as a ZIP archive (Project Administrator). Pass `?include_argocd=true` to force including managed ArgoCD targets when a project also has a ZIP package repository.
- `POST /steps/git-export/push` commits current steps, `.durpdeploy/argocd.yaml`, and workloads to a new branch with optional one-time credentials, optional `"include_argocd": true`, and GitLab auto-MR push options (Project Administrator).

Creating a release freezes the applied Git ArgoCD snapshot.
When neither the caller nor the project `default_repository_url` provides provenance, release creation also records the applied Git ArgoCD `repository_url` and `commit_sha`.
Subsequent `POST /argocd/application-plan` calls use that frozen snapshot without contacting Git or requiring a ZIP package repository.

## Retry a failed deployment step

Use `POST /api/v1/deployments/{id}/steps/{stepIndex}/retry` to retry a failed step without running earlier steps again.
The request requires effective `deployer` permission on the deployment's project.
Include an optional `Idempotency-Key` header for safe retries on uncertain writes.
For a server step, send an empty body or `{}`. The server runs the failed step and continues any following steps that were scheduled in the source deployment.
For a remote agent step, send `{"agent_id":"<agent-id>"}` to target only that failed agent step.

The server creates a linked child deployment and returns `201` with `step_retry` and `step_selection`.
The original failed deployment and its logs remain unchanged.
The child deployment copies the source deployment's frozen steps, encrypted variable capture, and retained package pin.
Later project edits, release refreshes, and credential rotations do not change the child deployment's inputs.
The child deployment captures the current environment name at retry time, matching standard new deployments.
Steps before the retried step are marked as skipped with `outside_retry` (or preserve their original `skip_reason` if excluded in the source deployment) and do not run.
Following steps that were excluded in the source deployment (such as `operator_excluded`) stay skipped with their original `skip_reason`.
For single-agent remote retries (`agent_id` set), unrelated steps after the retried step are also marked as skipped with `outside_retry`.
A successful retry child does not satisfy whole-release promotion, deployed-version, or rollback eligibility.
The child deployment re-evaluates current lifecycle and pre-deployment approval requirements instead of inheriting prior approval.

This endpoint supports server containers (Docker or Podman) and remote agent steps (host mode or container mode) on SQLite, PostgreSQL, and SQL Server.
For a container step, the step must use a digest-pinned image (`@sha256:...`) or a captured immutable image identity.
If a failed step needs earlier staging files, the server retains its input archive for 24 hours.
An admitted retry restores the archive that the failed step received.
Set `requires_previous_staging: false` only for steps that can run with empty staging.
Remote step retries pin execution to the exact recorded `agent_id` and never substitute another agent.
Read `GET /api/v1/deployments/{id}` for `step_retry` and `step_retries`. Inspect `step_selection` for the selection summary and `steps` for individual step details.

The endpoint returns `404` for missing or inaccessible deployments.
It returns `422` for an invalid `stepIndex`, an unexpected `agent_id`, a missing remote `agent_id`, or an unparticipating agent.
It also returns `422` for unsupported execution types, floating image tags, or missing execution inputs.
Missing execution inputs include expired or unavailable staging archives for dependent steps.
It returns `409` if the source deployment is not `failed`, if the selected step or agent did not fail, if cleanup is unconfirmed, or if another retry is already active for that target.
Whole-deployment `POST /api/v1/deployments/{id}/retry` and `POST /api/v1/deployments/{id}/redeploy` return `422` for a single-step retry child; retry the original deployment for a full repeat, or retry a failed step on the child.
If a step belongs to an artifact-gated suffix, create a new complete gated deployment instead.

## Diagnose deployment queues

Call `POST /api/v1/admin/maintenance` with an administrator token and an empty body.
Read `slots` and `orphaned_deployments` for deployment IDs, blockers, cleanup flags, buffered logs, and remote runs.
The response describes persisted state and does not perform cleanup.
`cleanup_evidence` identifies recorded cleanup confirmation, subject to the reported execution and log barriers.
If existing evidence permits release, call `POST /api/v1/admin/maintenance/deployments/{id}/reconcile` with an empty body or `{}`.
Success returns `deployment_id` and `changed`.
Retries after release return `changed: false`.
Unresolved execution, cleanup, or buffered logs return `409`.
Terminal status or missing protocol rows cannot replace recorded cleanup confirmation.
Missing deployments return `404`.
Successful releases commit an operator-attributed `reconcile_deployment_queue` audit event with the queue change.
An audit failure rolls back the release.

Restore the same agent identity, state directory, and runtime for remote cleanup.
Let the agent confirm process and managed staging cleanup before polling.
Do not synthesize readiness, remove state, or reset pairing to release a queue.

If a remote agent is permanently lost or revoked mid-run, verify externally that workloads stopped.
Revoke any still-active lost agent first through `POST /api/v1/admin/agents/{id}/revoke`.
Then call `POST /api/v1/admin/maintenance/deployments/{id}/resolve` as an administrator with `{"acknowledge_unconfirmed_cleanup": true, "reason": "<reason>"}`.
This operation stamps `cleanup_overridden_at`, clears unrecoverable buffered logs, keeps `cleanup_confirmed_at` unset, and advances unblocked slots.
Each override commits an atomic `resolve_queue_slot` audit event and rolls back if audit storage fails.
Active deployments, active agents, local container namespaces, and active ArgoCD syncs return `409`.
Operators can also use `/admin/maintenance` or `durpdeploy admin queue resolve`.

## Analyze caller-supplied script text

Send `POST /api/v1/lint` with a valid PAT and an `application/json` body.
Include only `profile: "builtin-shell-warnings-v1"` and the `script` string.
All effective roles and valid scoped or global PATs can use this operation.
Execute-only tokens cannot use this endpoint.
It grants no stored script or project access and performs no execution.
Limit scripts to 65,536 UTF-8 bytes and encoded bodies to 524,288 bytes.
A smaller configured JSON ceiling still applies.
Read at most 100 complete warnings and check the explicit `truncated` flag.
Empty warnings do not prove valid syntax or safe execution.
Reject incomplete responses and preserve authorization errors.
Protect real bodies from request logs and use only synthetic evidence.
Use the served OpenAPI specification for the exact response schema.

## Project execution history

Use `GET /api/v1/projects/{id}/execution-history` to list deployments and runbook executions together, newest first.
Set `type` to `all` (default), `deployment`, or `runbook`.
Combine `q`, `env_id`, `status`, `from`, and `to` to filter results.
Use inclusive Unix seconds for both dates.
Use `q=%2342` to find public ID 42 in either type.
A deployment and a runbook execution can have the same ID.

Read `items`, `total`, `limit`, `offset`, and `snapshot_id`.
If the response includes `next_cursor`, send it as `cursor` with the same filters and `snapshot_id`.
Omit `offset` when you use a cursor.
This excludes newer runs and continues after the last result if execution statuses change.
Refresh the first page to see new matches above that result.
For `kind=deployment`, use `id` with `GET /api/v1/deployments/{id}`.
For `kind=runbook`, use `id` with `GET /api/v1/projects/{project_id}/runbook-executions/{id}`.
Execute-only tokens cannot read combined history.

## Execute-only API tokens

Use an execute-only token (`scope: "execute"`) when an agent only needs to run reviewed runbooks or existing project releases.
Execute-only tokens always expire and follow a deny-by-default route policy.
They cannot read scripts, variables, step definitions, or other tokens' executions, and they cannot author content or manage tokens.

Inspect granted targets first with `GET /api/v1/execute-grants`.
For project deployment tokens, list safe release IDs with `GET /api/v1/execute-grants/projects/{id}/releases`.
For global or project-scoped runbook tokens, list safe runbook and version IDs with `GET /api/v1/execute-grants/projects/{id}/runbooks`.

Example: execute a preapproved diagnostic runbook with a pinned execute token:

```bash
# 1. Discover approved project, environment, runbook, and version IDs
curl -sS -H "Authorization: Bearer $EXEC_TOKEN" \
  "$BASE/api/v1/execute-grants"

# 2. Run the approved immutable version (version_id is required for pinned tokens)
curl -sS -X POST -H "Authorization: Bearer $EXEC_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"environment_id":1,"version_id":9}' \
  "$BASE/api/v1/projects/12/runbooks/5/executions"

# 3. Poll status and read logs for the created execution
curl -sS -H "Authorization: Bearer $EXEC_TOKEN" \
  "$BASE/api/v1/projects/12/runbook-executions/42"
curl -sS -H "Authorization: Bearer $EXEC_TOKEN" \
  "$BASE/api/v1/projects/12/runbook-executions/42/logs"
```

Execute-only tokens can cancel or retry executions that they created via `POST .../cancel` and `POST .../retry`.
They cannot pass `ansible_check_mode` or `selection` overrides.
Expiry, revocation, grant removal, or owner demotion blocks further API calls and closes active log streams.
Already accepted queued or running executions finish with their captured inputs and remain cancellable by an authorized operator.

## Export secret variables

Require an instance administrator with the global `admin` role.
Project administrator membership does not grant export permission.
Use a global bearer token with administrator permission.

Send `POST /api/v1/admin/secret-exports` with `{"scope":"project","scope_id":123}`.
Use `"scope":"lifecycle"` for shared lifecycle variables.
The response returns `201` with `id`, `approval_url`, `claim_token`, and `expires_at`.
The request expires after five minutes.
Keep `claim_token` private.

Open the relative `approval_url` on the same instance in a browser.
Sign in as the user who owns the requesting token.
Confirm the displayed scope.
Complete fresh password or OAuth/OIDC reauthentication.
For SSO-only accounts, use **Use single sign-on** without a local password.
Keep the Authentik session active when you confirm another export.
If confirmation fails immediately after an Authentik sign-in, wait two seconds and start a new confirmation.
If local MFA is enabled, complete the required factor check.

Use `GET /api/v1/security/passkeys` to read the token owner's passkey warning state.
The response contains `credential_id`, `name`, and boolean `clone_warning` for each passkey.
The credential identifier uses base64url without padding.
Project-scoped tokens cannot use this endpoint.
The endpoint never returns public keys or assertions.

Counter warnings persist until credential deletion and do not block otherwise valid authentication.
As an administrator, use `GET /api/v1/admin/audit?action=mfa_passkey_clone_warning` to review flagged ceremonies.
The event details identify the credential and ceremony purpose.
Later uses of a flagged credential also emit events.
Audit insertion failures are logged without blocking authentication.
Treat counter warnings as anomalies that require operator review, not proven cloning.
Each export requires a new confirmation.

Send `POST /api/v1/admin/secret-exports/{id}/download` with `{"claim_token":"<claim_token>"}` and the original bearer token.
Keep the approving browser session active until the download completes.
The response returns a JSON attachment with `scope`, `scope_id`, and `variables`.
Each variable contains `id`, `name`, plaintext `value`, and nullable `environment_id`.
Project exports contain local project secrets.
Lifecycle exports contain shared lifecycle secrets.
Exports exclude non-secret values, historical snapshots, account passwords, and other stored credentials.

Store the downloaded file in a secure location.
Keep secret values and claim credentials out of URLs, logs, and tickets.
Do not retry a successful download with the same request.
An export permits one download and records an audit event without secret values.
Invalid, expired, canceled, consumed, or unapproved requests return `404`.
Insufficient administrator or token permissions return `403`.

## Shared saved step templates

Saved step templates are global shared definitions without source-project ownership.
Global tokens, including viewer tokens, can read full scripts through these endpoints:

```text
GET /api/v1/templates
GET /api/v1/templates/{id}
GET /api/v1/templates/{id}/history
GET /api/v1/projects/{id}/templates-picker
```

The project picker requires access to its destination project.
Project-scoped tokens cannot use these shared-template endpoints.
Every authenticated browser user can read shared scripts and history without source-project membership.
Template reads include script literals without deployment-log redaction.
Do not include secret values in script text.
Use secret-variable references instead.
Editing a template does not remove literals from earlier versions or copies.

Whole-project templates retain source-project membership controls.
Curated definitions use the separate routes below.

## Curated step and workflow templates

Browse `GET /api/v1/template-library` with a global token.
Preview `GET /api/v1/template-library/{slug}` before applying an entry.
The library contains 19 entries across Bash, PowerShell 7, Python 3, and a Terraform workflow.
Append `-powershell` or `-python` to an existing Bash slug for its Linux-host variant.
Read the preview's scripts, configuration, execution target, dependencies, and permissions.

For scoped tokens, use these selected-project routes:

```text
GET  /api/v1/projects/{id}/template-library
GET  /api/v1/projects/{id}/template-library/{slug}
POST /api/v1/projects/{id}/template-library/{slug}/apply
```

Supply the preview version, `reviewed: true`, `agent_selectors`, and `variable_values` keyed by the preview's variable keys.
Supply required values and fresh optional secrets through `variable_values`.
Do not include credentials in URLs.
Use a unique agent label for a single target host.
Each matching agent runs the selected interpreter's Linux and Compose steps in host mode.
Prepare the documented tools, paths, services, and permissions before deployment.

```json
{
  "version": "1",
  "reviewed": true,
  "agent_selectors": ["app-host-01"],
  "variable_values": {"HEALTH_URL": "https://app.example.test/health"}
}
```

This request applies `http-health-check`.
Successful application returns `201` with the project, slug, version, and created-record counts.
It appends independent editable steps and encrypted variable definitions in one transaction.
It starts no deployment and changes no existing release snapshot.

Existing project or inherited lifecycle variable names return `409` without changes.
A stale template version also returns `409`.
Refresh the preview before retrying a stale version.
Missing required values, invalid configuration, and unknown agent labels return `422`.
Missing entries return `404`.
Effective Maintainer permission is required to apply templates.
Viewer and Deployer permission ceilings return `403`.
Successful application records `apply_library_template` without secret values.
Create a release and deploy separately after reviewing the editable copies.

For `terraform-plan-apply`, omit `agent_selectors` or supply an empty array.
Supply `TF_CONTAINER_IMAGE` and `TF_CONFIG_DIR` through `variable_values`.
Use a reviewed image containing Bash, Python 3, Terraform, providers, configuration, and `.terraform.lock.hcl`.
Configure a remote backend with state locking.
Supply fresh optional `TF_HTTP_USERNAME` and secret `TF_HTTP_PASSWORD` values for an HTTP backend.
Configure other backend credentials through editable secret variables and step restrictions before deployment.
The copied Terraform steps run in server containers with bridge networking.
They have no host mounts, agent execution, or host fallback.
The plan step pauses for artifact approval before the apply step.
Keep `terraform-context` absent from managed staging before the plan step.
An existing context fails the step before Terraform runs.
Inspect the exact saved plan before approval.
The apply step uses only that approved plan and fails if remote state has changed.
Copying the workflow does not run Terraform or create infrastructure.

DurpDeploy runs ordered script steps against environments.
Agents can use these clients and interfaces:

- **durpdeployctl** — the preferred remote CLI, using the server's bearer-token API.
- **JSON API** at `/api/v1/*` — direct HTTP fallback, with bearer-token authentication and no CSRF.
- **Web UI routes** (`/login`, `/projects`, …) — browser forms, session cookies,
  authenticated-write CSRF tokens, and redirect status codes.
- **Server CLI subcommands** on the `durpdeploy` binary for host administration.

The endpoint reference is the Swagger UI at `/api/swagger/`
(no auth) on a running server. Use it alongside this workflow guide.
Swagger requests use the current instance's host, port, and scheme.
Check **API target** before you authorize a token.

Invalid, revoked, expired, or invalid-scope bearer tokens return `401`.
Token lookup infrastructure failures return `503` with `{"error":"internal server error"}`.
These failures do not grant access or indicate token revocation.

## Base URL

Use the configured HTTPS origin for remote connections.
The supported Caddy proxy requires TLS 1.2 or TLS 1.3.
It sends `Strict-Transport-Security: max-age=86400` only over HTTPS.
The public demo proxy sends the same header, including authenticated API responses.
Loopback demos and development proxies omit HSTS.
HSTS affects every port on the hostname and requires trusted HTTPS for policy updates.
Removing the header does not clear cached policy.
Use trusted HTTPS with `max-age=0`, or wait for expiry after the last accepted policy response.
API and web responses send `X-Content-Type-Options: nosniff`.
Browser session cookies use Secure, HttpOnly, and SameSite=Lax on configured HTTPS origins.
Intentional loopback HTTP development omits Secure and HSTS.
Forwarded headers do not select the public origin or change cookie security.
Do not trust certificates by disabling verification globally.

Open browser pages as top-level documents or within same-origin frames.
The server sends `Content-Security-Policy: frame-ancestors 'self'` and `X-Frame-Options: SAMEORIGIN` on HTTP responses.
Cross-origin frames are blocked, including parents on another port of the same site.
These headers do not change bearer API authentication or browser CSRF requirements.

Replace `$BASE` (e.g. `https://durpdeploy.example.com` or
`http://localhost:8080`) throughout. The server listens on `:8080` by
default behind a reverse proxy in production. `/healthz` is public and checks
database connectivity, returning 503 when unavailable. `/api/v1/healthz` is a
public API liveness probe returning `{"ok":true}` without a database check.

Call `GET /api/v1/version` with a bearer token to read the server executable identity.
All authenticated roles can read `version`, `build_number`, `commit`, and `modified`.
Unknown commits and build numbers use the string `unknown`.
Open `/settings/version` to read the same values in the web UI.
CI derives the build number from the source commit count.
Untagged CI builds use a development version with the count and source SHA.
Tagged releases preserve their semantic version separately from OCI image tag normalization.

Administrators can call `GET /api/v1/admin/database-security` with a bearer token.
The response describes configured database transport policy, not a live TLS session.
It contains `backend`, `policy`, and an optional `warning` without connection details or credentials.
Treat `plaintext_allowed`, `tls_unverified`, `tls_ca_verified`, and `tls_pinned` as operator-approved exceptions with warnings.
`tls_verified` requires server verification.
`local` identifies SQLite or PostgreSQL Unix-socket transport.

Administrators can call `GET /api/v1/admin/resource-config` with a global administrator bearer token.
The response contains the server's captured resource-limit groups without credentials or other startup settings.
The JSON object has no wrapper and uses `Cache-Control: no-store`.
Project-scoped tokens and roles below administrator receive `403`. Missing or invalid bearer tokens receive `401`.
Restart the server to apply environment or YAML changes.
The endpoint reports server policy, without attesting to agent compatibility or external runtime enforcement.
The server and each agent enforce their own resource settings.
Successful mTLS polls echo a valid version 1 `X-DurpDeploy-Resource-Policy` header when supplied.
Legacy polls can omit the header. Invalid or repeated headers return `409`.
An unstarted claim can be issued again once. If both claims expire, the deployment fails.
Check the agent log when a remote step fails before it starts.
The artifact timeout fields control server-side repository tests and package retrieval after a restart.
A repository test that exceeds an applicable timeout returns `502` without exposing credentials.

## Project groups

Project groups organize projects without changing access permissions.
Each project response includes a nullable `group_id`.
Existing projects remain in Ungrouped until assigned.

Create a grouped project with `POST /api/v1/projects` and `{"name":"my-app","group_id":12}`.

Project names contain 1 to 255 UTF-16 code units after trimming.
Characters outside the Basic Multilingual Plane use two units each.
Overlong names return `422` on project creation, updates, and creation from project templates.
Empty names retain `400` on ordinary API creation and updates.
Descriptions and notes keep their existing limits.
Omit `group_id` or send `null` to create an ungrouped project.
Use a positive integer to select a visible group.
Invalid field types return `400`.
Nonpositive IDs return `422`.
Missing or inaccessible groups return `404` without creating a project.
Project creation saves the project, creator membership, and group assignment in one transaction.

Call `GET /api/v1/project-groups` to list visible groups and their accessible `project_count` values.
The response contains `items`, `total`, `limit`, and `offset`.
Only global administrators using global access can see empty groups.
Scoped tokens see only groups containing selected, accessible projects.

Use a global administrator with a global Admin token to manage groups.
Legacy global administrator tokens without a ceiling also work.
Create a group with `POST /api/v1/project-groups` and `{"name":"Team"}`.
Rename a group with `PUT /api/v1/project-groups/$GROUP_ID` and the same body shape.
Delete a group with `DELETE /api/v1/project-groups/$GROUP_ID`.
Deletion returns `204` and moves projects to Ungrouped.

Names contain 1 to 100 characters after trimming.
Names must be unique without case differences.
Control characters and the name `Ungrouped` are invalid.
Invalid names return `422`.
Duplicate names return `409`.

Assign a project with `PUT /api/v1/projects/$PID/group` and `{"group_id":12}`.
Move a project to Ungrouped with `{"group_id":null}`.
Always include `group_id` in assignment requests.
The global role, project membership, and token ceiling must each permit Maintainer access.
The destination group must be visible to the caller.
Unknown or inaccessible destinations return `404`.

Use Manage Groups in the web interface to change project assignments.
Manage Groups opens a modal above the Projects list.
Use New Group to create a group.
Use Cancel to close the modal.
Changes save when you apply them.
Cancel does not undo changes.
Project Maintainers can move authorized projects there.
Select projects with checkboxes before you select Move to group.
Select all includes only editable projects on the current page.
Moves run one project at a time with the existing assignment endpoint.
Successful moves remain saved if a later move fails.
Only global administrators can create, rename, or delete groups.

Search projects with `GET /api/v1/projects?q=application`.
Search matches project names and descriptions.
ASCII case does not affect search.
Search treats wildcard characters as literal characters.
Filter with `group_id=12`, or use `group_id=0` for Ungrouped.
Omit `group_id` to include all accessible groups.
Set `sort` to `newest`, `name`, or `name_desc`.
The default sort is `name`, which sorts project names from A to Z.
Creation time and project ID resolve equal names in descending order.
Use `limit` and `offset` to paginate matching projects.
The default limit is 100 and the maximum is 1000.

Set `updates_available=true` to list projects with a newer release for an environment.
GET project responses include `release_availability`.
Read `latest_release`, `updates_available`, and `environments` from that object.
Each environment includes `current_release`, `last_deployment`, `update_available`, `ready_to_deploy`, `reason`, and `requires_approval`.
`last_deployment` is null when the environment has no deployments.
When present, `last_deployment` includes `deployment_id`, `release_id`, `version`, `status`, `deployed_at`, `created_at`, `started_at`, `finished_at`, and `forced`.
`deployed_at` uses `finished_at`, then `started_at`, then `created_at`.
The latest release uses creation time and release ID.
Version labels do not determine order.
Only successful deployments update the current release.
Check runs do not update the current release.
Promotion readiness uses the existing lifecycle rules.
Approval requirements remain separate from promotion readiness.
Projects without releases or eligible environments have no updates.

The web list uses the same project filters and pagination.
Group headings appear alphabetically, followed by Ungrouped.
Sorting controls project order within each displayed group.
Pagination selects projects before the web list adds group headings.
A group can appear on more than one page.
Changing a filter starts from the first page.

## Access groups (team RBAC)

Catalog `/api/v1/project-groups` only organizes the project list and grants no access.
Use `/api/v1/access-groups` to assign teams of users to projects.

Global administrator endpoints (require global `admin` and an unscoped admin token without a permission ceiling):

- `GET /api/v1/access-groups` — list access groups (paginated).
- `POST /api/v1/access-groups` — create with `{"name":"payments-team","description":"..."}`.
- `GET /api/v1/access-groups/{groupId}` — fetch one access group.
- `PUT /api/v1/access-groups/{groupId}` — update name and description.
- `DELETE /api/v1/access-groups/{groupId}` — delete the group and its grants.
- `GET /api/v1/access-groups/{groupId}/members` — list local and OIDC-managed members.
- `POST /api/v1/access-groups/{groupId}/members` — add a local member with `{"user_id":123}`.
- `DELETE /api/v1/access-groups/{groupId}/members/{userId}` — remove only the local membership.
- `GET /api/v1/access-groups/{groupId}/oidc-mappings` — list exact provider-group mappings.
- `POST /api/v1/access-groups/{groupId}/oidc-mappings` — create with `{"issuer":"...","provider_group":"...","enabled":true}`.
- `PUT /api/v1/access-groups/{groupId}/oidc-mappings/{mappingId}` — update or disable (disabling immediately removes its synchronized members).
- `DELETE /api/v1/access-groups/{groupId}/oidc-mappings/{mappingId}` — delete and immediately remove its synchronized members.

Project endpoints (under existing project access rules; writes require project admin):

- `GET /api/v1/projects/{id}/access-groups` — list assigned access groups and roles.
- `POST /api/v1/projects/{id}/access-groups` — assign with `{"access_group_id":1,"role":"deployer"}`.
- `PUT /api/v1/projects/{id}/access-groups/{groupId}` — update assigned role.
- `DELETE /api/v1/projects/{id}/access-groups/{groupId}` — unassign the group from the project.
- `GET /api/v1/projects/{id}/effective-members` — list effective users, resolved roles, and sources (`direct`, `local_group`, `oidc_group`).

Direct `/api/v1/projects/{id}/members` endpoints continue to manage only direct user grants.
Effective project role is the highest active grant, limited by the user's global role and token ceiling.
OIDC group changes synchronize on the user's next successful OIDC login.
Disabling OIDC retains the last synchronized memberships until the mapping is disabled or deleted.

## Remote CLI: durpdeployctl

Use an installed, verified binary from the [durpdeployctl project](https://gitlab.durp.info/durfy/apps/durpdeployctl).
Configure the target origin and validate an existing personal access token:

```bash
durpdeployctl context create dev --server https://durpdeploy.example.com
durpdeployctl context use dev
durpdeployctl auth login --context dev
durpdeployctl auth status --context dev --json
durpdeployctl projects list --json
durpdeployctl environments list --json
```

Login reads hidden terminal input and stores the validated PAT in the OS credential store.
For automation, supply `DURPDEPLOY_TOKEN` through the environment and use `auth status` without interactive login.
Keep tokens out of command arguments, context files, and shell tracing.
Use explicit selectors such as `id:7` or `name:v1.2.3`.
Select the intended project, release, and environment before submission:

```bash
durpdeployctl releases list --project id:7 --json
durpdeployctl releases create v1.2.3 --project id:7 --json
durpdeployctl deploy --project id:7 --release name:v1.2.3 --environment id:3 \
  --wait --timeout=10m --json
durpdeployctl deployments status id:42 --json
durpdeployctl deployments logs id:42 --json
durpdeployctl deployments wait id:42 --timeout=10m --json
```

Release creation snapshots the existing server configuration.
It does not upload local configuration or refresh an existing release.
Without `--wait`, deployment success reports acceptance only.
With `--wait --json`, stdout contains acceptance and final wait results as separate NDJSON records.
The default wait policy exits with code 4 when approval is required.
Waiting never grants approval.
A timeout, interruption, or unknown state leaves the outcome unconfirmed.
Inspect the deployment before retrying or reporting completion.
After an explicit cancellation, wait for the terminal state and confirm cleanup.
Read the CLI's deployment and wait documentation for command-specific exit codes.

If the CLI cannot perform an operation, use the bearer-token helpers and endpoint reference below.

## Server CLI: host administration

Run on the host with the server's database (matching `DURPDEPLOY_DB`):

```bash
durpdeploy version                               # print software version, build number, and commit
durpdeploy admin create --email X --password Y   # first admin, runs migrations
durpdeploy admin queue list                      # list held deployment queue slots and unconfirmed cleanup
durpdeploy admin queue resolve <deployment-id> \
  --actor <admin-email> --acknowledge-unconfirmed-cleanup --reason <text>
durpdeploy tokens create --user admin@example.com --name ci [--expires-at <RFC3339|unix>]  # prints token ONCE
durpdeploy tokens create --user admin@example.com --name author --scope scoped --role maintainer --project-id 12
durpdeploy tokens create --user admin@example.com --name exec --scope execute \
  --execute-coverage <global|scoped|pinned> [--execute-projects] [--execute-runbooks] \
  [--runbook-grant <project_id:environment_id:runbook_id:version_id>] --expires-at <RFC3339|unix>
durpdeploy tokens list --user admin@example.com
durpdeploy tokens revoke <token-prefix>
durpdeploy secret-key rotate [--plaintext]       # rotate encryption key (stop server first)
durpdeploy audit prune --days 180
```

## Auth

### API tokens (recommended for agents)

Create tokens with `POST /api/v1/tokens`, the web form, or the server CLI.
New global ceilings cannot exceed the owner's global role.
New scoped ceilings cannot exceed the owner's authority in any selected project.
Global Maintainers with Admin membership in every selected project can mint scoped `admin` tokens for delegated member management.
Global administrators bypass project membership checks.
The API and web form return HTTP 422 when a ceiling exceeds owner permissions.
Rejected creation stores no token.
Existing tokens keep their stored ceilings and remain limited by current owner permissions.

Use the complete token: `ddp_pat_` followed by exactly 64 hexadecimal characters.
Malformed tokens return HTTP 401 before a credential lookup, including on API log and event streams.
Token expiry and revocation remain checked on each request and during open streams.

Mint a token on the server host with the server CLI above, or in the web UI at
`/settings/tokens` if scripting: POST the form `name=<label>&csrf_token=$CSRF`,
then GET the redirect Location (an opaque single-use flash reference,
`/settings/tokens?flash=<id>` — never the token itself) and take the plaintext
from the one-time banner in that page's body. The flash is consumed on first
read and expires if abandoned. Then:

```bash
TOKEN="ddp_pat_..."
api_get()  { curl -s -H "Authorization: Bearer $TOKEN" "$@"; }
api_post() { curl -s -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
                  -X POST -d "$1" "$2"; }
api_get "$BASE/api/v1/users/me"    # sanity check: who am I
```

Use `GET /api/v1/users/me/preferences` and `PUT /api/v1/users/me/preferences` to read or update your own display preferences.
Send an unrestricted global bearer token and JSON fields `theme` (`mocha` or `light`) and `ui_density` (`relaxed` or `compact`).
All roles can update their own display preferences.
Project-scoped tokens and tokens with a permission ceiling receive `403`.

Global administrators can manage display preferences and API tokens for other non-admin users (`viewer`, `deployer`, `maintainer`).
Use an unrestricted global administrator bearer token with no project scope and no permission ceiling.
Self-target and `admin`-target requests return `403`.

- `GET /api/v1/admin/users/{id}/preferences` reads a non-admin user's `theme` and `ui_density`.
- `PUT /api/v1/admin/users/{id}/preferences` updates a non-admin user's `theme` and `ui_density`.
- `GET /api/v1/admin/users/{id}/tokens` lists a non-admin user's API tokens with pagination.
- `POST /api/v1/admin/users/{id}/tokens` creates an API token bounded by the target user's current permissions.
- `PATCH /api/v1/admin/users/{id}/tokens/{tokenId}` replaces the scope, role ceiling, expiration, or targets of a token owned by that user.
- `DELETE /api/v1/admin/users/{id}/tokens/{tokenId}` revokes a token owned by that user.

Updating or revoking a token that does not belong to `{id}` returns `404`.
Token grants that exceed the target user's permissions return `422`.

Use `POST /api/v1/users/me/password` to change your own local password.
Send an unrestricted global bearer token and these JSON fields:
`current_password`, `new_password`, and `password_confirmation`.
Use matching new passwords with at least eight characters.
New passwords must leave room for all password fields, email, and CSRF in the configured encoded password form limit.
The default password form limit is 64 KiB.
Do not include line breaks in new passwords.
The operation supports every user role, including Viewer.
Project-scoped tokens and tokens with a permission ceiling receive `403`.
Invalid credentials or password fields receive `422`.
Success returns `204` and invalidates all browser sessions and pending MFA challenges.
API tokens and enrolled MFA factors remain valid.
Sign in again with the new password.
For SSO-only accounts, change the password with the identity provider.
Forgotten-password recovery is unavailable.

- No CSRF, no cookies. Errors are JSON envelopes (`400/401/404/422`).
- Global tokens cover all projects available to the owner.
- Both scopes support a `viewer`, `deployer`, `maintainer`, or `admin` permission ceiling.
- Legacy global tokens without a role inherit the owner's current permissions.
- Scoped tokens also require a selected project and a `viewer`, `deployer`, `maintainer`, or `admin` permission ceiling.
- Viewer tokens cannot write, execute deployments, or approve operations.
- Deployer tokens can start existing releases, retry, re-run, and cancel deployments.
- Retries and re-runs recheck lifecycle promotion and approval gates.
- Deployer tokens cannot author content, manage schedules or tokens, run runbooks, request rollback, or approve operations.
- Maintainer tokens permit authoring and runbook execution within existing administrator boundaries.
- Global roles, project membership roles, and token ceilings each limit project operations.
- Scoped `admin` tokens grant no instance administration.
- Project membership and global-administrator approval requirements still apply to the owner.
- Browser MFA protects web logins only — API tokens are single bearer
  credentials and keep working.

Create a project-scoped token through an authorized Maintainer or administrator session, a legacy global token, or the server CLI.
Select one or more accessible projects and a role in `/settings/tokens`.
Use this API request for the same operation:

```bash
api_post '{"name":"ci","scope":"scoped","role":"deployer","project_ids":[12,34]}' "$BASE/api/v1/tokens"
```

The creation response returns the bearer value once in `id`.
Store `token_id` as its non-secret management identifier.
Token lists show `scope`, `role`, and `project_ids` without the bearer value.
Name-only API requests and legacy web or CLI creation retain global access.
The web form defaults to **All accessible projects**.
The permission selector defaults to `viewer` for either scope.
Select **Selected projects** to set a project selection.
Use `{"name":"ci-reader","scope":"global","role":"viewer"}` to create an all-project reader through the API.
Explicit scoped requests reject empty selections, invalid roles, and inaccessible projects.
For an otherwise valid scoped request without projects, token creation and scope updates return `422` with `select at least one project`.

Replace scope with `PATCH /api/v1/tokens/{token_id}` using `scope`, `role`, and `project_ids`.
Provide an explicit `scope` on updates.
Use `{"scope":"global"}` only when you intend to remove restrictions.
Use `DELETE /api/v1/tokens/{token_id}` to revoke the token.

Token list responses report `last_used_at` as an approximate Unix-second timestamp.
The default recording interval is one minute during normal use.
The server operator can configure the interval, write concurrency, and write timeout at startup.
Recording is best effort, so database failures or heavy load can delay or omit updates.
Authentication and revocation checks use current credentials on every request.

Scoped tokens and tokens with a permission ceiling cannot access token management APIs.
Use the owner's browser session or a global token for these operations.

Scoped project lists, deployment lists, activity, and totals exclude unrelated projects.
Shared lifecycle reads require assignment to a selected project.
Environment reads follow selected projects' lifecycle eligibility and historical usage.
Projects without a lifecycle retain access to all environments.
Scoped variables require an existing environment, including projects without a lifecycle.
Invalid environment selections return `422`.
If a parent disappears during a variable write, the API returns `422`.
Deployment creation returns `404` for missing release or environment selections.
If a parent disappears during deployment admission, the API returns `409`.
Environment deletion returns `409` with a lifecycle stage count when stages reference the environment.
Remove those references before retrying deletion.
Global templates, shared lifecycle variable administration, and shared-resource writes are unavailable to scoped tokens.
Inherited project variables retain existing secret masking.

Owner permission changes, token changes, expiry, and revocation affect new requests and existing log streams.
These changes do not cancel work already accepted by the server.
Creation, scope changes, and revocation record non-secret identifiers in the audit log.
Administrators can filter `GET /api/v1/admin/audit` with `user` for an exact current name or email.
ASCII case is ignored.
Combine `user` with `user_id`, `action`, or `entity_type` to narrow results.
Each entry retains its IDs and adds `actor_name`, `actor_email`, and a relative `target_url`.
An empty `target_url` means no unambiguous supported target record exists.
Existing scoped database rows without valid grants fail authentication.
Migration rollback is refused because older applications ignore token restrictions.
The four-role upgrade migrates existing Deployer users, memberships, and explicit token ceilings to Maintainer.
Legacy global tokens continue to inherit the owner's current role.
Configure the OIDC Maintainer group to preserve authoring access on the next OIDC login.

### Web session + CSRF (only when driving the UI)

Unauthenticated browser page requests redirect to `/login?next=<local-path>`.
Fetch that login page with a cookie jar before submitting credentials to preserve the destination.
Successful password, MFA, and SSO login returns to that local page with normal authorization checks.
External and invalid destinations fall back to `/`.
Failed password login returns `422`, retains the email, and leaves the password empty.
Direct `/login` requests start without a saved destination.

Submit browser password forms from the same origin.
When the origin check rejects a request, login returns `403` before authentication or session creation.
Body validation can return `400` before the origin check.
Password login uses Fetch Metadata first, then compares the parsed `Origin` host with the request `Host`.
The fallback includes ports but does not compare schemes or enforce strict Origin syntax.
Clients without either header remain supported, including the curl example below.
Browsers that omit both headers remain outside this protection.
Preserve the public `Host`, `Origin`, and `Sec-Fetch-Site` through custom proxies.
Public password login does not require a session CSRF token.

```bash
curl -c /tmp/dd-cookies -X POST \
    -d "email=you@example.com&password=SECRET" "$BASE/login"    # 303 on success
CSRF=$(curl -s -b /tmp/dd-cookies "$BASE/" \
    | grep -oP '<meta name="csrf-token" content="\K[^"]+' | head -1)
```

Token placement rules:

- POST/PUT/PATCH: append `csrf_token=$CSRF` to the form body.
- DELETE: pass the header `X-CSRF-Token: $CSRF` — Go does not parse form
  bodies on DELETE, so a body-only token 403s.
- Status contract: `303` = success (id or path in `Location`), `422` = validation
  failure, `403` = invalid CSRF or cross-origin password login. Viewer application writes return `200` with an
  `HX-Trigger` toast for HTMX, or a styled `403` for native requests.

## Agent fleet (admin only)

The dedicated mTLS agent listener defaults to TCP port `23187`.
The web listener remains on port `8080`.
Pairing advertises `DURPDEPLOY_AGENT_PUBLIC_URL` to the agent.
Explicit listener and public URL port overrides remain supported.
Existing agents retain their stored server endpoint after an upgrade.
Follow the port migration instructions in `docs/agents.md` before changing existing endpoints.

All paths below use the `/api/v1` prefix and require an admin token.

- `GET /admin/agents` lists agents with `administrative_status`, `draining`, `health`, `current_work`,
  `queued_work`, `last_successful_deployment`, `last_error`, `server_version`,
  `recommended_agent_version`, and `compatibility`.
  The nullable `agent_version` identifies agent-reported software separately from `agent_protocol`.
  A missing version remains unknown until the agent supplies it through polling.
- `GET /admin/agents/$ID` also includes capability `labels` and
  `environment_labels` (environment routing labels).
- `POST /admin/agents/$ID/drain` and `POST /admin/agents/$ID/resume` return
  `204`, including repeats; `404` if missing and `409` unless active/paired.
  Drain blocks new claims, retains waiting work, and allows already-issued
  work to finish. Later remote steps wait for Resume. State survives restart.
  Waiting on drained targets pauses their timeout; issued work still times out.
  `administrative_status` is `draining` while issued work remains, then `drained`
  once none remains. Both retain `draining: true` and block claims until Resume.
  The existing `status` field keeps the base registration state (e.g. `active`).
- `POST` or `DELETE /admin/agents/$ID/environments` accepts
  `{"environment_id":N}` and returns `204`; invalid IDs return `400`,
  missing resources return `404`. Repeated add is harmless.
- Before a downgrade without staging support, drain the agent and wait for its jobs to finish.
  Revoke the agent through `POST /admin/agents/$ID/revoke` before the downgrade.
  Re-pair the agent after the downgrade.
  Revocation and re-pairing clear its previous staging capability.
- Capability label changes use `POST` or `DELETE /admin/agents/$ID/labels`
  with `{"label":"linux"}`. Routing changes and Drain/Resume are audited.

Health is `healthy`, `stale` (120 seconds), `offline` (600 seconds), or
`unknown`. It is separate from administrative status and uses server time.
Before the first heartbeat, health deadlines use the latest completed pairing
time, so re-pairing starts a new grace period. Draining agents still heartbeat.
Global notifications emit each stale/offline
transition and recovery once; delivery is best effort and does not block claim
maintenance. Alerts stay ordered; a full in-memory queue skips new alerts and
logs a warning without retry. Last error is a stable
outcome code with a deployment link for redacted logs. Compatibility confirms
the observed supported protocol, while agent versions remain unverified.

## Project templates

Project templates belong to their source project.
Current source-project membership controls access.
Saving or applying a template requires effective Maintainer permission on that project.
Applying a template also requires project creation permission.
Scoped tokens can read and save templates through selected project routes.
Scoped tokens cannot create projects or read the global project-template list.

1. Save a snapshot with `POST /api/v1/projects/{id}/project-templates`.
   Supply `{"name":"Reusable workflow","description":"Project template"}`.
2. Browse accessible templates with `GET /api/v1/project-templates?limit=50&offset=0`.
   Use `GET /api/v1/projects/{id}/project-templates` for one source project.
3. Preview a snapshot with `GET /api/v1/projects/{id}/project-templates/{templateId}`.
4. Review the ordered steps, copied defaults, and reference hints in `snapshot`.
5. Create a project with `POST /api/v1/projects/{id}/project-templates/{templateId}/projects`.

Use this creation body:

```json
{
  "name": "New project",
  "description": "Independent copy",
  "reviewed": true,
  "lifecycle_id": 0,
  "environment_mappings": {"12": 34},
  "variable_values": {"2": "new secret"},
  "agent_selectors": {"1": ["production"]},
  "package_repository": {
    "url_template": "https://packages.example.com/{version}/app.zip",
    "auth_type": "bearer",
    "username": "",
    "credential": "new credential"
  }
}
```

Use variable `key` values from the preview in `variable_values`.
Supply a nonempty value for every secret definition.
Non-secret values use their copied defaults unless overridden.
In the web form, select **Use replacement value** to override a non-secret default.
Leave this checkbox clear to preserve the original default exactly, including line breaks.
If you omit `description`, creation uses the snapshot description.
Supply an empty `description` to clear it.
Map every nonzero source `environment_id` to an existing destination environment.
Environment mappings must match the selected lifecycle.
Only global administrators can assign a lifecycle.
Use `0` for no lifecycle.

Agent selectors remain unchanged unless overridden.
Use one-based step positions as selector keys.
Use an empty array to clear selectors explicitly.
Selected labels must exist when creation runs.
Review broad selectors before creation.

If the snapshot includes a package source, supply `package_repository` with fresh credentials.
Omit this object when the snapshot has no package source.
Templates never contain secret-variable values or package credentials.
Scripts and non-secret defaults remain verbatim.
Review them for embedded credentials before reuse.

Successful save and creation requests return `201`.
Creation returns the new project.
Invalid references or missing secrets return `422` without partial creation.
Duplicate names return `409`.
Unauthorized operations return `403`.
A template under the wrong source project returns `404`.
Both creation operations record audit events.

The snapshot excludes runbooks, lifecycle definitions, shared lifecycle values, notifications, schedules, releases, deployments, memberships, and API tokens.
Creation starts no deployment.
Source edits do not change templates or created projects.
Deleting a source project removes its templates.
Created projects and release snapshots remain independent.

## Deploy flow (the common ask)

Environments are shared execution resources without separate project ownership or caller memberships.
Effective Deployer permission permits deploying existing releases from a project without a lifecycle to any existing environment.
This includes environments used by inaccessible projects and applies to authorized project-scoped tokens.
Lifecycle-bound projects can deploy only to their lifecycle stages.
Force cannot bypass environment eligibility.
Promotion and approval gates still apply, including at scheduled execution time.

Environment selection chooses matching remote agents and environment-specific variable values from the source release and assigned lifecycle.
It does not import another project's variables or grant access to that project.
Treat free-floating projects' authorized authors and deployment operators as trusted users of every environment's matching execution resources.
Environment-name visibility alone grants no execution permission.

Administrators can read delivery history with `GET /api/v1/admin/notifications`.
Each `results` field contains a JSON string that maps channels to delivery statuses.
Email status `ok: sent without TLS` means delivery succeeded over plaintext.
Treat this status as a transport warning, not a delivery failure.
Verified STARTTLS delivery returns `ok`.

Deployments and runbook executions share a durable FIFO queue per project and
environment pair. Only one item owns that pair, including while it waits for agents or
verification. Later eligible items have status `queued`.
Approval and window holds do not own a slot.
When all holds end, work becomes eligible in original creation order without preempting active work.
Different projects in the same environment and the
same project in different environments can execute independently.

Deployment GET/status responses and runbook execution GET responses include
`queue_position` (1-based for queued work, otherwise 0), plus
`active_deployment_id` and `active_work_url` when that work is visible to the
caller. Viewers can read queue state. Authorized writers can cancel queued
work through the existing cancel endpoint; this does not signal the active
deployment. Server restart preserves order and repairs missed launches.
Queued runbook cancellation returns `status: "cancelled"`; active runbook
cancellation returns `status: "cancellation_requested"` while stopping work.
Unconfirmed container cleanup, lost agents, or unacknowledged cancellation
keep that project/environment pair blocked: a timeout is not proof that execution stopped.

`GET /api/v1/deployments/$ID/status` includes `waiting_for_agents`. It is
`true` while remote work is queued with no issued claim, and `false` once
claimed or terminal. The web deployment page shows “Waiting for agents”
while this flag is true; polling updates it automatically.

1. **Project** `POST /api/v1/projects` `{"name":"my-app"}` → reply has `id`.
2. **Environment** `POST /api/v1/environments` `{"name":"prod"}` → `id`.
   Environments can carry tags; agents can be routed by tag later.
Native Ansible uses `kind: "ansible"` and an `ansible` configuration object.
Read `docs/ansible.md` for the complete contract and execution limits.
Use inline static YAML inventory and an explicit server execution image.
Map each extra variable to an effective DurpDeploy variable name.
Empty mappings pass no user variables.
Select an enrolled secret SSH credential by name.
Supply verified `known_hosts` entries.
Select `network_mode: "bridge"` for SSH access.
Set `ansible.connection: "local"` to run inside the isolated server execution container.
Use `inventory: "all: {hosts: {localhost: {}}}"` without host connection options.
Omit `ssh_key_variable` and `known_hosts` for local connections.
Mixed local and SSH configuration is invalid.
Omitted connections and `connection: "ssh"` retain SSH credential and host verification requirements.
Use `network_mode: "bridge"` for local API access or `"none"` for offline work.
Local mode preserves container isolation and does not execute on the server host.
Map `ARTIFACT_PATH` and `DURPDEPLOY_STAGE_DIR` to extra variables for packaged playbooks and generated output.
Import a packaged playbook with `- ansible.builtin.import_playbook: '{{ package_dir }}/playbooks/export.yml'`.
For multi-file Ansible projects without a package repository, set `ansible.playbook_path` and `ansible.files`.
For Git Sync, use `ansible.project_dir` in `.durpdeploy/steps.yaml`.
Each bundle permits 256 supporting UTF-8 files, 500 files and directories in total, and 256 KiB per file.
The bundle limits are 2 MiB per step, including the playbook, and 16 MiB per Git manifest.
Count a shared project once for each step that uses it.
Bundled files stage read-only under `/ansible/project/` with `roles_path = /ansible/project/roles` while `/ansible/ansible.cfg` stays enforced via `ANSIBLE_CONFIG`.
Write generated kubeconfig files under the mapped staging directory for subsequent steps.
Use writable `/tmp` paths for tool caches.
Replace secret environment lookups with explicit mappings and preserve separate handoff operations.
Read `docs/ansible.md` for the minimal local API example and complete packaged-playbook example.
Connection mode persists through releases, runbooks, execution snapshots, retries, and execution check mode.
Use `POST /api/v1/projects/$PID/ansible/preview` with the Ansible configuration object to preview selected targets.
The response contains a sorted `targets` array without credential values.
Omit `script_body`, `interpreter`, and `variable_names` for Ansible steps.
Remote-agent Ansible execution is unsupported.
Existing script steps retain their variable selection behavior.

The web log view formats captured Ansible steps with compact timestamps, headings, and status colors.
Recap counts highlight nonzero results by status and mute zero counts.
JSON, SSE, NDJSON, and plain-text exports retain the original log text.

Select check mode when you start an execution, not in its step configuration.
Set `ansible_check_mode: true` on deployment creation or manual runbook execution requests.
Each fresh execution defaults to apply mode.
The Deploy page shows check mode only when the selected release snapshot contains an Ansible step.
Schedules use apply mode.
Retries and redeploys copy the source execution mode.
Successful check runs do not unlock promotion or change the current deployed version.
Other step kinds run normally, and trusted Ansible tasks can still make changes.
The option requires an Ansible step and otherwise returns `422`.
Deployment and runbook execution history expose `ansible_check_mode` as a nullable integer object.
`Int64: 1, Valid: true` means check mode, and `Int64: 0, Valid: true` means apply mode.
`Valid: false` retains historical per-step options.

3. **Steps** `POST /api/v1/projects/$PID/steps`:

```json
{
  "name": "build", "script_body": "make build",
  "interpreter": "bash",
  "sort_order": 1, "timeout_seconds": 300, "max_retries": 0,
  "execution_target": "local",
  "container_image": "registry.example/build@sha256:<digest>",
  "variable_names": ["API_URL"]
}
```

Set `max_retries` from zero through the configured maximum, which defaults to 10.
Zero retries permits one attempt.
Set `timeout_seconds` from zero through the configured maximum, which defaults to 86400 seconds (24 hours).
Zero timeout uses the captured server default, which is 300 seconds unless configured otherwise.
Set `DURPDEPLOY_LIMITS_EXECUTION_DEFAULT_TIMEOUT_SECONDS` or YAML `limits.execution.default_timeout_seconds`, then restart the server.
Set `DURPDEPLOY_LIMITS_EXECUTION_MAX_RETRIES` and `DURPDEPLOY_LIMITS_EXECUTION_MAX_TIMEOUT_SECONDS` to change the maxima.
Use `limits.execution.max_retries` and `limits.execution.max_timeout_seconds` in YAML.
Keep the default timeout within the maximum timeout.
Read the captured limits through `GET /api/v1/admin/resource-config` with administrator authorization.
Explicit positive step timeouts retain their saved values.
Each agent checks received step settings against its local execution limits.
These limits apply to project steps, runbook steps, and immutable execution snapshots.
Invalid step API input returns 400.
Invalid runbook or execution snapshot input returns 422.
Invalid persisted snapshots fail before execution or remote dispatch.
If a release exceeds lowered maxima, correct project steps and refresh the release.
Refresh validates replacement steps and preserves existing deployment snapshots.
Legacy releases without server container images still require a new release.

`local` means mandatory server-container execution; specify an image with
`bash`, `pwsh`, or `python3` installed. `agent` runs on matching remote agents.
Local step containers have no DurpDeploy-imposed RAM ceiling or CPU quota,
including when sharing deployment artifacts. Host/runtime resource policy
still applies; account for workloads consuming more RAM and CPU. PID limits,
temporary-filesystem bounds, and other container isolation remain enforced.
Remote-agent resource limits depend on the installed agent version; the
matching change is tracked in
[agent issue #14](https://github.com/DeveloperDurp/durpdeploy-agent/issues/14).
`agent_execution_mode` defaults to `host`, which rejects a container image.
For remote containers, set `execution_target: "agent"`,
`agent_execution_mode: "container"`, and a valid `container_image`.
This requires an `agent/3` agent reporting a ready Docker or Podman runtime
and support for the selected container interpreter. API requests may use `powershell`; DurpDeploy
normalizes it to `pwsh`. All resolved release variables enter a step by
default; set `variable_names` only to restrict the step to those names. Local
steps exclude container/SSH client configuration names such as `PATH`, `HOME`,
`SSH_AUTH_SOCK`, or `XDG_*`; agent-host steps retain their host variable support.
Agent-container steps apply the same reserved-name restrictions as local containers.
Steps, template versions, releases, and runbook versions preserve these fields.
An empty `variable_names` list passes all resolved variables; a non-empty
list restricts that step, including remote host steps.

`DURPDEPLOY_ENVIRONMENT_NAME` and `DURPDEPLOY_ENVIRONMENT_ID` bypass this restriction.
Every deployment and runbook step receives these non-secret variables.
The ID is a numeric string.

DurpDeploy captures the destination environment name when it accepts the deployment.
Automatic retries keep that name after an environment rename.
A new deployment, re-run, or promotion captures its destination environment at acceptance.

The names are reserved against project, lifecycle, and credential definitions.
Runtime identity replaces conflicting legacy definitions without changing stored variables or snapshots.
Existing deployments capture the current environment name during the database upgrade.
Historical secret values remain redacted in logs and artifact reviews.
Matching text can remain redacted even when a runtime variable supplies it.

Values enter the process as environment data without shell interpolation.
Quote references according to the script interpreter.

The server validates effective entries after environment overrides and variable selection.
Names require 1–255 ASCII letters, digits, or underscores, starting with a letter or underscore.
Values must not contain NUL. Empty and multiline values remain valid.
Invalid legacy entries fail the deployment before dispatch or local script execution.
Deployment logs report the validation error without variable names or values.
Target-specific reserved-name restrictions still apply.
The admin agent API reports `execution_modes`, `container_runtimes`, and
`container_interpreters` from the last valid poll.
Upgrade the server before enabling agent containers. Keep old agents on host
steps. Do not downgrade the server while container work is pending or cleanup
is unresolved. Downgrading an agent clears its container capabilities and
fails its incompatible waiting work before claim.
An agent result of `cleanup_unconfirmed` blocks the environment queue, retry,
and project/environment deletion until that agent reconciles its containers
and reports a ready v3 poll.
The original terminal result remains visible after confirmation.
Re-pairing a revoked agent returns `409` while its remote execution or cleanup
remains unconfirmed. Reconcile its workloads before revocation; a replacement
installation cannot confirm cleanup for the old installation.
Administrators may remove an agent from inventory with
`DELETE /api/v1/admin/agents/{id}` (empty body or `{}`). Success is `204`; an
unknown/deleted agent returns `404`; unresolved execution, cleanup, or buffered
logs return `409` and leave the agent unchanged. Drain and reconcile workloads
and log delivery first.
Deletion removes the server registration, credentials, and configuration.
Deployments, snapshots, logs, and step attempts remain with agent references
cleared; agent-owned remote protocol state is removed. The same identity can
pair through `POST /api/v1/admin/agents/pair` as a new registration with a new ID
and default configuration; no tombstone blocks it. Stop the reconciled idle
agent, move only `state.json` out of its
private state directory, preserve its identity keys, and restart to obtain a
fresh code. The bootstrap listener validates that code; an incorrect code does
not restore the deleted registration. The existing
`POST /api/v1/admin/agents/{id}/revoke` keeps the agent visible for later re-pairing.
Pairing and recovery recheck the registration after the agent's completion
acknowledgement using a separate bounded context, including after an ACK timeout.
If deletion or revocation wins during that exchange, pairing returns `409`
instead of reporting the removed registration as paired.
After a heartbeat or cancellation timeout, the same paired agent can replay
its durable terminal report with the original claim token. This resolves the
remote uncertainty without changing a failed deployment to success. A late
`cleanup_unconfirmed` report still requires a ready v3 poll before retry.
The embedded agent pulls an image when it is missing. Container steps default
to no network; local steps can opt into `network_mode: "bridge"`. They have no
host mounts. A mutable image tag does not
freeze image contents; prefer a digest. The web/API rejects a new image-less
server step. Old image-less releases remain readable but cannot run, re-run,
or refresh; recreate their steps and create a new release (`409` on launch).

4. **Variables** (optional) `POST /api/v1/projects/$PID/variables`
   `{"name":"API_URL","value":"...","environment_id":N}` — resolved at
   deploy time for the target environment. Omit `environment_id` (or use
   `null`) for Unscoped. On projects bound to a lifecycle, create and update
   accept only its stage environments; other IDs return `422`. Projects
   without a lifecycle can use any environment.
   Use 1–255 ASCII letters, digits, or underscores for project and lifecycle variable names.
   Start each name with a letter or underscore.
   Unsupported nonempty project names return `422` on creation and updates.
   Empty project names retain their `400` validation response.
   `ARTIFACT_PATH`, `DURPDEPLOY_STAGE_DIR`, and `DURPDEPLOY_APPROVED_DIR` remain reserved.
**Export Git files.** Download `GET /api/v1/projects/$PID/steps/git-export` with a Project Administrator token to get a ZIP archive.
Extract the ZIP at the checkout root. Review `.durpdeploy/` before committing it.
To push directly to a new branch off the configured Git source, send `POST /api/v1/projects/$PID/steps/git-export/push` with optional `branch`, `commit_message`, `create_merge_request` (default `true`, uses GitLab `push-options` when advertised), `merge_request_title`, and optional one-time `username`/`password` (reuses saved credentials when omitted, never persists one-time credentials).
The export includes variable references. Their values stay in DurpDeploy.
A step push preserves the `runbooks/` directory in the manifest folder.

**Import reviewed Git steps.** Set the HTTPS repository and branch with `PUT /api/v1/projects/$PID/steps/git-source`.
For a private repository, send `username` and `password` with the source.
Use a read-only access token as the password when supported by the Git server.
Omit both fields to keep credentials for the same repository URL.
If the URL changes, send new credentials or set `remove_credential` to `true`.
DurpDeploy periodically checks the branch and stages a preview.
Read the source status and drift flag at `GET /api/v1/projects/$PID/steps/git-source`.
Schedule an immediate check with `POST /api/v1/projects/$PID/steps/git-check` (`202 Accepted`).
Read the preview and step diffs at `GET /api/v1/projects/$PID/steps/git-preview`.
For bundled Ansible steps (`ansible.project_dir` in `steps.yaml`), each step change includes `ansible_bundle` (`file_count`, `total_bytes`, and per-file `file_changes` with bounded diffs).
Send its `preview_token` to `POST /api/v1/projects/$PID/steps/git-import` to approve it.
Review removals and replacements before setting `confirm_replacement: true`.
If a concurrent change returns `409`, read the current preview again.
Pass the returned `steps_revision`, `repository_url`, and `commit_sha` to release creation.
Read `docs/git-steps.md` for the versioned manifest and approval workflow.

5. **Release** (snapshot of current steps + variables)
   `POST /api/v1/projects/$PID/releases` `{"version":"1.2.0"}` → `id`.
   For Git steps without Git ArgoCD workloads, a version-only request checks the configured branch immediately.
   Creation updates the project steps and saves the same files and Git commit in the release.
   A failed release leaves project steps unchanged.
   If Git fails or the update needs confirmation, creation returns `409`.
   Check `GET /api/v1/projects/$PID/steps/git-source` for errors.
   Manual edits require review even when the branch commit has not changed.
   If the first import reorders existing steps, pass the reviewed preview token.
   Review manual edits and step removals at `GET /api/v1/projects/$PID/steps/git-preview`.
   To import a reviewed preview with the release, pass its `preview_token` as `git_preview_token`.
   To use the current project steps without a branch check, pass the imported `steps_revision`.
   Set `confirm_git_replacement: true` when the preview sets `requires_confirmation: true`.
   Do not combine `git_preview_token` with `steps_revision`.
   Optionally supply `repository_url`, `commit_sha`, `artifact_ref`, and `ci_run_url` as top-level JSON fields.
   Set `default_repository_url` in `POST /api/v1/projects` or `PUT /api/v1/projects/$PID`.
   Omit the field on update to preserve the current default.
   Send an empty string to clear the project default.
   Git steps supply the repository URL and commit SHA unless you specify different source details.
   Otherwise, omit `repository_url` or send an empty string to use the project default.
   Supply a repository URL to override the default for one release.
   A default rejected by the current credential rules is hidden on project reads.
   Replace an invalid default or supply a valid repository URL before creating a release.
   Project edits preserve the repository URL already recorded on a release.
   Use HTTPS URLs without credentials, query parameters, or fragments.
   Use a full hexadecimal SHA-1 or SHA-256 value for `commit_sha`.
   Use a public HTTPS URL or artifact identifier for `artifact_ref`.
   OCI references can include an `@sha256:` digest.
   Each field accepts at most 2048 bytes without whitespace or control characters.
   Never include secrets in provenance fields.
   Recognized credential formats are rejected with `422`.
   Caller-supplied and `default_repository_url` provenance stay unchanged during refresh.
   A release whose `repository_url` and `commit_sha` pair was inferred from Git ArgoCD updates to the current applied Git ArgoCD revision on refresh.
   Release reads include these fields.
   Deployment detail reads include a `provenance` object.
   Release and deployment pages, notifications, and creation audit details also show provenance.
   A duplicate version returns `409` with an instruction to enter a different version.
   Change `version` before retrying.
   With an attached package repository, creation freezes its source, URL and
   version without downloading. Missing versions and unreachable repositories
   do not block creation. The artifact endpoint returns `pending: true`, an
   empty `sha256` and `size: 0` until the first validated deployment pull.
   Deployment pull failures stop execution before any steps run. The first
   successful validated pull locks SHA-256 and size across all copies of that
   package generation; later deployments reject changed bytes. The package is
   retained, not omitted. Refresh downloads and validates again, replacing the
   release checksum and size for future deployments while existing deployment
   and runbook copies retain their original generation. Refresh also updates
   steps and variables and refuses active or unconfirmed deployments.
   Later step edits do NOT affect it; `POST /projects/$PID/releases/$RID/refresh`
   re-snapshots the release, including after failed or successful deployments.
   Active or unconfirmed deployments and buffered agent logs return `409`;
   wait for completion and log flushing, then retry.
   Existing deployment steps and pinned artifacts stay unchanged. New
   deployments use the refreshed release; re-runs use the original deployment
   steps and artifact pin, with the release's current variables.
   Refresh also cannot upgrade an old image-less release.
   `DELETE /api/v1/projects/$PID/releases/$RID` returns `204` when removed,
   `404` if absent or in another project, and `409` if it has active or
   unconfirmed deployments. It also deletes schedules and terminal deployment
   history, including logs; this cannot be undone.
6. **Deploy**
   `POST /api/v1/projects/$PID/deployments`
   `{"release_id":$RID,"environment_id":$EID}` → `201` with deployment `id`.
   For either creation endpoint, optionally send an `Idempotency-Key` header.
   Use 1 to 255 visible ASCII characters without spaces.
   Keep the same key and JSON field values when retrying a request.
   JSON field order and insignificant JSON whitespace do not affect matching.
   Matching retries return the original `201` response with `Idempotency-Replayed: true`.
   A matching release retry returns the original repository URL after a project default changes.
   Reuse with different field values returns `409`.
   Keys are scoped to the authenticated user, project, and creation operation.
   Another token for the same user can retry the request.
   Each retry must pass current authentication and authorization checks.
   Keys survive restarts and concurrent requests without an expiry.
   Failed creation transactions do not consume keys.
   Deleted results remain replayable while the owning user and project exist.
   A replay never recreates a resource or starts deployment execution.
   Use a new key for each intended creation.
7. **Poll** until terminal or operator action is required:

```bash
for i in {1..150}; do
  S=$(api_get "$BASE/api/v1/deployments/$DID/status" | python3 -c 'import sys,json;print(json.load(sys.stdin)["status"])')
  [[ "$S" =~ ^(failed|succeeded|cancelled|rejected|expired|cleanup_unconfirmed|pending_approval|awaiting_artifact_approval)$ ]] && break
  sleep 0.5
done
```

8. **Act on state**:
   - `awaiting_artifact_approval` → list
     `GET /api/v1/deployments/$DID/artifact-gates`, use the current gate's
     `step_index` as `$STEP`, download `/$STEP/artifact` under that gate URL,
     and independently inspect it with trusted tools.
     Review counts are unverified step claims. An admin then sends the listed
     revision and artifact SHA-256 to `/$STEP/approve` or `/$STEP/reject`
     under that gate URL. After approval, return to polling; another step can
     require another review. Follow the artifact-gate details below.
   - `rejected` or `expired` → stop polling. Resolve the rejection or expiry,
     then redeploy to generate a fresh artifact and review.
   - `pending_approval` → an admin `POST /api/v1/deployments/$DID/approve`
     with an empty body or `{}` unblocks it. The authenticated admin is
     recorded as the approver. Non-admin tokens get 403.
   - failure → `GET /api/v1/deployments/$DID/logs` (JSON array, secrets are
      redacted) and `GET /.../logs.txt`; fix and create a new release, then redeploy with
     `POST /api/v1/deployments/$DID/redeploy`.
    - `POST /api/v1/deployments/$DID/cancel` cancels queued work or requests
      cancellation of a running deploy.
    - `cleanup_unconfirmed` means container removal failed. Retry and redeploy
      return `409` while cleanup remains unconfirmed. For local execution, a
      successful startup runtime sweep changes the deployment to `failed`.
      For agent execution, a ready v3 poll confirms cleanup and permits retry
      or redeploy while preserving the original terminal result.

## Post-deployment verification and rollback

`GET /api/v1/projects/$PID/deployments` returns deployments for that project.
`GET /api/v1/deployments` returns deployments from accessible projects.
Both lists sort by creation time, newest first.
When creation times match, larger deployment IDs come first.

Use `q` to search project names, environment names, release versions, and deployment notes.
Use `GET /api/v1/environments?q=development` to search environment names.
Search ignores ASCII case and treats wildcard characters as literal characters.
Search accepts no more than 1000 bytes.
Use valid UTF-8 text without NUL bytes.
Pagination and totals apply after filtering.

`GET /api/v1/deployments/activity` returns 14 UTC calendar days, including
today, in ascending order: `[{"date":"2026-10-04","counts":{"succeeded":2}}]`.
Each `counts` object groups deployments by their current status; dates with
no deployments have `{}`. Only accessible projects are counted (all projects
for global admins). Runbook executions are excluded. The home-page charts use
these counts. The API requires a bearer token; the equivalent
`GET /dashboard/activity` endpoint uses the authenticated web session.
Home charts refresh every 30 seconds.
Deployment panels refresh every five seconds.

Only global admins can configure verification, because environments are
shared across projects. `POST /api/v1/environments` and
`PUT /api/v1/environments/$EID` accept:

```json
{
  "name": "prod",
  "verification_type": "http",
  "verification_target": "https://service.example.com/health",
  "verification_timeout_seconds": 30
}
```

Types are `""` (disabled), `http`, and `bash`. Timeout defaults to 30 seconds
and must be 1–300. An update that omits verification fields preserves them.
Environment responses omit `verification_target` for non-admin callers.
Targets and frozen verification snapshots are encrypted at rest and included
in secret-key rotation. Bash snapshots retain selected variables without storing a
second plaintext copy of the check script. Explicit HTTP ports must be 1–65535.
The configuration is frozen on deployment creation, including deployments
waiting for approval. HTTP performs one server-side GET; only 2xx succeeds.
Redirects, URL user credentials, loopback, link-local/metadata addresses
(including Alibaba ECS's `100.100.100.200` and AWS's `fd00:ec2::254`),
environment proxies, and DNS rebinding are rejected; private unicast service
addresses are allowed. Use a release secret variable for sensitive Bash values;
arbitrary literals embedded in a script are not automatically identified as secrets.

Bash runs after all steps in a fixed, digest-pinned official Bash 5.2 server
container, using the last step's selected variables and artifact mount. Project
images and agents never receive the check script, including for older snapshots.
The server container runtime is required even for all-agent deployments. Tools
from project images and remote host/network access are unavailable. Containers
retain the existing no-network restrictions; Bash uses privileged startup mode,
with no retries. Shell startup and loader variables (`BASH_ENV`, `ENV`, `SHELLOPTS`,
`BASHOPTS`, `CDPATH`, `GLOBIGNORE`, `PS4`, `GCONV_PATH`, `GLIBC_TUNABLES`, and `LD_*`)
are excluded by default and rejected when explicitly selected. Bash verification
requires at least one step.
An empty-step Bash deployment is rejected with 422. A scheduled attempt with
this configuration is disabled with an actionable `last_error`.
Verification output uses the same secret scrubber as deployment logs.
HTTP output also redacts the frozen URL, path segments, and query names and values,
including their URL-encoded forms. Hostnames and DNS labels are redacted without
case sensitivity, including Unicode and IDNA forms, so an echoed request cannot
expose configuration credentials.
Failure marks the deployment failed, records a verification audit event, and
emits the standard failure notification. Cancellation waits for container
cleanup as normal.

`GET /api/v1/deployments/$DID/verification` returns safe metadata (type,
timeout, status, timestamps); commands and URLs are omitted. A deployment
without a check returns `{"status":"disabled"}`. The deployment detail page
also shows verification status and redacted output in its logs.

Rollback is manual:

1. `GET /api/v1/deployments/$DID/rollback` previews exact source and target
   versions, environment, and lifecycle/approval state. It selects the latest
   prior successful full deployment of a different release.
   The deployment must use the same project and environment.
   Deployments with excluded steps cannot be rollback targets.
2. Confirm `target_deployment_id` from that preview with
   `POST /api/v1/deployments/$DID/rollback` and
   `{"target_deployment_id":123}`. Success returns `201` with a **new**
   deployment. The web confirmation is `/deployments/$DID/rollback`.
3. Poll, approve, cancel, and inspect that new deployment as usual.

Use the latest terminal deployment that acquired the deployment slot for the project and environment.
Rollback uses slot admission order, even when deployment IDs or approval requests have a different order.
Deployments cancelled before admission do not replace the rollback source.
Wait for all active executions and unconfirmed cleanup in that project and environment to finish.
Missing history, stale confirmation, or an overlapping submission returns `409`.
A lifecycle gate returns `422`.

Rollback cannot force a gate.
Viewers cannot submit a rollback.
Project authorization and admin-only approval still apply. The new deployment
reuses the prior successful deployment's frozen steps and package pin and the
release's current snapshot of variables, then runs the environment's current
verification. An explicit release refresh replaces those variables for future
deployments, re-runs, and rollbacks; historical variable values cannot be
reconstructed. It records rollback provenance and an audit entry.
Mutable container image tags
also remain mutable; use digests when exact image contents matter.

## Gates (know the 422s)

Enforced identically on web and API (source: `internal/gate/gate.go`):

- **Lifecycle order**: projects bound to a lifecycle deploy along its stage
  order. Skipping the previous stage → `422` (bypassable with `force=true`
  on the web deploy form `POST /projects/{id}/deploy`; the REST API
  `POST /api/v1/projects/{id}/deployments` does not accept `force`).
  Deploying to an environment outside the
  lifecycle → `422` and **force does not help**.
- **Approval**: stages with `requires_approval` park at `pending_approval`
  instead of running. Approve is admin-only.
- **Membership**: non-admin tokens need to be in the project; unknown or
  forbidden projects return `404`/`403`.
- **Lifecycle assignment**: only a global admin can attach a lifecycle on
  project creation or change its assignment. Other project admins can retain
  or remove an existing assignment. Assignment grants execution access to
  the lifecycle's shared variables, including secrets; unauthorized attempts
  return `403` before project creation or edits.
- **Parent deletion**: deleting environments or lifecycles is global-admin
  only because deletion also removes scoped/shared variables. Lifecycle
  deletion is `DELETE /api/v1/lifecycles/$ID` and returns `204`; projects
  using it become unassigned while existing snapshots remain intact.
- **Lifecycle stages**: adding, updating, reordering, or removing stages is
  global-admin only (`403` otherwise). Restoring a removed stage reactivates
  its retained scoped shared values for assigned projects.
  Create a stage with `POST /api/v1/lifecycles/{id}/stages` and `environment_id`.
  A positive `sort_order` selects an unused position and can leave gaps.
  Omitted, zero, and negative `sort_order` values append after the highest position.
  An occupied position or duplicate environment returns `409` without a stage change.
  A conflicting stage update also returns `409` and identifies `environment_id` or `sort_order`.
  Use `POST /api/v1/lifecycles/{id}/stages/reorder` with every stage ID in `stage_ids`.
  Reordering assigns consecutive positions from one in the requested sequence.
  Reordering preserves each stage's environment and approval requirement.
  A missing lifecycle returns `404`. Invalid stage permutations return `400` without a stage change.
- **Cross-project release**: deploying a release id under the wrong
  project → `404`.

## Scheduling

Manage project schedules with `GET/POST /api/v1/projects/$PID/schedules`,
`GET/PUT/DELETE /api/v1/projects/$PID/schedules/{schedId}`, and
`POST /api/v1/projects/$PID/schedules/{schedId}/toggle`. Create with
`release_id`, `environment_id`, 5-field `cron` (e.g. `* * * * *`), optional
`note`, `enabled=true`. The scheduler ticks once per minute — never test
sub-minute cron expectations.
Schedule creation and updates return `404` if the selected release is deleted
before the write commits.
An old image-less server release cannot be scheduled. Existing schedules
pointing at one disable on their due run and expose an actionable `last_error`.
Concurrent schedule edits take priority over an older scheduler observation.
Skipped, parked, and disabled occurrences preserve the edited schedule and its next execution time.
Transient storage failures leave the occurrence due for a later scheduler tick.
Intentional lifecycle gate skips advance to the next cron occurrence without changing `last_fired_at`.

### Deployment windows

Use these paths to inspect or replace weekly deployment windows.

- Environment default — `/api/v1/environments/$EID/deployment-windows`
- Project override — `/api/v1/projects/$PID/environments/$EID/deployment-windows`

Use `GET` to read the policy.
Use `PUT` to replace the entire policy.
Both return the policy with `200`.
Use `DELETE` to restore unrestricted environment starts or project inheritance (`204`).
Environment changes require a global administrator with a global token that permits administration.
Project changes require effective Maintainer permission.

For example, this policy permits weekday starts from `09:00` through `16:59` in server local time.

```json
{"mode":"custom","windows":[{"days":[1,2,3,4,5],"start":"09:00","end":"17:00"}]}
```

Use distinct start days from Sunday (`0`) through Saturday (`6`) in each window.
Use different start and end times in `HH:MM` format.
An earlier end time means the window continues into the next day.
Each policy can have up to 128 windows.
Any matching window permits a start.
Invalid window settings return `422`.

Project overrides replace the environment default.
Send `{"mode":"unrestricted"}` to permit starts at any time.
For a project, send `{"mode":"inherit"}` to use the environment default.
Omit `windows` in both cases.

Required approval precedes the window check.
After approval, poll `GET /api/v1/deployments/$DID/status`.
Status `queued` with a positive `window_opens_at` indicates a window hold.
The value gives the expected opening in Unix seconds.
The queue checks the current policy each tick and starts eligible work when a slot is available.
Running deployments continue when a window closes.
Runbooks and ArgoCD syncs are exempt.

With deployment permission, use `POST /api/v1/deployments/$DID/cancel` to cancel a held deployment.
Only a global administrator can bypass the window with `POST /api/v1/deployments/$DID/run-now`.
This operation records `deployment_window_run_now` and preserves normal queue limits.
Success returns `204`.
If the deployment has no window hold, the operation returns `409`.

## Request bodies

API JSON bodies and `/api/lint` bodies default to **4 MiB (4,194,304 encoded bytes)**.
The limit includes script text, escaping, and JSON overhead.
Send exactly one JSON object that matches the documented request schema.
Unknown fields, top-level `null`, extra documents, and trailing non-whitespace data return `400 {"error":"Invalid JSON body"}`.
Nested fields use the same strict schema validation.

Oversized input returns `413 {"error":"Request body too large"}` before any mutation.
Chunked requests use the same limit.
Whitespace after the object is allowed and counts toward the ceiling.
Control actions with no fields accept an empty body or `{}`.
Additional fields are rejected.

General web request bodies, including multipart bodies, default to a **16 MiB encoded byte** ceiling.
They return 413 when exceeded.
Package-repository forms and password changes default to separate 64 KiB ceilings.
Login and password reauthentication default to 64 KiB limits and retain their existing 400/422 error responses.
The server operator can configure these byte limits at startup.

Scripts must fit the applicable ceiling after JSON or form encoding.
Runbooks share one JSON ceiling across all steps.
Proxies can impose lower limits.

## Runbooks

Runbooks save immutable versions of ordered steps. Create one with
`POST /api/v1/projects/$PID/runbooks` and a JSON body containing `name` and
`steps` (`name`, `script_body`, optional `interpreter`, `timeout_seconds`,
`max_retries`, `execution_target`, `agent_selectors`, `container_image`, and
`variable_names`). Local runbook steps require an image. Save the next
version with `PUT /api/v1/projects/$PID/runbooks/$BID` and `steps`.
If `git_managed` is `1`, use the Git workflow below for definition changes, schedule changes, and deletion.
Direct writes to these settings return `409`.

`POST /api/v1/projects/$PID/runbooks/$BID/executions` takes
`environment_id` and optional `version_id`; omit the version or pass `0`
for the latest. Its response includes the runbook execution `id` and the
underlying `deployment_id`. Read the execution at
`/api/v1/projects/$PID/runbook-executions/$XID`, logs at `/logs`, and live
logs at `/logs/stream` (SSE by default, `?format=ndjson` for NDJSON).

Delete a locally managed runbook with `DELETE /api/v1/projects/$PID/runbooks/$BID`.
Send an empty body.
Successful deletion returns `204` without a response body.
Missing, deleted, or inaccessible runbooks return `404`.
Viewers receive `403` for API writes.
Unfinished executions or unconfirmed cancellation and cleanup return `409` with an explanation.
Finish or cancel executions before deletion.
Confirm cleanup before you repeat deletion.

Deletion removes the runbook from active lists and disables all its schedules.
Deletion prevents new executions, retries, saved versions, and schedules.
Saved versions, backing releases, artifact pins, completed executions, and logs remain for history.
Deleted runbook names remain reserved within the project.
Deletion does not provide restoration or permanent history removal.
Existing project and environment deletion policies still apply to retained history.

Read retained executions and logs through the existing runbook execution endpoints.
The `runbook_deleted_at` field uses the existing nullable integer format.
Its `Valid` field is `true` when the runbook is deleted.
Runbook definition and version endpoints return `404` after deletion.

Use `GET /api/v1/deployments/$DID/logs/page` for bounded history.
Pass `step_index=N` to filter to one step, or `step_index=-1` for unscoped deployment messages.
Runbooks support `GET /api/v1/projects/$PID/runbook-executions/$XID/logs/page`.
Cancel a runbook execution with `POST /api/v1/projects/$PID/runbook-executions/$XID/cancel`. It returns `cancelled` when canceled immediately or `cancellation_requested` while an agent stops it.
Responses contain `items`, `next_before`, `last_id`, `limit`, `before`, `byte_limit`, and `line_byte_limit`.
By default, each page contains at most 2000 entries, ordered by increasing persisted ID.
The default JSON response budget is 4 MiB, including its envelope.
The default display text budget is 16 KiB per field, including truncation markers.
Operators can change these budgets at server startup.
Read `limit`, `byte_limit`, and `line_byte_limit` from each page for the effective budgets.
Shortened entries include `truncated: true`.
Byte limits can reduce the number of entries on a page.
Complete persisted output remains available through full streams and exports.
Omit `before` for the newest page.
Pass a nonzero `next_before` as `?before=ID` to retrieve the preceding page.
A zero `next_before` means no older page remains.
Explicit zero, negative, malformed, or overflowing cursors return `400`.
Resume structured streams after `last_id`.

The existing `/logs` endpoints retain their complete JSON arrays.
Query `limit` does not bound these arrays or override page budgets.
Deployment `/logs` places unscoped rows first, then legacy remote rows, then scoped step rows.
Unscoped and scoped step rows use `created_at` descending, then persisted ID descending.
Legacy remote rows use producer sequence order.

Use `/logs/page` for increasing persisted IDs and bounded responses.
The `before` cursor is exclusive.
Runbooks also support `/logs.txt` for complete text export.

Startup recovery appends its reason to deployment notes and persists a deployment-log event.
Read the note through `GET /api/v1/deployments/$DID`.
Server warnings include the deployment ID, resulting status, and recovery reason.
Confirmed local cleanup does not confirm remote cleanup.
Unconfirmed cleanup keeps retries blocked.

Deployment and runbook pages use the captured row and byte budgets for history and live retention.
Defaults are 2000 displayed entries and 4 MiB of previews.
On deployment detail pages, collapsed step panels lazy-load on expand and use per-step **Older logs** to prepend earlier rows in place.
On runbook pages and direct `?before=` links, use **Older logs** to view earlier output with live updates paused and **Latest logs** to resume live updates.
Use **Export all logs** to download complete history.
Deployment step states remain available when their output leaves the displayed window.
Older output pages show current step states.

Set log budgets with the `DURPDEPLOY_LIMITS_LOGS_` environment prefix or the `limits.logs` YAML section.
The fields are `page_bytes`, `line_bytes`, `preview_batch`, `pending_bytes`, `export_batch`, and `page_rows`.
Use the uppercase field name after the environment prefix.
Environment values override YAML. Restart the server after changes.
Inspect captured settings with `GET /api/v1/admin/resource-config` as an admin.
All values must be positive. Preview lines require at least 128 bytes.
The page budget must cover 18 times the line budget plus 2048 bytes.
The pending buffer bounds server script output, including each incoming write before newline processing.
Overflow cancels the attempt and drops ambiguous output before redaction can leak it.
Agent protocol event and batch limits remain fixed.
Log settings do not change stored history or complete exports.

Default HTTP limits allow five seconds for headers and 30 seconds for the complete request, including headers.
Ordinary responses have a default 60-second write budget.
Deployment and runbook SSE and NDJSON streams have no total lifetime limit.
Each event write and flush has a default 60-second deadline.
The server operator can configure these timeouts at startup.
Consume streams continuously and reconnect after disconnects.

An operator's reverse proxy may impose additional limits.

Deployment logs also support structured SSE at
`GET /api/v1/deployments/$DID/logs/stream?format=structured`. Each `log`
event has an SSE `id` and JSON fields `id`, `line`, `step`, `step_index`
(nullable for legacy/unassigned output), `created_at`, `display_timestamp`,
and optional `state`
(`waiting`, `running`, `succeeded`, `failed`, or `cancelled`). Step indices
are zero-based snapshot positions; duplicate names remain separate. State
events are trusted lifecycle records, not parsed script output. `created_at`
is the persisted Unix time in seconds. `display_timestamp` formats that time
as `YYYY-MM-DD HH:mm:ss` in the server's local timezone, matching timestamps
on the deployment page before and after refresh. Resume with
`Last-Event-ID` or an initial `after` query parameter. A terminal deployment
drains its logs, sends `event: complete` with JSON `status`, then closes;
clients should close their EventSource on that event. Default SSE/NDJSON and
plain-text export retain their formats.

Queued cancellation saves a `cancelled` lifecycle log for each frozen step.
Each log explains `Not run: cancelled while queued` and why no output exists.
The web page retains this explanation after reload.
Cancellation after execution starts retains its existing step states and output.

Add `preview=true` to a structured deployment or runbook stream to receive bounded display text.
Shortened events include `truncated: true` and a visible truncation marker.
Omit `preview`, or use `preview=false`, to receive complete text.
Invalid `preview` values return `400` before the stream starts.
Preview streams preserve persisted IDs, lifecycle states, replay cursors, and the final completion event.

Execution location entries appear in the existing `line` field before script output.
Server container attempts identify the physical host, runtime, container name, image reference, interpreter, and attempt number.
Remote steps also record the selected agent name and ID.
Remote log entries include the authenticated `agent_id` to distinguish interleaved fan-out output.
Remote log acknowledgments track durable receipt separately from redaction readiness.
If redaction retention exceeds capacity, the server masks the remaining output for that claim.
This suppression survives restarts and can hide otherwise safe text.
Sequence gaps remain subject to independent raw storage and distance limits.
Embedded NUL characters and line separators appear as escaped text.
Remote step log labels apply the same masking as claim-start labels.
Long labels are shortened to fit database limits.
Each log line retains its authenticated `agent_id`.
Agent attempts distinguish `container` from `host/shell` and record each retry and fan-out target.

Unavailable physical hostnames appear as `unknown`.
Containerized host agents without runtime information can set `DURPDEPLOY_AGENT_HOSTNAME` to the physical machine hostname.
Historical logs retain their original information.

Default text SSE also emits `complete` after terminal log replay.
Close its EventSource on that event.
Initial text replay preserves remote sequence order and checkpoints its cursor after replay.
Subsequent text events use persisted log IDs.
Resume text SSE with `Last-Event-ID` or `after`.
An interrupted initial replay repeats history instead of skipping out-of-order rows.

NDJSON retains `line` and `step` fields and closes after terminal replay.
Live NDJSON keeps its existing empty `step` field.
All stream formats recover missed broker notifications from persisted logs.

Open streams recheck credentials, current roles, and project membership each second.
Revocation ends responsive streams within approximately two seconds.
With default settings, a stalled consumer can delay closure up to 62 seconds.
Custom stream-write timeouts change this bound to their event budget plus approximately two seconds for authorization checks.
Authorization failures and database errors close the stream.
Runbook streams use the execution's project membership.

Errors before a structured stream starts use the usual JSON `error` envelope,
including invalid cursors, missing deployments, and startup failures.

Project and global notification credentials are write-only, including for administrators.
GET and PUT responses return empty `slack_webhook_url`, `gotify_token`, and `discord_webhook_url` fields.
The corresponding `*_configured` fields report whether stored credentials exist.
Blank or omitted credential fields preserve stored values in PUT requests.
Gotify tokens require an unchanged `gotify_url` after trimming surrounding URL whitespace.
Changing or removing the URL clears the saved token unless you supply a replacement.
An omitted, empty, or whitespace-only URL disables the destination.
Case, port, path, escaping, query, and trailing-slash changes count as destination changes.
Delivery skips Gotify when its URL or token is absent.
Set `clear_slack_webhook_url`, `clear_gotify_token`, or `clear_discord_webhook_url` to `true` to clear a credential.
Clear flags take precedence over replacements.
The server retains credentials for delivery.
Existing write permissions still apply.
Email recipients and Gotify server URLs remain readable.

Use comma-separated bare email addresses for `notify_emails`.
Empty entries are ignored.
Control characters or invalid addresses return `422` without saving changes, even when SMTP is disabled.
Notification URL validation errors return `400` through the API and `422` through web forms.
Notification URLs reject local names, blocked IP literals, ambiguous numeric hosts, and IPv6 zone identifiers.
They also reject `host.containers.internal`, including case and root-dot variants.
Save-time host checks use no DNS lookups.
Delivery retains its independent public-IP restrictions.

Notification history omits provider error details that can contain credentials.
If notification settings cannot be loaded, history records a generic failed status instead of `skipped`.
Notification failures do not change deployment results.
Inspect server warnings for `load notification settings failed` or `write notification history failed`.
These diagnostics include safe event and entity identifiers without credentials or driver error details.

Execution actions are `POST .../$XID/cancel`, `/approve` (admin only),
and `/retry` (after a terminal status). Retry returns `409` while the source
execution has a lost or unconfirmed remote outcome; inspect the agent before
retrying. Retry also returns `409` while container cleanup remains unconfirmed.
Local cleanup requires a successful startup runtime sweep; agent cleanup
requires a ready v3 poll. Confirmed agent cleanup permits retry without
changing the historical `cleanup_unconfirmed` result.

`GET /api/v1/projects/$PID/runbook-executions?limit=100&offset=0`
returns `{items, total, limit, offset}`. The default page has 100 items;
the maximum is 1000. `POST /api/v1/projects/$PID/runbooks/$BID/schedules`
takes `environment_id`, five-field `cron`, and optional `version_id`.
Omit the version or pass `0` to follow the latest saved version. Disable a
schedule with `POST .../schedules/$SID/disable`.

The web UI starts at `/projects/$PID/runbooks`. It supports editing,
execution history, live logs, approval, cancellation, retry, and schedules.
Deleting a project with a pending, running, approval-gated, or unconfirmed
remote runbook returns `409`. Approve an approval-gated execution, then wait
for a confirmed terminal status (or cancel it after it starts) before deleting
the project. An unconfirmed remote outcome needs operator inspection.
Deleting an environment with any active or unconfirmed remote deployment
also returns `409`.
Once deployments are terminal, environment deletion removes their history.

### Git-managed runbooks

Use `/api/v1/projects/$PID` as the base for these routes.
Configure the shared source with `PUT /steps/git-source` as a Project Administrator.
Store the version 1 manifest at `runbooks/runbooks.yaml` under the configured folder.
Resolve script paths relative to the manifest.
A runbook-only repository needs no `steps.yaml`.
See `docs/git-steps.md` for an example and migration steps.

As a Project Administrator, download `GET /runbooks/git-export` for the current definitions, files, and schedules.
To push a new branch, send `POST /runbooks/git-export/push` with the Git step push options except `include_argocd`.
Review scripts for embedded credentials first.
Keep secret and variable values in DurpDeploy.

As a Project Maintainer or Administrator, follow these steps.

1. Request a check with `POST /steps/git-check` or wait for polling.
2. Read `GET /runbooks/git-preview`.
3. Check `last_error`, `applied_sha`, `pending_sha`, and each diff in `changes`.
4. If `requires_adoption` is true, obtain confirmation before setting `confirm_adoption: true`.
5. If `requires_deletion` is true, obtain confirmation before setting `confirm_deletion: true`.
6. Send the reviewed `preview_token` and applicable confirmations to `POST /runbooks/git-import`.
7. On `409`, resolve the conflict and review a fresh preview.

One approval applies all runbook changes and schedules atomically.
Deployment steps require a separate approval.
Approval does not start an execution.
Adoption keeps existing IDs and history.
Removing a managed runbook from the manifest proposes soft deletion.
Deletion disables schedules and reserves the name.
An absent or invalid manifest does not delete runbooks.

Read `GET /runbooks/$BID/schedules` for the schedule name (`git_name`), configured state (`git_enabled`), local pause (`git_paused`), and effective state (`enabled`).
The manifest accepts `version: latest` or a saved version number.
Keep schedule names stable across edits.
As a Project Maintainer or Administrator, send an empty `POST /runbooks/$BID/schedules/$SID/pause` to stop future runs.
The pause survives imports and restarts.
If Git enables the schedule, send an empty `POST /runbooks/$BID/schedules/$SID/resume` to resume.
Both actions return `204` on success.

## Inspect variables while authoring steps

Call `GET /api/v1/projects/{id}/variables/available` to inspect current variable definitions.
The endpoint requires project access and honors scoped-token grants.
It returns `configured`, `predefined`, `environments`, `context`, and `warnings`.
Environment choices contain only IDs and names.
Secret values are `null` and are never decrypted for this view.
Non-secret values follow existing project inspection permissions.

Set `environment_id` to select an eligible environment.
Without it, the response shows scope alternatives without an effective environment.
Set `step_id` to load a saved project step's metadata.
The optional draft fields override that metadata:

- `interpreter`: `bash`, `pwsh`, `powershell`, or `python3`.
- `execution_target`: `local` or `agent`.
- `agent_execution_mode`: `host` or `container`. Local steps require `host` in this field.
- `variable_names`: comma-separated names. An explicit empty value removes the saved restriction for this preview.

Each definition includes its source, scope, secret flag, effective flag, status, reason, and copyable reference.
`overridden_by` identifies the winning definition by its `key`.
Configured statuses include `available`, `excluded`, `overridden`, `out_of_scope`, `requires_environment`, `conditional`, and `unsupported`.
Python references require `import os`.
References contain variable names, never values.

Predefined paths remain conditional because authoring has no deployment package or approval context.
`ARTIFACT_PATH` requires a package.
`DURPDEPLOY_STAGE_DIR` requires managed deployment staging.
`DURPDEPLOY_APPROVED_DIR` requires an approved artifact volume and is unsupported on the current remote agent.
Managed paths bypass configured-variable restrictions when injected.
Their values are assigned at execution.

`DURPDEPLOY_ENVIRONMENT_NAME` and `DURPDEPLOY_ENVIRONMENT_ID` have `status: "available"` and null values in authoring metadata.
Both variables bypass `variable_names` and become fixed when DurpDeploy accepts a deployment.
Legacy conflicts have `status: "overridden"` and an `overridden_by` runtime key.

Host process environments and server configuration are excluded.
This endpoint does not change snapshots, precedence, injection, or permissions.

Invalid context returns `400`.
A missing or foreign step returns `404`.
For lifecycle projects, an environment outside the lifecycle returns `422`.
For projects without a lifecycle, a missing environment returns `404`.
Responses use `Cache-Control: no-store`.

## Endpoint cheat sheet

Lifecycle variables are shared by every project assigned to that lifecycle.
Global admins manage them with `GET/POST /api/v1/lifecycles/{id}/variables`
and `GET/PUT/DELETE /api/v1/lifecycles/{id}/variables/{varId}`. The write body
uses the same `name`, `value`, optional `environment_id`, and boolean `secret`
fields as project variables. Names must be shell identifiers of at most 255
characters. A scoped environment must be a current lifecycle stage. Secret
values are masked in responses; a blank value on an existing secret preserves
it. Reserved artifact and container variable names are rejected.

Project members can read `GET /api/v1/projects/{id}/variables/inherited` for
the lifecycle source and any same-scope project override. The existing project
variables endpoint continues to return only project-owned rows.
Set `sort=name` on `GET /api/v1/projects/{id}/variables` to list matching names together in environment ID order.
Use `PUT /api/v1/projects/{id}/variables/{varId}/group` to update the values for a group in one transaction.
Use the ID of any scoped override for `varId`.
Send `{"overrides":[{"id":12,"value":"example"},{"id":13,"value":""}]}` with each editable override in the group.
Use an empty value to preserve a stored secret or clear a nonsecret value.
If a lifecycle excludes an environment, omit its override.
Expect `204` on success or `409` if the group has changed.
To override,
create a project variable with the same name and environment scope. Delete that
project variable with `DELETE /api/v1/projects/{id}/variables/{varId}?reset=inherit`
to reset inheritance. This removes all matching local rows in that name/scope,
including legacy unscoped duplicates, while retaining other scopes. Ordinary
DELETE without the query parameter removes only the selected row.
From highest to lowest priority:
project environment, lifecycle environment, project unscoped, lifecycle
unscoped. Removing a lifecycle stage excludes its scoped shared values from
future deployments. Releases and runbook versions snapshot only project-owned
variables. Each new deployment, re-run, rollback and runbook execution resolves
the project's current lifecycle variables and scope, then captures encrypted
values for that execution. No release refresh is needed after a shared edit.
Queued, approval-waiting and active executions retain their captured values,
including secrets for consistent log redaction. Historical releases that already
contain merged values are not migrated; recreate them when upgrading.

| Resource | Endpoints |
|----------|-----------|
| Projects | `GET/POST /api/v1/projects`, `GET/PUT/DELETE /projects/{id}` |
| Environments | same shape under `/environments` |
| Steps | `/api/v1/projects/{id}/steps[/{stepId}]` (`POST/GET/PUT/DELETE`, `PATCH /steps/reorder`) |
| Variables | `/api/v1/projects/{id}/variables[/{varId}]` |
| Inherited variables | `GET /api/v1/projects/{id}/variables/inherited` |
| Available authoring variables | `GET /api/v1/projects/{id}/variables/available` |
| Shared lifecycle variables | `/api/v1/lifecycles/{id}/variables[/{varId}]` (global admin) |
| Releases | `/api/v1/projects/{id}/releases[/{relId}]` (`GET/POST/DELETE`), `GET .../deployment-targets`, `POST .../refresh` |
| Deployments | `POST /api/v1/projects/{id}/deployments`, `GET /api/v1/deployments` (member projects; global admins see all; optional positive `project_id` filter) |
| Deployment detail | `GET /deployments/{id}`, `/status`, `/logs`, `/logs/{logId}`, `/logs/stream`, `/events` (text SSE alias), `/logs.txt` |
| Actions | `POST /deployments/{id}/cancel\|redeploy\|retry\|rollback\|run-now`, `POST /deployments/{id}/steps/{stepIndex}/retry`; admin-only `POST .../approve` |
| Lifecycles | `/api/v1/lifecycles[/{id}]`, `POST /lifecycles/{id}/save`, `/stages`, `/stages/reorder`, `POST /stages/{stageId}/delete` |
| Schedules | `/api/v1/projects/{id}/schedules[/{schedId}]`, `POST .../schedules/{schedId}/toggle` |
| Runbooks | `/api/v1/projects/{id}/runbooks[/{runbookId}]`, `GET .../versions/{versionId}`, `/runbook-executions[/{executionId}]` |
| Notifications | `GET/PUT /api/v1/projects/{id}/notifications`, `GET /api/v1/admin/notifications`, `GET/PUT /api/v1/admin/notifications/settings` |
| Admin / diagnostics | `GET /api/v1/admin/stats`, `GET /api/v1/admin/db-tables`, `GET /api/v1/admin/tokens`, `DELETE /api/v1/admin/tokens/{id}`, `POST /api/v1/admin/agents/{id}/retry-pair`, `/api/v1/admin/argocd/instances[/{id}]` (`GET/PUT/DELETE`, `PUT .../credentials/{credentialID}`, `DELETE .../grants/{grantID}`) |
| Users/tokens | admin under `/api/v1/admin/...`; `/api/v1/users/me`; `POST /api/v1/tokens` (`{"name":"..."}`) mints another token for yourself — 201, plaintext is in the `id` field of the reply |

User updates require `name` and `role` in `PUT /api/v1/admin/users/{id}`.
Set `role` to `viewer`, `deployer`, `maintainer`, or `admin`.
An omitted, empty, null, or unknown role returns 422 before the account update starts.
User profile and optional password updates commit together.
A password or role change removes browser sessions and pending MFA challenges in the same transaction.
If any account update fails, the original account and browser-auth state remain unchanged.
API tokens remain valid and use the current account permissions.
OIDC role synchronization applies the same browser-auth invalidation policy.
After a role change, complete a new login before using browser pages.

Local user updates and deletions must leave at least one administrator.
The API returns 422 if a local mutation would remove the final administrator.
Create or promote a replacement administrator before demoting the current administrator.
OIDC role mappings remain provider-authoritative.
Use `durpdeploy admin create` for host recovery when no administrator remains.

Release creation and refresh capture step fields and agent selectors from one consistent source version.
Later step edits do not change a stored release until refresh.

## Inspect deployment targets for a release

Call `GET /api/v1/projects/{id}/releases/{relId}/deployment-targets` to read candidate environments for a release.
Pass `?operation=script` or `?operation=argocd` to select the deployment mode explicitly.
If you omit `operation`, DurpDeploy selects `argocd` for projects with ArgoCD targets and `script` otherwise.
An unknown `operation` returns `400`, and `operation=argocd` without configured ArgoCD targets returns `409`.

For a project with a lifecycle, `environments` follows lifecycle stage order.
The `default_environment_id` field identifies the first eligible stage that has no successful deployment of that release.
Failed, cancelled, running, single-step retry, and check-mode deployments do not advance `default_environment_id`.
If the project has no lifecycle or every stage already has this release, `default_environment_id` is `null`.
The web deployment form and the project **Deploy to** button use the same target.
The project hides the button while that environment has an active deployment.
The button starts one deployment and leaves existing rollouts unchanged.
For scripts, send `release_id` and the default target as `environment_id` to `POST /api/v1/projects/{id}/deployments`.
For ArgoCD, review the sync plan before you confirm it.

## Select release steps for a deployment

Read `GET /api/v1/projects/{id}/releases/{relId}` to get `steps_json` and `steps_snapshot_sha256`.
Send `POST /api/v1/projects/{id}/deployments` without `selection` to run all release steps.
To run a subset, include `selection` with `snapshot_sha256` and zero-based `step_indices`.
The server executes included steps in original release order.
Excluded steps are recorded as `operator_excluded` and never execute.

The server rejects `selection: null`, empty `step_indices`, negative indices, duplicates, and out-of-range indices with `422`.
If `snapshot_sha256` does not match the current release snapshot, the server returns `409`.
Fetch the release again and review the updated steps before retrying.

By default, every step sets `requires_previous_staging` to `true`.
Step index `0` never requires earlier staging.
If you exclude an earlier step, later included steps with `requires_previous_staging: true` fail validation with `422`.
As a Maintainer, set `requires_previous_staging: false` on a step before creating or refreshing the release.
Operators cannot override `requires_previous_staging` during deployment creation.

Steps from the first artifact-producing approval step through the final release step form a protected segment.
Include or exclude that complete segment together.
Partial selection inside the protected segment returns `422`.
Mandatory environment verification steps remain outside operator step selection and still run.

Read `step_selection` and `steps` from `POST /api/v1/projects/{id}/deployments` and `GET /api/v1/deployments/{id}`.
Re-running or retrying a deployment preserves its frozen step selection and frozen step snapshot.
Scheduled deployments continue to run all release steps by default.

## Getting help

- Swagger: `https://<your-host>/api/swagger/` — full request/response shapes.
- Remote CLI: <https://gitlab.durp.info/durfy/apps/durpdeployctl> — installation, command help, compatibility, and examples.
- Server docs: <https://github.com/DeveloperDurp/durpdeploy>.
## Passing files between deployment steps

Deployment steps receive `DURPDEPLOY_STAGE_DIR`, even with a `variable_names` restriction.
Write or copy files into this directory to pass them to later steps in the same deployment.
Server containers and agent containers use `/stage`.
Agent host steps use a private directory on that agent.
For example, run `cp build.tar "$DURPDEPLOY_STAGE_DIR/build.tar"` in a producing step.
Read the file through the same variable in a later step.

The server automatically transfers all staging files between jobs, including jobs on different agents.
Upgrade each participating agent to a build that reports `X-DurpDeploy-Staging: staging/1`.
Older agents cannot receive these deployment jobs.
Active staging requests do not consume the assigned run's step timeout.
Each agent in a parallel step receives the same input snapshot.
The server combines independent changes and deletions after every agent succeeds.
Identical changes are accepted, but conflicting changes fail the deployment.

Only regular files and directories transfer.
Each snapshot permits 512 MiB of file content and 20,000 file and directory entries.

Staging publication checks cancellation before each encrypted 1 MiB chunk.
Canceled publication closes temporary spools without publishing partial snapshot data.

File modes and ownership are normalized during transfer.
The server encrypts transfer snapshots at rest and restricts downloads to the assigned agent's live claim.
Use `GET /api/v1/deployments/{id}/staging` to list active transfer metadata without file contents.

By default, each remote step permits 64 agent outputs, 2 GiB of canonical input archives, and 200,000 merge entry visits.
Set `DURPDEPLOY_LIMITS_MERGE_AGENT_OUTPUTS`, `DURPDEPLOY_LIMITS_MERGE_ARCHIVE_BYTES`, and `DURPDEPLOY_LIMITS_MERGE_ENTRY_VISITS` before server startup.
Use `limits.merge.agent_outputs`, `limits.merge.archive_bytes`, and `limits.merge.entry_visits` in YAML.
Environment values override YAML. Inspect the captured budgets with `GET /api/v1/admin/resource-config` as an admin.
Archive bytes include the base and duplicate outputs.
Entry visits count the base once, then base and output entries for each agent.
Excess input fails the step with `staging merge budget exceeded` before downstream execution.
Cleanup still runs. The final merged tree must satisfy the captured staging payload, entry, and archive budgets.
Archive and output-count checks precede input decryption. Entry-visit checks precede output comparison and content copying.
Restart the server after changing budgets. Create a new deployment to repeat a failed merge.
These merge settings apply to the server.

Staging uploads, staging downloads, and agent package downloads share one admission budget per server process.
By default, the server admits four concurrent transfers, with one active request per authenticated agent.
Operators can change these budgets with `DURPDEPLOY_LIMITS_TRANSFER_GLOBAL` and `DURPDEPLOY_LIMITS_TRANSFER_PER_AGENT` at server startup.
Excess agent transfer requests receive HTTP `429` with `Retry-After: 1` before expensive work starts.
The pinned agent retries these responses automatically.
Permits cover one server process and release after success, failure, cancellation, or disconnect.
Invalid deployment IDs return HTTP 400.
This endpoint returns an empty array after cleanup.
Use `GET /api/v1/admin/audit?action=publish_staging` to identify staging publishers after cleanup.
Each successful upload audit records the authenticated agent ID in its details JSON field `agent_id`.

Each deployment starts with an empty directory. Files survive step completion
and retries; failed attempts can leave partial files. Publish completed outputs
with a temporary file and atomic rename when a retry must not consume partial
data. Ordinary step `/tmp` files remain private to each attempt.

The runtime also needs the digest-pinned Alpine staging helper documented in
`docs/deploy.md`; an offline installation must preload it alongside step
images before launching deployments.

The staging and approved paths are reserved: variable create/update requests
return 422 for `DURPDEPLOY_STAGE_DIR` and `DURPDEPLOY_APPROVED_DIR`, including
blank-secret updates. Step variable selections cannot include them. Staging
is writable, noexec, nosuid, and nodev, backed by a bounded temporary volume
(512 MiB plus 20,000 host pages, 40,002 inode units). These filesystem bounds do
not impose a RAM ceiling or CPU quota on local step containers. The staging
helper retains its own resource limits. The volume is removed on success,
failure, cancellation, or shutdown; startup reclaims orphaned volumes within
the configured runtime namespace. Unconfirmed removal yields
`cleanup_unconfirmed` and blocks retry until a successful startup runtime sweep
changes the deployment to `failed`, even if a later cleanup attempt removed
the remaining resources. This preserves the existing conservative recovery
contract for local execution.

Server container process and thread budgets use the startup settings `limits.container.pids` and `limits.container.helper_pids`.
Their defaults are 128 for workloads and 32 for staging helpers.
The environment variables are `DURPDEPLOY_LIMITS_CONTAINER_PIDS` and `DURPDEPLOY_LIMITS_CONTAINER_HELPER_PIDS`.
Both values require positive integers and a server restart.
Configure container limits independently on the server and each agent.
Host-mode scripts do not receive a container PID budget.

Server `/tmp` capacity uses `limits.container.tmpfs_bytes`.
Approval generation and approved-context execution add the artifact download budget.
Staging helpers use `limits.container.helper_cpus` and `limits.container.helper_memory_overhead_bytes`.
Their memory limit includes the staging filesystem capacity.
Staging snapshots use `limits.staging.payload_bytes` and `limits.staging.entries`.
Their environment variables are `DURPDEPLOY_LIMITS_STAGING_PAYLOAD_BYTES` and `DURPDEPLOY_LIMITS_STAGING_ENTRIES`.
Entries include implicit parent directories. Defaults are 536870912 content bytes and 20000 entries.
Snapshot transfers, merges, and approval contexts enforce the captured budgets.
Lower budgets can reject saved contexts without changing their encrypted data.
Staging capacity includes one page per entry. Its inode budget is twice the entry count plus two.
The runtime rounds filesystem capacity to whole pages. Helper memory adds its configured overhead.
The logical snapshot budget is smaller than this filesystem allowance.
Each process enforces its local staging and archive budgets.
The environment variables use the `DURPDEPLOY_LIMITS_CONTAINER_` prefix and the uppercase field name.
Restart the executor after changing its container settings.

The server purges transfer snapshots when the deployment ends, except for saved retry inputs.
New retries can use the encrypted input archive for 24 hours after the original failure.
An admitted retry keeps the archive until it finishes.
Agents remove their private staging files before reporting completion or cancellation.
Host jobs stop all remaining descendants before transfer, retry, or cleanup, including detached processes.
If process cleanup cannot be confirmed, the agent retains staging and exits for service-wide cleanup.

Staging is not shared between deployments or runbooks.
Existing local staging remains available within a runbook execution.
Runtime staging lasts for one execution and ends at an approval pause or restart.

Pinned release packages use `ARTIFACT_PATH` outside writable staging.
Container jobs mount this package at `/artifacts` with read-only access.
Host jobs receive a private package directory with read-only file permissions.
If an agent withdraws `artifact/1`, incompatible waiting package jobs fail before dispatch.
Bash post-deployment verification receives the package in a server container, including releases with only agent steps.
If Bash verification is configured, keep server container execution enabled.

Local steps accept `network_mode` (`none` by default, or `bridge`). Artifact
gates use `approval_artifact_path`, `approval_review_path`, and
`approval_review_format` (`summary` or `terraform`), relative to
`DURPDEPLOY_STAGE_DIR`. Local Terraform gates also accept
`skip_approval_when_no_changes` (`false` by default). The server rejects
`skip_approval_when_no_changes: true` on non-gated steps, `summary` gates,
agent steps, and runbooks. Release and deployment snapshots preserve this
setting.
After a step edit, refresh the release and start a new deployment.
**Re-run** keeps the original deployment steps.

Automatic approval requires `format_version: "1.2"` and `errored: false`.
Terraform must report `complete: true` and `applyable: false`.
OpenTofu 1.13 omits both fields.
For OpenTofu, add the numeric `tofu plan -detailed-exitcode` result to the saved plan review as `opentofu_plan_exit_code`.
Only exit code `0` permits automatic approval.
Exit code `2` requires approval.
For other exit codes, fail the producer step.
Never infer the result from log text or resource counts.
If the gate reports `missing_status_flags`, check the plan producer and the review JSON.

All resource and output actions must be `["no-op"]`,
with no drift, moves, imports, deferred changes, or failed checks. The server
continues the deployment with the exact saved artifact and sets
`decision_kind: "automatic_no_changes"` with no human approver. It also records
an `artifact_approval_skipped` audit event. Plans with changes, output-only
changes, missing status flags, older formats, or indeterminate results still
wait for manual approval. `review_source: "step_output"` and
`review_verified: false` remain unchanged, and lifecycle or pre-deployment
approvals remain unchanged. A gated deployment pauses before the next step and
reserves its project/environment slot; later deployments and runbooks for that
same project and environment queue until it completes, is
rejected, is cancelled, or expires. Artifact approval retains its queue slot.
Other projects can deploy to that environment concurrently. The same project
can also deploy to other environments concurrently. Queue positions and active
work links refer only to the deployment's project/environment pair.

Gate producers must run locally in deployment releases.
Gated deployments can include agent steps, but cannot use automatic retries.
Runbooks and agent steps cannot produce approval gates.
Local steps receive approved artifacts through the read-only `DURPDEPLOY_APPROVED_DIR` directory.
If agent delivery needs apply results, write those files to `DURPDEPLOY_STAGE_DIR` in the local apply step.

Both approval paths and
an explicit review format are required together; an empty format is rejected.
Approval bundles and review JSON have no application byte limits.
API and browser previews show at most 100 resources and 1 MiB of resource text.
Oversized values or sensitivity metadata omit the affected side in full.
The API reports `preview_truncated`, `resources_omitted`, and per-resource `omitted_fields`.
Preview bounds do not change approval counts, stored context, or artifact downloads.
Sparse staging files are rejected before export.
Runtime staging capacity, scratch capacity, disk space, and memory still constrain execution.
If approval publication fails, the generation step reports `failed`.
Read the `Artifact approval failed:` diagnostic in `GET /api/v1/deployments/{id}/logs.txt`.
Read `skip_approval_when_no_changes` in `GET /api/v1/deployments/{id}/artifact-gates` to check the deployment snapshot.
The endpoint also returns counts, checksums,
revision, expiry, status, `no_change_classification`, `classification_reason`,
`decision_kind`, `decision_reason`, and approver metadata, including
`decision_ready` (true only while the deployment is waiting for a decision
and this gate is awaiting and unexpired),
`review_format` (`terraform` or `summary`), `review_source: "step_output"`
and `review_verified: false`: counts are
unverified producer claims, not an independent analysis of the artifact.
Use trusted tools to inspect the exact downloaded artifact before approving.
Checksums establish byte identity, not review accuracy. Generation and apply
scripts remain trusted; a gate does not sandbox them to plan/apply semantics.
Write-capable project members can download `/{stepIndex}/artifact`; viewers
cannot. They can also inspect `/{stepIndex}/review`, which returns `resources`
with resource addresses, ordered actions, formatted before/after JSON strings,
per-attribute `attributes` diffs (`add`, `remove`, `update`, `redacted`,
`unchanged`), and `changed_count`, `redacted_count`, and `unchanged_count`
totals. Masked values compared on both sides are classified as `redacted` rather
than `unchanged` so reviews never falsely claim a secret stayed the same or
reveal whether it changed. Terraform sensitivity masks and known secret release variables are
redacted; unknown values are labelled `(known after apply)`. Configuration,
variables, and outputs are omitted. This producer-supplied view retains
`review_source: "step_output"` and `review_verified: false`; it is not an
independent decoding of the saved binary plan. Summary-format gates return no
resources. Expired or unavailable reviews return 409. The deployment UI's
**View resource changes** disclosure loads this view on demand.
Administrator-only
`/{stepIndex}/approve` and `/{stepIndex}/reject` accept
`{"revision":1,"sha256":"..."}`. Stale or duplicate decisions return 409.
Wait for `decision_ready: true` before submitting a decision. A gate can be
published while container cleanup is still finishing; its status alone does
not imply readiness. Readiness is advisory; decisions still validate identity,
expiry, deployment state, and artifact integrity at submission time.
Approved context is read-only at `DURPDEPLOY_APPROVED_DIR`; apply the saved
artifact exactly, never regenerate it. Gated scripts and logs remain visible
under normal permissions and secret-variable log redaction. Keep Terraform
JSON in the review file; printing it can expose plaintext sensitive values. Gates
expire after 24 hours; the minute worker records expiry and releases queues.
Polling is read-only, and expired downloads and decisions return 409 immediately.
Stopped container references retain pinned image IDs through waits and restarts;
maintenance removes them after terminal decisions. Encrypted terminal bundles
are removed after seven days. See `docs/artifact-approval.md` for Terraform setup.

## Generic ZIP packages

Each project has one active HTTPS ZIP repository. Saving it automatically
enables packages for future release snapshots; no separate selection is needed.

- `GET/PUT/DELETE /api/v1/projects/{id}/package-repository`
- `POST /api/v1/projects/{id}/package-repository/test` with `{"version":"1.6.0"}`
- `GET /api/v1/projects/{id}/releases/{relId}/artifact` (pin or `null`)

Repository bodies contain `url_template`, `auth_type` (`noauth`,
`bearer`, or `basic`), `username` (basic only), and `credential` (token or
password). Use exactly one `{version}` in the HTTPS URL path, for example
`https://repo.example/app/{version}/package.zip`. URL credentials, query
strings, and cross-origin redirects are rejected. Private HTTPS destinations
are allowed; loopback and link-local destinations are blocked. Configure normal
system trust for a private repository's TLS certificate; TLS verification is
never disabled.

Repository save-time checks reject local names, blocked IP literals, ambiguous numeric hosts, and IPv6 zone identifiers.
Use canonical IP literals instead of integer, shortened, octal-looking, or hexadecimal forms.
These checks preserve private repositories, including `host.containers.internal`.
Save-time checks use no DNS lookups and preserve the stored URL template text.
Delivery retains its independent destination restrictions.

Artifact versions cannot be dot segments (`.` or `..`) or contain path
separators. ZIP paths must fit Linux staging filesystems: at most 255 bytes per
component and 4,000 bytes per relative path.

GET returns the active configuration or `null`. PUT configures or replaces it
and returns 200. DELETE disables packages for future snapshots, retaining source
records and credentials required by existing pins. Replacing the URL template,
auth type, or username creates a new source record rather than altering old pins.
Credentials are encrypted and omitted from all responses. A blank credential
preserves the current secret only when those source fields are unchanged.
Supply new credentials when replacing an authenticated source.
To rotate a retained historical source, save its exact URL template, auth type,
and username again with an explicit credential. This reactivates that source
record and updates the credential used by existing pins without changing them.

The test endpoint downloads and validates the requested ZIP without creating a
release. Success returns `exists: true`, the resolved `url`, `version`, `sha256`,
and compressed ZIP `size`. Invalid versions/ZIPs return 422; missing configuration
returns 404; upstream fetch failures return 502 and do not claim the package is
absent. Generic templates do not provide version discovery or listing.

Release creation captures the repository, URL and version without a pull.
Deployment creation copies that package generation; the first successful ZIP
pull validates and atomically records SHA-256/size on every pending copy before
any step runs. Concurrent pulls with different bytes produce one winning pin
and a checksum failure. Re-runs retain the original generation even after
release refresh. Refresh explicitly downloads and validates the current package
and replaces only the release pin. Deployments use current credentials for
their captured repository and reject content that no longer matches their pin.

Runbook create/save accepts `artifact_release_id`, selecting an existing release
in the same project that has a package attachment, including a pending pull.
It is required while a project repository is selected. The runbook version
copies that package generation; later refreshes of
the source release do not change it. Runbook version responses include
`artifact` (the copied pin or `null`).

Deleting the source project release removes its completed deployment history and
its own artifact pin, but retains copies held by saved runbook versions. Those
copies clear `source_release_id` and remain executable with their pinned bytes.
When editing a saved runbook, `keep_artifact_pin: true` copies its latest pin
directly, including when its source release has been deleted. This cannot be
combined with `artifact_release_id` and is not valid for creating a new runbook.
The web edit form defaults to "Keep current pinned package" for deleted sources.

Every package-bearing step receives `ARTIFACT_PATH`, including steps with a variable allowlist.
Container steps use `/artifacts` with a read-only, noexec mount.
Host steps use a private directory with read-only file permissions.
The server owner remains responsible for trusted host scripts and their effects.
Copy package files into `DURPDEPLOY_STAGE_DIR` to share changed outputs with later jobs.
For host copies, add owner write permission to copied files before changing them.
The agent excludes the original package directory from staging uploads.
This variable is reserved. Interpreters can read package files.
Duplicate explicit ZIP entries, including directories, are rejected.
An implicit parent directory can be declared once.
ZIP paths, links, and
special files are rejected. The default download budget is 300 MiB.
Server startup can override it with `DURPDEPLOY_LIMITS_ARTIFACT_DOWNLOAD_BYTES` or YAML `limits.artifact.download_bytes`.
Captured startup budgets apply to fetches, ZIP validation, and server extraction.
Configure `limits.artifact.extracted_bytes`, `files`, `staging_nodes`, and `metadata_bytes` through YAML or their derived environment variables.
Remote package dispatch requires matching download, ZIP safety, and transport budgets on both peers.
Safety defaults are 512 MiB extracted,
10,000 ZIP entries, 19,999 total distinct files/directories (including implicit
parents), a 16 MiB ZIP metadata-read budget, and a five-minute
download timeout. The metadata budget includes footer discovery and repeated
parser reads, not payload contents; unusually metadata-heavy ZIPs are rejected.
It is not an exact memory limit and does not scale with server RAM. Temporary server files
and runtime staging volumes are removed on completion, failure, or cancellation.
Cleanup uncertainty blocks retries until runtime reconciliation succeeds.
Approval-context capture uses the configured staging-node budget.
Restored approval contexts must also pass the current node budget before downstream execution.
Artifact helper capacity includes extracted bytes and one host page for every permitted node.

The staging TAR archive budget defaults to 570425344 bytes.
Set `DURPDEPLOY_LIMITS_STAGING_ARCHIVE_BYTES` or YAML `limits.staging.archive_bytes` before server startup.
Snapshot input and canonical output must both fit this budget.
Headers, padding, and parent directories consume archive bytes.
Staging uploads return `413` for oversized declared or streaming bodies.
Invalid archives or oversized canonical snapshots return `422` without publication.
Lower budgets can reject existing snapshots and approval contexts without rewriting their hashes or encrypted chunks.
Approval restore checks the saved archive size before decrypting chunks.
Approval decisions return `409` when their saved context exceeds the current archive budget.
Raise the startup budget or cancel that deployment before creating a new plan.
Each process enforces its own staging budget.

The container image uses native `TMPDIR=/data/tmp` on its writable data volume,
not Compose's 64 MiB `/tmp` mount. Reserve about 1.3 GiB of workspace per
concurrent maximum-size deployment for the ZIP, extracted files, and transport
tar. Direct installations can select a suitable directory with `TMPDIR`.
The server holds an exclusive lease on a private `durpdeploy-artifacts`
subdirectory and reclaims stale ZIP, extraction, and tar files at startup.
Concurrent server instances must use separate `TMPDIR` directories.

Package-bearing deployments and runbooks support server containers, agent containers, and agent host jobs.
Agents must report `X-DurpDeploy-Artifact: artifact/1` and `X-DurpDeploy-Staging: staging/1` when polling.
The encrypted job payload contains the pinned package checksum and size.

The agent downloads each package through the existing contract:
`POST /agent/v1/deployments/{id}/artifact` with JSON `{"claim_token":"..."}`
on the separate mTLS listener. It requires the assigned agent's live step claim,
returns verified ZIP bytes with `X-Artifact-SHA256` and `X-Artifact-Size`, and
never sends repository credentials. Its request body is limited to 4 KiB and
does not accept a `protocol` field.

Invalid packages or changed pinned bytes return `422`.
Package downloads share the staging transfer budgets and return `429` with `Retry-After: 1` when capacity is unavailable.
Rejected requests do not fetch packages or pause execution timing.
An admitted request holds capacity through upstream retrieval, response completion, and temporary ZIP cleanup.
Package transfers keep heartbeats active and pause the remote step timeout during authenticated HTTP transfer.
By default, transfers stop after five minutes without progress.
`DURPDEPLOY_LIMITS_TRANSFER_IDLE_TIMEOUT_SECONDS` changes the server's staging and package-transfer socket inactivity deadline.
The server setting does not change an agent's client timeout or the upstream package-fetch timeout.
Managed package files and volumes follow the same cleanup barrier as writable staging.

## External credential expiry and rotation

Use the dedicated rotation endpoints to update existing release secrets.
Only explicitly enrolled variables are credentials.
Existing secrets require individual enrollment, including secrets with expiry dates.
Ordinary secrets remain variables and keep their existing snapshot behavior.
Authenticated package sources remain credentials, including retained sources.

Create credential variables with `POST /api/v1/projects/{id}/credentials`.
Send `name`, a nonempty `value`, optional `environment_id`, and optional dates.
Use the same endpoint under `/api/v1/lifecycles/{id}` for shared credentials.
Creation returns `201` with secret-free metadata.
Credential names and environment scopes stay fixed after creation.

List enrollment candidates with `GET /api/v1/projects/{id}/credentials/candidates`.
Enroll one existing secret with `POST /api/v1/projects/{id}/credentials/enroll`.
Send its `variable_id` and the candidate `revision`.
Use the same suffixes under `/api/v1/lifecycles/{id}` for shared secrets.
Enrollment preserves the secret value and dates.
Enrollment does not replace historical release values until rotation.

Read project banner counts with `GET /api/v1/projects/{id}/credentials/status`.
Counts include applicable inherited credentials and active or retained authenticated package sources.
Exact project overrides suppress matching shared credentials.
Project credential lists identify inherited entries with `inherited` and `lifecycle_id`.
Manage inherited credentials through their lifecycle endpoints.

Delete a variable credential with `DELETE /api/v1/projects/{id}/credentials/variable/{credentialId}`.
Send the latest `revision` in the JSON body.
For shared credentials, use `DELETE /api/v1/lifecycles/{id}/credentials/lifecycle/{credentialId}`.
Deletion returns `204` and preserves release snapshots and execution history.
Ordinary variable write endpoints cannot change enrolled credentials.

- List project credential metadata with `GET /api/v1/projects/{id}/credentials`.
- List shared lifecycle credential metadata with `GET /api/v1/lifecycles/{id}/credentials`.
- Save dates and an optional replacement with `PUT /api/v1/projects/{id}/credentials/{kind}/{credentialId}`.
- Rotate with `POST /api/v1/projects/{id}/credentials/{kind}/{credentialId}/rotate`.
- For shared secrets, use the same write suffix under `/api/v1/lifecycles/{id}/credentials`.

Project `kind` values are `variable` and `package`.
Shared lifecycle writes require `kind=lifecycle`.
Project writes require effective Maintainer permission.
Shared lifecycle operations require a global administrator with unrestricted global access.

Send `revision` from the latest metadata response with every write.
Send `expires_at` and `rotation_due_at` as Unix seconds.
Zero or an omitted date clears that date.
For replacement through either write endpoint, include a nonempty `value`.
For date-only saves through `PUT`, omit `value` or send an empty string.
An empty replacement preserves the secret and its last rotation time.
The explicit `POST .../rotate` endpoint requires a nonempty replacement.
Responses contain metadata and `release_variables_updated`, never the credential value.

Project rotation updates every matching secret in all releases and runbook versions.
Matching uses project, exact variable name, and environment scope.
Rotation does not insert missing variables or follow historical renames.
Shared replacements affect new executions of every existing release while preserving project overrides.
Queued deployments, pending approvals, and other existing executions keep their captured variables.
Legacy executions receive encrypted captures before release variables change.
Re-runs capture current release and lifecycle values.

Package rotation updates active or retained source credentials without changing the active source selection.
The next download uses the replacement while preserving package pins.
An active transfer can retain the previous credential.

Statuses are `unknown`, `current`, `due_soon`, `due`, and `expired`.
The earliest configured date controls status, with expiry taking precedence after expiration.
The warning window is 30 days.
Metadata does not block execution or validate provider access.
Create and validate replacement tokens with their provider separately.
Coordinate revocation with executions that still hold captured credentials.
Automatic provider rotation and scheduled reminders are unavailable.

Successful metadata, enrollment, and rotation writes return `200`.
Stale revisions return `409`.
Invalid dates and whitespace-only replacements return `422`.
An empty replacement on `POST .../rotate` also returns `422`.
Unknown credentials return `404`.
Permission denials return `403`.
Audit events identify the operation and credential without secret values.

## Prometheus metrics

Global administrators manage Prometheus metrics exposition at runtime.
Prometheus metrics are disabled by default on the public API and main HTTP listener.
The public `/metrics` path on the main HTTP listener always returns `404`.

- Read current metrics state with `GET /api/v1/admin/metrics/settings`.
- Enable or disable metrics with `PUT /api/v1/admin/metrics/settings` and JSON body `{"enabled": true}` or `{"enabled": false}`.
- Scrape Prometheus text format with `GET /api/v1/admin/metrics` using an admin bearer token.

All three endpoints require a global administrator token.
Unauthenticated requests return `401`, and non-admin tokens return `403`.
When metrics are disabled, `GET /api/v1/admin/metrics` returns `404`.
A missing `enabled` field in `PUT /api/v1/admin/metrics/settings` returns `422`.
Settings changes record an `update_metrics_settings` audit event.

Operators can also bind a dedicated internal listener at startup with `DURPDEPLOY_METRICS_LISTEN_ADDR` or `metrics.listen_addr`.
That listener serves `GET /metrics` and returns `404` if an administrator disables metrics through the API or `/admin/metrics`.
The bind address is startup-only and cannot be changed through the API or web interface.

## Stage 1 auto-deployment

Global administrators can enable automatic stage 1 deployments on a lifecycle.
Each lifecycle stage defaults to `auto_deploy` off (`0`).
Each project defaults to `auto_deploy_disabled` set to `false` so it follows its lifecycle policy.

- Set `auto_deploy: true` on stage 1 with `POST /api/v1/lifecycles/{id}/stages` or `PATCH /api/v1/lifecycles/{id}/stages/{stageId}`.
- If you try to enable `auto_deploy` on stage 2 or higher, the API returns `422`.
- If you try to reorder an `auto_deploy` stage out of stage 1, the API returns `422`.
- Disable `auto_deploy` on stage 1 before you move that stage to another position.

Project Maintainers and Administrators can disable automatic deployments for one project without changing its lifecycle.
Send `auto_deploy_disabled: true` in `POST /api/v1/projects` or `PUT /api/v1/projects/{id}`.
Omit `auto_deploy_disabled` or send `null` on `PUT` to keep the current project setting.
Read `auto_deploy_disabled` and `auto_deploy` in `GET /api/v1/projects/{id}` to inspect the resolved state.

When you create a release with `POST /api/v1/projects/{id}/releases`, DurpDeploy checks the resolved stage 1 policy.
If stage 1 enables `auto_deploy`, `auto_deploy_disabled` is `false`, and the project has no ArgoCD targets, DurpDeploy creates a stage 1 deployment.
If stage 1 also sets `requires_approval`, the deployment starts in `pending_approval` status.
Idempotent release replays, release refreshes, and setting changes do not trigger deployments for older releases.
If deployment creation fails, DurpDeploy keeps the created release snapshot and logs the error.
Each auto-triggered deployment records an `auto_deploy_release` audit entry.

Set `auto_promote` to `true` on project creation or update to continue after a successful automatic stage 1 deployment.
The default is `false`.
Omit `auto_promote` or send `null` on update to keep the current setting.
Read the setting with `GET /api/v1/projects/{id}`.
The setting applies to new releases and does not change active rollouts.
Manual deployments and manual promotions never start automatic promotion.

## Release rollouts

Deployers, Maintainers, and Administrators can promote one immutable release sequentially through all stages of its project lifecycle.
Rollouts work uniformly for local container, remote agent, and ArgoCD-linked projects.
The `promotion` field describes a tracked rollout.
For a single deployment, use `default_environment_id`.

- Read `promotion` with `GET /api/v1/projects/{id}/releases/{relId}/deployment-targets` as a deployer.
- If `promotion.environment_id` exists without `promotion.rollout_id`, start a manual rollout with `POST /api/v1/projects/{id}/rollouts`.
- Send the release and target IDs, for example `{"release_id": 12, "expected_environment_id": 3}`.
- Pass an optional `Idempotency-Key` header on `POST /api/v1/projects/{id}/rollouts` to prevent duplicate rollouts on retry.
- List project rollouts with `GET /api/v1/projects/{id}/rollouts` and inspect stage progress with `GET /api/v1/projects/{id}/rollouts/{rolloutId}`.
- Pause a rollout between stages with `POST /api/v1/projects/{id}/rollouts/{rolloutId}/pause`.
- If a manual rollout has a next environment, advance it with `POST /api/v1/projects/{id}/rollouts/{rolloutId}/resume?revision={revision}`.
- Use the same endpoint to resume a paused automatic rollout.
- Cancel a rollout with `POST /api/v1/projects/{id}/rollouts/{rolloutId}/cancel`.

If the rollout is paused or awaits approval, you can restart it at a successful or skipped stage.
Read `rollout.revision` and the selected `stages[].stage.id` from the rollout detail.
Send `POST /api/v1/projects/{id}/rollouts/{rolloutId}/redeploy?stage_id={stage_id}&revision={revision}` with an empty body.
The restart cancels the pending approval and keeps earlier results.
The selected stage and all later stages must pass again with fresh approvals.
A stale revision or an ineligible stage returns `409`.

Manual rollouts have `manual_promotion: 1`.
Each successful intermediate stage pauses for the next promotion.
Use the same rollout ID to keep the frozen inputs, timeline, and approval gates.
If the optional target or revision no longer matches, the server returns `409`.
Read the current target again before you retry.
Execute-only tokens do not receive the `promotion` field. Use the ordered stages of your own rollout.

By default, a rollout skips contiguous leading stages that already succeeded with matching frozen inputs for the same release.
Set `restart_from_first_stage: true` to execute from stage 1 instead.
If all stages already match prior successes and `restart_from_first_stage` is `false`, creation returns `422`.

Only one stage runs at a time. The next stage can start only after the previous stage succeeds with confirmed cleanup.
If a stage requires approval, the rollout enters `awaiting_approval`.
A global administrator can approve the stage deployment at `POST /api/v1/deployments/{id}/approve`.
Resuming a rollout cannot bypass pending approval and returns `409`.
If a stage fails, is rejected, expires, or stops with unconfirmed cleanup, the rollout stops and cancels remaining waiting stages.
If the initiating operator or API token loses deployment permission before a later stage activates, the rollout pauses safely until an authorized operator resumes it.
Project-authorized execute-only API tokens can create and control their own rollouts.
For these tokens, a skipped stage hides the prior deployment ID and status.
Viewers can read rollout state but cannot start, pause, resume, or cancel rollouts.
Rollout actions record `create_release_rollout`, `await_release_promotion`, `pause_release_rollout`, `resume_release_rollout`, and `cancel_release_rollout` audit events against the rollout entity.
Asynchronous transitions record `activate_release_rollout_stage`, `change_release_rollout_actor`, `pause_release_rollout_completed`, `pause_release_rollout_auth_revoked`, `pause_release_rollout_preflight`, `complete_release_rollout`, `fail_release_rollout`, and `cancel_release_rollout_completed` events.
