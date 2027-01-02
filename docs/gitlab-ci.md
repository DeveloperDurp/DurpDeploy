# GitLab CI

The pipeline runs on the DMZ Kubernetes executor with one privileged pod for each job.
The runner supports Linux AMD64 and accepts untagged jobs.
The runner manager controls concurrency for all projects on the cluster.
ARM64 build and scan coverage is removed.

## Pipeline events

Merge requests run lint, Go and API tests, database parity, and security scans.
The job list puts lint first because the coverage and application checks wait for it.
The `vet` job starts with lint and runs formatting checks while it generates templates and Swagger UI assets.
It runs `go vet ./...` after it generates these assets.
Tests can start when lint and their build dependencies pass.
Both jobs must pass before the pipeline succeeds or publishes images or charts.
Lint requests two CPUs and uses up to four Go workers per command.
The `e2e` job starts the scanned application image and runs API and Chromium tests against it.
On merge requests, the `images` job computes build metadata directly from its checkout.
It reuses the static `templ` executable when the CI image has identical `go.mod` and `go.sum` files.
Other builds compile the generator from the locked modules.
Both paths generate the templates and build the server inside the application image builder.

The `api-token-telemetry` job runs the required API token test with race detection on every merge request.
Full pipelines reuse the race-enabled API test binary.
Standard pipelines compile the test from the shared build inputs.
The security scanners can run while the test builds.

The `race-tests` job runs concurrency tests with race detection on every merge request, regular schedule, and manual `CI_FULL_TESTS=true` web run.
It uses `CI_RUNTIME: none` and skips Docker and external database subtests.
It selects `Race`, `Concurrent`, `Atomic`, and `Deadlock` tests in eight core packages.
It reads the shared race build cache when available and skips protected `main` pushes.

The `transport-security` job enters the validation queue when that image is available.
It builds the tools image and compiles the Go test binaries in parallel.
Both builds must pass before the fixture starts.
The host checks reuse one compiled test binary.
Each invocation runs in a separate process with its own cleanup session.
The browser container uses a separate static test binary.
The `pre-commit` job runs when an MR changes CI files, the Makefile, or scripts.
GitLab retries jobs that inherit `.test` once when it reports `runner_system_failure`.
This includes test binaries, shared test assets, and fixture images if a runner cannot pull the CI image.
Test failures and other script failures do not trigger this retry.
Same-project merge requests also run SonarCloud in the validation stage after coverage.

Merge request jobs fetch only the current commit by default.
GitLab Runner can try the source checkout twice for merge request jobs.
Both attempts require certificate verification.
The checkout retry does not rerun tests.
Build version, `vet`, agent dependency comparison, security scan, and SonarCloud jobs fetch full history.
The Podman contracts job compares agent dependencies.
The Podman staging and capacity jobs use the default checkout depth.
Other pipeline events also fetch full history.

Apply the `full-ci` label before you create a new MR pipeline to run the extended tests.
Use this label when changes need the specialized browser, agent, database recovery, TLS, MFA, stress, or fuzz suites.
For a manual or scheduled extended pipeline, set `CI_FULL_TESTS=true`.
The extended pipeline runs the default functional checks and the specialized suites.
Manual extended pipelines skip product publication.

Main pushes, tags, manual pipelines, and scheduled pipelines run the shared build and security checks.
Protected default-branch pushes in `durfy/apps/durpdeploy` also run the coverage builds, ten coverage shards, and SonarCloud.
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

To refresh the image, start a web or API pipeline on protected `main` with `CI_RUNTIME_REFRESH=true`.
The `ci-runtime` job builds the browser base in its temporary Docker daemon.
It tests and pushes one `ci:toolchain-<commit>-<pipeline>` image.
Copy the digest from `artifacts/runtime.env` to `CI_RUNTIME_IMAGE` in a reviewed MR.
Refresh the pin when the tool images or pinned tool versions change.
Keep the previous image tag while branches or retryable pipelines still use its digest.
The refresh pipeline runs only the tooling job.

