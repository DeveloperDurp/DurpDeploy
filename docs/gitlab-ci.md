# GitLab CI

The pipeline runs on the DMZ Kubernetes executor with one privileged pod for each job.
The runner supports Linux AMD64 and accepts untagged jobs.
The runner manager controls concurrency for all projects on the cluster.
ARM64 build and scan coverage is removed.

## Pipeline events

Merge requests run lint, Go and API tests, database parity, and security scans.
The job list puts lint first because the coverage and application checks wait for it.
The `e2e` job starts the scanned application image and runs API and Chromium tests against it.
On merge requests, the `images` job computes build metadata directly from its checkout.
The `transport-security` job enters the validation queue when that image is available.
The `pre-commit` job runs when an MR changes CI files, the Makefile, or scripts.
GitLab retries this job once after a runner system failure.
Same-project merge requests also run SonarCloud in the validation stage after coverage.

Merge request jobs fetch only the current commit by default.
Build version, lint, agent dependency comparison, security scan, and SonarCloud jobs fetch full history.
Other pipeline events also fetch full history.

Apply the `full-ci` label before you create a new MR pipeline to run the extended tests.
Use this label when changes need the specialized browser, agent, database recovery, TLS, MFA, stress, or fuzz suites.
For a manual or scheduled extended pipeline, set `CI_FULL_TESTS=true`.
The extended pipeline runs the default functional checks and the specialized suites.
Manual extended pipelines skip product publication.

Main pushes, tags, manual pipelines, and scheduled pipelines run the shared build and security checks.
Protected default-branch pushes run the standard and extended test jobs.
Default-branch pushes in `durfy/apps/durpdeploy` run the coverage builds, full coverage matrix, and SonarCloud.
Protected main pushes, protected tags, and protected manual pipelines can publish verified images and charts.
Scheduled pipelines never publish.
Feature branch pushes do not create duplicate pipelines.
Superseded merge request jobs can be canceled.
Publication jobs complete without automatic cancellation.

## Job image and container runtimes

Jobs pull the shared `CI_RUNTIME_IMAGE` digest from `.gitlab-ci.yml`.
The image supplies Go, Playwright, Docker, Podman, Helm, and the scanners.
It preloads Go modules and compiler objects in `/opt/go-mod` and `/opt/go-build`.
Go uses the checkout's module lock to check or download dependencies.
The npm setup reuses bundled dependencies when both package files match.
Browser E2E jobs install locked Chromium when the shared image lacks that revision.
Merge request jobs write zero helper images or build caches to the registry.

To refresh the image, start a manual pipeline on protected `main` with `CI_RUNTIME_REFRESH=true`.
The `ci-runtime` job builds the browser base in its temporary Docker daemon.
It tests and pushes one `ci:toolchain-<commit>-<pipeline>` image.
Copy the digest from `artifacts/runtime.env` to `CI_RUNTIME_IMAGE` in a reviewed MR.
Refresh the pin when the tool images or pinned tool versions change.
Keep the previous image tag while branches or retryable pipelines still use its digest.
The refresh pipeline runs only the tooling job.

The `coverage-test-binaries` job compiles the API and repository coverage variants without running tests.
It uploads the compiled test binaries as four-hour artifacts.
The API and repository coverage shards use the binaries from the same pipeline.
Each shard executes its selected tests and generates its own coverage report.
Full API coverage distributes long tests across six shards.
The remaining tests use their normal assignments in the sorted inventory.
The full `core-server` shard runs the server command and container runner tests.
The native server job uses its build for one version check.
The core coverage job runs the version checks on default-branch pushes.
The `coverage-handler-binaries` job compiles the handler, agent server, and migration tests.
Each handler coverage shard uses both binaries and combines their coverage reports.
The migration coverage shard uses the compiled migration tests.
The CI configuration lists the repository and core jobs before the API matrix.

The full API coverage job groups the backend contract tests in one shard.
These tests share a PostgreSQL server and a SQL Server instance.
Each test opens a separate copy of the migrated database.
This shard runs the PostgreSQL token serialization test.

The `ansible-test-image` job builds the Ansible fixture once per coverage pipeline.
API coverage shards verify the archive checksum and load it into their private Docker daemons.
API coverage shards preload the Testcontainers cleanup image.
The repository, handler, migration, core, and full API database shards also preload database images.
After the cleanup image is available, the setup pulls the two database images in parallel.
API coverage, browser execution, and the rootless agent jobs preload the pinned staging helper.
The artifact rollout shard preloads the pinned staging helper and Bash workload image before the API tests.
API coverage and rollout verification pull the pinned Bash verification image before tests.
The browser navigation shard pulls its Caddy proxy image before Chromium starts.
The rootless agent jobs pull the Bash workload image and the PowerShell interpreter fixture where needed.
The backup restore, artifact capacity, and crash recovery jobs pull their Bash workload image before running tests.
CI retries a failed fixture image pull twice.

