# Artifact approval

Local Docker/Podman steps can save an artifact and pause before a later step.
Set `approval_artifact_path` and `approval_review_path` to distinct relative
paths under `DURPDEPLOY_STAGE_DIR`. Set `approval_review_format` to `terraform`
for `terraform show -json`, or `summary` for nonnegative `create`, `update`,
`delete`, and `read` counts in a nonempty JSON object. Omitted counts are zero;
unknown keys, null counts, and non-object summaries are rejected.
The count summary is available to viewers. Write-capable project members can open **View resource changes** on the deployment page to inspect Terraform resource addresses, actions, and attribute diffs.
The review highlights added, modified, and removed attributes first.
It keeps masked attributes visible as redacted without claiming they are unchanged, and collapses confirmed unchanged attributes and unchanged resources by default.
Sensitive subtrees are masked using Terraform's sensitivity metadata.
Missing or malformed metadata hides the affected subtree. Known secret release variables are scrubbed too.
Unknown values are labelled `(known after apply)`. Configuration, variables,
and outputs are omitted from the resource review. Gated scripts and logs use
the same display rules as other deployments, including normal secret-variable
log redaction. Terraform's JSON output can contain plaintext sensitive values;
write it to the review file rather than printing it. Both paths and an
explicit review format are required together; an empty format is rejected.

