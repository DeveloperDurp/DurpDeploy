# durpdeploy Helm chart

Single-binary deploy tool (`/usr/local/bin/durpdeploy`) on Kubernetes with
PostgreSQL as the backing store. Mirrors the layout of the Docker Compose
stack in this repo, but uses `externalPostgres` instead of the
SQLite + Litestream pair.

## TL;DR

```bash
# 1. Create the namespace (or use an existing one).
kubectl create namespace durpdeploy

# 2. Create operator-managed secrets in the release namespace.
KEY=$(openssl rand -base64 32)
PG_PASSWORD=$(openssl rand -hex 32)
kubectl create secret generic durpdeploy-secret-key -n durpdeploy \
  --from-literal=secret-key="$KEY"
kubectl create secret generic durpdeploy-postgres -n durpdeploy \
  --from-literal=password="$PG_PASSWORD"
# Configure your Postgres server with that same password before continuing.
unset KEY PG_PASSWORD

# 3. Install with the existing secrets.
# The chart defaults to the internal Harbor repository and `dev` tag.
# Override image.repository and image.tag for external clusters.
helm install durpdeploy ./charts/durpdeploy \
  --namespace durpdeploy \
  --set image.repository=ghcr.io/developerdurp/durpdeploy \
  --set image.tag=latest \
  --set secretKey.existingSecret=durpdeploy-secret-key \
  --set postgres.existingSecret=durpdeploy-postgres \
  --set externalPostgres.host=my-rds.example.com \
  --set externalPostgres.port=5432 \
  --set externalPostgres.database=durpdeploy \
  --set externalPostgres.username=durpdeploy

# 4. Create the first admin (the pod must be Running).
ADMIN_PASS='change-me-strong'
kubectl exec deploy/durpdeploy -n durpdeploy -- \
  durpdeploy admin create --email admin@example.com --password "$ADMIN_PASS"

# 5. Port-forward and log in.
kubectl port-forward -n durpdeploy svc/durpdeploy 8080:80
open http://localhost:8080
```

## What the chart does (and does not)

These names assume the release name `durpdeploy` and default name overrides.
Use the names printed by Helm for another release name. Keep the encryption
key in restricted backup storage with the matching database backup.

The Deployment loads the password Secret into `PGPASSWORD` before `DURPDEPLOY_DB`.
The pgx driver reads this password separately from the DSN.
The chart percent-encodes connection fields and does not interpolate the password into the URL.
The default `secretKey.create: false` and `postgres.enabled: false` do not
render Secrets. Operators supply those Secrets outside Helm, so `helm upgrade`
never overwrites them. If you enable chart-managed Secrets, provide a non-empty
value or let `helm upgrade` preserve the live cluster Secret. If a live Secret
differs from a merged value during upgrade, Helm fails unless
`replaceOnRevision` matches the target release revision. Manual Secret
changes require a Deployment restart. The checksum annotation changes only when
Helm renders changed Secret data.

For additional connection options, supply a complete DSN through `externalPostgres.dsnSecret`.
This Secret replaces the connection fields and the password Secret reference.
Percent-encode reserved characters in each DSN value, including the username and password.
Encode spaces as `%20`.
For example, a synthetic password `p@ss:word` becomes `p%40ss%3Aword`.

```yaml
externalPostgres:
  dsnSecret:
    name: durpdeploy-connection
    key: dsn
```

Create this Secret in the release namespace with a `dsn` key containing the complete PostgreSQL URI.
Keep credentials out of committed values files.
Existing `extraEnv` overrides for `DURPDEPLOY_DB` remain supported.
Use `dsnSecret` for new configurations to avoid duplicate environment entries.