The `test-assets` job generates the Go templates, Swagger UI files, and test cleanup helper once for the binary builds.
The `coverage-test-binaries` job compiles the API coverage binary.
It uploads a four-hour archive for the API shards.
The repository job compiles the package once and runs two isolated processes concurrently, one for SQLite/PostgreSQL and one for SQL Server.
All repository tests share one PostgreSQL server and one SQL Server instance.
Each test still gets its own database.
The repository coverage job runs up to two database subtests at a time.
When one backend finishes, a worker can start another case while the other backend finishes.
The two workers can restore or remove separate SQL Server databases at the same time.
Template migrations run one at a time because Goose shares its dialect and migration files across the process.
The snapshot, token scope, and restart tests use private copies of the migrated SQLite template.
The restart tests close the database file and reopen it through the application migration code.
Each shard executes its selected tests and generates its own coverage report.
All coverage pipelines distribute long API tests across six shards.
The `api-1` shard groups the PowerShell tests so they can reuse the same image.
The `api-5` shard groups the Terraform builds and their Python download test to reuse base images.
The three API proxy tests on `api-5` share a Caddy image and start separate containers.
The remaining tests use their normal assignments in the sorted inventory.
The full `core-server` shard runs the server command and container runner tests.
The native server job builds the static executable and verifies its version on each run.
The job uses a separate Go compiler cache for static builds with `-trimpath`.
The cache key includes the project, source project, merge request, branch, protection status, Go toolchain, `go.mod`, and `go.sum`.
On a cache miss, the job archives only the compiler object directories after all version checks pass.
GitLab caches the single file `.cache/go-native-build.tar`.
On a cache hit, the job extracts the compiler objects into its private directory and leaves the archive unchanged.
The image job can read this cache without waiting for the native server job.
Only merge request builds pass restored objects to the Docker builder.
The builder generates the assets and builds the server on every run.
BuildKit discards changes to the mounted cache after compilation.
The core coverage job runs the version checks on default-branch pushes.
The `coverage-handler-binaries` job compiles the handler and agent server tests.
The `core-server` and migration shards compile their own tests from the shared build inputs.
Each handler shard, the `core-server` shard, the migration shard, and the repository shard run two isolated processes concurrently and combine the coverage reports.
The coverage, browser, and agent build jobs package the cleanup helper with their test binaries.
These temporary binaries and the core coverage binaries omit DWARF debugger data to reduce linking and transfer costs.
Go stack traces retain function names and source lines.
Each test invocation copies the helper to its private session directory.
CI jobs that run Go tests from source also reuse the helper from `test-assets` when available.
Local runs and jobs without the helper build it from source.
The CI configuration lists the repository and core jobs before the API matrix.

The full API coverage job groups the backend contract tests in one shard.
The process that owns these tests starts PostgreSQL and SQL Server while it runs the first tests.
Each test opens a separate copy of the migrated database.
This shard runs the PostgreSQL token serialization test.
Coverage jobs migrate an empty SQLite database once per test process.
Each fixture opens a private copy with its own connection settings.

The `ansible-test-image` job builds the Ansible fixture once per coverage pipeline.
The `api-2`, `api-4`, `api-6`, and `package-browser-resources` jobs verify the archive checksum and load the image into their private Docker daemons.
Each job deletes its local archive after Docker loads the image.
The `api-1`, `api-3`, and `api-5` shards do not download this archive.
API coverage shards preload the Testcontainers cleanup image and the Bash workload image.
The repository, migration, core, core-server, and API database shards also preload database images.
The rollout gate uses the same image preparation before its race tests.
The metrics parity test uses the existing database servers on the `api-3` shard.
In full pipelines, the `handlers` shard runs the PostgreSQL and SQL Server cases for the handler and agent server packages.
It also selects every fourth entry in each sorted test list, starting with the first entry.
The `handlers-2` shard runs the remaining cases without preloading database images.
Database setup starts the SQL Server image pull alongside the Ryuk cleanup image pull.
PostgreSQL uses the second slot after Ryuk finishes.
If the job disables Ryuk, both database pulls start together.
The repository, migration, and core-server jobs compile their tests while they pull database images.
Each API shard runs up to two image preparation tasks at a time.
Shards that use Ansible load its image while they prepare workload images.
The `api-3` shard finishes workload preparation before it starts the two database pulls.
Each job waits for all required setup tasks before it starts tests.
API coverage and the rootless agent jobs preload the pinned staging helper.
The execution, permissions, resources, and settings browser shards also preload this helper.
The `artifacts`, `contracts-3`, and `verification` rollout shards preload the staging helper and Bash workload image.
API coverage, the `contracts-3` and `verification` rollout shards, and the execution browser shard also preload the pinned Bash verification image.
The navigation, permissions, execution, resources, and settings browser shards prepare the Bash image while they prepare Chromium.
The navigation shard also prepares Caddy.
Make schedules each image pull separately within the browser job's parallelism limit.
The resources job allows three setup tasks at once, including the Ansible image load.
The other package browser shards allow two.
Each shard waits for all required images before it starts tests.
The rootless agent jobs pull the Bash workload image and the PowerShell interpreter fixture where needed.
The Docker and Podman agent contract jobs preload the pinned Bash, Python, and PowerShell images before starting the agent.
The backup restore jobs pull the Bash workload image before running tests.
The artifact stress jobs prepare the Bash workload and staging helper images in parallel.
CI retries a failed fixture image pull twice.