Review counts are unverified claims supplied by the deployment step. The API
reports `review_source: "step_output"` and `review_verified: false`. A separate
review file can be stale or misleading even when every checksum is valid.
Before approval, download and independently inspect the exact artifact using
trusted tools. For Terraform, run `terraform show` with a trusted toolchain and
providers, then compare the result with the review. Checksums bind immutable
bytes; they do not establish that the summary accurately describes those bytes.
The rotation CLI re-encrypts retained artifact chunks in the same transaction
as variables, package credentials, verification targets, TOTP seeds, stored
agent identities, remote log scrub buffers, ArgoCD credentials/bundles, Git
source credentials, and retry staging chunks. Rotation rejects active
deployment staging or unconfirmed cleanup. See the
[key rotation runbook](security.md#key-rotation-runbook).
`--plaintext` cannot migrate encrypted artifact gates, package credentials,
or verification targets. Eligible instances must stop the server for rotation
and install the exact CLI-generated key before restarting.
Generation and continuation scripts, container images, and credentials belong
to the existing trusted-team deployment model. Gates do not constrain a
malicious script to only plan, or prove that it applies the approved artifact.

Set `network_mode: "bridge"` on each step that needs network access. The
default remains `none`. Host networking, privileged containers, and host
mounts are not allowed. Network access can reach services accessible from
the container network, so grant it only to trusted scripts.

For Terraform, use an image containing Bash and Terraform. The generation
step can run:

```bash
mkdir /tmp/terraform-context
cd /tmp/terraform-context
# Write main.tf here, including the remote backend configuration.
terraform init -input=false
terraform plan -input=false -out=tfplan
terraform show -json tfplan > review.json
cp -a /tmp/terraform-context/. "$DURPDEPLOY_STAGE_DIR/"
```

Configure paths `tfplan` and `review.json`. The later apply step runs:

```bash
cp -a "$DURPDEPLOY_APPROVED_DIR/." /tmp/approved-context
cd /tmp/approved-context
terraform apply -input=false "$DURPDEPLOY_APPROVED_DIR/tfplan"
```

Staging is `noexec`. Execute Terraform and provider plugins from `/tmp`, then
copy the generated files into staging. Gated generation and continuation steps
have 364 MiB of bounded executable scratch space; other steps have 64 MiB.
The approved directory is read-only. The copied working directory preserves
configuration, initialized backend data, modules, and provider lock files.
Terraform applies the saved plan; it must not generate a replacement plan.
Terraform rejects stale backend state. Follow the backend's locking guidance.
[Saved plans](https://developer.hashicorp.com/terraform/cli/commands/apply)
and [HTTP backend locking](https://developer.hashicorp.com/terraform/language/backend/http)
describe these contracts. Review JSON may contain plaintext sensitive values;
never publish it as a log or separate public artifact.

The server pins every step image ID and release variables before generation.
Stopped container references retain those exact images through approval waits
and server restarts, including locally built images. Minute maintenance removes
the references after terminal decisions. Explicit container removal can remove
these references; image pruning alone preserves them.
It encrypts the whole staging context in authenticated database chunks.
Unlinked temporary descriptors are used during capture, restore, and download.
Approval bundles and review JSON have no application byte limits.
API and browser previews show up to 100 resources and 1 MiB of resource text.
Each value or sensitivity field uses a 64 KiB input budget and 64 nesting levels.
Addresses use a 4 KiB input budget. Each action list shows up to 16 actions.
Oversized values are omitted in full. Oversized sensitivity metadata omits the affected side.
The API reports `preview_truncated`, `resources_omitted`, and per-resource `omitted_fields`.
The browser shows an omission notice. Preview bounds do not change approval counts, stored context, or artifact downloads.
Download and independently inspect the exact artifact before approval.
Runtime staging capacity, scratch capacity, disk space, and memory still constrain execution.
Unsafe archive entries, missing files, and altered ciphertext or checksums fail closed.
Sparse staging files are rejected before export because tar can expand holes beyond the allocated staging space.
If capture, publication, or cleanup fails, the generation step reports `failed`.
Deployment logs include an `Artifact approval failed:` diagnostic.
Read this diagnostic in the deployment page or `GET /api/v1/deployments/{id}/logs.txt`.
Diagnostics do not include review contents or archive entry names.

An administrator reviews and approves the exact revision and SHA-256 in the
deployment page or API once `decision_ready` is true. A saved gate can have
status `awaiting` while its deployment is still `publishing_artifact` and
cleaning up containers. The decision buttons appear only after cleanup has
finished and the deployment is `awaiting_artifact_approval`. The panel polls
every three seconds, so no manual refresh is needed. Failed web decisions
return to deployment details with a warning and current gate state; failed
decisions do not create successful approval/rejection audit entries.

Approval expires after 24 hours. Project members with write access can download
the sensitive artifact; viewers can see the count summary only.
Rejection, cancellation, and expiry stop the deployment.
The minute worker records expiry and advances queues; polling reads state only.
Expired artifacts and decisions are blocked immediately, before that worker runs.
Terminal bundle chunks are deleted after seven days. Audit records retain the
decision, and gate records retain checksums, counts, times, and approver ID.

An active gated deployment reserves its project/environment pair, including
while waiting. Later jobs for that pair enter its FIFO queue. Other projects
can deploy to the same environment concurrently, and that project can deploy
to other environments concurrently. Approval resumes the
same deployment without giving up its slot; rejection, cancellation, or expiry
releases the slot for the next deployment.

Gate producers must run locally and have a later continuation step in a deployment release.
Gated deployments cannot use automatic retries or runbook releases.
Gated deployments can include agent steps before or after local approval steps.
The server pins images for local steps only.

Local steps receive approved artifacts through the read-only `DURPDEPLOY_APPROVED_DIR` directory.
Agent steps receive shared files through `DURPDEPLOY_STAGE_DIR`.
If agent delivery needs apply results, write those files to `DURPDEPLOY_STAGE_DIR` in the local apply step.

Restart resumes a waiting review or an approved pending continuation.
A crash during execution fails the run and does not replay an uncertain apply.

An optional `skip_approval_when_no_changes` boolean is available on steps and step templates.
Its default value is `false`.
You can enable this setting only on a local script artifact gate that sets `approval_review_format` to `terraform`.
The server rejects this setting on non-gated steps, `summary` gates, Ansible steps, agent steps, and runbooks.
Release and deployment snapshots preserve the configured value.
Existing releases without this field continue to require manual approval.

After you change the setting, refresh the release.
Start a new deployment from the release or project.
**Re-run** keeps the original deployment steps.
The release page and deployment form show the approval setting for each Terraform step.

The server classifies the complete streamed Terraform plan JSON at capture time.
The classifier does not use preview output or displayed action counts.
Automatic continuation requires `skip_approval_when_no_changes: true`, a successful producer step, valid bundle capture, confirmed container cleanup, and a `no_changes` classification.
The plan JSON must use `format_version` `1.2` and declare `errored: false`.
Terraform must also report `complete: true` and `applyable: false`.

Every `resource_changes` entry and every `output_changes` entry must specify only `["no-op"]`.
The classifier requires manual approval for resource changes, output-only changes, reads, moves, imports, action reasons, resource drift, deferred changes, and failed or unknown checks.
Unknown resource actions fail artifact capture.
Missing or null required status fields, duplicate decision fields, unknown output actions, and unknown top-level plan fields produce `indeterminate`.
Plans with more than 1,024 output entries or older Terraform formats also produce `indeterminate` and fall back to manual approval.

The server retains `review_source: "step_output"` and `review_verified: false` for automatic decisions.
The trusted generation script remains responsible for generating the review JSON from the exact saved plan.
Checksums bind the saved plan and review bytes together, and they do not prove semantic equivalence.

When automatic continuation runs, the server records `decision_kind: "automatic_no_changes"`, leaves `approved_by` empty, and writes an `artifact_approval_skipped` audit entry.
The deployment page shows `Approval skipped: no changes`.
The continuation consumes the same immutable saved artifact and retains the same project/environment queue slot.
Lifecycle approvals and pre-deployment approvals remain unchanged.

### OpenTofu plans

OpenTofu 1.13 omits `complete` and `applyable` from `tofu show -json`.
Without the detailed exit code, the gate reports `missing_status_flags` even when the log says `No changes`.
Use the `terraform` review format.
In the plan step, include the numeric result from [`tofu plan -detailed-exitcode`](https://opentofu.org/docs/cli/commands/plan/) in the review JSON.
Use the same saved plan for the review and the apply step.

```bash
set -euo pipefail
plan_status=0
tofu plan -input=false -lock-timeout=5m -no-color -detailed-exitcode -out=tfplan || plan_status=$?
case "$plan_status" in
    0|2) ;;
    *) exit "$plan_status" ;;
esac
tofu show -json tfplan |
    sed "1s/^{/{\"opentofu_plan_exit_code\":$plan_status,/" > review.json
```

Exit code `0` permits automatic approval only if all other plan checks pass.
Exit code `2` requires approval even when all four resource counts are zero.
Any other exit code fails the step.
The server rejects automatic approval if the review combines `opentofu_plan_exit_code` with `complete` or `applyable`.
If you import steps from Git, set `skip_approval_when_no_changes: true` on the plan step in `.durpdeploy/steps.yaml`.

### Artifact gate API

API routes under `/api/v1/deployments/{id}/artifact-gates`:

- `GET /` returns review metadata, counts, `skip_approval_when_no_changes`, `no_change_classification`, `classification_reason`, `decision_kind`, and `decision_reason`.
  The setting comes from the deployment snapshot.
- `GET /{stepIndex}/artifact`: exact binary download, with `Cache-Control: no-store`.
- `GET /{stepIndex}/review`: writer-only redacted Terraform resource changes,
  with `review_source: "step_output"`, `review_verified: false`, and
  `Cache-Control: no-store`. The web equivalent renders the same changes on
  demand. Summary-format gates return an empty resource list.
- `POST /{stepIndex}/approve`: `{"revision":1,"sha256":"..."}`.
- `POST /{stepIndex}/reject`: the same checksum-bound body.

Step indices start at zero. Decisions require an administrator API token or
an administrator session with CSRF. Duplicate or stale decisions return 409.
After you change steps, create or refresh the release.
Start a new deployment.
The server never reuses approval.
