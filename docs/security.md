# DurpDeploy — Security Reference

Current security boundaries, controls, and known gaps. Reviewed against the
implementation on 2027-01-02. See [the attack drill](attack-drill.md) for live checks.

---

## Threat model

DurpDeploy is a small-team internal deploy tool with trusted script authors and
operators. Global roles and project memberships restrict application access.
Agent host-mode scripts run with the agent's account authority; container
execution has the limits described below.

The server owner is responsible for deployment scripts and their effects.
Deployment cleanup covers managed staging and normal job descendants.
Deliberate supervisor sabotage and script-created copies outside staging are outside this cleanup guarantee.
The agent stops polling when it cannot confirm process or staging cleanup.
Recovery requires operator action when recorded staging is missing or replaced.
Staging transfer adds no per-job cgroup or delegation requirement.

What we defend against:

- Unauthenticated deploys
- CSRF on a teammate's browser
- Replay with a stolen CSRF token (tokens are per-session random 16 bytes)
- Password DB leak (argon2id with per-user salt)
- Accidental writes by a viewer (UI gating + CSRF gate)
- Cross-project access by a non-member (per-project authorization middleware)
- Roster tampering by a non-admin project member (per-project admin gate on member add/remove)
- A database leak alone does not disclose encrypted project, release, lifecycle,
  or deployment variable values (AES-256-GCM at rest)
- The server sends remote agents neither its database nor its encryption key
- Paired agent transport uses outbound mTLS with pinned peer fingerprints;
  pairing uses a temporary inbound callback on the agent

Each remote step creates one run for every active, paired agent that matches the
deployment environment and all required capability labels. Each pre-start claim
belongs to one agent and can expire after 60 seconds, but started work is not
requeued, replayed, or moved to the local runner. Missed heartbeats mark work
lost after 45 seconds. A cancel needs an agent acknowledgement within 30
seconds, otherwise the result is `cancel_unconfirmed` and requires host
inspection before a new deployment.

### Agent listener identity replacement

Server listener identity rotation requires controlled re-pairing of existing agents.
Seamless staged server-pin rotation is not supported.
Replacing the certificate causes existing agent connections to fail closed.
The server also rejects pairings that reference a different server fingerprint.
Preserve the listener identity during ordinary restarts and upgrades.