The `browser-test-binary` job compiles the race-enabled API test binary for extended pipelines.
This job starts with the other prepare jobs.
Browser, rollout, database TLS, backup restore, and artifact stress jobs share that binary.
The `sqlite-test-template` job applies the SQLite migrations to an empty database with race detection enabled.
This job runs in parallel with the binary builds.
The API, rollout, agent browser, and agent container contract jobs download the template from the same pipeline.
The rollout gate uses the template without waiting for the browser build.
Each test that uses the SQLite fixture gets a private copy.
Migration and recovery tests still create their own databases.
The `backup-restore-server` job builds the race-enabled server for all three restore backends.
The pipeline lists SQL Server and PostgreSQL restore before the rollout matrix and SQLite restore after it.
Each native backend checks rejected archives and a successful restore on one fresh target server.
The settings shard runs the configured log preview browser checks.
The settings shard also runs the deployment log history browser check.
The ArgoCD shard also runs the runbook log history browser check.
The `agent-browser-binaries` job prepares both race-enabled builds for the agent browser job.
Each test invocation sets its count to one.
Coverage builds use the dependencies precompiled in the CI image.
Most jobs keep additional Go build objects in their private `/opt/go-build` directories.
The lint job caches `golangci-lint` analysis and runs in parallel with the coverage builds.
Its key includes the project, source project, merge request, branch, protection status, Go toolchain, linter installer, and linter configuration.
The `testifylint` rule `useless-assert` rejects self-comparisons and constant assertions in Testify tests included in the lint build.
Use an independent expected value when you test an output format.
Only successful lint jobs upload this cache.
GitLab stores the lint cache as one tar file.
Each warm job extracts the file into its working directory and leaves the archive unchanged.
The lint, native server, and fuzz jobs use `tarzstd` to compress small cache files together.
Persistent GitLab caches use the runner S3 configuration and a one-day bucket lifecycle policy.
Job installers check the bundled tool versions before reuse.
Scanner jobs analyze the current commit and fetch current vulnerability data.

Product images are published to both the GitLab registry and GHCR.
Application images use `$CI_REGISTRY_IMAGE` and `ghcr.io/developerdurp/durpdeploy`.
Helm charts are published only to `$CI_REGISTRY_IMAGE/charts/durpdeploy`.
The image publisher verifies the same scanned image digests in both registries.
Protected `main` pipelines promote `latest` monotonically along `main` ancestry until a tagged release exists.
A protected tagged release supersedes a `main` `latest` tag, and later `main` builds preserve a tagged `latest` release.
The chart publisher uploads one package and compares its downloaded bytes from the GitLab registry.