The `browser-test-binary` job compiles the race-enabled API test binary for extended pipelines.
This job starts with the other prepare jobs.
Browser, rollout, database TLS, backup restore, and artifact stress jobs share that binary.
The `backup-restore-server` job builds the race-enabled server for all three restore backends.
Each native backend checks rejected archives and a successful restore on one fresh target server.
The settings shard runs the configured log preview browser checks.
The settings shard also runs the deployment log history browser check.
The ArgoCD shard also runs the runbook log history browser check.
The agent browser job compiles its own tagged tests and build-version cases.
Each test invocation sets its count to one.
Coverage builds use the dependencies precompiled in the CI image.
Each job keeps additional Go build objects in its private `/opt/go-build` directory.
The lint job caches `golangci-lint` analysis and runs in parallel with the coverage builds.
Its key includes the project, source project, merge request, branch, protection status, Go toolchain, linter installer, and linter configuration.
Only successful lint jobs upload this cache.
Persistent GitLab caches use the runner S3 configuration and a one-day bucket lifecycle policy.
Job installers check the bundled tool versions before reuse.
Scanner jobs analyze the current commit and fetch current vulnerability data.

Product images are published to both the GitLab registry and GHCR.
Application images use `$CI_REGISTRY_IMAGE` and `ghcr.io/developerdurp/durpdeploy`.
Helm charts are published only to `$CI_REGISTRY_IMAGE/charts/durpdeploy`.
The image publisher verifies the same scanned image digests in both registries.
The chart publisher uploads one package and compares its downloaded bytes from the GitLab registry.

