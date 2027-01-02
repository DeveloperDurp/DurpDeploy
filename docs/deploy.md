# Production deployment

Read [native Ansible steps](ansible.md) for Ansible image, inventory, credential, networking, and cleanup requirements.

Run `durpdeploy version` before and after an upgrade to record the installed software identity.
Read [software versioning](versioning.md) for build numbers, container tags, and API diagnostics.

Before expanding access, complete the [deployment access review](security.md#deployment-access-review).

Run DurpDeploy with Docker Compose behind Caddy for HTTPS. The stack includes
SQLite storage, an embedded container executor, and a Litestream backup sidecar.
You need Docker with Compose, a DNS name pointing to the host, and inbound
ports 80 and 443. Restrict the separate agent port 23187 to agent networks.
For existing installations, follow the [agent port migration](agents.md#migrate-the-dedicated-agent-port) instructions before changing ports.

## HTTP connection limits

The browser/API listener, the mTLS agent listener, and the optional Prometheus metrics listener enforce these defaults, whether a proxy is present or not.
Use [startup configuration](configuration.md) to change the timeouts through environment variables or optional YAML.

| Phase | Default |
| --- | --- |
| Request headers | 5 seconds |
| Whole request read, including headers and body | 30 seconds |
| Ordinary response writes | 60 seconds after headers are read |
| Idle keep-alive connection | 60 seconds |

Read limits use absolute deadlines.
Sending a few bytes does not extend a deadline.
Password-form and agent-protocol body limits still apply.
A timeout can close the connection without an HTTP error response.
Do not depend on a specific status code.

Browser/API request bodies use these configurable defaults.
Use [startup configuration](configuration.md) to change each byte limit.

| Body | Default |
| --- | --- |
| API JSON and `/api/lint` | 4 MiB |
| General web forms, including multipart | 16 MiB |
| Login, reauthentication, and password changes | 64 KiB |
| Package-repository web forms | 64 KiB |

Larger bodies use more memory before validation.
Specialized form limits must not exceed the general form limit.
Separate agent-protocol body limits remain unchanged.

Deployment and runbook log streams, including SSE and NDJSON, have no total response lifetime limit.
Each event write and flush has a default 60-second deadline.
The configured stream write timeout replaces that default.
A failed write ends the stream.
The server clears the deadline between events, so quiet streams remain open.
Consume output continuously and reconnect after a disconnect.

Caddy fronts browser/API traffic, not the direct mTLS agent listener. Keep
the plain HTTP browser backend on a private network or loopback in production.
The Go limits protect backend connections, not slow clients held by a proxy:
configure defensive client header/body limits at your proxy too. Proxies must
flush SSE/NDJSON promptly and allow long-lived responses, including quiet
periods; a finite proxy response/idle timeout can still cut a stream short.
The shipped Caddy configuration has no finite upstream response lifetime
limit. Do not add a blanket response timeout to streaming paths.

---

## Quick start: Docker Compose (recommended for self-hosting)

A Docker Compose stack ships the app, Caddy (reverse proxy + Let's Encrypt
TLS), and Litestream (continuous SQLite backup to S3) in three services.
The image is based on Alpine and operates as a non-root user. Caddy and Litestream
are the official upstream images.

```bash
# 1. Clone and prep
git clone <repo> durpdeploy && cd durpdeploy
cp compose.example.yml compose.yml
$EDITOR deploy/litestream.example.yml   # fill in S3 bucket, path, region, etc.

# 2. Generate the encryption key (32 random bytes, base64)
mkdir -p secrets
openssl rand -base64 32 > secrets/durpdeploy_key
chmod 0600 secrets/durpdeploy_key
# Rootful Docker: file-backed secrets retain host ownership.
sudo chown 10001:10001 secrets/durpdeploy_key
# For rootless Podman, use instead of sudo chown:
# podman unshare chown 10001:10001 secrets/durpdeploy_key

# 3. Create compose env files
cat > compose.caddy.env <<'EOF'
DURPDEPLOY_URL=https://durpdeploy.example.com
BACKEND=app:8080
EOF

cat > compose.app.env <<'EOF'
# Optional OIDC block (omit all variables if you do not need SSO)
# DURPDEPLOY_OIDC_ISSUER=https://idp.example.com/realms/example
# DURPDEPLOY_OIDC_CLIENT_ID=durpdeploy-example
# DURPDEPLOY_OIDC_CLIENT_SECRET=<secret>
# DURPDEPLOY_OIDC_ADMIN_GROUP=durpdeploy-admin
# DURPDEPLOY_OIDC_MAINTAINER_GROUP=durpdeploy-maintainer
# DURPDEPLOY_OIDC_DEPLOYER_GROUP=durpdeploy-deployer
# DURPDEPLOY_OIDC_VIEWER_GROUP=durpdeploy-viewer
# DURPDEPLOY_OIDC_DISPLAY_NAME=SSO
# DURPDEPLOY_OIDC_GROUP_CLAIM=groups
# DURPDEPLOY_OIDC_REQUIRE_EMAIL_VERIFIED=false  # default true

# Include any other app env your deployment needs, e.g. SMTP.
EOF

cat > compose.litestream.env <<'EOF'
LITESTREAM_S3_BUCKET=my-durpdeploy-backups
AWS_ACCESS_KEY_ID=AKIA...
AWS_SECRET_ACCESS_KEY=...
EOF

# Compose uses .env for interpolation of its explicit public listener setting.
cat > .env <<'EOF'
DURPDEPLOY_AGENT_PUBLIC_URL=https://durpdeploy.example.com:23187
EOF
chmod 0600 compose.app.env compose.caddy.env compose.litestream.env
# Keep AWS credentials in compose.litestream.env, not .env or compose.app.env.

# 4. Pull the published Linux AMD64 image and verify key access without printing the key
# Set DURPDEPLOY_IMAGE in .env to pin a release tag.
# For ARM64 or custom local images, build and tag your image locally,
# set DURPDEPLOY_IMAGE in .env, and skip `docker compose pull app`.
docker compose pull app
docker compose run --rm --no-deps --entrypoint /bin/sh app -ec \
  'su-exec 10001:10001 test -r /etc/durpdeploy/key'

# 5. Cache the staging helper in the execution runtime, then start
STAGING_HELPER_IMAGE=docker.io/library/alpine@sha256:ce64758a109eb420d874a118f87920e625e12d3634e03b4a5573fd9f6e5d3507
docker pull "$STAGING_HELPER_IMAGE"
# For a private Docker Hub mirror, set DURPDEPLOY_DOCKERHUB_MIRROR in compose.app.env.
# Pull the mirrored image reference before starting Compose.
docker compose up -d
# With rootless Podman, use instead:
# podman pull "$STAGING_HELPER_IMAGE"
# podman compose -f compose.yml -f compose.podman.yml up -d

# 6. Bootstrap the first admin
docker compose run --rm --no-deps app admin create \
  --email admin@example.com --password '<strong-password>'
```

Docker Compose [file-backed secrets](https://docs.docker.com/reference/compose-file/services/#secrets)
ignore the declared `uid`, `gid`, and `mode`. The key must be readable by
container UID 10001 without granting other users access. Keep
`deploy/litestream.example.yml` readable by mapped UID/GID 10001 as well,
because the Litestream sidecar runs as `10001:10001`. Rootless engines and
user-namespace remapping require the corresponding mapped host ownership;
the Podman command above applies ownership inside its user namespace.
For Podman, use `podman compose -f compose.yml -f compose.podman.yml` for all
Compose commands, including pulling images, checking key access, and creating
the admin user.
Keep `BACKEND=app:8080` in Caddy's environment; its default `localhost:8080`
is for a reverse proxy on the same host as a bare server binary.

### Remote agent control plane

The complete agent runbook is [`docs/agents.md`](agents.md). Read it before
opening the listener or starting an agent pairing. The short deployment
boundary is:

* The server owns SQLite, WAL/SHM files, agent records, policies, and the
  server encryption key. An agent has no database and receives none of those
  files or secrets.
* Caddy and Let's Encrypt serve browser and API HTTPS on ports 80 and 443.
  The dedicated agent listener is direct TLS 1.3 mTLS on port 23187 and does
  not route through Caddy. Publish 23187 separately and firewall it to agent
  networks.
* The server listener is always active and creates a local identity when
  needed. Production must override its localhost-oriented defaults:

  ```dotenv
  DURPDEPLOY_AGENT_LISTEN_ADDR=0.0.0.0:23187
  DURPDEPLOY_AGENT_PUBLIC_URL=https://<agent-control-host>:23187
  DURPDEPLOY_AGENT_IDENTITY_DIR=/var/lib/durpdeploy/agent-identity
  ```

* An unpaired agent needs only a private state directory, temporary local
  pairing listener, and version. The administrator pairing flow stores the
  pinned server endpoint and agent identity. Restarts use that paired state.

  ```dotenv
  DURPDEPLOY_AGENT_STATE_DIR=/var/lib/durpdeploy-agent
  DURPDEPLOY_AGENT_LISTEN_ADDR=0.0.0.0:23187
  DURPDEPLOY_AGENT_VERSION=<agent-version>
  ```

Agent host-mode execution does not use a per-step `chroot`; scripts share the
service account. The operator or user remains responsible for scripts, supplied secrets,
network access, and their effects. Read-only filesystems do not prevent secret
exfiltration. Install standalone agents using [the agent runbook](agents.md).

DNS must be pointed at the host (port 80/443 open inbound) before the first
`docker compose up` — Caddy issues Let's Encrypt certs on first request.
See [`docs/backup-restore.md`](backup-restore.md) for the Litestream
restore drill and [`docs/security.md`](security.md) for the threat model.

### Browser MFA and public URL

Set `DURPDEPLOY_URL` to one absolute public origin, for example
`DURPDEPLOY_URL=https://durpdeploy.example.com`. Production must use HTTPS.
HTTP is accepted only for `localhost` or loopback development. The app derives
the WebAuthn RP ID from this hostname and does not trust request Host or
forwarded-host headers. Changing the hostname or origin invalidates existing
passkeys. Keep the same URL through restores and migrations, or have affected
users enroll new passkeys.

Browser MFA is optional. After the first admin signs in, each user can enroll
a TOTP authenticator or passkey from **Security**. Recovery codes are shown
once when the first factor is activated or regenerated. Store them in an
approved password manager or offline protected storage, never in tickets, chat,
or source control. An administrator can reset another user's MFA from user
management after fresh reauthentication. Resetting MFA removes that user's
browser sessions, challenges, factors, and recovery codes. It preserves API
tokens, which are separate single-bearer credentials.

### Optional OIDC sign-in

Follow the [OIDC configuration and Authentik guide](authentik-oidc.md).
It lists the required variables, callback URL, role mapping, and recovery limits.
For Compose, put the app-specific settings in `compose.app.env`.
Keep the client secret private and restart the service after changes.

### Plain Docker (binary distribution only)

Pull the published Linux AMD64 image to run the binary behind your own reverse proxy.
Save the generated encryption key in persistent secret storage so container recreation can decrypt the database.
Local `docker build` uses private `harbor.durp.info/dockerhub/` base image mirrors in `Dockerfile`, so external builds must substitute a reachable registry mirror.

```bash
DURPDEPLOY_SECRET_KEY=$(openssl rand -base64 32)
# Store DURPDEPLOY_SECRET_KEY securely before starting the container.
docker run -d --name durpdeploy -p 8080:8080 \
  -v durpdeploy-data:/data \
  -e DURPDEPLOY_DB=/data/durpdeploy.db \
  -e DURPDEPLOY_SECRET_KEY="$DURPDEPLOY_SECRET_KEY" \
  -e DURPDEPLOY_EMBEDDED_AGENT_ENABLED=false \
  ghcr.io/developerdurp/durpdeploy:latest
```

Mount a runtime socket if you keep server-side container execution enabled, and persist `/var/lib/durpdeploy/agent-identity` with port `23187` if you pair remote agents.

### Prometheus metrics (optional)

Set `DURPDEPLOY_METRICS_LISTEN_ADDR` (for example `127.0.0.1:9090` or an internal cluster interface) to start the dedicated Prometheus `/metrics` listener.
Enable metric export from **Admin → Metrics** (`/admin/metrics`) or through `PUT /api/v1/admin/metrics/settings`.
Keep the metrics listener internal and do not route it through Caddy or public ingress.
Administrators can also scrape `/api/v1/admin/metrics` with a bearer token on the main listener.

You still have to bootstrap the first admin with the CLI — there is no
env-var shortcut:

```bash
docker exec -it durpdeploy /usr/local/bin/durpdeploy admin create \
  --email admin@example.com --password '<strong-password>'
```

Caddy, TLS, and Litestream are NOT included — bring your own.

---

## Time zone

The web UI renders timestamps in the server's local time zone. Set the
standard `TZ` environment variable for the server process to change the
displayed zone, for example:

```bash
export TZ=America/New_York
```

Scheduled deployment cron expressions also use the server's local time zone.
Deployment activity counts group by UTC calendar days and the statistics page
labels them accordingly.

## Deployment windows

A schedule requests a deployment at a specified time.
A deployment window controls when a requested deployment can start.
Windows repeat each week in the server's local time zone (`TZ`).
Use the same time zone on all server instances.

1. As a global administrator, open `/environments/{id}/deployment-windows`.
2. Select **Custom windows**.
3. Select the days when each window starts.
4. Enter different start and end times in 24-hour format.
5. Select **Save windows**.

Each policy can have up to 128 windows.
Any matching window allows a start.
The start minute is included and the end minute is excluded.
For example, Friday `22:00` to `02:00` permits starts through Saturday at `01:59`.
When clocks move forward, skipped minutes never occur.
When clocks move back, both occurrences of a repeated minute count.

To change one project, open **More** in the project navigation.
Select **Deployment windows**.
Select **Edit** for the environment.
On a phone, select the environment card.

**Inherit environment default** uses the current environment windows.
**Custom windows** replaces them for this project.
**Unrestricted** permits starts at any time, even when the environment has windows.
Without an environment default or a project override, starts are unrestricted.

Windows apply to manual and API deployments, schedules, rollouts, automatic deployments, retries, re-runs, and rollbacks.
They exclude runbooks and ArgoCD syncs.
Required approval comes first.
Each scheduled occurrence can queue a separate deployment while the window is closed.
Running deployments continue when the window closes.
This includes deployments that have started and are waiting for a remote agent to take a step.

The deployment page shows the next opening for a held deployment.
The queue checks the current windows again on each tick.
Changing a window can release existing deployments at the next check.
The deployment still needs a free slot for its project and environment.

In the deployment list, open **Actions** on the held deployment.
To stop the deployment, select **Cancel deployment**.
For an urgent start, a global administrator can select **Run now** to bypass the window for that deployment.

Before a downgrade, stop new requests and scheduled deployments.
Cancel held deployments or wait for them to finish.
Back up the window configuration before removing the schema.
Older versions can start queued deployments outside the configured windows.

## Database: SQLite (default), PostgreSQL, or SQL Server

DurpDeploy uses SQLite by default. SQLite does not require a separate database
server. Use SQLite for an installation with one application instance. Refer to
`docs/backup-restore.md` for the Litestream backup procedure.

PostgreSQL and SQL Server are also supported for teams that already operate
those databases. The driver is selected from `DURPDEPLOY_DB`: `postgres://`
and `postgresql://` URLs use PostgreSQL, while `sqlserver://` URLs use SQL
Server. Any other value is treated as a SQLite file path (the default).
PostgreSQL uses the SQLite migrations. SQL Server applies the embedded native
MSSQL migrations and uses the same generated query API.

```bash
# SQLite (default)
export DURPDEPLOY_DB=/var/lib/durpdeploy/durpdeploy.db

# PostgreSQL (verify the certificate and hostname)
export DURPDEPLOY_DB="postgres://durpdeploy:<password>@postgres.example.com:5432/durpdeploy?sslmode=verify-full&sslrootcert=/etc/durpdeploy/db-ca.pem"

# SQL Server (TLS is necessary by default; use a certificate trusted by the host)
export DURPDEPLOY_DB="sqlserver://durpdeploy:<password>@sqlserver.example.com:1433?database=durpdeploy"
```

Migrations run automatically on startup against whichever database
`DURPDEPLOY_DB` points at. There is no dump/import path between database
engines — pick one per environment.

### Database TLS and permitted exceptions

Use verified TLS for network database connections.
Mount the trusted CA certificate inside the application container when necessary.
Use `sslmode=verify-full` with `sslrootcert` for PostgreSQL.
For SQL Server, keep `encrypt=true` and `trustservercertificate=false`.
Use `certificate=/etc/durpdeploy/db-ca.pem` when SQL Server needs a private CA.
The certificate must match the configured database hostname.
Verified mode rejects invalid certificates without retrying with weaker TLS settings.

Operators can explicitly allow these exceptions:

| Database | Connection options | Result |
| --- | --- | --- |
| PostgreSQL | `sslmode=require` without a CA | TLS without server certificate verification. |
| PostgreSQL | `sslmode=verify-ca&sslrootcert=/path/to/ca.pem` | Certificate authority verification without hostname verification. |
| PostgreSQL | `sslmode=disable` | Unencrypted network connection. |
| PostgreSQL | `sslmode=prefer` or `sslmode=allow` | Connection policy permits plaintext fallback. |
| SQL Server | `encrypt=true&trustservercertificate=true` | TLS without server certificate verification. |
| SQL Server | `encrypt=true&servercertificate=/path/to/server.pem` | Exact certificate pinning without hostname, expiration, or certificate authority checks. |
| SQL Server | `encrypt=false&trustservercertificate=true` | Policy permits unencrypted application data. Login traffic can still use TLS. |
| SQL Server | `encrypt=disable` | Client encryption is disabled. Server policy can reject the connection. |

The application logs a startup warning when the configured network policy permits plaintext or incomplete server verification.
Explicit exceptions remain supported.
Existing defaults remain unchanged.
PostgreSQL defaults to `prefer` when the driver receives no overriding SSL configuration.
The Helm chart uses `require` by default and produces a warning without server verification.
SQL Server defaults to verified TLS.
SQLite and PostgreSQL Unix sockets use local transport and produce no TLS warning.

Administrators can inspect the configured policy through `GET /api/v1/admin/database-security` with a bearer token.
The response contains `backend`, `policy`, and an optional `warning`.
It omits connection strings, database addresses, certificate paths, and credentials.
The response describes startup configuration, not the encryption of every live pooled connection.
Optional policies can establish TLS when the server requires encryption.

Database TLS checks run on GitLab merge requests labeled `full-ci` (and on manual or scheduled `CI_FULL_TESTS=true` pipelines) for PostgreSQL 16 and SQL Server 2022.
They verify trusted TLS, certificate rejection, supported exceptions, startup warnings, and authenticated API access.
Run `DURPDEPLOY_TLS_BACKEND=postgres make database-tls-test` or `DURPDEPLOY_TLS_BACKEND=mssql make database-tls-test` on Linux.
SQL Server checks require amd64.
The tests use disposable databases with loopback-only ports and remove their owned containers.

Back up and restore the database together with the server secret key. MFA
records, browser sessions, recovery-code hashes, and encrypted TOTP material
are database state. Restoring one without the matching key can make encrypted
TOTP material unusable. A restore does not change the configured origin, so a
hostname change still requires passkey re-enrollment.

---

## Record release provenance from GitLab CI

Use the project setting **Default repository URL** for releases from one repository.
Supply `repository_url` in a release request to override the project setting.
Use credential-free HTTPS URLs without query parameters or fragments.

Run this job after the build publishes an artifact.
Set `BUILD_ARTIFACT_REF` from that build to its public artifact identifier or HTTPS URL.
Set `DURPDEPLOY_URL` and `DURPDEPLOY_PROJECT_ID` for the target instance and project.
Store `DURPDEPLOY_API_TOKEN` as a masked CI variable with permission to create releases.
Use a job image with `curl` and `jq`.

```yaml
record_release:
  stage: deploy
  script:
    - |
      payload=$(jq -n \
        --arg version "$CI_COMMIT_SHA" \
        --arg repository_url "$CI_PROJECT_URL" \
        --arg commit_sha "$CI_COMMIT_SHA" \
        --arg ci_run_url "$CI_PIPELINE_URL" \
        --arg artifact_ref "${BUILD_ARTIFACT_REF:?Set the published artifact reference}" \
        '{version: $version, repository_url: $repository_url, commit_sha: $commit_sha,
          ci_run_url: $ci_run_url, artifact_ref: $artifact_ref}')
      curl --fail-with-body --silent --show-error \
        --header "Authorization: Bearer $DURPDEPLOY_API_TOKEN" \
        --header "Content-Type: application/json" \
        --header "Idempotency-Key: gitlab-release-$CI_PIPELINE_ID" \
        --data-binary "$payload" \
        "$DURPDEPLOY_URL/api/v1/projects/$DURPDEPLOY_PROJECT_ID/releases"
```

Use the same key and payload when retrying this job.
Project edits and release refresh preserve the source identifiers stored at creation.
Provenance is independent of checkout, package downloads, and deployment execution.

## Server-side container execution

Every new server-side step (`execution_target: "local"`) requires a
`container_image`. The control plane never executes its script on the host.
The embedded agent connects only to a local Unix socket and pulls a missing
step image automatically. Docker Compose mounts `/var/run/docker.sock` without
additional configuration. For rootless Podman, start its socket and use the
shipped override:

```bash
systemctl --user enable --now podman.socket
podman compose -f compose.yml -f compose.podman.yml up -d
```

The Podman override disables SELinux labelling for the control-plane container
so it can connect to the host user's socket; step containers retain their own
security options and receive no socket mount.

`DURPDEPLOY_CONTAINER_NAMESPACE` defaults to `durpdeploy`.

Deployments that keep staging mounted use the digest-pinned Alpine helper
from the quick-start pull command above.
Cache it in the runtime that executes the steps.
Use the same Podman user or Docker endpoint.
The runtime pulls a missing helper before execution.
Before starting offline deployments, transfer the helper and step images.
Use the runtime's `save` and `load` commands.

The helper keeps a per-deployment tmpfs volume mounted between local steps and retries.
Podman can mount the volume directly for a single server step without retries or artifact approval.
DurpDeploy checks the volume before starting the step.
For an eligible final script, the initialized workload holds the mount while DurpDeploy removes its helper.
DurpDeploy uses the configured Podman socket to create and inspect bounded single-use volumes.
DurpDeploy uses the client when the native API route is unavailable.
Podman container execution requires Podman 5 or newer.
The staging path is exercised against a rootless Podman 5.8.7 Unix-socket
service, including kernel byte/inode bounds and success, failure, and cancel
cleanup. To verify another rootless installation, run the real API test against
its socket:

```bash
go tool templ generate
make swagger-ui-copy
DURPDEPLOY_CONTAINER_RUNTIME=podman \
DURPDEPLOY_CONTAINER_URL="unix://${XDG_RUNTIME_DIR}/podman/podman.sock" \
go test -tags=e2e -count=1 -run '^TestDeploymentStagingCleanupE2E$' ./internal/handler/api
```

Set `DURPDEPLOY_EMBEDDED_AGENT_ENABLED=false` to disable server-side container
execution. Remote mTLS agents remain available. The Helm chart disables the
embedded agent because native Kubernetes Job execution is tracked in
[issue #98](https://github.com/DeveloperDurp/DurpDeploy/issues/98); use
standalone agents for executable steps in Kubernetes.

Deployment staging also transfers automatically between server containers, agent containers, and agent host steps.
Write files under `DURPDEPLOY_STAGE_DIR` and read them through that variable in later steps.
Upgrade participating agents to a build that reports the `staging/1` capability.
The server transfers regular files and directories within one deployment.
Parallel agents receive the same input, and conflicting changes fail the deployment.
Completed deployments remove runtime staging and transfer snapshots.
If a failed step needs earlier staging files, DurpDeploy keeps its input archive encrypted for 24 hours.
An admitted retry keeps that archive until it finishes.
The archive uses the existing staging size and file-count limits.
Step retry restores the archive before it starts the failed step, then passes live staging output to following scheduled steps.
If the archive is unavailable, run the original deployment again to create the files.

Release packages also support agent host and container jobs.
Upgrade these agents to a build that reports both `artifact/1` and `staging/1` capabilities.
Each job receives the pinned package through `ARTIFACT_PATH`, including jobs with variable allowlists.
Container jobs mount this package read-only at `/artifacts` with noexec enabled.
Host jobs receive a private package directory with read-only file permissions.
The server owner remains responsible for trusted host scripts and their effects.

Copy package files into `DURPDEPLOY_STAGE_DIR` before changing them.
For host copies, add owner write permission to copied files before changing them.
The server transfers these outputs between server and agent jobs within the deployment.
The original package directory stays separate from writable staging.
Agents verify the authenticated checksum and size before extracting the package.
Managed package files and volumes follow the staging cleanup barrier.

The server admits four staging uploads or downloads at once, with one active request per agent.
Excess requests receive HTTP `429` and `Retry-After: 1` without starting expensive transfer work.
Agents retry these responses with the same claim and archive.
Admission applies per server process and preserves existing archive and idle limits.
Temporary upload, canonical, and encrypted spools still require operator-provided disk capacity.

Each remote step permits at most 64 agent outputs and 2 GiB of canonical input archives, including the base.
Merge work permits 200,000 entry visits per step.
The server counts the base once, then base and output entries for each agent.
Duplicate outputs consume these budgets.

The server processes outputs individually and closes each producer spool after copying accepted changes.
Excess input fails the step with `staging merge budget exceeded` before downstream execution.
Existing cleanup and final 512 MiB and 20,000-entry limits remain active.

Staging publication checks cancellation before each encrypted 1 MiB chunk.
Canceled publication closes temporary spools and does not publish partial snapshot data.

Run the public API transfer suite with a staging-capable agent binary:

```bash
AGENT_TEST_SOCKET="unix://${XDG_RUNTIME_DIR}/podman/podman.sock" \
DURPDEPLOY_AGENT_E2E_BINARY=/absolute/path/durpdeploy-agent \
bash scripts/go_test.sh -tags 'e2e agentstaging' -count=1 \
  -timeout=10m -run '^TestDeploymentStagingTransferAPIE2E$' ./internal/agentserver
```

Each attempt runs as non-root with a read-only root filesystem, no network by
default (`network_mode: "bridge"` explicitly enables networking for local steps),
no capabilities, no new privileges, a bounded process count, and no
host mounts. A 64 MiB temporary filesystem at `/tmp` supplies its writable
home by default. Set `limits.container.tmpfs_bytes` to change this capacity.
Approval generation and approved-context execution add `limits.artifact.download_bytes` to this capacity.
The default combined capacity is 364 MiB.
DurpDeploy imposes no per-step RAM ceiling or CPU quota, including on attempts
sharing `/stage`. Applicable host/runtime limits still govern execution;
operators must account for scripts consuming more host RAM and CPU. Limits on
the control plane do not automatically constrain sibling step containers
started through the runtime socket. The staging helper retains its own RAM
and CPU limits, and temporary-filesystem byte/inode bounds remain in place.
Remote agents support independent container PID, `/tmp` tmpfs, and helper resource limits through `DURPDEPLOY_AGENT_LIMITS_*` (see [independent agent limits](configuration.md#independent-agent-limits)).
Per-workload CPU and memory ceilings remain governed by the agent runtime and are tracked in [agent issue #14](https://github.com/DeveloperDurp/durpdeploy-agent/issues/14).
`TERM=dumb` keeps non-interactive
logs free of terminal control codes.
It receives its script on stdin and all compatible resolved release
variables by default; `variable_names` restricts the step when it is non-empty.
The server validates effective environment entries after overrides and variable selection.
Names require 1–255 ASCII letters, digits, or underscores, starting with a letter or underscore.
Values must not contain NUL. Empty and multiline values remain valid.
Invalid legacy entries fail before script execution with a validation error in deployment logs.
The error does not include variable names or values. Target-specific reserved-name restrictions still apply.
Images supply their own interpreter and tools. Tags are mutable even
inside an immutable release snapshot, so use digest-pinned references for
reproducibility. The mounted runtime socket gives the DurpDeploy process
host-level container control; use a dedicated host or standalone agent when
the control plane is exposed to untrusted users. Steps needing network or host
filesystem access should run
on an appropriately isolated remote agent instead. Secret redaction is
best-effort; anyone who controls the runtime can manage its containers and see
the secrets sent to them.

Old deployments and logs remain readable, but old server-side steps without
images must be recreated and captured in a **new release**. Old releases
cannot run, re-run, or refresh; due schedules that point at one disable with
an actionable `last_error`. Agent steps retain host execution on their agent.

---

## Inspect step variables

Every deployment step receives `DURPDEPLOY_ENVIRONMENT_NAME` and `DURPDEPLOY_ENVIRONMENT_ID`.
The ID is a numeric string.
Both variables are non-secret and bypass `variable_names` restrictions.
They work with Bash, PowerShell, and Python on server containers and remote agents.

DurpDeploy captures the environment name when it accepts the deployment, before queueing or approval.
Renaming the environment does not change an accepted deployment or its automatic retries.
A new deployment, re-run, or promotion captures its destination environment at acceptance.
Runbook executions use the same rules.

These names are reserved against project, lifecycle, and credential definitions.
Runtime identity replaces conflicting legacy definitions without changing stored variables or snapshots.
Existing deployments capture the current environment name during the database upgrade.
The upgrade cannot recover earlier environment names.
Historical secret values remain redacted in logs and artifact reviews.
Matching text can remain redacted even when a runtime variable supplies it.

Values enter the process as environment data without shell interpolation.
Quote variable references in scripts as required by the interpreter.

The available-variable API and viewer list both names with `status: "available"` and a null value.
The values become fixed when DurpDeploy accepts a deployment.
Legacy conflicts appear as overridden by the corresponding runtime definition.

Open a project's **Steps** page.
Select **View Variables** to open the read-only viewer.
The same button is available in new, edit, and fullscreen script editors.
The viewer preserves unsaved fields, script selection, scroll position, and the editor dialog.

Search by variable name.
Select an environment to see effective definitions and overrides.
Without an environment, the viewer shows scope alternatives.
Project variables override lifecycle variables only within the same name and scope.
Environment-specific values take precedence over unscoped defaults.
The viewer uses current definitions and does not change existing snapshots.

Inspect each definition's source, scope, secret flag, and availability reason.
The viewer reads the active step's unsaved interpreter, target, and variable selection.
Excluded variables remain visible with an explanation.
Secret values stay masked.
Select **Copy name** or **Copy reference** to copy names without values.
Python references require `import os`.

Runtime paths are conditional and receive their values at execution.
`ARTIFACT_PATH` requires a package.
`DURPDEPLOY_STAGE_DIR` requires managed staging.
`DURPDEPLOY_APPROVED_DIR` requires an approved artifact volume.
The current remote agent does not inject `DURPDEPLOY_APPROVED_DIR`.
Managed paths bypass the configured-variable selection when their execution context exists.
Server configuration and host process environments are excluded.

Use `GET /api/v1/projects/{id}/variables/available` for the same metadata through the public API.
Read the shipped agent skill for query fields and response details.

## Reverse proxy trust

Preserve the browser-facing `Host`, including any explicit public port, when forwarding password login requests.
Preserve the `Origin` and `Sec-Fetch-Site` headers.
The shipped Caddy configuration preserves these values during TLS termination.
Password login does not use forwarding headers to authorize an origin.
Do not use `Forwarded`, `X-Forwarded-Host`, or `X-Forwarded-Proto` as substitutes for the public `Host`.

The shipped HTTPS proxy sets HSTS for one day, without subdomain coverage or preload registration.
The app sets `X-Content-Type-Options: nosniff` for browser and API responses.
Read [transport verification](transport-security.md) for TLS policy, intentional listeners, and isolated installation checks.

DurpDeploy applies login rate limits itself. It trusts forwarding headers from
loopback proxies by default. If Caddy or another trusted proxy is on a different
host, set `DURPDEPLOY_TRUSTED_PROXIES` to its IP address or CIDR. Multiple
entries are comma-separated. Only those peers may supply `X-Forwarded-For`.
The bundled Compose file assigns Caddy a fixed private address and trusts only
that address, not the rest of the container network.

If a CDN or load balancer sits in front of Caddy, also set
`DURPDEPLOY_CADDY_TRUSTED_PROXIES` in Caddy's environment to that provider's
documented egress CIDRs. Caddy parses the incoming chain from right to left,
then sends DurpDeploy one canonical client address. Do not use broad public or
private ranges: every configured address is authorized to speak for clients.

---

## Verify the installation

Open your public URL, sign in with the admin account, and confirm the dashboard
loads. Configure optional [notifications](notifications.md) through the UI.
If startup or TLS fails, check:

```bash
docker compose ps
docker compose logs --tail=100 app caddy litestream
```

---

## Maintenance

For backups, restore drills, audit pruning, and Litestream health alerts,
follow [backup and maintenance](backup-restore.md). Back up the matching
server encryption key and agent-listener identity with the database.

---

## Troubleshooting

### Forgot the admin password

There is no email-reset flow. Another administrator can reset the password
through **Admin → Users → Edit**, preserving the account's role and memberships.
If no administrator can log in, create a separate recovery administrator using
an unused email:

```bash
docker compose run --rm --no-deps app admin create \
    --email recovery-admin@example.com --password '<new-password>'
```

Log in as the recovery administrator and edit the original account. Password
changes invalidate that user's browser sessions and pending challenges; revoke
leaked API tokens separately. Remove the temporary recovery account afterward.
Deleting and recreating the original user loses memberships and token records.

### Graceful shutdown and terminal results

Startup recovery appends a reason to the deployment note and persists the same reason in deployment logs.
The server emits one `startup recovery: reconciled deployment` warning for each committed recovery transition.
Each warning includes `deployment_id`, `status`, and `reason`.
Successful runtime reconciliation reports confirmed local container cleanup.
Unresolved local cleanup reports `cleanup_unconfirmed` and keeps retries blocked.
Other interrupted executions report failure after server restart.

These records do not confirm remote cleanup or restart interrupted steps.
Repeated startup does not repeat a completed transition.

Read the note through `GET /api/v1/deployments/{id}`.
Read recovery events through `GET /api/v1/deployments/{id}/logs/page`.

Shutdown closes runner admission and drains local cleanup before the database closes.
Shutdown also joins terminal-status retries admitted before shutdown starts.
Each retry keeps its existing 30-second deadline.
Shutdown uses a 30-second budget for admitted retries.

An expired shutdown deadline cancels outstanding retry database operations.
Failed writes after retry admission closes remain available for startup recovery.
Startup recovery also reconciles writes that exceed the retry deadline.
Cancellation and unconfirmed cleanup retain their existing status rules.
Remote cancellation still requires agent acknowledgment or lease expiry.

#### Recover an interrupted Podman create

Before creating a single-use Podman volume or workload, DurpDeploy records the pending operation.
Before creating the workload, DurpDeploy also records the exact names of its staging volumes.
DurpDeploy retains those names until it confirms volume removal.
This permits recovery when Podman replaces a missing staging volume without its labels.
After restart, an exact object with matching ownership labels confirms that Podman completed the request.
The runner then removes the deployment resources.
If the object is absent, its deployment stays in `cleanup_unconfirmed`.
Other deployments continue their normal recovery.

If the warning identifies an unconfirmed create, check the exact object on the configured runtime.
If the object appears, restart DurpDeploy to retry reconciliation.
If the object stays absent, use the following procedure during a maintenance window.

1. Stop every DurpDeploy server that uses the affected database and runtime namespace.
2. Drain requests on the configured Podman API service and any intervening socket proxy.
3. Verify that the service has finished or discarded every request from the stopped server.
4. If you cannot verify this, leave the database record in place.
5. Match the four recorded fields to the exact warning.

```sql
SELECT deployment_id, namespace, object_kind, object_name FROM container_create_intents;
```

6. Bind the four verified values to this statement in your database client.

```sql
DELETE FROM container_create_intents
WHERE deployment_id = ? AND namespace = ? AND object_kind = ? AND object_name = ?;
```

7. Verify that the statement removed exactly one record.
8. Start DurpDeploy with the same runtime namespace.
9. Verify the cleanup result in the deployment log.

### The dashboard loads but deploys fail

Check deployment logs and the configured container socket. A missing
image, unavailable runtime, or interpreter absent from the image fails the
step; installing the interpreter on the DurpDeploy host does not help. The
runner removes attempts on completion, timeout, cancellation, and shutdown,
and reconciles its labelled containers on startup. A cleanup error is not a
confirmed cancellation; inspect the container runtime before retrying. There
is no direct host execution or development-mode fallback for server steps.
