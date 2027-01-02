# Agent protocol

`agent/1`, `agent/2`, and `agent/3` are the JSON contracts between DurpDeploy
and a remote agent. Paired operation uses outbound agent connections; pairing
uses a temporary inbound callback listener on the agent. Version 1 is Bash-only host execution.
Version 2 adds fixed host interpreter reporting. Version 3 adds explicit
host/container modes and ready Docker/Podman container capabilities.

## Endpoints and payloads

Release packages require the optional `X-DurpDeploy-Artifact: artifact/1` poll capability.
Each accepted poll replaces the stored package capability.
If a fresh poll omits this header, the server removes package eligibility and fails incompatible waiting jobs.

Package jobs also require `X-DurpDeploy-Staging: staging/1`.
The encrypted release object includes `artifact: {"sha256":"...","size":123}`.
The server selects package-capable agents before it queues these jobs.
Each package job contains one step and sets `staging: true`.

Download packages through `POST /agent/v1/deployments/{id}/artifact` on the mTLS listener.
Send JSON `{"claim_token":"..."}` without a `protocol` field.
The server checks the agent identity and live claim before serving verified ZIP bytes.
The response includes `X-Artifact-SHA256`, `X-Artifact-Size`, and `Content-Length`.
The agent verifies these values against its authenticated payload pin.

Invalid packages or changed pinned bytes return `422`.
Authenticated package transfers pause the remote step timeout and keep heartbeats active.
Transfers stop after five minutes without progress.

Each job receives `ARTIFACT_PATH` independently from writable `DURPDEPLOY_STAGE_DIR`.
Containers mount the package read-only at `/artifacts` with noexec enabled.
Host jobs use private package files with read-only permissions within the trusted operator boundary.
Managed package cleanup follows the existing staging recovery barrier.
Bash post-deployment verification receives the package in a server container, including releases with only agent steps.
If Bash verification is configured, keep server container execution enabled.

Regular protocol JSON requests are exactly one object and require a present, non-null
`protocol` of `agent/1`, `agent/2`, or `agent/3`. They reject unknown fields, trailing JSON
values, malformed JSON, and every other protocol value. Pairing remains
`agent/1` so existing identities can upgrade without re-pairing.

| Endpoint | Request contract | Notes |
| --- | --- | --- |
| `POST /agent/v1/pairings/server-init` | `PairRequest` | Server-initiated pairing completion on the agent's temporary mTLS listener. The first call uses `completion_ack: false`; after durable confirmation the same request is retried with `completion_ack: true` to perform listener cleanup. |
| `POST /agent/v1/poll` | `PollRequest` | Version 1 sends protocol and agent version and is recorded as Bash-only. Version 2 also requires `supported_interpreters`, containing only `bash`, `pwsh`, or `python3`. A no-work response has no deployment payload. |
| `POST /agent/v1/deployments/{id}/start` | `StartRequest` | Acknowledges that the claimed work started. |
| `POST /agent/v1/deployments/{id}/heartbeat` | `HeartbeatRequest` | Response carries cancellation state and only the current server fingerprint. |
| `POST /agent/v1/deployments/{id}/logs` | `LogBatchRequest` | Ordered line events. |
| `POST /agent/v1/deployments/{id}/result` | `ResultRequest` | Result is `succeeded` or `failed`; v3 also accepts `cleanup_unconfirmed`. |
| `POST /agent/v1/deployments/{id}/cancelled` | `CancelledRequest` | Cancellation acknowledgement is distinct from a normal result. |
| `POST /agent/v1/deployments/{id}/artifact` | Object containing `claim_token` | Claim-bound ZIP download for package-capable agents on the mTLS listener. No `protocol` field. |