The default `externalPostgres.sslmode: require` encrypts connections without verifying the server identity.
The application produces a startup warning for this policy.
Use `verify-full` with a trusted CA for certificate and hostname verification.
Set `PGSSLROOTCERT` through `extraEnv` to the mounted CA certificate path.
Explicit unverified TLS and plaintext policies remain supported with warnings.
See [database TLS settings](../../docs/deploy.md#database-tls-and-permitted-exceptions) for connection options and administrator API checks.

| ✓ Renders                                       | ✗ Does not                                       |
|-------------------------------------------------|--------------------------------------------------|
| Deployment (single replica, non-root, RO root)  | A Postgres server (bring your own)               |
| Service (ClusterIP :80 → :8080, :23187 → :23187) | Litestream (Postgres replaces SQLite + Litestream) |
| PersistentVolumeClaim for agent-listener identity (unless `agent.persistence.existingClaim` is set) | A Caddy reverse proxy (use an Ingress) |
| ServiceAccount (no token automount)             | A baked admin user (you create it post-install)  |
| Optional Secret for the encryption key          | Anything TLS / LetsEncrypt (terminate at Ingress) |
| Optional Secret for the Postgres password       |                                                  |
| Optional metrics Service (`:9090`) and `ServiceMonitor` |                                          |
| Ingress, PDB (opt-in)                           |                                                  |

The chart assumes you'll handle Postgres through whatever you already
use — managed (RDS, Cloud SQL, Aurora, Supabase) or self-hosted
(CloudNative-PG, Zalando, Crunchy). If you want a real subchart for
that, add it as a dependency and remove the `externalPostgres.*` fields
from `values.yaml`; this chart deliberately does not bundle one.

## Replicas

Keep the default `1`. Schedulers, log brokers, and cancellation tracking are
process-local. Multiple schedulers can trigger the same due schedule, and live
SSE delivery is not shared between pods. Deployment admission uses database
transactions and conditional claims, but that does not make the whole server
safe for multiple replicas. This chart does not include a
HorizontalPodAutoscaler until these components support coordinated operation.

## Encryption key rotation

`durpdeploy secret-key rotate` re-encrypts all persisted server-key ciphertext
in one database transaction, including project/lifecycle variables, credentials,
TOTP seeds, stored agent identities, remote log scrub buffers, ArgoCD
credentials/bundles, Git source credentials, and retry staging chunks.
Rotation fails if active deployment staging or unconfirmed cleanup exists, and
in-flight browser OIDC login flows must restart after rotation. See the
[key rotation runbook](../../docs/security.md#key-rotation-runbook).

Before rotating, finish workloads and scale the Deployment to zero.
Run `durpdeploy secret-key rotate` in a separate utility pod or Job with the
same database connection and current encryption-key Secret. It generates the
new key itself. Install the **exact printed key**, then start the Deployment.
Generating another key with OpenSSL cannot decrypt the rotated database.
Use the release namespace on every command and keep the old key with older
backups. For the sample installation, the key Secret is
`durpdeploy-secret-key` and the Deployment is `durpdeploy` in namespace
`durpdeploy`.

## Backup

Postgres backups are your platform's job, not the chart's. Litestream
(the SQLite backup mechanism) is intentionally absent — see [the backup runbook](../../docs/backup-restore.md)
in the main repo for the S3-compatible approach when using SQLite.

## Values reference

See `values.yaml`. Notable knobs:

- `replicaCount` — keep at 1 unless you've read the comment above.
- `image.repository` / `image.tag` — container image reference. Override for external clusters because `values.yaml` defaults to `harbor.durp.info/github/developerdurp/durpdeploy` and `Chart.yaml` `appVersion` (`dev`).
- `externalPostgres.*` — connection fields, or `externalPostgres.dsnSecret` for a complete DSN.
- `agent.port` / `agent.listenAddress` / `agent.publicURL` / `agent.persistence.*` — `DURPDEPLOY_AGENT_LISTEN_ADDR`
  defaults to `0.0.0.0:<agent.port>` (`23187`). If you set `agent.listenAddress`, its
  port must match `agent.port`. `agent.publicURL` sets the pinned mTLS URL advertised to agents. `agent.persistence` configures the PVC (`1Gi` default) or `existingClaim` for `/var/lib/durpdeploy/agent-identity`.
- `oidc.*` — optional OIDC SSO settings (`oidc.publicURL`, `oidc.issuer`, `oidc.clientId`, `oidc.clientSecret.existingSecret`, role groups including optional `oidc.maintainerGroup`, `oidc.displayName`, `oidc.groupClaim`, `oidc.requireEmailVerified`).
- `secretKey.existingSecret` / `postgres.existingSecret` — bring your own
  Secrets to integrate with External Secrets, Sealed Secrets, or SOPS. Default
  `secretKey.create: false` and `postgres.enabled: false` also expect
  operator-managed Secrets.
- `ingress.enabled` — front with cert-manager + your IngressController
  for TLS.
- `extraEnv` — pass through `DURPDEPLOY_SMTP_*` or a complete database DSN.
  Do not set `DURPDEPLOY_AGENT_LISTEN_ADDR` here (chart rendering rejects it; use `agent.port` and `agent.listenAddress`).
  Discord webhook URLs are configured through the app, not server environment variables.
- `embeddedAgent.enabled` — keep disabled until native Kubernetes Job
  execution is available in
  [issue #98](https://github.com/DeveloperDurp/DurpDeploy/issues/98).
  Standalone agents remain available for executable steps.
- `metrics.enabled` — disabled by default. Set `metrics.enabled=true` to expose
  the dedicated internal `metrics` port (`9090` by default) through a separate
  `ClusterIP` Service (`<fullname>-metrics`) and configure
  `DURPDEPLOY_METRICS_LISTEN_ADDR` (derived from `metrics.port` unless
  `metrics.listenAddress` is set). Set `metrics.serviceMonitor.enabled=true`
  to render a Prometheus Operator `ServiceMonitor`. Keep the metrics Service
  internal to the cluster and never expose it through Ingress.

## Uninstalling

```bash
helm uninstall durpdeploy -n durpdeploy
kubectl delete pvc -n durpdeploy -l app.kubernetes.io/instance=durpdeploy
```

Deleting the PVC removes the server's mTLS agent-listener identity, so paired
remote agents must re-pair with a future installation. Postgres data is not
touched — drop the database in your managed instance or destroy the Postgres
server per its own operator docs.