The disposable CI images use root to prepare checkout ownership and test fixtures.
The helper also starts its private Docker daemon and switches to the rootless Podman user.
SonarCloud rule `docker:S6471` has an exception for these two Dockerfiles only.
The browser image follows the reviewed policy in [SonarCloud issue #112](sonar-issue-112.md).
Other security rules and quality gate thresholds remain active.
The published application image uses `USER 10001:10001`.
The browser image installs templ from `go.mod` and `go.sum` with `-mod=readonly`.
It disables npm lifecycle scripts with `npm ci --ignore-scripts`.

The application builder and CI tools use Node.js 24.22.3 from digest-pinned official images.
The browser image removes its older Node package before copying the patched distribution.
The copied distribution retains Node and npm dependency license notices.
The independent cache cleanup job uses the same pinned Node version.

Repository image pulls use these Harbor proxy projects:

| Upstream registry | Harbor project |
| --- | --- |
| Docker Hub | `harbor.durp.info/dockerhub` |
| Forgejo | `harbor.durp.info/forgejo` |
| GHCR | `harbor.durp.info/github` |
| GitLab.com | `harbor.durp.info/gitlab` |
| Kubernetes | `harbor.durp.info/k8s` |
| Microsoft | `harbor.durp.info/microsoft` |
| Quay | `harbor.durp.info/quay` |

Docker Hub official images retain the `library/` namespace after the Harbor project.
Existing image tags and digest pins remain unchanged.
Isolated E2E setup pulls interpreter images before deployment execution deadlines start.
Package browser shards use Chromium already installed in the helper image.
Standalone container browser checks pull Playwright before browser startup deadlines start.
Testcontainers uses the Docker Hub proxy for its auxiliary images.
Trivy downloads its databases and check bundle through the GHCR proxy.
Compose builds the application image locally.
Helm and development defaults pull published application and agent images through the GHCR proxy.
Publication checks access GHCR directly to verify current tags before pushing.
The protected tooling refresh job writes to the GitLab registry.
The agent dependency owns additional image references outside this repository.
The CI agent build redirects its Dockerfile base images through Harbor without changing the dependency.

Other jobs start a private Docker daemon inside their job container.
The daemon and test process use the same filesystem paths.
The daemon stores image layers on the Kubernetes build volume.
The daemon uses the pod's `eth0` MTU for its default bridge and new bridge networks.
Read the [Docker daemon network options](https://docs.docker.com/reference/cli/dockerd/#default-network-options) for these settings.
The setup rejects invalid interface MTUs before starting the daemon.
Daemon logs stay in the job's `CI_JOB_TEMP` directory.
Use an ephemeral build volume for private Docker data.
The setup preserves the job temporary directory on disk.
This arrangement supports bind mounts, agent socket mounts, and loopback published ports.
The pod removes the private daemon and its containers when the job ends.
The Go test runner also removes containers owned by each test session.

Docker jobs print numeric interface MTUs, cgroup counters, and build-volume capacity after daemon startup.
Failed coverage jobs capture these values again in `artifacts/ci-build-diagnostics/failure.txt`.
The capture excludes environment values, credentials, process arguments, and daemon logs.
Numeric reports use directory mode `0755` and file mode `0644` so scanner jobs can read downloaded artifacts.
Each capture allows eight seconds and a two-second termination grace period.
Read these records before changing job limits or networking.

The Podman job runs as `pwuser` with subordinate user and group mappings.
It uses VFS storage and starts `podman system service` without systemd.
Podman stores its images and volumes in a private directory on the ephemeral build volume.
The CI helper delegates CPU, memory, and PID controllers inside the current Kubernetes build-container cgroup.
It configures that subtree as the explicit rootless Podman parent.
The helper refuses host roots, pod parents, missing controllers, and reused setup paths.
The existing Kubernetes CPU and memory limits still apply to all descendants.
The job pod teardown removes its cgroup subtree.
The job verifies rootless execution before it runs the agent tests.
The job temporarily allows exit code `77` when `user.max_user_namespaces=0`.
Other Podman failures fail the pipeline.
Remove `allow_failure:exit_codes` after runner nodes enable user namespaces.
Rootless Podman requires enabled user namespaces on the runner nodes.
Ask the runner administrator to enable user namespaces if the job reports this prerequisite failure.

Keep `runUntagged` enabled for this runner.
Keep the existing privileged Kubernetes job setting for the nested runtimes.
Use the scheduled CI registry cleanup for legacy pipeline images and closed merge request caches.

### Stock ArgoCD integration test

The `argocd-stock` merge request job runs two ArgoCD installations on one temporary Kind node.
The `native-server` job builds the server from the same commit during preparation.
The integration job runs this binary after lint passes.
It uses ArgoCD v3.6.1 and a dedicated account with scoped permissions.
The Helm chart installs the test account and TLS configuration before the pods start.
The installations have separate credentials, control namespaces, and workload namespaces.
The job checks first deployment, a second release, promotion, and a move to a clean instance.
It also checks permission errors in the API and deploy form before ArgoCD receives any writes.
The job checks deployment to a preconfigured AppProject with an empty source list and no project read permission.
The first successful deployment uses the default status check interval.
Later deployments shorten the wait between status checks after ArgoCD accepts the sync request.
Read `artifacts/argocd-stock/proof.log` for the results.

To run the same test locally, build the application with `make build`.
Run `bash scripts/argocd_stock_e2e.sh` on Linux AMD64 with Docker, Helm, Python 3, and OpenSSL.
For rootless Podman, set `DURPDEPLOY_CONTAINER_RUNTIME=podman` and use a systemd user session.
Set `DURPDEPLOY_E2E_BINARY` to use an existing server build.
The script deletes the test cluster and the temporary credentials when it exits.

### Scheduled CI registry cleanup

The `cache-cleanup` job covers this project's `ci`, `ci-browser`, and exact `ci-cache/mr-<number>` registry paths.
It preserves open merge requests and merge requests with active head pipelines.
It waits 24 hours after a merge request closes or merges.
Before deletion, it checks the merge request state again.

For `ci` and `ci-browser`, it deletes only `pipeline-<number>` tags.
It waits 24 hours after the corresponding pipeline finishes.
It retains successful legacy default-branch pipeline images for eight days.
The `toolchain-*` tags remain available for jobs that use their digests.
It preserves active pipelines and the latest pipeline of each open merge request.
Before deleting a tag, it checks the pipeline state again.
It preserves unrelated repositories, release tags, and `latest` tags.

GitLab deletes registry repositories asynchronously.
The report records deletion requests, not completed storage reclamation.

The job uses `CI_JOB_TOKEN` for registry and merge request API requests.
It does not require a separate cleanup token.
The `pre-commit` job runs the cleanup unit tests.
Cleanup schedules run these tests before registry inventory or deletion.
Merge requests run a read-only inventory only when the cleanup script, tests, or job configuration changes.
Reports are available in `artifacts/cache-cleanup/report.json` for one day.

After merging, create a daily pipeline schedule targeting protected `main`.
Set the schedule variable `CI_CACHE_CLEANUP` to `true`.
Set `CI_CACHE_CLEANUP_DRY_RUN` to `false` to enable deletion.
For a preview without deletion, set `CI_CACHE_CLEANUP_DRY_RUN` to `true`.
Use a schedule owner with permission to delete this project's registry repositories.
Cleanup schedules run only `cache-cleanup`.
Normal security schedules retain their existing jobs.

The scheduled job also covers old pipeline tags previously handled by the built-in `pipeline-.*` cleanup policy.
If an old pipeline's helper image has expired, create a new pipeline instead of retrying its jobs.
The source scan excludes `.cache/` from application analysis.

### Scheduled agent canary

Use a daily GitLab schedule on protected `main` to check agent compatibility.
Set `CI_AGENT_CANARY=true` on the schedule.
Run the same pipeline manually with the same variable to verify setup.
The canary pipeline runs separately from release and registry cleanup jobs.

One job checks the agent version locked in `go.mod`.
The other job resolves protected agent `main` to a commit and builds it once.
Restrict agent `main` write access to the same trusted users as application `main`.
The upstream agent can access the private job runtime and its GitLab job identity.
The runtime jobs run serially.
Each job runs the happy path, mixed interpreters, the complete fault matrix, and container execution.
The container test requires Bash, Python, and PowerShell success using image digests.
The test images contain GNU Bash 5.2.37, CPython 3.12.16, and PowerShell 7.4.2.

Set `AGENT_CANARY_ISSUE_TOKEN` as a masked, protected project variable.
Scope it to the `agent-canary-report` environment.
Use a dedicated project access token with permission to read the current user and pipeline jobs.
Grant the bot permission to read, create, and update this project's issues.
Run the report job with debug tracing disabled.
The report job uses GitLab job results and updates one open issue per failing revision lane.
The runtime jobs publish source and scenario evidence under `artifacts/agent-canary/`.
The fault outcome report lists the verified events and failed scenarios.
For a cancellation failure, the artifact contains a snapshot of the final recorded claim state.
Verify the `sonar` and `production` credential scopes before running the canary.
Disable parent-project pipelines for fork merge requests before enabling the canary.
Check both runtime jobs and the report job before enabling the daily schedule.

The `main-test-gate` job waits for default-branch validation before image publication.

#### Cancellation fault fixture

The `cancel-unconfirmed` scenario previously failed intermittently in the full fault matrix.
The cause of the historical failure remains unverified.
The `cancel-unconfirmed` scenario disconnects the proxy after the claim reaches `started`.
It checks for `cancel_requested` before stopping the agent.
It then waits for `cancel_unconfirmed`.
If the scenario times out, retain the first failure and its claim state evidence.
Run the isolated actor with a local server build and a locked agent executable:

```bash
DURPDEPLOY_E2E_BINARY="$PWD/durpdeploy" \
DURPDEPLOY_AGENT_E2E_BINARY=/absolute/path/to/locked-agent \
DURPDEPLOY_AGENT_E2E_HOST_PROCESS=1 \
node scripts/agent_admin_browser_proof.mjs --lifecycle --fault-scenario cancel-unconfirmed
```

## Parallel test groups

The agent image job builds the locked agent once for Docker and rootless Podman checks.
Both runtimes verify the pipeline, producing job, commit, module version, checksum, and artifact hashes.
The rootless capacity and staging shards use the verified executable directly.
Each runtime runs the race-enabled application API test from the shared binary.
If dependency locks change, run the locked agent's upstream executor checks.
Manual and scheduled full pipelines always run the upstream checks.

The CI image precompiles locked dependencies with normal and race instrumentation.
Coverage jobs reuse normal dependency objects, and race jobs reuse race dependency objects.
Go validates reused application objects against its content-addressed build inputs.
Dependency locks, Go version, probe source, and image definitions control cache invalidation.

Each package browser shard shares one Chromium process.
Each test creates a separate browser context and disposes it after its assertions.
Browser contexts isolate cookies and local storage.
Tests that change browser-wide certificate settings retain private Chromium processes.
Standalone browser checks retain their owned-container fallback.
Private browser processes use the installed Chromium when the shared wrapper finds it.
Each private process has a separate profile and stops when its test closes the input pipe.
The shared browser wrapper removes its owned process group and temporary profile after the shard exits.
The existing-server job shares one Chromium process across its browser checks.
It uses the test binary from `browser-test-binary` for both live browser invocations.
Each check keeps its own browser context.
HTTPS checks keep private Chromium processes because certificate overrides affect the entire process.
Screenshot helpers wait for fonts, lazy images, layout, and finite animations within a bounded deadline.
CI records the screenshot readiness proof.
Set `DURPDEPLOY_TEST_BROWSER_SCREENSHOTS=all` to collect routine screenshots in CI.

The common API, handler, and agent harnesses copy a migrated SQLite template into separate on-disk databases.
Each copy uses the real startup connection path and retains independent data and foreign-key enforcement.
Fixture cleanup drains active database connections before it removes database files.
Dedicated migration and database recovery checks start with their own database setup.
Agent restart checks reopen their own on-disk SQLite copy.
Fixed fixture passwords use one full-strength hash per password and package process.
Each fixture keeps independent users, sessions, CSRF tokens, and API tokens.
Password creation, verification, change, and salt-randomness tests still execute their original operations.

The handler, repository, and migration packages each share one PostgreSQL server and one SQL Server per test process.
Handler, repository, and migration parity tests clone a migrated PostgreSQL database or restore a checked SQL Server backup.
Dedicated migration tests each create an empty database and run the original migrations.
Case cleanup closes connections before it removes the database.
Package cleanup removes both servers and fails if removal fails.
The shell test runner retains its owned-session cleanup after timeouts and interruption.
Recovery and TLS fixtures keep their dedicated servers.

Fixture preload checks pull an image only when it is absent from the private runtime.
Application image pulls and pull-failure assertions retain their existing behavior.

The container E2E, development stack, and MR transport jobs reuse the scanned application image from their pipeline.
Each job verifies the archive checksum, commit, tree, pipeline, build identity, and producing job before loading the image.
The development stack job also extracts the static server binary for native E2E.
The stock ArgoCD, existing-server, SQLite MFA, and agent smoke jobs share the `native-server` binary.
Local checks build from the checkout unless `DURPDEPLOY_E2E_BINARY` selects an existing binary.
Container E2E builds its image unless `DURPDEPLOY_E2E_IMAGE` selects an existing image.
Go tests that run application handlers in-process retain their existing builds and race settings.

The `dev-stacks` job uses the scanned application image.
The `pre-commit` job runs independent release, E2E harness, and cleanup regression checks.
These checks do not wait for the application image build.
The `e2e` job runs the containerized control-plane scenario and its runbook browser checks.
The `auth-mfa-sqlite` job runs the dedicated HTTP and browser MFA scenarios against a host server.
The SQLite MFA job runs without a container daemon or interpreter image pulls.
The HTTP fixture selects a fresh TOTP counter within the server's verification window.
The Go coverage shards run the PostgreSQL and SQL Server MFA parity checks.
Set `DURPDEPLOY_AUTH_MFA_PARITY_REQUIRED=1` on an extended run to fail on unavailable parity fixtures.
The `dev-stacks` job checks staging and workload isolation on two native servers.
It also checks worktree ownership, retry, retained fixtures, and teardown through the T3 settle hook.
It retains connection records and screenshots in `artifacts/dev-stacks`.
The `existing-server-e2e` job runs the disabled-runtime probe and the existing-server SQLite suite.
The parallel native tests use 1 MiB payloads for the staging handoff.
The packaged application tests verify the 512 MiB handoff through the API and web form.
The packaged tests also own the request body, deployment list, and scheduled deployment checks in CI.
Each invocation uses a separate namespace and database.
Interpreter images load before deployment deadlines start.
The existing-server job pulls the Terraform base image before server checks start.
Run `bash scripts/e2e_server_containers.sh` without arguments to select all server scenarios in an isolated CI job.

The package browser jobs run ArgoCD, execution, navigation, permissions, settings, and resources shards.
The ArgoCD browser shard runs browser cases and targeted concurrent API tests with race detection.
The API coverage shards run all ArgoCD API cases.
The resources job loads the same Ansible test image as API coverage.
The agent browser job runs the agent scenarios.
The resources shard runs browser scenarios, Ansible cancellation, and concurrent provenance submissions with and without immediate dispatch.
The permissions shard keeps browser scenarios and targeted concurrent API checks.
The coverage shards run the remaining resource and permission API scenarios.
Each of these six shards uses one Go test process.
These processes retain race detection and isolated browser contexts.
The agents shard runs its browser checks in the release-version build and checks build metadata in both stamped builds.
It builds both stamped variants with the CI image's precompiled race dependencies.
The SSH Ansible suite verifies that check mode leaves the target unchanged and apply mode writes to it.
The local Ansible package suite verifies that redeploy preserves both modes.
The existing-server SQLite suite checks browser navigation, project tokens, runbook deletion, and log following.
The log-following check releases each batch of output after Chromium reaches the expected state.
Browser evidence uses a separate directory for each shard.
The rollout job runs two contract shards, one artifact race shard, and one verification shard.
The agent rollout gate runs after lint with its own package tests.
Agent claim and drain tests use a short fixture poll interval. The idle deadline test uses the protocol interval.
The first rollout shard runs artifact package race tests and handler and API race checks.
The coverage shards run the sequential API contracts.
The core coverage shard runs the synchronous bulk ZIP and Terraform parser tests.
The second rollout shard runs additional API race checks and the Docker-backed API cases.
The API coverage shards run the synchronous artifact download limit test.
The rollout jobs use the shared race-enabled API binary and select the rollout cases.
The browser resources job tests SQLite release idempotency with the race detector.
The API coverage job tests release idempotency on all three databases.
The `agent-test-binaries` job builds the agent-server and race-enabled agent-container test binaries.
The rootless staging shard enters the queue when lint and its build artifacts finish.
The rootless contracts shard also runs package staging cases.
The rootless capacity shard runs the regular transfer cases and the largest transfer case.
The agent smoke job verifies and uses the agent binary from `agent-image`.
It runs without a container daemon.
It tests the explicit listener port and runs the mixed-interpreter deployment on the default port.
Each group retains its required-test checks and runtime settings.
Each shard reports its elapsed time through `CI_TIMING`.
The coverage shards run the ordinary API checks for container limits, artifact policy, and deployment timeouts.
The staging test checks payload and entry limits through the API. It checks both archive boundary outcomes through the web form.
The artifact parser tests cover malformed summaries. One deployed workload checks that an invalid summary cannot publish an approval gate.
The artifact shard requires the selected concurrent lifecycle cases to pass with race detection.
The coverage shards discover new artifact API tests automatically.
The artifact stress job runs capacity, crash recovery, and the 301 MiB Terraform bundle in separate shards.
The capacity and crash recovery shards use race detection.
They pull the pinned staging image before starting the tests.
The capacity fixture reuses compressed data of each file size.
The deployment still stages 512 MiB across 10,000 files.
The coverage shards run the smaller Terraform review case.
GitLab requires all blocking jobs before the pipeline can pass.

Each restore backend runs a TERM cleanup check in CI.
The PostgreSQL job also runs the native Go timeout cleanup check with a session-owned database volume.
Local restore runs exercise both interruption modes by default.
The restore and interruption checks share one race-enabled application build per backend job.
The timeout budget uses the startup time measured inside the TERM test plus 45 seconds.
The minimum budget is one minute.
The maximum is two minutes for SQLite and four minutes for PostgreSQL and SQL Server.
The fixture requires at least 30 seconds of timeout headroom after workload startup.
If setup exhausts the shorter budget, the job retries once with the maximum budget.
Job logs report startup time and remaining timeout headroom.
Cleanup checks still verify owned resources and preserve an unrelated container.

After assertions finish, disposable database fixtures use no graceful shutdown wait during removal.
Cleanup still uses an independent bounded context and fails if container removal fails.
Explicit shutdown, recovery, timeout, and interruption checks keep their existing behavior.
This change does not affect retained running-server examples or application shutdown.

The full Go suite runs once and collects coverage in the same invocation.
Regular pipelines use six jobs across five package groups.
Full pipelines use thirteen coverage jobs, with six API shards and two each for handlers, repository, and core.
Each split uses the compiled test inventory or the package list to run each test once.
Full API shards report the elapsed time for each test.
The split includes examples and fuzz seed tests.
Each coverage job uses a thirty-minute test timeout.
The `e2e` tag includes ordinary tests and API E2E tests.
A contract test verifies that this tag includes every ordinary test file.
Targeted race, browser, backend, and stress checks remain separate.
The navigation and settings browser shards use Chromium for navigation and password checks.
The API shards verify the corresponding HTTP contracts and the ArgoCD preflight deadline.
Every Go package belongs to one package group.
New packages enter the core shard unless a specific group includes them.
Each shard records statement hits with `-covermode=set` and `-coverpkg=./...`.
SonarCloud waits for every scheduled coverage job and requires each expected report.
The SonarCloud job merges the reports by statement block before analysis.
A hit in any report marks the block as covered.
The scanner waits for the quality gate.
The `validate` stage queues long checks before the `test` stage.
The coverage jobs enter this stage first to start SonarCloud sooner.
These jobs wait for lint and their required artifacts and caches.

The API and SQLite repository parity fixtures use WAL mode with normal synchronization.
This reduces disk synchronization during test transactions.
Repository SQLite parity tests copy the migrated schema into separate databases.
Historical migration tests start with empty databases.
The fuzz job caches build objects for its Go toolchain and merge request.
Each fuzz run starts with the checked-in seed inputs.
The API Python workload fixtures share the `python:3.12-slim` image.
This image supplies the GNU utilities used by the shipped templates.

The rootless Podman capacity fixture imports 512 MiB across 20,000 files.
The agent verifies the bulk file size and the total file count.
The agent replaces the bulk file with a short result and returns all 20,000 files.
The capacity test allows ten minutes for VFS copying and staging transfer.
The contracts shard also runs the shared policy, staging merge, and independent limit checks.
The capacity test and the Podman container contracts run in separate shards.
The staging suite timeout is thirty minutes.
The agent identity test uses the `python:3.12-alpine` image for Python workloads.
Bash execution fixtures use the standard thirty-second verification deadline unless they test timeouts.
These fixtures allow one minute for deployment completion.
Dedicated timeout and cancellation tests set their own deadlines.
The slow-package fixture gives the step five seconds and delays the package download for six seconds.

Security scan jobs do not start a container daemon.
Trivy scans the image archive, configuration, and npm dependencies without running containers.
The image build job retains its private Docker daemon.

### Timing baseline

Pipeline [3642](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/3642) provides a baseline for the former all-MR matrix.
Its 43 jobs used 290 runner-minutes.

Full pipeline [3699](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/3699) passed 51 checks in 17 minutes 5 seconds.
Its jobs used 263 runner-minutes with zero retries.
Full pipeline [3700](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/3700) passed 51 checks in 16 minutes 19 seconds.
Its jobs used 272 runner-minutes with zero retries.
Full pipeline [3702](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/3702) passed 52 checks in 15 minutes 18 seconds.
Its jobs used 269 runner-minutes with zero retries.
Full pipeline [3703](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/3703) passed 52 checks in 21 minutes 25 seconds.
The first attempt took 14 minutes and the pipeline used 254 runner-minutes with one registry-related retry.
Full pipeline [3704](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/3704) passed 53 checks in 13 minutes 39 seconds.
Its jobs used 240 runner-minutes with zero retries.
Full pipeline [3705](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/3705) passed 54 checks in 13 minutes 33 seconds.
Its jobs used 238 runner-minutes with zero retries.
Full pipeline [3710](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/3710) passed 54 checks in 12 minutes 46 seconds.
Its jobs used 234 runner-minutes with zero retries.
Full pipeline [3713](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/3713) passed 54 checks in 13 minutes 15 seconds.
Its jobs used 222 runner-minutes with zero retries.
Full pipeline [3715](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/3715) passed 54 checks in 13 minutes 15 seconds.
Its jobs used 226 runner-minutes with zero retries.
The fuzz job restored its compiler cache and completed in 4 minutes 17 seconds.
Full pipeline [3717](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/3717) passed 54 checks in 12 minutes 44 seconds.
Its jobs used 213 runner-minutes with zero retries.
Full pipeline [3719](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/3719) passed 54 checks in 12 minutes 31 seconds.
Its jobs used 222 runner-minutes with zero retries.
Full pipeline [3722](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/3722) passed 55 checks in 12 minutes 48 seconds.
Its jobs used 213 runner-minutes with zero retries.

Compare elapsed time, summed job durations, and queue times separately.
Shared runner load and cold image caches can affect elapsed time.
Record the MR pipeline URL and commit with each measurement.

These changes preserve the runner's current concurrency and job resources.
Shards run as runner slots become available.
Runner storage and persistent distributed cache configuration require separate GitOps work.

## CI variables

For transport-only manual or scheduled pipelines, set `HTTPS_SECURITY_ONLY=true`.
This selector excludes production publication jobs and selects disposable verification targets.
Read [transport verification](transport-security.md) before running these checks.

Configure variables in **Settings > CI/CD > Variables**.
Keep credential values out of repository files and command output.

| Variable | Environment scope | Requirements |
| --- | --- | --- |
| `SONAR_TOKEN` | `sonar` | Mask the token. Allow analysis of trusted merge request source. |
| `GHCR_USER` | `production` | Protect the variable. Use the GHCR publishing account. |
| `GHCR_TOKEN` | `production` | Mask and protect the token. Allow package publication only. |

GitLab downloads the current pipeline's required image artifacts before publication starts.
Publication does not need a separate GitLab API token.
GitLab registry publication uses the automatic `CI_REGISTRY_USER` and `CI_REGISTRY_PASSWORD` credentials.
GHCR image publication requires the two production variables above.
The image publisher pushes the current pipeline's scanned archive without rebuilding it.
Chart publication does not use GHCR credentials.

Production variables must remain unavailable to unprotected merge request pipelines.
The `production` scope is used only by the two publication jobs.
Security jobs do not select this environment.
Missing credentials fail the corresponding job.
When environment scopes are unavailable, protect publication variables and use the default scope.
The default setup removes an inherited Sonar token before build and test commands.
It removes inherited publication credentials before commands outside the production environment.

SonarCloud waits for its quality gate and fails the pipeline when the gate fails.
The SonarCloud job requests 2 GiB of container memory and permits up to 6 GiB.
The scanner uses a 2 GiB Java heap to leave memory for native allocations.
Set the heap through `SONAR_SCANNER_JAVA_OPTS`.
If analysis exhausts the heap, inspect the job log before changing its limits.
Analysis keys use `gitlab-<merge-request-number>` to separate them from historical GitHub pull requests.
Default-branch push analysis sets `sonar.branch.name` and omits all `sonar.pullrequest.*` parameters.
Fork merge requests cannot select the SonarCloud job in the target project.
Fork default-branch pushes cannot select the coverage builds, coverage shards, or SonarCloud jobs.
Extended manual and scheduled pipelines retain coverage reports without uploading them to SonarCloud.
Self-managed GitLab supports SonarCloud analysis without native merge request decoration.
Read findings with `make sonar-issues MR=<merge-request-number>` and a local `SONAR_TOKEN`.

After the first merge, inspect the default-branch push pipeline and its SonarCloud job.
Confirm that SonarCloud records the merged commit as the latest main analysis.
Then rerun affected merge request analysis against the current baseline.
A current baseline does not guarantee that existing findings or quality gate failures disappear.
Keep valid findings and quality gate thresholds unchanged.
If recovery is required, revert the CI change through a new merge request.
The revert restores job selection but does not remove analysis already stored in SonarCloud.

Bundled PowerShell and Python templates run through deployment API tests in separate processes.
These processes do not emit coverage for the Go reports.
SonarCloud excludes these script files from coverage and keeps their static analysis.
Go catalog, validation, and copy code remain in the coverage gate.

## Publication and retained evidence

The image job builds and scans Linux AMD64 OCI archives.
The image job retains archives and scan evidence for four hours for downstream jobs.
The retention job runs only in protected publication pipelines.
It keeps successful archives and source metadata for four hours in the same pipeline.
Merge request checks consume the original image artifacts directly.
If the artifacts expire, run a new pipeline before publication.
Source and configuration security reports remain available for seven days.
Browser and agent evidence remains available for one day.
Agent archives, version metadata, and coverage reports expire after four hours.
The runtime refresh report expires after eight days.
If handoff artifacts expire, run a new pipeline instead of retrying downstream jobs.

Consumers exclude downloaded image archives and build metadata from their artifact uploads.
Verification gates wait for required jobs without downloading their artifacts.
Publication downloads archives only in the image publisher.
SonarCloud downloads coverage reports without uploading another copy.
The scanner caches downloaded plugins and its JRE for the same project and merge request.
Docker build contexts exclude `artifacts/` to avoid sending downloaded archives to the builder.

Disable **Keep artifacts from most recent successful jobs** in **Settings > CI/CD > Artifacts**.
GitLab otherwise preserves the latest successful artifacts for each ref despite `expire_in`.
This setting and YAML retention changes do not shorten the expiration of existing artifacts.
Review existing artifacts separately before deletion.
Keep archives that pending publication jobs require.

Registry tag deletion does not guarantee immediate disk reclamation.
If registry storage remains high after cleanup, inspect the registry garbage collection configuration.
Use the registry administrator procedure for the installed GitLab version.

Publication uses the current pipeline's scanned image archive.
It does not require merge request artifacts or compare the merged source tree with an earlier merge request pipeline.
The publisher verifies the archive checksum, commit, source tree, pipeline, producing image job, version, build number, and AMD64 platform metadata.
Missing or mismatched artifacts stop publication.

The publisher verifies the embedded build identity.
It publishes the scanned image bytes without rebuilding them.
Image publication must succeed in both registries before chart publication starts.
Chart publication must succeed in the GitLab registry before its job passes.

### Automatic release pages

The `release-page` job runs after publication succeeds on protected default-branch pushes.
Merges into `main` create these pipelines.
The job creates a GitLab Release with the existing software version, such as `v0.0.0-dev.742+g0123456789ab`.
GitLab creates the release tag at the pipeline commit.
The job uses `CI_JOB_TOKEN` through the [Releases API](https://docs.gitlab.com/api/releases/).
It requires no additional secret.

Release notes list every commit since the nearest previous release on the default branch.
The first release includes the full source history.
The notes include commit links and a comparison link when a previous release exists.
Failed publication leaves those changes for the next successful release.
Retrying the job preserves an existing release for the same version and commit.
Merge request, tag, manual, and scheduled pipelines do not create release pages.
Automatic development tags do not start another pipeline.
Release notes remain available in `artifacts/release/notes.md` for one day.

After merge, the default branch pipeline builds and scans the merged source before publication.
Publication requires successful lint, source security, configuration security, and image retention jobs from that pipeline.

## Project settings and cutover

After the first successful merge request pipeline, enable **Pipelines must succeed**.
Keep main and release tags protected before enabling publication credentials.
Create a weekly security schedule for Monday at 06:23 UTC.
Keep the schedule disabled until manual pipeline verification passes.
Select main as the schedule target.
GitLab runs all repository CI workflows.
The four GitHub workflows were removed after pipeline 1062 and its SonarCloud gate passed.
Runner GitOps changes and live product releases require separate work.

## Local checks

Run the contract checks before pushing pipeline changes:

```bash
make templ-generate swagger-ui-copy
bash scripts/check-ci-contract.sh
bash scripts/check-agent-ci-contract_test.sh
bash scripts/check-mobile-browser-container-contract.sh
bash scripts/go_test.sh -count=1 ./internal/cicontract
DURPDEPLOY_CONTAINER_RUNTIME=podman bash scripts/release_images_test.sh
```

Validate the combined configuration with the project CI Lint API.
Inspect merge request, main, tag, manual, and scheduled job graphs.
Verify actual runtime startup through the GitLab job logs.