The disposable CI images use root to prepare checkout ownership and test fixtures.
The helper also starts its private Docker daemon and switches to the rootless Podman user.
SonarCloud rule `docker:S6471` has an exception for these two Dockerfiles only.
The browser image follows the reviewed policy in [SonarCloud issue #112](sonar-issue-112.md).
Other security rules and quality gate thresholds remain active.
The published application image uses `USER 10001:10001`.
The browser image installs templ from `go.mod` and `go.sum` with `-mod=readonly`.
It disables npm lifecycle scripts with `npm ci --ignore-scripts`.

The application builder and CI tools use Node.js 26.15.1 from digest-pinned official images.
The browser image removes its preinstalled Node distribution before copying the pinned distribution.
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
Compose builds the application image locally and defaults supporting services to Docker Hub.
Helm defaults pull published application images through the GHCR proxy.
Development agent defaults pull from GHCR directly unless `DEV_AGENT_IMAGE` overrides them.
CI sets `DURPDEPLOY_DOCKERHUB_MIRROR` and `DURPDEPLOY_MCR_MIRROR` so helper and E2E pulls use Harbor proxies.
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
Testcontainers uses `127.0.0.1` because the IPv6 loopback address can map the same port to a different container.
The pod removes the private daemon and its containers when the job ends.
The Go test runner also removes containers owned by each test session.

Docker jobs print numeric interface MTUs, cgroup counters, and build-volume capacity after daemon startup.
If the runner supplies pressure counters, the report includes CPU, I/O, and memory stall times in microseconds.
Podman jobs capture the initial values before rootless setup.
The final Podman report reads the build cgroup to include the job shell and all rootless workloads.
Coverage, Podman, existing-server E2E, package browser matrix, resources, and rollout matrix jobs capture these values again after testing.
Read the final report in `artifacts/ci-build-diagnostics/success.txt` or `artifacts/ci-build-diagnostics/failure.txt`.

If available, `/proc/stat` supplies the boot time and aggregate CPU ticks for the runner VM.
Use the boot time to compare jobs that might share a VM.
For each coverage job, subtract the initial CPU counters from the final counters.
Divide the idle, I/O wait, and steal differences by the total tick difference to calculate each share.
These counters include other workloads on the VM.

The capture excludes environment values, credentials, process arguments, and daemon logs.
Numeric reports use directory mode `0755` and file mode `0644` so scanner jobs can read downloaded artifacts.
Each capture allows eight seconds and a two-second termination grace period.
Read these records before changing job limits or networking.

The Podman job runs as `pwuser` with subordinate user and group mappings.
Podman tries overlay storage before VFS when it initializes the private store.
Check the `storage=` line in the job log for the selected driver.
The job starts `podman system service` without systemd.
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
It requests two CPUs and 2 GiB of memory for the cluster and its workloads.
The `native-server` job builds the server from the same commit during preparation.
The integration job runs this binary after lint passes.
It uses ArgoCD v3.6.1 and a dedicated account with scoped permissions.
The Helm chart installs the test account and TLS configuration before the pods start.
The installations have separate credentials, control namespaces, and workload namespaces.
The second installation starts when Kubernetes establishes all three shared custom resource definitions.
Both Helm releases must become ready before the deployment checks start.
After Helm installs both releases, the job prepares their namespaces and API connections in parallel.

The job checks first deployment, a second release, promotion, and a move to a clean instance.
It also checks permission errors in the API and deploy form before ArgoCD receives any writes.
The job checks deployment to a preconfigured AppProject with an empty source list and no project read permission.
The first successful deployment uses the default status check interval.
Later deployments shorten the wait between status checks after ArgoCD accepts the sync request.
Read `artifacts/argocd-stock/proof.log` for the results.
Cleanup makes up to three attempts to delete the test cluster.
The job fails if it cannot confirm that all nodes for that cluster are gone.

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

A failed server build or runtime job fails the pipeline.
The runtime jobs publish source and scenario evidence under `artifacts/agent-canary/`.
The fault outcome report lists the verified events and failed scenarios.
For a cancellation failure, the artifact contains a snapshot of the final recorded claim state.
Verify the `sonar` and `production` credential scopes before running the canary.
Disable parent-project pipelines for fork merge requests before enabling the canary.
Confirm that both runtime jobs pass before enabling the daily schedule.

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

The `coverage-test-binaries`, `browser-test-binary`, `transport-security`, and `vet` jobs use separate GitLab caches.
Each key includes the project, source project, merge request, branch, protection status, Go toolchain, `go.mod`, and `go.sum`.
On a cache miss, each job archives only new Go build objects in `.cache/go-test-build.tar`.
On a cache hit, the job restores the objects directly into its private build directory.
It keeps existing objects and leaves the archive unchanged.
Go checks the build inputs and rebuilds changed packages.
The `vet` job runs all formatting checks and `go vet ./...` on each invocation.
The transport job caches only compilation for its tools and test binaries.
Each run starts a new fixture and runs both transport suites.

Other coverage and race builds can read the matching cache without waiting for its producer.
The `lint`, `agent-test-binaries`, `dev-stacks`, and `security-scan` jobs can read Go build objects from the `vet` cache.
Only `vet` writes this cache.
If the cache is empty, the jobs build from source without waiting for `vet`.
The `argocd-stock` job caches its checksum-verified `kind`, `kubectl`, and Argo CD chart downloads under `.cache/argocd-stock/`.
The caches contain no test results or coverage reports.

Each package browser shard shares one Chromium process.
Each test creates a separate browser context and disposes it after its assertions.
Browser contexts isolate cookies and local storage.
Tests that change browser-wide certificate settings retain private Chromium processes.
The four login origin cases use one private process and separate browser contexts.
Each context checks the HTTPS health endpoint before the form submission.
If Chromium reports a closed connection, a reset, or a network change, the browser can repeat the health check once.
The test submits the form only once per case.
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
The API and common web handler tests use write-ahead logging with `synchronous=NORMAL`.
This lets readers see committed data during writes and reduces disk flushes when pipelines overlap.
In-memory handler, staging, polling, authentication query, dashboard, and event tests restore the empty schema into private SQLite databases.
Release snapshot tests keep separate files and their original connection settings.
Fixture cleanup drains active database connections before it removes database files.
Dedicated migration and database recovery checks start with their own database setup.
Agent restart checks reopen their own on-disk SQLite copy.

The API and web pairing tests run their acknowledgement timeouts in parallel.
The three-second test deadline includes TLS setup and the nested deletion.
Both tests require the real timeout and verify that the deleted registration remains absent.

Fixed fixture passwords use one full-strength hash per password and package process.
Each fixture keeps independent users, sessions, CSRF tokens, and API tokens.
Password creation, verification, change, and salt-randomness tests still execute their original operations.

The handler, dispatch, repository, and migration packages each share one PostgreSQL server and one SQL Server per test process.
During coverage, the dispatch, repository, handler, and migration packages start both servers while the first tests run.
The agent server poll tests share one SQL Server instance and restore a separate database for each test.
Listing tests does not start either server.
In Docker CI jobs, disposable PostgreSQL and SQL Server fixtures use separate 512 MiB tmpfs mounts.
The database TLS tests use these mounts for data files on their dedicated servers.
The migration job stores temporary SQLite files on `/dev/shm` and runs the cleanup helper from `/tmp`.
This reduces disk writes when pipelines overlap on a runner.
Controlled resilience, backup, and restore tests keep disk storage.
Handler, repository, and migration parity tests clone a migrated PostgreSQL database or restore a checked SQL Server backup.
Dedicated migration tests each create an empty database and run the original migrations.
Case cleanup closes connections before it removes the database.
Package cleanup removes both servers and fails if removal fails.
The shell test runner retains its owned-session cleanup after timeouts and interruption.
Recovery tests keep their dedicated servers.

Fixture preload checks pull an image only when it is absent from the private runtime.
Application image pulls and pull-failure assertions retain their existing behavior.

The `helm-renderer` job builds Helm 4.3.2 with Go 1.26.12 and `golang.org/x/net` v0.64.0 in a temporary Go module.
It checks the executable and license checksums before rendering the DurpDeploy chart.
The image build and the ArgoCD browser shard verify and use the same artifact.
Local Docker builds compile Helm from the pinned source.
When you update the renderer, verify both Linux architectures and update the checksums and third-party notices.

The container E2E, development stack, and MR transport jobs reuse the scanned application image from their pipeline.
Each job verifies the archive checksum, commit, tree, pipeline, build identity, and producing job before loading the image.
The development stack job also extracts the static server binary for native E2E.
The stock ArgoCD, existing-server, SQLite MFA, and agent smoke jobs share the `native-server` binary.
Local checks build from the checkout unless `DURPDEPLOY_E2E_BINARY` selects an existing binary.
Container E2E builds its image unless `DURPDEPLOY_E2E_IMAGE` selects an existing image.
Go tests that run application handlers in-process retain their existing builds and race settings.

The `dev-stacks` job runs the development stack and native server isolation suites in parallel.
Both suites use the scanned application image or its extracted binary.
The `pre-commit` job runs independent release, E2E harness, and cleanup regression checks.
It reuses the cleanup helper from `test-assets`.
It runs up to two independent Make targets at a time, starting with the local registry and cleanup tests.
These checks do not wait for the application image build.
The `e2e` job runs the containerized control-plane scenario and its runbook browser checks.
The `auth-mfa-sqlite` job runs the HTTP and browser MFA suites in parallel.
Both suites use the `native-server` binary with its embedded templates and Swagger UI files.
The pipeline lists the longer package browser checks before SQLite restore and MFA.
Each suite uses a separate server, port, and SQLite database.
The SQLite MFA job runs without a container daemon or interpreter image pulls.
The HTTP fixture selects a fresh TOTP counter within the server's verification window.
The Go coverage shards run the PostgreSQL and SQL Server MFA parity checks.
Set `DURPDEPLOY_AUTH_MFA_PARITY_REQUIRED=1` on an extended run to fail on unavailable parity fixtures.
The `dev-stacks` job checks staging and workload isolation on two native servers.
It prepares the staging helper and Bash images once before both servers start.
The staging-only checks do not need Python or PowerShell images.
It also checks worktree ownership, retry, retained fixtures, and teardown through the T3 settle hook.
It retains connection records and screenshots in `artifacts/dev-stacks`.
The `existing-server-e2e` job runs the disabled-runtime probe and the existing-server SQLite suite.
The parallel native tests use 1 MiB payloads for the staging handoff.
The packaged application tests verify the 512 MiB handoff through the API and web form.
The packaged tests also own the request body, deployment list, and scheduled deployment checks in CI.
Each invocation uses a separate namespace and database.
The server E2E jobs pull up to two images at a time before deployment deadlines start.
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
The settings, permissions, and ArgoCD jobs run their API checks alongside their browser checks in a separate Go process.
Each job still uses one browser test process.
Each process uses race detection and a separate test session.
The agents shard runs its browser checks in the release-version build and checks build metadata in both stamped builds.
The SSH Ansible suite verifies that check mode leaves the target unchanged and apply mode writes to it.
The local Ansible package suite verifies that redeploy preserves both modes.
The existing-server SQLite suite checks browser navigation, project tokens, runbook deletion, and log following.
The log-following check releases each batch of output after Chromium reaches the expected state.
Browser evidence uses a separate directory for each shard.
The rollout job runs two contract shards, one artifact race shard, and one verification shard.
The agent rollout gate runs after lint with its own package tests.
Agent claim and drain tests use a short fixture poll interval. The idle deadline test uses the protocol interval.
The `agent-rollout-handler` job reuses generated files from `test-assets` and reads the race build cache.
It prepares database images while it runs the artifact and API race checks.
It starts the handler race checks after setup and both suites pass.
The coverage shards run the sequential API contracts.
The core coverage shard runs the synchronous bulk ZIP and Terraform parser tests.
The `contracts-3` shard runs the API race checks and the Docker-backed API cases concurrently.
The artifact race shard runs two groups concurrently and verifies each required test result.
Each job waits for both groups and fails if either group fails.
The API coverage shards run the synchronous artifact download limit test.
The rollout jobs use the shared race-enabled API binary and select the rollout cases.
The browser resources job tests SQLite release idempotency with the race detector.
The API coverage job tests release idempotency on all three databases.
The `agent-test-binaries` job builds the agent server tests.
The `agent-container-binary` job builds the container tests with race detection.
Only the `agent-container-podman-contracts` job needs both test binaries.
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
The `vet` job builds the mobile and large bundle tests together in full pipelines.
Both jobs download the same archive and run their own binary.
The large bundle test keeps its original build tags and runs without race instrumentation.
The capacity fixture reuses compressed data of each file size.
The deployment still stages 512 MiB across 10,000 files.
The coverage shards run the smaller Terraform review case.
GitLab requires all blocking jobs before the pipeline can pass.

Each restore backend runs a TERM cleanup check in CI.
GitLab retries a restore job once if the runner reports a system failure.
The PostgreSQL job also runs the native Go timeout cleanup check with a session-owned database volume.
The SQLite and PostgreSQL recovery drills run alongside their cleanup checks in CI.
Each invocation owns a separate database, test session, and container namespace.
Each SQLite source database starts with a private copy of the migrated schema.
Only the Litestream replica can supply the restored SQLite database.
SQL Server runs the checks in sequence to limit memory use.
Each job requires the recovery drill and all its cleanup checks to pass.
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
Regular pipelines use ten coverage jobs across five package groups.
Full pipelines use twelve coverage jobs, with six API shards and two each for handlers and core.
Each split uses the compiled test inventory or the package list to run each test once.
Full API shards report the elapsed time for each test.
Each API shard runs the assigned long tests and the remaining tests sequentially in two isolated processes.
Each process owns a separate Testcontainers session and coverage report.
The job requires both processes to pass before it merges the reports.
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
The `core` job combines duplicate statement blocks from the package reports before upload.
SonarCloud waits for every scheduled coverage job and requires each expected report.
The SonarCloud job merges the reports by statement block before analysis.
A hit in any report marks the block as covered.
The scanner waits for the quality gate.
The `validate` stage queues long checks before the `test` stage.
The coverage jobs enter this stage first to start SonarCloud sooner.
These jobs wait for lint and their required artifacts and caches.
The pipeline lists fuzzing after coverage and before the browser and agent test matrices in `validate`.
Fuzzing waits for `version` and downloads `test-assets` when the pipeline includes that job.
Standalone fuzz jobs generate the templates, Swagger UI files, and cleanup helper once before running the five targets.

The API and SQLite repository parity fixtures use WAL mode with normal synchronization.
This reduces disk synchronization during test transactions.
Repository SQLite parity tests copy the migrated schema into separate databases.
Runner tests restore a private in-memory SQLite database from the same migrated schema for each test.
Dispatch lifecycle tests also copy the migrated schema into separate SQLite files with their original connection settings.
Historical migration tests start with empty databases.
The fuzz job caches one archive of Go build objects for its toolchain and merge request.
On a cache hit, it extracts the objects directly into the private build directory.
The job keeps the archive unchanged and excludes fuzz discoveries.
It compiles the first instrumented package before the first target deadline starts.
Each fuzz run starts with the checked-in seed inputs.
The API Python workload fixtures share the `python:3.12-slim` image.
This image supplies the GNU utilities used by the shipped templates.

The rootless Podman capacity fixture imports 512 MiB across 20,000 files.
The agent verifies the bulk file size and the total file count.
The agent replaces the bulk file with a short result and returns all 20,000 files.
The capacity test allows ten minutes for container setup and staging transfer.
The contracts shard also runs the shared policy, staging merge, and independent limit checks.
The capacity test and the Podman container contracts run in separate shards.
The staging suite timeout is thirty minutes.
The Podman staging job prepares the Python and PowerShell workload images before the agent identity test starts.
It pulls `python:3.12-alpine` in parallel with the pinned PowerShell host fixture.
Bash execution fixtures use the standard thirty-second verification deadline unless they test timeouts.
These fixtures allow one minute for deployment completion.
The rollback browser test waits for the redirect, then waits for the deployment completion event.
It checks the verification output on the same page without reloading it.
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

Full pipeline [4256](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4256) at `517bafd1` passed 61 checks in 30 minutes and 12 seconds from creation to completion.
Its jobs used 283 runner-minutes with zero retries.
The last API shard waited 12 minutes and 23 seconds in the queue.
It ran for 9 minutes and 23 seconds before SonarCloud could start.

Full pipeline [4360](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4360) at `ab4f2805` passed 63 checks in 24 minutes and 44 seconds from creation to completion.
Its jobs used 197 runner-minutes with zero retries.
Pipeline [4359](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4359) occupied all 25 slots at its peak during the overlap.
The fuzz job waited 19 minutes and 40 seconds in the queue and ran for 4 minutes and 17 seconds.

Full pipelines [4689](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4689) and [4690](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4690) tested `84ee8080` and overlapped for 15 minutes and 25 seconds.
GitLab created them 4.8 seconds apart.
Each pipeline passed the same 65 checks without retries.
Both exceeded the ten-minute target.

| Pipeline | Creation to completion | Runner-minutes | Longest job queue time |
| --- | --- | ---: | --- |
| 4689 | 15 min 32 s | 222.9 | 8 min 15 s (`agent-container-docker`) |
| 4690 | 21 min 39 s | 196.5 | 15 min 47 s (`pre-commit`) |

At the ten-minute mark, pipeline 4689 occupied all 21 active slots in the pair.
Pipeline 4690 had completed 18 checks, and its remaining 47 checks had not started.

Full pipelines [4695](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4695) and [4696](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4696) tested `4cdfe1f8` and ran together for 13 minutes and 4 seconds.
GitLab created them 5.6 seconds apart.
Both passed all 65 checks without retries, including the SonarCloud quality gate.
Both exceeded the ten-minute target.

| Pipeline | Creation to completion | Runner-minutes | Longest job queue time |
| --- | --- | ---: | --- |
| 4695 | 13 min 13 s | 186.8 | 8 min 3 s (`agent-container-docker`) |
| 4696 | 19 min 39 s | 177.5 | 13 min 33 s (`pre-commit`) |

The two pipelines used up to 21 runner slots at once.
In pipeline 4696, the six API coverage jobs each waited between 8 minutes 24 seconds and 8 minutes 35 seconds.
SonarCloud started seven seconds after the last coverage report became available.
It finished last.

Full pipelines [4706](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4706) and [4707](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4707) tested `1fd464fb`.
GitLab created them 5.3 seconds apart.
Both passed all 65 checks, including the SonarCloud quality gate.
Another pipeline started 88 seconds after GitLab created pipeline 4706.

| Pipeline | Creation to completion | Runner-minutes | Longest job queue time |
| --- | --- | ---: | --- |
| 4706 | 13 min 27 s | 178.5 | 6 min 40 s (`pre-commit`) |
| 4707 | 25 min 7 s | 176.2 | 13 min 15 s (`pre-commit`) |

In pipeline 4707, the registry authentication endpoint refused the connection during the `api-2` job image pull.
The automatic retry waited 7 minutes and 26 seconds for a runner.
SonarCloud needed that job's coverage report and finished last.

Full pipelines [4709](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4709) and [4710](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4710) tested `c23c2570`.
GitLab created them 2.6 seconds apart.
Both passed all 65 checks without retries, including the SonarCloud quality gate.
GitLab created another pipeline 72 seconds after pipeline 4709.

| Pipeline | Creation to completion | Runner-minutes | Longest job queue time |
| --- | --- | ---: | --- |
| 4709 | 12 min 26 s | 179.3 | 7 min 15 s (`pre-commit`) |
| 4710 | 19 min 3 s | 176.9 | 13 min 39 s (`pre-commit`) |

The pair used up to 21 runner slots at once.
The two pipelines used 356.2 runner-minutes.
At those job durations, 21 fully occupied slots would need at least 16 minutes and 57 seconds.
After ten minutes, 49 jobs in pipeline 4710 had not started.
The SQLite recovery job finished last in that pipeline.
Its recovery drill took 125 seconds before the cleanup fixture started.

Full pipelines [4717](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4717) and [4718](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4718) tested `7a0d3233`.
GitLab created them 6.7 seconds apart.
Both passed all 65 checks without retries, including the SonarCloud quality gate.

| Pipeline | Creation to completion | Runner-minutes | Longest job queue time |
| --- | --- | ---: | --- |
| 4717 | 13 min 0 s | 184.0 | 7 min 14 s (`pre-commit`) |
| 4718 | 18 min 13 s | 181.1 | 13 min 23 s (`pre-commit`) |

The pair used up to 21 runner slots at once.
After ten minutes, 49 jobs in pipeline 4718 had not started.
The rollout gate migrated the same empty SQLite database in five test processes.

Full pipelines [4720](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4720) and [4721](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4721) tested `44a0c6d1`.
GitLab created them 6.4 seconds apart.
Both passed all 66 checks without retries, including the SonarCloud quality gate.

| Pipeline | Creation to completion | Runner-minutes | Longest job queue time |
| --- | --- | ---: | --- |
| 4720 | 13 min 6 s | 177.5 | 7 min 53 s (`database-tls: [postgres]`) |
| 4721 | 18 min 52 s | 175.9 | 14 min 23 s (`pre-commit`) |

The pair used up to 21 runner slots at once.
After ten minutes, 44 jobs in pipeline 4721 had not started.

Full pipelines [4743](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4743) and [4744](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4744) tested `ffbaebd2` after the project queue cleared.
GitLab created them 2.45 seconds apart.
Both passed the same 66 checks without retries.

| Pipeline | Creation to completion | Runner-minutes | Jobs waiting to start at ten minutes |
| --- | --- | ---: | ---: |
| 4743 | 12 min 19 s | 171.8 | 1 |
| 4744 | 18 min 34 s | 165.5 | 50 |

The pair used up to 21 runner slots.
At the measured job durations, 21 continuously occupied slots would need over 16 minutes for both pipelines.
The six API coverage jobs in pipeline 4744 each waited between 7 minutes 29 seconds and 7 minutes 40 seconds for a runner.

Full pipelines [4766](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4766) and [4767](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4767) tested `ade901e5` after the project queue cleared.
GitLab created them 9.63 seconds apart.
Both passed all 66 checks without retries, including the SonarCloud quality gate.
All six rootless Podman jobs used overlay storage.

| Pipeline | Creation to completion | Runner-minutes | Jobs waiting to start at ten minutes |
| --- | --- | ---: | ---: |
| 4766 | 11 min 7 s | 154.6 | 0 |
| 4767 | 17 min 44 s | 152.7 | 42 |

The pair used up to 20 runner slots.
For 4 minutes and 7 seconds, no job ran in pipeline 4767 while jobs waited for a runner.
The native server jobs spent 45 and 48 seconds archiving restored compiler caches.

Full pipelines [4774](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4774) and [4775](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4775) tested `2a456d18`.
GitLab created them 2.55 seconds apart.
Both passed all 66 checks without retries, including the SonarCloud quality gate.
Other pipelines started during the measurement.

| Pipeline | Creation to completion | Runner-minutes | Jobs waiting to start at ten minutes |
| --- | --- | ---: | ---: |
| 4774 | 17 min 12 s | 181.4 | 17 |
| 4775 | 35 min 39 s | 181.7 | 50 |

The pair used up to 20 runner slots.
For 8 minutes and 54 seconds, no job ran in pipeline 4775 while jobs waited for a runner.
Each native server job spent one second archiving its restored compiler cache.

Full pipelines [4801](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4801) and [4802](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4802) tested `128c9932`.
GitLab created them 6.57 seconds apart after the DurpDeploy queue cleared.
An agent pipeline shared the runners during the first part of the measurement.
Both SonarCloud quality gates passed.

| Pipeline | Creation to completion | Runner-minutes | Jobs waiting to start at ten minutes | Result |
| --- | --- | ---: | ---: | --- |
| 4801 | 11 min 27 s | 158.5 | 0 | 65 passed, 1 failed |
| 4802 | 17 min 38 s | 161.1 | 40 | 66 passed |

The [Argo CD browser job](https://gitlab.durp.info/durfy/apps/durpdeploy/-/jobs/87801) in pipeline 4801 failed during Git export.
The push returned HTTP 409 after a local TLS handshake timed out.
Each fuzz job restored approximately 14,500 cache entries before it copied the compiler objects into a separate directory.

Full pipelines [4803](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4803) and [4804](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/4804) tested `fb9420d7`.
GitLab created them 1.68 seconds apart after the project queue cleared.
Both pipelines built the new fuzz compiler cache and passed the five fuzz targets and the SonarCloud quality gate.

| Pipeline | Creation to completion | Runner-minutes | Jobs waiting to start at ten minutes | Result |
| --- | --- | ---: | ---: | --- |
| 4803 | 11 min 52 s | 173.4 | 0 | 65 passed, 1 failed |
| 4804 | 18 min 19 s | 170.6 | 47 | 66 passed |

The [execution browser job](https://gitlab.durp.info/durfy/apps/durpdeploy/-/jobs/87931) in pipeline 4803 reached the new deployment page.
Its 15-second browser wait expired while the rollback was still running.
At the measured job durations, 21 continuously occupied runner slots would need at least 16 minutes for both pipelines.

Compare elapsed time, summed job durations, and queue times separately.
Shared runner load and cold image caches can affect elapsed time.
Record the MR pipeline URL and commit with each measurement.
The `CI_TIMING` line records the pipeline creation time and the job start time.
The difference includes time spent waiting for prerequisites.
Use the GitLab job queue duration to isolate runner wait time.

The binary builds wait for `test-assets` to reduce simultaneous starts on the shared runners.
The pipeline lists the shared native server and browser builds before the agent builds.
The agent staging, agent container, and backup server builds also wait for lint.
This leaves three more runner slots per pipeline available during the coverage builds.
These jobs download only the shared build inputs.
The fuzz job waits for `version`.
The agent image and agent browser builds wait for `ansible-test-image`.
These jobs do not download the version or Ansible archives.

The shared asset job and both coverage builds request two CPUs and set `GOMAXPROCS=4`.
Each API coverage job requests 750 millicores.
The `api-1`, `api-4`, and `api-5` shards request 896 MiB each.
The `api-2` and `api-6` shards request 640 MiB each.
The `api-3` database shard keeps the default memory request.
The `core`, `core-server`, `repository`, and `migrations` jobs request two CPUs for compilation and database tests.
The remaining coverage test jobs request one CPU each.
SonarCloud requests two CPUs for analysis after all coverage jobs finish.
The `core`, `core-server`, and `migrations` shards each request 2 GiB of memory.
The pipeline lists these jobs before the smaller API jobs to reduce waits for available memory.
The rollout, restore, package browser, artifact stress, and database TLS matrices wait for the API and handler coverage builds.
This lets coverage jobs enter the queue before these matrices can occupy the available slots.
The matrices do not download coverage binaries or wait for coverage tests to finish.
The lint job, shared asset job, and coverage builds set `KUBERNETES_CPU_LIMIT=4`.
They use `GOFLAGS=-mod=readonly -p=4` so Go can build up to four packages at once.
The fuzz job keeps its two-CPU limit.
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
Publication requires successful `version`, `lint`, `vet`, source security, configuration security, and image retention jobs from that pipeline.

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