Plan a maintenance window and follow the [identity replacement procedure](agents.md#replace-the-server-listener-identity).
Keep schedules disabled until affected agents pass verification.
Freeze deployment and runbook submissions from UI, API, CI, and external automation.
Finish or cancel unfinished work before draining agents.
Allow only controlled verification deployments that target repaired agents.
Re-pairing clears the drain flag and starts polling automatically.

Do not bypass certificate checks or edit stored pins to restore connectivity.
After partial re-pairing, complete recovery against one verified server identity.
Restoring an old identity does not repair agents that now trust its replacement.
Never restore a compromised identity.

The listener certificate and private key are separate from `DURPDEPLOY_SECRET_KEY`.
The encryption-key rotation command does not rotate the listener identity or repair agent trust.

### Shared step-template read boundary

Saved step templates intentionally share full script bodies and historical versions across projects.
Every authenticated browser user and global bearer token can read these definitions, including viewers without source-project membership.
Project-scoped tokens cannot read shared saved step templates or their project picker.
Script reads also expose saved execution settings, container images, variable names, and agent selectors through the API.

Saving a project step as a template creates a shared copy without source-project ownership.
Later membership changes do not restrict that copy.
Destination-project authoring controls still apply when a user inserts the template.
Whole-project templates instead retain source-project membership controls.
Curated library definitions remain shared and support scoped-token previews through authorized project routes.

Do not store literal secrets in template scripts.
Template reads and historical versions do not use deployment-log scrubbing.
The server does not identify or redact arbitrary secret text in stored scripts.
Use secret-variable references instead of secret literals.
References remain readable and resolve separately during execution.
Editing the current script does not remove literals from earlier template versions or copies.
If a script disclosed a secret, rotate that secret and review existing versions and copies.

### OIDC boundary

OIDC adds browser sign-in; local password login and bearer API authentication
remain separate. Provider group removal takes effect on the next OIDC login.
Logout is local only. Use [the OIDC guide](authentik-oidc.md) for identity linking,
email verification, provider outage, and administrator recovery requirements.

### Execution boundary

Environments are globally shared execution resources, including their matching remote-agent fleets.
Effective Deployer permission on a free-floating project permits deploying its existing releases to any existing environment.
The caller does not need membership in another project that uses that environment.
Project-scoped tokens retain this execution eligibility within their authorized source projects and permission ceilings.
Environment-name visibility alone grants no execution permission.

Lifecycle-bound projects can deploy only to their assigned lifecycle stages.
Force cannot bypass this restriction.
Promotion and approval gates remain active, including at scheduled execution time.
Schedule authoring requires effective Maintainer permission.
These controls do not provide separate environment memberships or project ownership of agent fleets.

Environment selection chooses matching agents and environment-specific values from the source release and its assigned lifecycle context.
It does not import arbitrary foreign-project variables.
New deployments capture their variables and environment identity through the existing snapshot rules.
Existing snapshots, retry, and re-run contracts remain unchanged.

Trust free-floating projects' authorized script authors and deployment operators with every environment's matching execution resources.
Agent environment and capability labels select agents without establishing project isolation.
Use separate instances when projects must not share environment execution authority.
See [shared environment execution](roles.md#shared-environment-execution) for the role requirements.

Server-side steps run only in containers managed through the embedded agent's
local Docker or Podman socket. No step receives that socket or a control-plane mount;
the root filesystem is read-only, network is disabled by default (local steps
can explicitly opt into `network_mode: "bridge"`), capabilities are
dropped. Steps receive all compatible resolved variables by default; a nonempty
frozen `variable_names` list restricts the variables passed. A missing
runtime fails closed. The socket grants the control plane broad authority over
the container host, so use a dedicated host or standalone agent when that
boundary is required. A container shares its host kernel and is not a VM.
Only trusted operators may administer runtime sockets or host-mode agents.
Use separate hosts or virtual machines for workloads with different trust levels.
Host-mode scripts inherit the supervisor account's runtime authority.
Set host resource limits separately from log redaction and application authorization.
DurpDeploy does not impose per-step CPU or RAM quotas.
Agent steps still execute on their agent hosts, which must be isolated from
control-plane state if their scripts are untrusted. Historical image-less
server releases remain readable but cannot execute; issue #28's old same-UID
host execution is not a supported path for new work.

Deployments outlive their initiating HTTP request. Cancel through the API or UI;
cancel and shutdown ask the runtime to remove the step container. Startup
reconciles orphaned attempts. Killing the container client does not confirm
cleanup. An unconfirmed outcome requires inspection before retrying.

### Deployment access review

Before expanding network exposure or script authoring access, record these deployment decisions.
Keep the deployment inventory private. Record secret references without their values.

| Decision | Required record and check |
| --- | --- |
| Script authors | List approved authors, projects, service identities, and permitted execution resources. |
| Execution resources | Record allowed network destinations, mounts, and secret references for each resource. |
| Execution access | For existing-release deployment execution, assign [Deployer permission](roles.md#capabilities). Review global roles, project memberships, and token ceilings. |
| Network exposure | Until a separate exposure assessment is complete, keep external access behind a VPN or access gateway. |
| Execution hosts | Separate execution hosts by trust level. Check host-mode identity access and container-mode kernel sharing. |
| Resource limits | Configure CPU, RAM, process, and disk limits at the runtime or host boundary that owns execution. Verify limits on actual jobs. |

Control-plane service limits do not automatically constrain sibling step containers.
DurpDeploy does not impose per-step CPU or RAM quotas.
Use the [execution boundary](#execution-boundary) and [agent boundary](agents.md#agent-execution-boundary) to check each resource.

A separate exposure assessment must cover the planned network access, credential theft, and authorized script execution.

---

## Authentication

**Implementation:** `internal/auth/auth.go`

- Session cookie (`session` key, `HttpOnly`, `SameSite=Lax`).
- `AuthMiddleware` validates the cookie on session-authenticated browser routes. Redirects to
  `/login` on miss.
- Passwords hashed with **argon2id** (`time=2, memory=64 MB, threads=2`).
  Each wrong-password guess costs ~100 ms of server CPU and ~64 MB of RAM.
  Comparison uses `subtle.ConstantTimeCompare` to prevent timing attacks.
- No plaintext password is stored anywhere in the database.

### Browser MFA

Browser MFA is optional. An enrolled user completes a browser login with their
password and one current TOTP code, passkey, or recovery code. TOTP is not
phishing-resistant. Passkeys are bound to the single origin and RP ID derived
from `DURPDEPLOY_URL`. Changing its hostname or origin invalidates the stored
credential relationship and requires passkey re-enrollment.

Passkey counter warnings use a warn, flag, and audit policy without blocking otherwise valid authentication.
Non-increasing counters trigger the library warning when either counter is nonzero.
Two zero counters alone do not trigger a warning, and synced authenticators require operator review rather than assumptions about cloning.
Warnings persist until credential deletion and appear on the owner's Security page and `GET /api/v1/security/passkeys`.
Each committed flagged login, reauthentication, or activation records `mfa_passkey_clone_warning`, including later uses of an already flagged credential.
The existing audit policy logs insertion failures without blocking authentication, so an audit failure can leave a persisted warning without an event.

Passkey names must contain 1 to 255 UTF-16 code units after whitespace trimming.
Registration, credential storage, and renaming use the same limit.
The server removes expired ordinary MFA challenges during periodic maintenance.
Each authentication operation also enforces challenge expiry and one-use consumption.
Administrator reset continuations use their separate acknowledgement lifecycle.

Recovery codes are one-time values. They are displayed only when first
generated or regenerated, and only their hashes are stored. Users must keep
the displayed values in approved protected storage. MFA ceremony and secret
responses use `Cache-Control: no-store`. Do not put recovery codes, TOTP
seeds, cookies, challenges, or assertions in URLs, logs, tickets, or docs.

Regeneration requires a current browser session with recent authentication.
It replaces the recovery codes, retires old browser sessions and pending MFA
challenges, and creates a new browser session in one transaction.
If a database write fails, the prior credentials stay valid.

A newly minted API token is a one-time value too. The web create flow stores
the plaintext in a short-lived single-use flash record bound to the creating
user and session, redirects with an opaque flash identifier, and consumes the
record on first display; abandoned records expire within minutes. The
plaintext never appears in a URL, and the display response sends
`Cache-Control: no-store` and `Referrer-Policy: no-referrer`.

The final `session` cookie is `HttpOnly`, `SameSite=Lax`, and `Secure` when
`DURPDEPLOY_URL` uses HTTPS. Pending MFA cookies are separate from the final
session and do not authorize protected routes. Factor completion issues a new
browser session and records `reauthenticated_at`. Factor changes, disablement,
password changes, and administrator resets invalidate the affected browser
sessions and pending challenges.

API tokens contain `ddp_pat_` followed by exactly 64 hexadecimal characters.
API authentication and durable stream checks use the same parser before hashing or credential lookup.
Malformed tokens return HTTP 401 JSON errors. Valid tokens keep their existing SHA-256 representation.

API token lists report `last_used_at` as approximate, best-effort usage telemetry.
The default recording interval is one minute during normal use.
Each API router defaults to eight telemetry queries with independent five-second deadlines.
Startup configuration can change these three telemetry limits.
See [startup configuration](configuration.md) for environment variables and YAML settings.

Repeated concurrent use of one token shares its in-flight update.
Full admission capacity skips telemetry without queuing or delaying the response.
Database errors can delay or omit updates.
Conditional writes preserve monotonic timestamps and skip revoked tokens.
Authentication, permission, and stream revocation checks continue to read current credentials.

Browser MFA protects browser sessions only. API tokens are single bearer
factors: `/api/v1/*` does not prompt for MFA, and MFA disablement or an
administrator reset does not revoke API tokens. Revoke API tokens separately
when their bearer value may have leaked.

### Change your password

Open **Security** from the account menu.
If your security session is stale, select **Confirm identity** before you change your password.
For accounts with MFA, complete the configured factor check.
Enter your current password and matching new passwords of at least eight characters.
Select **Change password**.
Sign in again with your new password.

Every role, including Viewer, can change its own local password.
Validation failures keep the password unchanged and clear all password fields.
A successful change removes all browser sessions and pending MFA challenges in one transaction.
Enrolled MFA factors and API tokens remain valid.
Revoke API tokens separately if their values may have leaked.
For SSO-only accounts, change the password with the identity provider.

Use `POST /api/v1/users/me/password` for the corresponding public API operation.
Send an unrestricted global bearer token and a JSON object with `current_password`, `new_password`, and `password_confirmation`.
The API requires the current password for every role.
The API rejects project-scoped tokens and tokens with a permission ceiling.
The API returns `204` after success and `422` for invalid credentials or password fields.
New passwords must leave room for all password fields, email, and CSRF in the existing 64 KiB encoded form limit.
The API rejects oversized new passwords and new passwords with line breaks before changing credentials.

Users enroll or recover factors from **Security**. An administrator may reset
another user's MFA only after fresh reauthentication. That reset removes the
target's factors, recovery codes, browser sessions, and pending challenges.
It intentionally preserves API tokens. This is an operational contract. The
browser ceremony end-to-end proof is tracked separately from this document.

---

## Browser framing

The production Caddy sample and public demo proxy send `Strict-Transport-Security: max-age=86400` only over HTTPS.
The policy lasts one day and omits `includeSubDomains` and `preload`.
This limited period reduces recovery time compared with a one-year policy.
Browsers apply HSTS to the hostname across all ports, including other demos on `citadel.durp.loc`.
Use a separate browser profile and scope certificate trust to that profile.
Untrusted certificates cannot establish HSTS, and cached HSTS prevents certificate-error bypasses.
Loopback demo mode and development proxies do not add HSTS.
Direct local HTTP remains supported, but cached hostname policy can upgrade browser HTTP requests.

To remove cached HSTS, serve `max-age=0` through trusted HTTPS and revisit the hostname in each affected profile.
If trusted HTTPS is unavailable, wait until the cached policy expires after the last accepted HSTS response.
Reverting configuration or removing the header does not clear existing browser policy.
Keep trusted HTTPS available during recovery.

The shared HTTP server sets `Content-Security-Policy: frame-ancestors 'self'` and `X-Frame-Options: SAMEORIGIN`.
Browsers permit same-origin frames and block cross-origin frames, including parents on a different port of the same site.
The policy also covers login, errors, and responses forwarded through the supported Caddy proxy.
This framing policy does not restrict scripts or replace authentication, CSRF checks, or cookie protections.

Authenticated browser responses also set `Referrer-Policy: no-referrer` and retain `Cache-Control: no-store`.
Project names contain at most 255 UTF-16 code units after trimming, including projects created from templates.
Descriptions and notes keep their existing limits.

## Secret variable exports

Secret variable exports require the global `admin` role and fresh authentication for each export.
The export flow supports local passwords and OAuth/OIDC with the existing MFA requirements.
A recent login or unrelated security confirmation does not approve an export.

Export requests expire after five minutes and permit one download.
The server binds approval to the selected project or lifecycle, user, and browser session.
API requests also bind the original global token and a separately hashed claim credential.
Logout, session expiry, cancellation, consumption, or loss of administrator permission invalidates the approval.

Downloads contain plaintext secret variables from the selected scope.
Ordinary reads remain masked.
Exports exclude account passwords, release snapshots, deployment snapshots, and other stored credentials.
The server uses `Cache-Control: no-store` and records the scope in the audit log without secret values.

Store downloaded files in a secure location.
Keep API claim credentials out of URLs, logs, and tickets.

## CSRF protection

**Implementation:** `internal/auth/csrf.go`

- Session-authenticated browser writes require a valid `csrf_token` form field
  or `X-CSRF-Token` header. `/api/lint` is a read-only session action exempt
  from CSRF. Public login ceremonies have their own checks; `/api/v1` uses
  bearer authentication instead of browser CSRF.
- Token is per-session, random 16 bytes, stored in the `sessions` table.
- Viewer rejections (read-only role attempting a write):
  - HTMX requests → `200` + `HX-Trigger: makeToast` (red toast, page stays).
  - Non-HTMX form submits → `403` + styled error page.
- CSRF rejections are **not** written to `audit_log` (intentional — failed
  attempts must not be enumerable).

Public password login uses Go's `http.CrossOriginProtection` before authentication.
Rejected requests return a generic 403 without creating sessions, MFA challenges, or successful-login audit records.
Existing body validation can return 400 before the origin check.

`Sec-Fetch-Site: same-origin` and `none` allow login.
Other nonempty values reject login, including `same-site`.
Fetch Metadata takes precedence over `Origin`.
Without Fetch Metadata, the parsed `Origin` host must match the request `Host`, including its port.
This fallback does not compare schemes or enforce strict Origin syntax.
Parseable values with matching hosts can include other URL components.

Requests without either header remain supported for nonbrowser clients.
Browsers that omit both headers remain outside this protection.
Use a supported browser and HTTPS.
Preserve the public `Host` and both protection headers through custom proxies.
MFA, OIDC, and authenticated writes retain their separate transaction and CSRF checks.

---

## Authorization

### Role-based access

Permission order is `viewer < deployer < maintainer < admin`.
Global roles, membership roles, and token ceilings each limit project operations.
Migration `064`, or SQL Server migration `049`, extends the database constraints.
See [roles](roles.md) for the capability matrix and upgrade behavior.

The browser and API reject Viewer application writes.
They also reject Deployer writes except existing-release deployment execution, single-step and full deployment retry, re-run, cancellation, sequential rollout actions, and ArgoCD application planning and sync.
Logout, the user's own Security settings, and own display preferences (`/settings/profile` and `PUT /api/v1/users/me/preferences` with an unrestricted global token) retain the existing CSRF and reauthentication checks.

The UI uses `CanWrite` for authoring and `CanDeploy` for deployment execution.
Both helpers include the current project membership ceiling.
The middleware also rejects forged requests.
Hidden controls do not replace authorization checks.

### Per-project authorization

`RequireProjectAccess` checks project coverage and applies the effective membership permission ceiling (resolved as the highest role across direct `project_members`, local access groups, and enabled OIDC access-group mappings; see [access groups](roles.md#access-groups)).
Global administrators bypass membership and remain subject to token restrictions.
Other users need membership to read a project.
A missing project returns `404`.
A non-member receives `403`, or an unauthorized toast for browser HTMX requests.

Viewer memberships permit reads.
Deployer memberships also permit deployment execution.
Maintainer memberships also permit authoring.
Project creation adds the creator as a project administrator.

### Per-project member management

`auth.CanManageProject` permits global administrators and project administrators with global Maintainer permission.
An explicit token must also have an `admin` ceiling.
Restricted global users cannot gain authoring permission through an administrator membership.
The handlers enforce member management checks.
The UI uses the same permission check to hide member controls.

### Shared directory and environment names

Every authenticated browser user can list all environment names at `/environments`, without project membership.
Global bearer tokens have the same visibility at `/api/v1/environments`.
Project-scoped tokens list environments eligible through selected projects, their lifecycles, or execution history.
An accessible selected project without a lifecycle makes all environments eligible.
Environment names are shared instance metadata in the shared-infrastructure model.

Global administrators and project administrators with global Maintainer permission can see all user names and emails in the member picker.
Project members can read roster names, emails, and project roles.
Non-members without global administrator permission cannot open the project member page.
The separate `/admin/users` page and `/api/v1/admin/users` endpoint require a global administrator.
Directory visibility does not grant project access or member management permission.
See [roles](roles.md#shared-directory-and-environment-names) for the existing visibility model.

### Admin-only routes

Routes under `/admin/*` (users, access groups, agents, ArgoCD instances, audit log, queue maintenance, notifications, Prometheus metrics, admin tokens, and secret exports) are gated by `RequireRole("admin")`. The
`CanWrite` templ guard is applied there too as belt-and-suspenders.

---

## Audit log

**Implementation:** `internal/audit/audit.go`, `audit.Middleware`

- Records successful state changes unless the handler suppresses or records
  the event directly. Audit insertion failures are logged without blocking
  the request.
- The middleware does not audit CSRF rejections or 4xx responses; authentication
  handlers can record separate security events directly.
- Every new state-changing route must be added to `actionMap` in
  `internal/audit/routes.go` for a stable action name. The fallback heuristic
  (method + first path segment) is lossy.
- The `actionMap` covers the user-management routes
  (`create_user`, `update_user`, `delete_user`) and the project-member routes
  (`add_project_member`, `remove_project_member`).

Passkey registration records `mfa_passkey_add` after successful verification.
Staged registration, option retrieval, and cancellation do not record a completed addition.

Route coverage checks compare registered web, API, and agent writes with audit declarations and documented exclusions.
These checks also require authentication on protected writes.
Run `bash scripts/go_test.sh -run '^TestRegisteredWrite' ./internal/audit` to check route coverage.

---

## Middleware stacks

Session-authenticated browser routes in `internal/server/server.go` use:

1. `auth.AuthMiddleware(repo)` — session → user in context.
2. `webRequestBodyLimit` — form validation and bounds before CSRF parsing.
3. `auth.CSRFMiddleware()` — token check + role gate, with the exceptions above.
4. `audit.Middleware(repo)` — records successful state changes unless a handler
   suppresses or records them directly.

The `/api/v1` group uses `api.LintNoStore`, `auth.ApiTokenMiddleware(repo)`,
`auth.TokenScopeMiddleware()`, `auth.WriteBlockMiddleware()`, `api.RequestBodyLimit`, and audit middleware.
Project and admin gates apply inside each group. The dedicated agent listener
uses mTLS agent authentication and claim checks.

Project-scoped bearer tokens intersect selected projects, a token role, and the owner's current permissions.
Global administrators remain subject to token scope and its role ceiling.
All-project tokens can also apply a permission ceiling to the owner's current permissions.
Tokens with an explicit permission ceiling cannot manage API tokens, manage `/api/v1/access-groups*`, manage another user's preferences or tokens under `/api/v1/admin/users/{id}`, or remove their ceiling themselves.
Execute-only tokens (`scope: "execute"`) enforce a deny-by-default execution allowlist and cannot call `/api/v1/lint`.
API and web token creation reject ceilings above the owner's current global or selected-project authority with HTTP 422.
Scoped `admin` ceilings preserve delegated member management for global Maintainers with Admin membership in every selected project.
This validation does not modify existing tokens or add token-list flags.
Scoped tokens cannot manage tokens, manage another user's preferences or tokens, create projects, or use instance administration.
Resource-ID routes resolve the owning project before they return data.
Aggregate queries filter rows and totals to the same authorized projects.
Open log streams recheck stored token grants, owner access, expiry, and revocation.

Do not reorder or skip any of these.

---

## Secret encryption at rest

**Implementation:** `internal/secret/secret.go`, `internal/repository/repository.go`

The `value` columns in `variables`, `release_variables`, `lifecycle_variables`,
and `deployment_variable_snapshots` use AES-256-GCM encryption before database storage:

- **Key source:** `DURPDEPLOY_SECRET_KEY`, then YAML `secret_key`, then the legacy `/etc/durpdeploy/key` file.
  Each source contains 32 bytes encoded as Base64.
  The server validates the resolved key before startup effects.
  It refuses startup without a valid key.
- **Encrypt path:** `Repository.CreateVariable` / `UpdateVariable` encrypt
  `value` before the INSERT/UPDATE. Release snapshot creation
  (`ReleaseHandler.CreateRelease` / `RefreshRelease`) re-encrypts each
  variable's value via `Repository.EncryptValue` before writing the
  `release_variables` row (values are never round-tripped through the DB
  in plaintext).
  Lifecycle variable writes encrypt each value. Deployment creation encrypts
  the complete resolved variable capture, including shared values and project snapshots.
- **Decrypt path:** The repository decrypts a value into a temporary Go string.
  It does not write plaintext to the database or a log. It does not put
  plaintext in an error message. `secret.Box.Decrypt` returns only fixed error
  text.
  API reads skip decryption for masked secret variables and omitted environment verification targets.
  Unreadable hidden values do not prevent metadata reads.
  Execution and snapshot operations still require readable values.
  - **Runner:** Each execution reads its decrypted deployment variable capture.
    New executions resolve current lifecycle values with frozen project values.
    Queued and active executions retain their capture.
    A frozen `variable_names` list restricts values passed to the execution runtime.
    The scrubber uses captured secret values before log storage or streaming.
- **Acceptance check:** Run this read-only query against the database:

  ```bash
  sqlite3 durpdeploy.db '
  SELECT value FROM variables
  UNION ALL SELECT value FROM release_variables
  UNION ALL SELECT value FROM lifecycle_variables
  UNION ALL SELECT value FROM deployment_variable_snapshots;'
  ```

  Each returned value must be base64 ciphertext. Verify normal variable reads
  and a deployment through the UI or API after rotation.

### Key rotation runbook

First finish deployments and confirm remote cleanup.
Both rotation modes reject staging from active deployments or unconfirmed cleanup.
Standard rotation re-encrypts saved retry inputs from failed deployments.
For plaintext rotation, wait for saved retry inputs to expire before you stop the server.
Back up the database, matching key, and server identity. Stop all server and
replication processes; an active server keeps the old key and can write
old-key ciphertext after the rotation transaction. For Compose:

```bash
docker compose stop app litestream
docker compose run --rm --no-deps app secret-key rotate
```

The one-off container uses the app's configured database and current key.
Keep the printed replacement key private and available until it is installed.

This one-shot command (`cmd/server/main.go: runSecretKey`):

1. Loads the current key through the same resolved startup configuration as the server.
2. Generates a fresh random 32-byte key.
3. Re-encrypts stored server secrets in one transaction.
   This includes project, release, lifecycle, and deployment variables, package credentials, verification targets, retained artifact-gate chunks, and saved retry staging chunks.
   This includes TOTP seeds, pending enrollment seeds, project templates, stored agent identities, pairing identities, and remote log scrub buffers.
   This includes ArgoCD instance credentials, connection and accepted synchronization credentials, package source credentials and chart bundles, and Git source credentials and ArgoCD Git snapshots.
   A failure rolls back the transaction.
4. Prints the new key (base64) to stdout.

After successful rotation, write the exact printed key to the key source used
by the app. In the supplied Compose stack, replace `secrets/durpdeploy_key`
and keep mode `0600` and ownership readable by container UID 10001. For rootful
Docker, use `sudo chown 10001:10001 secrets/durpdeploy_key`; for rootless Podman,
use `podman unshare chown 10001:10001 secrets/durpdeploy_key`. Preserve the
appropriate user-namespace mapping for other engines. Repeat the
[key-readability check](deploy.md#quick-start-docker-compose-recommended-for-self-hosting)
before restarting.

The environment key takes precedence over YAML and the mounted key file.
The YAML key takes precedence over the mounted key file.
Update the selected source with the exact rotated key.
Use the same startup configuration for rotation and server startup.
Recreate the app and resume replication:

```bash
docker compose up -d --force-recreate app litestream
```

Keep the old key with pre-rotation backups. Install the exact key printed by
the CLI before starting the server; an independently generated key cannot
decrypt the rotated data.

Restart pending OIDC login flows after rotation. Their encrypted browser cookies
use the old key and cannot be migrated by the database transaction.
Agent dispatch payloads use agent certificates and do not require server-key rotation.
The `--plaintext` option migrates legacy project and release variables.
The command rejects this option when populated encrypted-only stores exist.

---

## Log redaction

**Implementation:** `internal/logscrub/scrubber.go`,
`internal/runner/runner.go`, `internal/agentserver/lifecycle.go`

DurpDeploy scrubs deployment logs before an SSE broadcast or a database write.
`broadcastWriter` delegates to `logscrub.Scrubber` (`internal/logscrub/scrubber.go`),
built once per deployment run from that environment's secret variable
values:

- **Single compiled regular expression:** The scrubber escapes each literal
  secret with `regexp.QuoteMeta`. It sorts the secrets from longest to shortest.
  It also includes patterns for common credentials. These include bearer
  tokens, GitHub PATs, AWS keys, Slack tokens, and credential assignments. RE2
  processes the combined expression in linear time.
- **Configurable patterns:** Additional regex patterns can be added via the
  `DURPDEPLOY_EXTRA_SCRUB_PATTERNS` environment variable (comma-separated).
  These are appended to the common credential patterns at startup. A possible
  custom-pattern match remains buffered while it can still grow across an
  event or line boundary. Local tails stay in memory; persisted remote tails
  are encrypted. Once later input terminates the possible match, redacted
  output resumes. A pattern such as `.*` that can consume all future input
  necessarily remains buffered until terminal flush.
  Custom anchors and word-boundary assertions are treated as empty matches.
  This can over-redact, but prevents chunk boundaries from exposing a match
  whose assertion depends on text that was already released.
- **Buffered operation:** `broadcastWriter.Write` scrubs all text through the
  last newline in its buffer. Thus, it finds a secret in two writes. It also
  finds a secret that contains a newline.
- **Remote ingress:** The server applies the same scrubber before database and
  SSE delivery. It keeps a bounded encrypted tail in the lifecycle row so a
  plaintext secret split across events, requests, or a server restart is
  redacted before release. An initial sequence gap remains encrypted until the
  missing events arrive or a terminal agent message flushes the tail.
  If an agent is lost, revoked, or times out before completing a buffered
  fragment, DurpDeploy discards that incomplete fragment instead of publishing
  ambiguous plaintext.
- **Remote receipt limits:** The server stores durable receipt progress separately from redaction readiness.
  Hidden secret literals do not control acknowledgment acceptance.
  Published log text escapes NUL characters before database insertion.
  Remote step metadata uses the same scrubbed label at claim start and publication.
  Long labels are shortened to fit 255 UTF-16 units.
  Each log line retains its authenticated agent identity.
  Unresolved sequence gaps retain independent raw count, byte, and distance limits.
  If the encrypted redaction tail exceeds its remaining capacity, the server publishes masked placeholders.
  It then masks all later output from that claim, including otherwise safe text.
  This suppression survives retries and restarts until terminal completion.
  Terminal completion commits logs and clears receipt state in one transaction.
  The transport and existing agent binaries remain compatible.
  Do not run mixed server versions.
  Drain active claims before downgrading the server.
  Older binaries reject retained version 2 buffers and can block claims.
  Recover affected claims with the fixed server.
  Reverting the fix restores secret-dependent acknowledgment behavior.
- **Best-effort:** this catches known secret values and a handful of common
  token shapes. The security contract is protection against accidental
  plaintext exposure, not intentional exfiltration by an agent that encodes,
  transforms, or decorates secret data. **Redaction is best-effort. Do not
  paste secrets into your script body. Use environment variables marked
  Secret.**

Run `TestSecretCanaryInterpretersAPIWebE2E` to verify redaction in real Bash, Python, and PowerShell containers.
The test checks API history, live output, replay, and browser log export with a synthetic secret.
Use `TestAgentContainerAPIE2E` for the same three interpreters on the pinned agent.
Use `TestSplitCredentialRedactionAPIWebE2E` for split remote credentials and pending buffer recovery.
See the [secret and artifact test matrix](security-regression-matrix.md#secret-and-artifact-boundaries) for the tested boundaries.

## Known gaps

| Gap | Risk | Planned |
|-----|------|---------|
| **Container runtime compromise** | The embedded agent's socket can control the Docker or Podman host; container escape remains possible on a shared kernel | Use a dedicated host or disable the embedded agent and use standalone agents |
| **Audit log retention / integrity** | Pruning is opt-in through `audit prune` and an operator-managed schedule; no tamper-proofing | Operator setup; integrity remains future work |
| **Password reset flow** | Signed-in local users change their password under Security. Administrators can reset passwords through Admin → Users → Edit. | Forgotten-password recovery remains future work. |

---

## What this document does not cover

- **Compromised teammate's laptop** — if the attacker has a valid cookie +
  CSRF token, they are that teammate. No defense available client-side.
- **Server root compromise** — an attacker with root can replace the binary,
  read the DB, or sniff process memory. OS-level problem.
- **Network-level DDoS** — handled upstream (Caddy, firewall).
- **Supply chain** — `go mod verify` and pinned versions only.
- **Compromised remote agent host:** An agent can run work explicitly routed to it. Isolate it from the control-plane host. Rotate its pairing and certificate material.

See `docs/attack-drill.md` for hands-on verification of the active defenses.

## External credential rotation

Use **Credentials** in a project to manage secret variables and authenticated package sources.
Use **Credentials** under shared lifecycle variables to manage shared secrets.
Project changes require effective Maintainer permission.
Shared lifecycle changes require a global administrator with unrestricted global access.

Enter expiry and rotation dates in the server's local time zone.
The server renders stored dates in that zone.
Select **Save** with an empty replacement field to preserve the stored secret.
To change the secret and dates atomically, enter a replacement and select **Save**.
Saving confirms storage only.
Create and validate the replacement with its provider separately.

Project rotation updates every matching secret in all releases and runbook versions.
Matching requires the same project, exact variable name, and environment scope.
Rotation does not insert missing variables or follow historical renames.
Ordinary variable edits keep their existing snapshot behavior.
Use the rotation workflow to update existing releases.

Shared lifecycle replacements apply to new executions of every existing release and runbook.
Project overrides keep their independent values.
Existing deployment captures remain unchanged, including queued deployments and pending approvals.
Legacy deployments receive an encrypted capture of their previous release values before rotation.
Re-runs capture current release and lifecycle values.

Package rotation changes only the selected source credential.
Retained sources can rotate without becoming active.
The next package download uses the replacement while preserving its pinned version, URL, checksum, and size.
An active transfer can already hold the previous credential.

Coordinate provider revocation with work that still uses captured credentials.
Automatic provider rotation and scheduled reminders are unavailable.
The status uses the earliest configured date, with a fixed 30-day warning window.
Expired metadata does not block execution or prove provider revocation.

API reads return metadata without secret values.
Updates require the latest `revision` and return `409` for stale submissions.
Dates use Unix seconds, with zero meaning unspecified.
Successful writes use audit middleware.
Failed rotation attempts record a separate event without submitted values or provider errors.
