# Mobile browser CI

`mobile-browser` runs in extended pipelines.
See [pipeline events](gitlab-ci.md#pipeline-events) for the selection rules.
It pulls the shared CI image pinned in `.gitlab-ci.yml`.
The job runs the shared `scripts/mobile-browser-container.sh` entrypoint.
The ordinary lint and Go test jobs do not run this suite.

`Dockerfile.mobile-browser` uses `harbor.durp.info/microsoft/playwright:v1.66.1-resolute`.
This version matches Playwright 1.66.1 in `package-lock.json`.
It copies Go 1.27.5 from `golang:1.27.5-bookworm` and supplies the templ build cache (while `go.mod` and CI select toolchain `go1.26.12`).
It installs Node dependencies with `npm ci --ignore-scripts`.
It supplies the locked Chromium and its OS dependencies.
In extended pipelines, `vet` compiles the tagged mobile test after it generates the assets and checks the Go packages.
The `mobile-browser` job runs that binary without a second Go module download.
It requires a receipt for all three roles.
The local container still builds the test from the checkout.
If the shared image lacks the locked Chromium, `make ci-browser-prepare` downloads it.
When you change Playwright, keep the image and lockfile versions aligned.
Run the local container path below to test changes to the bundled browser before the image refresh.

## Run the tagged test on the host

The direct tagged test runs on the host, not in Docker:

```bash
go test -tags=mobilebrowser -run '^TestMobileBrowserReadability$' -count=1 -v ./internal/handler
```

Before running it on a fresh checkout, the host needs Go, the `templ` CLI,
Node, `node_modules/playwright`, Playwright's downloaded Chromium, generated
templ output, and generated Swagger UI assets. For example:

```bash
npm ci --ignore-scripts
templ generate
make swagger-ui-copy
npx playwright install chromium
go test -tags=mobilebrowser -run '^TestMobileBrowserReadability$' -count=1 -v ./internal/handler
```

The test fails if Node, the locked Playwright package, or its Chromium
executable is unavailable. It does not skip and does not fall back to a system
browser. Docker is not a prerequisite for this direct command.

## Run the shared Docker path

Run the same suite with container-provided Go tooling, Node dependencies,
Chromium, templ generation, and Swagger assets:

```bash
make mobile-browser-container
```

This command needs Docker and a running Docker daemon on the host. It does not
need host Node, host Playwright, host Chromium, or a host templ installation.
It builds `durpdeploy-mobile-browser:<run-id>` (removing the temporary image on exit unless `MOBILE_BROWSER_IMAGE` is set), bind-mounts the checkout at `/workspace`, and writes exported results to `artifacts/mobile/local-*/`.
Set `MOBILE_BROWSER_IMAGE` or `MOBILE_BROWSER_RUN_ID` only to choose an image
tag or a distinct artifact directory.

## Strict checks and baseline diagnostics

The normal Go test always sets `MOBILE_STRICT=1`. Strict mode is the contract:
missing selectors, unreadable geometry, and interaction failures fail the test.

`MOBILE_BASELINE=1` is an explicit harness diagnostic only. The harness treats
it as a baseline when `MOBILE_STRICT` is anything other than `"1"`, including
when it is absent or `"0"`. The normal tagged test sets it to `"1"`. Use it
only while you diagnose the harness with its necessary environment inputs. Do not
add it to the Make target, container entrypoint, or CI job.

## Evidence and receipts

The Go test creates `.omo/evidence` itself with mode `0700` and writes its
receipt with mode `0600`. A direct successful run writes the default receipt
to `.omo/evidence/task-3-mobile-readability-receipt.json`. That ignored path is
an output, not a necessary checkout artifact.

The container supplies a run-specific receipt name, then copies it on exit to
`/artifacts/<run-id>/mobile-readability-<run-id>.json`. The harness also writes
its JSON reports and PNG screenshots below that run directory. Local Docker
runs export it as `artifacts/mobile/<run-id>/`. CI writes `artifacts/mobile/` and
retains that directory with `when: always` for one day. The container
does not copy source or evidence into an image layer.

## CI runner Docker

`mobile-browser` runs inside a privileged Kubernetes job pod on the AMD64 runner.
The job image already supplies the pinned browser and Go tooling.
The mobile entrypoint runs directly in the job container and writes evidence into the checkout artifact directory.
See [GitLab CI](gitlab-ci.md) for runner and helper image details.

## Static contract check

Run the lightweight contract check after changing the image, entrypoint,
strictness wiring, receipt creation, Make target, or CI job:

```bash
bash scripts/check-mobile-browser-container-contract.sh
```

It checks deterministic templ installation and generation, the exact strict
tagged-test path, explicit baseline behavior, Go-side evidence creation, and
the shared Docker wiring. It does not build an image or run Chromium.