Seamless staged server-pin rotation is not supported.
Use the [controlled re-pair procedure](agents.md#replace-the-server-listener-identity) after replacing the server listener identity.

Version 3 polls require all four capability arrays:
`supported_interpreters`, `execution_modes`, `container_runtimes`, and
`container_interpreters`. Values are fixed: modes `host`/`container`,
runtimes `docker`/`podman`, interpreters `bash`/`pwsh`/`python3`.
Host-only and container-only reports are valid. Missing/null arrays, duplicates,
unknown values, or container readiness without container mode are rejected.
A failed capability report changes no heartbeat or stored capabilities.

Encrypted v3 steps carry `execution_mode`, `container_image`, and
`variable_names`. The server matches mode, interpreter, runtime readiness,
environment, and selector labels before fan-out and checks eligibility again
before claim. Legacy payloads omit v3 fields. A single restricted legacy step
receives a server-filtered variable set. A legacy multi-step payload is safe
only when every step receives the same resolved variables; otherwise it fails
before claim with `remote_payload_requires_agent_3`.

A cleanup-uncertain result is terminal and idempotent only for the same
authenticated claim and outcome. It never restarts execution or changes to
success. The environment and agent remain blocked while cleanup is unresolved.
After local reconciliation, a ready authenticated v3 poll records
`cleanup_confirmed_at` separately and releases the queue. Older polls cannot
confirm cleanup. Pairing reactivation cannot clear this obligation.

The endpoint route, active mTLS identity, and later persistence checks bind a
claim to one agent. This contract deliberately does not document credential
material, certificate bodies, or secret values.

## Bounds and timing

The poll endpoint accepts an omitted `X-DurpDeploy-Resource-Policy` header.
For a valid version 1 header, successful `200` and `204` responses echo the supplied value.
The server checks the header format and keeps resource settings local to each process.
Malformed, repeated, empty, or unsupported headers return `409` before heartbeat or claim changes.

If an unstarted claim has transferred no input, the server can reissue it after its first expiry.
If both claims expire before start, the deployment fails and its log identifies the agent.
Check the agent log for a local validation failure.
Cancellation ends an unstarted claim immediately if input transfer has not begun.
If a claim expires after input transfer starts, the server waits for cleanup acknowledgement.

Server and agent workload containers use separate startup configurations.
Both default to a 64 MiB `/tmp` filesystem through `limits.container.tmpfs_bytes`.
Each executor applies its own scratch capacity when it starts a workload.
Server approval generation and approved-context execution add the artifact download budget to `/tmp` capacity.

Host-mode agent scripts do not receive a container tmpfs limit.
Supervisor `/tmp` mounts do not set the capacity of sibling workload containers.
Read [configuration](configuration.md#resource-settings) for supported server settings.

Deployment staging uses an optional capability within the existing protocols.

Each remote step permits 64 producer outputs and 2 GiB of canonical archives, including the base and duplicate outputs.
Merge work permits 200,000 entry visits, counting the base once, then base and output entries for each producer.
The server checks archive metadata before decryption and processes each output separately.
Excess input fails the deployment before downstream execution. Cleanup and per-snapshot limits remain active.

Agents send `X-DurpDeploy-Staging: staging/1` on each poll.
Missing poll headers cannot invalidate queued staging work from overlapping requests.
Before downgrading an agent without staging support, drain it and wait for its jobs to finish.
Revoke the agent before the downgrade.
Re-pair the agent after the downgrade.
Revocation and re-pairing clear its previous staging capability.
The encrypted release object contains `staging: true` for staging-enabled jobs.
These jobs contain one step and require staging-capable agents.

Send `POST /agent/v1/deployments/{id}/staging/download` to obtain the frozen input TAR.
Send `POST /agent/v1/deployments/{id}/staging/upload` with the final TAR before reporting success.
Include the claim token in `X-DurpDeploy-Claim` on both requests.
Both endpoints require the assigned agent's active mTLS identity and live step claim.
Uploads also require the `started` state.
Downloads return `Content-Length` and `X-Artifact-SHA256`.

An upload returns `204` and accepts identical retries.
Successful upload audits record the authenticated agent ID in the audit details JSON field `agent_id`.
These records remain available after terminal staging cleanup.
A changed retry or expired claim returns `409`.
An invalid TAR returns `422`, and an oversized body returns `413`.
Only regular files and directories are accepted.
The TAR root marker must be an empty directory.
Each snapshot permits 512 MiB of contents, 20,000 entries, and a 544 MiB TAR body by default.
Staging upload, staging download, and package artifact download requests share four active permits per server process by default.
Each authenticated agent can hold one permit by default.
Excess requests receive `429` with `Retry-After: 1` before spool allocation or decryption.
Retry the same transfer after the requested delay.
The server releases admission after success, failure, cancellation, or disconnect.
The server does not queue rejected requests.

The server checks request cancellation before each encrypted 1 MiB staging chunk.
Cancellation closes temporary spools without publishing a partial snapshot or chunk rows.

The entry limit includes parent directories omitted from TAR headers.
Staging transfers have no fixed total network deadline.
Staging requests pause the assigned run's step timeout while they remain active.
Both peers stop transfers after five minutes without network I/O progress by default.
Each staging read and write receives a fresh socket deadline.
See [resource settings](configuration.md#resource-settings) to configure staging, merge, and transfer defaults.

Agents keep heartbeats active during transfers and purge local staging before reporting their outcome.
The server encrypts snapshots at rest and merges all successful agent outputs against the same input.
Conflicting changes fail the deployment.
Terminal deployment transactions purge transfer snapshots and encrypted chunks.
The server retains the encrypted input archive for a failed step that requires earlier staging.
New retries can use the archive for 24 hours after the original failure.
An admitted retry keeps the archive until it finishes.
The public `GET /api/v1/deployments/{id}/staging` endpoint exposes active transfer metadata through deployment access checks.

| Contract | Fixed value |
| --- | --- |
| Regular protocol JSON request body | 1 MiB |
| Artifact download request body | 4 KiB |
| Log batch | 100 events and 256 KiB |
| Log line | 16 KiB UTF-8 bytes |
| Poll interval / maximum long poll | 25 seconds |
| Heartbeat interval | 10 seconds |
| Pre-start claim expiry | 60 seconds |
| Started-work lost threshold | 45 seconds without heartbeat |
| Cancellation acknowledgement deadline | 30 seconds |

These are protocol constants, not configuration knobs. Oversize requests and
batches fail before later agent or persistence work consumes them.

## Bootstrap and pairing flow

Pairing uses two channels:

1. The unpaired local listener prints a short-lived pairing code and its
   certificate fingerprint.
2. The operator enters the agent address, display name, and pairing code in
   the authenticated form. The server discovers the certificate fingerprint,
   and the operator approves it on a separate confirmation page after comparing
   it with the fingerprint printed by the agent.
3. The server submits `POST /agent/v1/pairings/server-init` over mTLS with
   `completion_ack: false`.
4. The callback validates the confirmed identity and persists the server pin
   and endpoint only after validation.
5. The same request is retried with `completion_ack: true` when needed to
   recover a lost `204 No Content` response. This acknowledgement closes the
   temporary callback listener. It is idempotent.

Pairing code disclosure is local-only. Codes and fingerprints are never API
responses.

## Agent labels

Administrators can attach capability labels through the browser or API and
environment labels through the agent details page. For each remote step, the
server selects active, paired agents that have the deployment's environment
label, every capability label required by the step, and the interpreter stored
in the immutable deployment-step snapshot. Label matching is case-insensitive.
A step with no capability labels matches every active, paired agent carrying
the environment label and reporting the required interpreter.

Each poll transactionally replaces the agent's interpreter capabilities. The
claim transaction rechecks the capability, so a capability removed after queue
creation cannot claim incompatible work; the pending run fails immediately
instead of waiting for the step timeout. The server creates one run per
matching agent, so every match receives the step. The deployment continues only
after all runs succeed. If nothing matches, the step fails without falling back
to local execution. Labels select work; they do not grant authorization or
create a security boundary.

Encrypted step payloads omit the interpreter for Bash, preserving strict
`agent/1` decoding. PowerShell and Python payloads include `pwsh` or `python3`
and are sent only to compatible `agent/2` agents.

## Dispatch state machine

| From | Allowed next state | Meaning |
| --- | --- | --- |
| `waiting` | `claimed` | A matching agent owns the pre-start claim. |
| `claimed` | `waiting` | The first 60-second pre-start expiry lets the server reissue the claim. |
| `claimed` | `failed` | A second unstarted claim expires. Legacy deployment claims use `cancelled` and fail the deployment. |
| `claimed` | `started`, `cancelled`, `cancel_requested` | The agent starts or the server cancels the claim. An exposed input transfer requires cleanup acknowledgement. |
| `started` | `succeeded`, `failed`, `cancelled`, `lost`, `cancel_requested` | Started work reaches a terminal state, becomes lost after missed heartbeats, or receives cancellation. |
| `cancel_requested` | `cancelled`, `cancel_unconfirmed`, `lost` | The agent acknowledges cancellation, misses the 30-second acknowledgement deadline, or is lost. |
| `cancel_requested` | `cleanup_unconfirmed` | A claim that exposed input before start misses the cancellation acknowledgement deadline. |
| `lost`, `cancel_unconfirmed` | `succeeded`, `failed`, `cleanup_unconfirmed` | The same authenticated claim reports its durable outcome after recovery; a failed deployment stays failed unless cleanup is uncertain. |
| `cancel_unconfirmed` | `cancelled` | The same authenticated claim replays its durable cancellation acknowledgement; the deployment stays failed. |

All other edges, including `started` to `waiting`, are invalid. A pre-start
claim may be reclaimed, but started work is never automatically replayed or
requeued and does not fall back to local execution. Recovery is an explicit new
deployment.

Terminal reports are idempotent for the same claim token and outcome.
A changed outcome is rejected.
The same paired agent can confirm cleanup by reconciling containers and sending a ready v3 poll.
For an exposed pre-start claim, the agent can also acknowledge cleanup with the original claim token.
Both confirmations preserve the reported terminal outcome.
A waiting poll whose protocol or capabilities have changed receives no work and must poll again.

## Transport trust

Agents initiate the connection. Both sides use self-signed X.509 identities
and pin the peer's SHA-256 certificate fingerprint directly. This has no
central CA, no trust-on-first-use mode, and no certificate-verification bypass.
Server listener identity replacement requires controlled re-pairing.
Seamless staged server-pin rotation is not supported.
