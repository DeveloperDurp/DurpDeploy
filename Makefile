.PHONY: build dev dev-server dev-postgres dev-mssql e2e-test e2e-test-isolated e2e-postgres e2e-mssql check-openssl templ-generate tailwind-build js-build npm-install golines golines-check clean test sonar-issues mfa-e2e-test auth-mfa-e2e-go-prepare auth-mfa-e2e-browser-prepare auth-mfa-e2e-sqlite-http auth-mfa-e2e-sqlite-browser auth-mfa-e2e-postgres auth-mfa-e2e-mssql auth-mfa-e2e swagger-spec mobile-browser-container agent-documentation-contract agent-compose-contract agent-helm-contract runner-container-contract runner-container-contract-test agent-ci-contract agent-e2e-sqlite agent-rollout-gate agent-smoke-test verify

BINARY_NAME=durpdeploy
DEV_POSTGRES_CONTAINER ?= durpdeploy-dev-postgres
DEV_POSTGRES_IMAGE ?= docker.io/library/postgres:16-alpine
DEV_MSSQL_CONTAINER ?= durpdeploy-dev-mssql
DEV_MSSQL_IMAGE ?= mcr.microsoft.com/mssql/server:2022-latest
DEV_AGENT_CONTAINER ?= durpdeploy-dev-agent
# Keep the published image pin separate from agent module revisions under review.
# Update this pin after the matching agent image is published.
DEV_AGENT_IMAGE ?= ghcr.io/developerdurp/durpdeploy-agent:4110429
DEV_AGENT_PORT ?= 23188
DEV_AGENT_STATE_VOLUME ?= $(DEV_AGENT_CONTAINER)-state
DEV_AGENT_RUNTIME_SOCKET ?=
DEV_HTTPS_PROXY_CONTAINER ?= durpdeploy-dev-https
DEV_HTTPS_PROXY_PORT ?= 8443
DEV_HTTPS_PROXY_BACKEND ?= host.docker.internal:8080
DEV_CONTAINER_ENGINE ?= $(shell for engine in docker podman; do \
	command -v $$engine >/dev/null 2>&1 && \
	$$engine info >/dev/null 2>&1 && { printf '%s' $$engine; break; }; done)

build: swagger-ui-copy templ-generate tailwind-build js-build
	bash scripts/build_server.sh -o $(BINARY_NAME)

# Hot-reload dev server. Watches .go/.templ/.sql in cmd, internal, views, migrations.
# Reads the shell-compatible DURPDEPLOY_SECRET_KEY assignment from ENV_FILE
# (default repository/.env), then uses inherited DURPDEPLOY_SECRET_KEY, then
# creates a persistent private key in .local/dev-secret-key if needed.
# ponytail: CSS/JS source changes need a separate `make tailwind-build && make js-build`
# and the air build to retrigger. Add a second air include_dir entry when that hurts.
MAKEFILE_DIR := $(dir $(abspath $(lastword $(MAKEFILE_LIST))))
ENV_FILE ?= $(MAKEFILE_DIR).env

dev: check-openssl
	DURPDEPLOY_HTTPS_PROXY_CONTAINER='$(DEV_HTTPS_PROXY_CONTAINER)' \
	DURPDEPLOY_HTTPS_PROXY_PORT='$(DEV_HTTPS_PROXY_PORT)' \
	DURPDEPLOY_HTTPS_PROXY_BACKEND='$(DEV_HTTPS_PROXY_BACKEND)' \
	DURPDEPLOY_URL="$${DURPDEPLOY_URL:-https://localhost:$(DEV_HTTPS_PROXY_PORT)}" \
	./scripts/dev_https_proxy.sh "$${MAKE:-make}" --no-print-directory dev-server

dev-server: SHELL := /bin/bash
dev-server:
	DURPDEPLOY_ENV_FILE="$(ENV_FILE)"; \
	. ./scripts/dev_secret_key.sh || exit 1; \
	DURPDEPLOY_AGENT_LISTEN_ADDR=$${DURPDEPLOY_AGENT_LISTEN_ADDR:-0.0.0.0:23187}; \
	DURPDEPLOY_AGENT_PUBLIC_URL=$${DURPDEPLOY_AGENT_PUBLIC_URL:-https://host.containers.internal:23187}; \
	DURPDEPLOY_AGENT_IDENTITY_DIR=$${DURPDEPLOY_AGENT_IDENTITY_DIR:-$(MAKEFILE_DIR)tmp/dev-agent-identity}; \
	export DURPDEPLOY_AGENT_LISTEN_ADDR DURPDEPLOY_AGENT_PUBLIC_URL DURPDEPLOY_AGENT_IDENTITY_DIR; \
	go run ./cmd/server dev-agent-identity; \
	if [ "$${DURPDEPLOY_URL+x}" != "" ]; then export DURPDEPLOY_URL; fi; \
	if [ "$${DURPDEPLOY_OIDC_ISSUER+x}" != "" ]; then export DURPDEPLOY_OIDC_ISSUER; fi; \
	if [ "$${DURPDEPLOY_OIDC_CLIENT_ID+x}" != "" ]; then export DURPDEPLOY_OIDC_CLIENT_ID; fi; \
	if [ "$${DURPDEPLOY_OIDC_CLIENT_SECRET+x}" != "" ]; then export DURPDEPLOY_OIDC_CLIENT_SECRET; fi; \
	if [ "$${DURPDEPLOY_OIDC_ADMIN_GROUP+x}" != "" ]; then export DURPDEPLOY_OIDC_ADMIN_GROUP; fi; \
	if [ "$${DURPDEPLOY_OIDC_DEPLOYER_GROUP+x}" != "" ]; then export DURPDEPLOY_OIDC_DEPLOYER_GROUP; fi; \
	if [ "$${DURPDEPLOY_OIDC_VIEWER_GROUP+x}" != "" ]; then export DURPDEPLOY_OIDC_VIEWER_GROUP; fi; \
	if [ "$${DURPDEPLOY_OIDC_DISPLAY_NAME+x}" != "" ]; then export DURPDEPLOY_OIDC_DISPLAY_NAME; fi; \
	if [ "$${DURPDEPLOY_OIDC_GROUP_CLAIM+x}" != "" ]; then export DURPDEPLOY_OIDC_GROUP_CLAIM; fi; \
	if [ "$${DURPDEPLOY_OIDC_REQUIRE_EMAIL_VERIFIED+x}" != "" ]; then export DURPDEPLOY_OIDC_REQUIRE_EMAIL_VERIFIED; fi; \
	DURPDEPLOY_EXECUTION_BOUNDARY=development \
	DURPDEPLOY_ENV_FILE="$(ENV_FILE)" go run github.com/air-verse/air@latest

.PHONY: dev-secret-key-test
dev-secret-key-test:
	bash scripts/dev_secret_key_test.sh

.PHONY: dev-stack dev-stack-thread dev-stack-test e2e-parallel-test
# Keep STATE outside the source worktree. Each up creates a new private stack.
dev-stack:
	@test -n "$(STATE)" || { echo 'Set STATE to a new absolute state directory.' >&2; exit 1; }
	bash scripts/dev_stack.sh $(or $(ACTION),up) '$(STATE)'

dev-stack-thread:
	bash scripts/dev_stack_thread.sh $(or $(ACTION),up)

dev-stack-test:
	timeout --signal=TERM --kill-after=60s 20m node scripts/dev_stack_test.mjs

e2e-parallel-test:
	bash scripts/e2e_parallel_test.sh

.PHONY: dev-agent dev-agent-down dev-agent-reset dev-agent-test
.PHONY: demo demo-stop demo-refresh demo-refresh-full demo-test

# Persistent, isolated demo for coding agents and manual testing.
demo:
	./scripts/demo.sh

demo-stop:
	./scripts/demo.sh stop "$(DEMO_DIR)"

# Rebuild only the server, retaining the URL, database, login and paired agent.
demo-refresh:
	bash scripts/demo-server-refresh.sh "$(DEMO_DIR)"

# Database changes require rebuilding and populating a fresh demo.
demo-refresh-full: demo-stop
	./scripts/demo.sh

demo-test:
	bash scripts/demo_test.sh
	bash scripts/demo-firewall-test.sh

# Foreground pairing output stays on the terminal, outside container logs.
dev-agent: export DURPDEPLOY_AGENT_HOSTNAME ?=
dev-agent:
	@test -n "$(DEV_CONTAINER_ENGINE)" || { echo 'Docker or Podman is unavailable.' >&2; exit 1; }
	@if [ -n '$(DEV_AGENT_RUNTIME_SOCKET)' ]; then \
		case '$(DEV_AGENT_RUNTIME_SOCKET)' in /*) ;; *) echo 'Agent runtime socket must be an absolute path.' >&2; exit 1 ;; esac; \
		test -S '$(DEV_AGENT_RUNTIME_SOCKET)' || { echo 'Agent runtime Unix socket is unavailable.' >&2; exit 1; }; \
	fi
	$(DEV_CONTAINER_ENGINE) pull '$(DEV_AGENT_IMAGE)'
	@printf '%s\n' \
		'Pair this agent at /admin/agents using https://127.0.0.1:$(DEV_AGENT_PORT).' \
		'Compare the fingerprint and approve. Ctrl-C or make dev-agent-down stops it.'
	@network_args='--add-host=host.containers.internal:host-gateway'; \
	state_volume='$(DEV_AGENT_STATE_VOLUME):/var/lib/durpdeploy-agent'; \
	set --; \
	if [ '$(notdir $(DEV_CONTAINER_ENGINE))' = podman ]; then \
		if command -v slirp4netns >/dev/null 2>&1; then \
			network_args='--network=slirp4netns:allow_host_loopback=true'; \
		else \
			network_args='--network=pasta:--map-host-loopback,169.254.1.2'; \
		fi; \
	fi; \
	if [ -n '$(DEV_AGENT_RUNTIME_SOCKET)' ]; then \
		runtime='$(notdir $(DEV_CONTAINER_ENGINE))'; \
		case "$$runtime" in \
			podman) set -- --userns=keep-id:uid=10001,gid=10001; state_volume="$$state_volume:U" ;; \
			docker) set -- --group-add=$$(stat -c %g '$(DEV_AGENT_RUNTIME_SOCKET)') ;; \
			*) echo 'Agent containers require Docker or Podman.' >&2; exit 1 ;; \
		esac; \
		set -- "$$@" --security-opt=label=disable \
			--volume '$(DEV_AGENT_RUNTIME_SOCKET):/run/durpdeploy/runtime.sock:ro' \
			--env DURPDEPLOY_AGENT_CONTAINER_ENABLED=true \
			--env "DURPDEPLOY_AGENT_CONTAINER_RUNTIME=$$runtime" \
			--env DURPDEPLOY_AGENT_CONTAINER_SOCKET=unix:///run/durpdeploy/runtime.sock; \
	fi; \
	$(DEV_CONTAINER_ENGINE) run --rm --name '$(DEV_AGENT_CONTAINER)' \
		$$network_args "$$@" --log-driver=none --read-only --user=10001:10001 \
		--publish '127.0.0.1:$(DEV_AGENT_PORT):23187' \
		--cap-drop=ALL --security-opt=no-new-privileges:true \
		--memory=512m --cpus=1 --pids-limit=128 \
		--tmpfs /tmp:size=64m,mode=1777 \
		--volume "$$state_volume" \
		--env DURPDEPLOY_AGENT_STATE_DIR=/var/lib/durpdeploy-agent \
		--env DURPDEPLOY_AGENT_LISTEN_ADDR=0.0.0.0:23187 \
		--env DURPDEPLOY_AGENT_HOSTNAME \
		--env 'DURPDEPLOY_AGENT_VERSION=$(lastword $(subst :, ,$(DEV_AGENT_IMAGE)))' \
		'$(DEV_AGENT_IMAGE)'

# Stop the --rm container; retain identity so the next run resumes pairing.
dev-agent-down:
	@test -n "$(DEV_CONTAINER_ENGINE)" || { echo 'Docker or Podman is unavailable.' >&2; exit 1; }
	@$(DEV_CONTAINER_ENGINE) info >/dev/null
	@if $(DEV_CONTAINER_ENGINE) container inspect '$(DEV_AGENT_CONTAINER)' >/dev/null 2>&1; then \
		$(DEV_CONTAINER_ENGINE) stop '$(DEV_AGENT_CONTAINER)'; \
	fi

# Explicitly discard this dev agent's identity; the next run needs pairing.
dev-agent-reset: dev-agent-down
	@if $(DEV_CONTAINER_ENGINE) volume inspect '$(DEV_AGENT_STATE_VOLUME)' >/dev/null 2>&1; then \
		$(DEV_CONTAINER_ENGINE) volume rm '$(DEV_AGENT_STATE_VOLUME)'; \
	fi

dev-agent-test:
	bash scripts/dev_agent_test.sh

# Disposable database containers for manual backend testing. Stop them with
# `$(DEV_CONTAINER_ENGINE) stop $(DEV_POSTGRES_CONTAINER)` or the matching
# SQL Server container command.
dev-postgres:
	@test -n "$$POSTGRES_PASSWORD" && test -n "$$DURPDEPLOY_DB" || { echo 'Set POSTGRES_PASSWORD and DURPDEPLOY_DB for PostgreSQL.' >&2; exit 1; }
	@test -n "$(DEV_CONTAINER_ENGINE)" || { echo 'Docker or Podman is unavailable.' >&2; exit 1; }
	$(DEV_CONTAINER_ENGINE) pull $(DEV_POSTGRES_IMAGE)
	-$(DEV_CONTAINER_ENGINE) rm -f $(DEV_POSTGRES_CONTAINER)
	@printf '%s\n' \
		'Database container: $(DEV_POSTGRES_CONTAINER)'
	$(DEV_CONTAINER_ENGINE) run -d --name $(DEV_POSTGRES_CONTAINER) \
		-e POSTGRES_USER=durpdeploy \
		-e POSTGRES_PASSWORD \
		-e POSTGRES_DB=durpdeploy \
		-p 127.0.0.1:5432:5432 $(DEV_POSTGRES_IMAGE)
	@printf '%s\n' \
		'Waiting for PostgreSQL...'
	@for i in $$(seq 1 60); do \
		if ! $(DEV_CONTAINER_ENGINE) inspect -f '{{.State.Running}}' $(DEV_POSTGRES_CONTAINER) 2>/dev/null | grep -q true; then \
			echo 'PostgreSQL container stopped before becoming ready.' >&2; exit 1; \
		fi; \
		if $(DEV_CONTAINER_ENGINE) exec $(DEV_POSTGRES_CONTAINER) pg_isready -U durpdeploy -d durpdeploy >/dev/null 2>&1; then \
			echo 'PostgreSQL is ready.'; exit 0; \
		fi; \
		sleep 1; \
	done; \
	echo 'Timed out waiting for PostgreSQL.' >&2; exit 1
	@echo 'Starting Durp Deploy with PostgreSQL...'
	@$(MAKE) dev

dev-mssql:
	@test -n "$$MSSQL_SA_PASSWORD" && test -n "$$DURPDEPLOY_DB" || { echo 'Set MSSQL_SA_PASSWORD and DURPDEPLOY_DB for SQL Server.' >&2; exit 1; }
	@test -n "$(DEV_CONTAINER_ENGINE)" || { echo 'Docker or Podman is unavailable.' >&2; exit 1; }
	$(DEV_CONTAINER_ENGINE) pull $(DEV_MSSQL_IMAGE)
	-$(DEV_CONTAINER_ENGINE) rm -f $(DEV_MSSQL_CONTAINER)
	@printf '%s\n' \
		'Database container: $(DEV_MSSQL_CONTAINER)'
	$(DEV_CONTAINER_ENGINE) run -d --name $(DEV_MSSQL_CONTAINER) \
		-e ACCEPT_EULA=Y \
		-e MSSQL_PID=Developer \
		-e MSSQL_SA_PASSWORD \
		-p 127.0.0.1:1433:1433 $(DEV_MSSQL_IMAGE)
	@printf '%s\n' \
		'Waiting for SQL Server...'
	@for i in $$(seq 1 120); do \
		if ! $(DEV_CONTAINER_ENGINE) inspect -f '{{.State.Running}}' $(DEV_MSSQL_CONTAINER) 2>/dev/null | grep -q true; then \
			echo 'SQL Server container stopped before becoming ready.' >&2; exit 1; \
		fi; \
		if SQLCMDPASSWORD="$$MSSQL_SA_PASSWORD" $(DEV_CONTAINER_ENGINE) exec -e SQLCMDPASSWORD $(DEV_MSSQL_CONTAINER) /opt/mssql-tools18/bin/sqlcmd -C -S localhost -U sa -Q 'SELECT 1' >/dev/null 2>&1 || \
			SQLCMDPASSWORD="$$MSSQL_SA_PASSWORD" $(DEV_CONTAINER_ENGINE) exec -e SQLCMDPASSWORD $(DEV_MSSQL_CONTAINER) /opt/mssql-tools/bin/sqlcmd -S localhost -U sa -Q 'SELECT 1' >/dev/null 2>&1; then \
			echo 'SQL Server is ready.'; exit 0; \
		fi; \
		sleep 1; \
	done; \
			echo 'Timed out waiting for SQL Server.' >&2; exit 1
	@echo 'Starting Durp Deploy with SQL Server...'
	@$(MAKE) dev

# Manual E2E checks against the disposable database containers. The matching
# `dev-*` target must already be running in another terminal.
e2e-postgres:
	@DURPDEPLOY_DB_CONTAINER='$(DEV_POSTGRES_CONTAINER)' ./scripts/e2e_db_test.sh postgres

e2e-mssql:
	@SQLCMDPASSWORD="$${SQLCMDPASSWORD:-$$MSSQL_SA_PASSWORD}" DURPDEPLOY_DB_CONTAINER='$(DEV_MSSQL_CONTAINER)' ./scripts/e2e_db_test.sh mssql

# Fails with a clear message instead of a cryptic "command not found" if
# openssl is missing and DURPDEPLOY_SECRET_KEY isn't already set.
check-openssl:
	@env_secret_key=$$(unset DURPDEPLOY_SECRET_KEY; \
		if [ -f "$(ENV_FILE)" ]; then . "$(ENV_FILE)"; fi; \
		printf '%s' "$${DURPDEPLOY_SECRET_KEY:-}"); \
	if [ -n "$$env_secret_key" ]; then DURPDEPLOY_SECRET_KEY="$$env_secret_key"; fi; \
	if [ -z "$$DURPDEPLOY_SECRET_KEY" ] && ! command -v openssl >/dev/null 2>&1; then \
		echo "ERROR: openssl not found. Install openssl, or set DURPDEPLOY_SECRET_KEY yourself." >&2; \
		exit 1; \
	fi

templ-generate:
	go tool templ generate

swagger-spec:
	swagger generate spec -m -o internal/swagger/spec.json ./internal/handler/api

agent-documentation-contract:
	bash scripts/check-agent-documentation-contract.sh

agent-compose-contract:
	bash scripts/check-agent-compose-contract.sh

agent-helm-contract:
	bash scripts/check-agent-helm-contract.sh

runner-container-contract:
	bash scripts/check-runner-container-contract.sh

runner-container-contract-test:
	bash scripts/check-runner-container-contract_test.sh

agent-ci-contract:
	bash scripts/check-agent-ci-contract.sh

agent-e2e-sqlite:
	bash scripts/agent_e2e_test.sh

agent-rollout-gate:
	bash scripts/agent_rollout_gate.sh

# Self-contained smoke check that provisions and pairs its own server and agent.
agent-smoke-test:
	bash scripts/agent_smoke_test.sh

swagger-ui-copy: npm-install
	sh scripts/copy_swagger_ui.sh node_modules/swagger-ui-dist static/swagger-ui

npm-install:
	bash scripts/npm_install.sh

.PHONY: ci-coverage-database ci-coverage-reaper ci-coverage-workloads ci-coverage-ansible
.PHONY: ci-coverage-staging ci-coverage-verification ci-coverage-bash
ci-coverage-database ci-coverage-reaper:
	bash scripts/ci_fixture_images.sh $(@:ci-coverage-%=%) docker

ci-coverage-staging ci-coverage-verification:
	bash scripts/ci_fixture_images.sh $(@:ci-coverage-%=%) "$${DURPDEPLOY_CONTAINER_RUNTIME:-docker}"

ci-coverage-workloads: ci-coverage-staging ci-coverage-bash ci-coverage-verification

ci-coverage-bash:
	bash scripts/ensure_fixture_image.sh harbor.durp.info/dockerhub/library/bash:5.2 "$${DURPDEPLOY_CONTAINER_RUNTIME:-docker}"

ci-coverage-ansible:
	cd artifacts/ansible-test-image && sha256sum -c image.sha256
	docker load --input artifacts/ansible-test-image/image.tar
ifeq ($(GITLAB_CI),true)
	rm -- artifacts/ansible-test-image/image.tar
endif

.PHONY: ci-browser-prepare ci-browser-images ci-browser-caddy
ci-browser-caddy:
	bash scripts/ci_fixture_images.sh caddy "$${DURPDEPLOY_CONTAINER_RUNTIME:-docker}"

# Share the job's make -j limit across Chromium and all required images.
ifeq ($(BROWSER_SHARD),execution)
ci-browser-images: ci-coverage-workloads
else ifeq ($(BROWSER_SHARD),navigation)
ci-browser-images: ci-coverage-bash ci-browser-caddy
else ifneq ($(filter permissions resources settings,$(BROWSER_SHARD)),)
ci-browser-images: ci-coverage-bash ci-coverage-staging
else ifneq ($(BROWSER_SHARD),argocd)
ci-browser-images:
	@echo 'Unknown or missing BROWSER_SHARD.' >&2; exit 2
endif

ci-browser-prepare: npm-install
	@if ! test -x "$$(node -p 'require("playwright").chromium.executablePath()')"; then \
		node node_modules/playwright/cli.js install chromium; \
	fi

tailwind-build: npm-install
	npx @tailwindcss/cli -i static/css/input.css -o static/css/tailwind.min.css --minify
	cat node_modules/tailwindcss/LICENSE node_modules/daisyui/LICENSE > static/css/tailwind.licenses.txt

js-build: npm-install
	npx esbuild static/js/app.js --bundle --minify --outfile=static/js/app.bundle.js
	npx esbuild static/js/charts.js --bundle --minify --outfile=static/js/charts.bundle.js
	cat node_modules/chart.js/LICENSE.md node_modules/@kurkle/color/LICENSE > static/js/charts.licenses.txt

# Reformat Go source to 80-char width. Skips sqlc- and templ-generated files.
.PHONY: install-hooks pre-commit-test release-images-test
install-hooks:
	mkdir -p "$$(git rev-parse --git-common-dir)/hooks"
	install -m 755 scripts/pre-commit "$$(git rev-parse --git-common-dir)/hooks/pre-commit"

pre-commit-test:
	bash scripts/pre-commit_test.sh

release-images-test:
	bash scripts/release_images_test.sh

golines:
	go tool golines --max-len=80 --ignore-generated -w .

.PHONY: lint-tools lint vet gofmt-check
lint-tools:
	bash scripts/install_golangci_lint.sh

lint: lint-tools templ-generate swagger-ui-copy
	./bin/lint/golangci-lint run ./...

vet: templ-generate swagger-ui-copy
	go vet ./...

gofmt-check:
	@files=$$(bash -o pipefail -c 'git ls-files -z "*.go" | xargs -0 gofmt -l') || exit 1; \
	if [ -n "$$files" ]; then printf '%s\n' "$$files"; exit 1; fi

# Fail if any Go file the branch or working tree touches needs the
# 80-col reformat (same tool the pre-commit hook uses). Scoped to the
# branch diff plus staged/unstaged/untracked Go files. The recipe is
# one shell so set -e and the file list survive to the golines call.
golines-check:
	@set -eu; \
	files="$$(git diff --name-only --diff-filter=ACMR HEAD -- '*.go' || true)"; \
	files="$$files $$(git diff --cached --name-only --diff-filter=ACMR -- '*.go' || true)"; \
	files="$$files $$(git ls-files --others --exclude-standard -- '*.go' | tr '\n' ' ')"; \
	if git rev-parse --verify origin/main >/dev/null 2>&1; then \
		files="$$files $$(git diff --name-only --diff-filter=ACMR origin/main...HEAD -- '*.go' || true)"; \
	fi; \
	if [ -z "$$files" ]; then exit 0; fi; \
	files=$$(echo $$files | tr ' ' '\n' | grep -v '^$$' | sort -u | tr '\n' ' '); \
	files=$$(echo $$files); \
	if [ -z "$$files" ]; then exit 0; fi; \
	out=$$(go tool golines --max-len=80 --ignore-generated -l $$files); \
	if [ -n "$$out" ]; then \
		echo "Files needing golines:"; \
		echo "$$out"; \
		exit 1; \
	fi


clean:
	rm -f $(BINARY_NAME)
	find . -name '*_templ.go' -delete
	-podman rm -f $(DEV_POSTGRES_CONTAINER) $(DEV_MSSQL_CONTAINER)

# Go unit/integration tests (mirrors CI's exact command).
# Fresh per-test SQL Server fixtures can exceed Go's default 10-minute limit.
test: templ-generate swagger-ui-copy
	bash scripts/go_test.sh -v -count=1 -timeout=20m ./...

.PHONY: backup-restore-test backup-restore-script-test
.PHONY: database-tls-test
database-tls-test:
	bash scripts/test-database-tls.sh

backup-restore-test:
	bash scripts/test-backup-restore.sh

backup-restore-script-test:
	bash scripts/test-backup-restore-script-test.sh

.PHONY: go-test-cleanup-test
go-test-cleanup-test:
	bash scripts/go_test_cleanup_test.sh
	bash scripts/go_test_exec_test.sh
	bash scripts/go_test.sh -count=1 scripts/go_test_cleanup.go scripts/go_test_cleanup*_test.go

# One-command pre-push gate: repo-wide 80-col check, go vet, the full
# test suite, and the clean-room E2E contracts. Engine tests only need
# a working container provider; on rootless Podman set
# XDG_RUNTIME_DIR to a directory whose docker.sock symlinks the podman
# socket and export TESTCONTAINERS_RYUK_DISABLED=true.
verify: lint golines-check templ-generate swagger-ui-copy e2e-test-isolated go-test-cleanup-test
	go vet ./...
	bash scripts/go_test.sh -count=1 -timeout=20m ./...

# Read unresolved SonarCloud findings for a merge request. Requires SONAR_TOKEN.
sonar-issues:
	./scripts/sonar_issues.sh $(MR)

# Task-local binaries; Go's checksum database verifies pinned modules.
.PHONY: security-tools security-scan security-scan-test trivy-tools container-scan-test
trivy-tools:
	bash scripts/install_trivy.sh

container-scan-test:
	bash scripts/container_scan_test.sh

security-tools:
	bash scripts/install_security_tools.sh

security-scan: templ-generate swagger-ui-copy
	@result=0; for scanner in govulncheck gosec gitleaks; do \
		bash scripts/security_scan.sh $$scanner || result=1; \
	done; exit $$result

security-scan-test:
	bash scripts/security_scan_test.sh

.PHONY: transport-security transport-security-quick transport-security-contract
transport-security:
	bash scripts/https_security_test.sh clear-evidence
	$(MAKE) templ-generate swagger-ui-copy
	bash scripts/https_security_test.sh full
	bash scripts/transport_cleanup_test.sh

transport-security-quick:
	bash scripts/https_security_test.sh clear-evidence
	$(MAKE) templ-generate swagger-ui-copy
	bash scripts/https_security_test.sh quick

transport-security-contract:
	bash -n scripts/https_security_test.sh
	bash -n scripts/transport_tls_policy.sh
	bash -n scripts/transport_testssl_report.sh
	bash -n scripts/transport_cleanup_test.sh
	bash -n scripts/transport_forwarding.sh
	bash -n scripts/transport_browser.sh
	bash -n scripts/transport_zap.sh
	bash scripts/go_test.sh ./scripts/transportcheck
	bash scripts/transport_tls_policy_test.sh
	bash scripts/transport_zap_test.sh

.PHONY: resilience-smoke resilience-full resilience-contract
resilience-smoke: templ-generate swagger-ui-copy
	bash scripts/resilience_test.sh smoke

resilience-full: templ-generate swagger-ui-copy
	bash scripts/resilience_test.sh full

resilience-contract:
	bash -n scripts/resilience_test.sh
	bash -n scripts/resilience_workload_runtime.sh
	bash -n scripts/resilience_report_test.sh
	bash scripts/resilience_report_test.sh

# API, web, and browser E2E checks against the running server. Start `make dev`
# first; this target never starts another app server. Browser tests use Podman.
e2e-test: templ-generate swagger-ui-copy
	DURPDEPLOY_BASE_URL="$${DURPDEPLOY_BASE_URL:-http://localhost:8080}" \
	DURPDEPLOY_DB="$${DURPDEPLOY_DB:-durpdeploy.db}" ./scripts/e2e_db_test.sh sqlite

# Isolated E2E checks for CI or a clean-room local run. Unlike e2e-test, this
# target builds and starts its own temporary SQLite-backed server.
e2e-test-isolated: build check-openssl
	env_secret_key=$$(unset DURPDEPLOY_SECRET_KEY; \
		if [ -f "$(ENV_FILE)" ]; then . "$(ENV_FILE)"; fi; \
		printf '%s' "$${DURPDEPLOY_SECRET_KEY:-}"); \
	if [ -n "$$env_secret_key" ]; then DURPDEPLOY_SECRET_KEY="$$env_secret_key"; fi; \
	DURPDEPLOY_SECRET_KEY=$${DURPDEPLOY_SECRET_KEY:-$$(openssl rand -base64 32)} \
	DURPDEPLOY_ENV_FILE="$(ENV_FILE)" ./scripts/e2e_test.sh

# Complete deterministic MFA proof. The browser script creates its own isolated
# database/key and virtual authenticator after the shell contracts above.
mfa-e2e-test: e2e-test-isolated
	node scripts/mfa_browser_test.mjs

auth-mfa-e2e-go-prepare: check-openssl
	@command -v go >/dev/null 2>&1 || { echo "ERROR: go is required for auth/MFA E2E." >&2; exit 1; }
	@test -f static/swagger-ui/swagger-ui.css -a -f static/swagger-ui/swagger-ui-bundle.js || { echo "ERROR: generated Swagger UI is required; run make swagger-ui-copy first." >&2; exit 1; }
	go tool templ generate

# Both SQLite suites copy the same server. The parity tests always compile Go.
.PHONY: auth-mfa-e2e-sqlite-prepare
ifdef DURPDEPLOY_E2E_BINARY
auth-mfa-e2e-sqlite-prepare: check-openssl
	@test -f "$$DURPDEPLOY_E2E_BINARY" && test -x "$$DURPDEPLOY_E2E_BINARY" || { echo "ERROR: DURPDEPLOY_E2E_BINARY must be an executable file." >&2; exit 1; }
else
auth-mfa-e2e-sqlite-prepare: auth-mfa-e2e-go-prepare
endif

auth-mfa-e2e-browser-prepare: auth-mfa-e2e-sqlite-prepare
	@command -v node >/dev/null 2>&1 || { echo "ERROR: node is required for auth/MFA browser E2E." >&2; exit 1; }
	@node -e 'require.resolve("playwright")' >/dev/null 2>&1 || { echo "ERROR: Playwright is required for auth/MFA browser E2E." >&2; exit 1; }

auth-mfa-e2e-sqlite-http: auth-mfa-e2e-sqlite-prepare
	@printf '%s\n' '{"engine":"sqlite","suite":"auth-mfa-http","result":"start"}'
	DURPDEPLOY_AUTH_MFA_HTTP_MATRIX=1 ./scripts/e2e_test.sh
	DURPDEPLOY_AUTH_MFA_HTTP_MATRIX=1 DURPDEPLOY_AUTH_MFA_HTTP_MATRIX_SCRIPT=./scripts/auth_mfa_sqlite_authz_matrix.sh ./scripts/e2e_test.sh
	@printf '%s\n' '{"engine":"sqlite","suite":"auth-mfa-http","result":"pass"}'

auth-mfa-e2e-sqlite-browser: auth-mfa-e2e-browser-prepare
	@printf '%s\n' '{"engine":"sqlite","suite":"auth-mfa-browser","result":"start"}'
	node scripts/mfa_browser_test.mjs
	node scripts/auth_mfa_authz_browser_matrix.mjs
	@printf '%s\n' '{"engine":"sqlite","suite":"auth-mfa-browser","result":"pass"}'

.PHONY: auth-mfa-e2e-sqlite
auth-mfa-e2e-sqlite: auth-mfa-e2e-sqlite-http auth-mfa-e2e-sqlite-browser

auth-mfa-e2e-postgres: auth-mfa-e2e-go-prepare
	./scripts/auth_mfa_db_parity.sh postgres

auth-mfa-e2e-mssql: auth-mfa-e2e-go-prepare
	./scripts/auth_mfa_db_parity.sh mssql

auth-mfa-e2e:
	+$(MAKE) --no-print-directory auth-mfa-e2e-sqlite
	+$(MAKE) --no-print-directory auth-mfa-e2e-postgres
	+$(MAKE) --no-print-directory auth-mfa-e2e-mssql

# Runs the strict Playwright browser contract in the shared CI image. The source checkout
# and secret-free evidence directory stay on the host; Docker owns the browser.
MOBILE_BROWSER_IMAGE ?=
MOBILE_BROWSER_RUN_ID ?= local-$$(date -u +%Y%m%dT%H%M%SZ)-$$$$

mobile-browser-container:
	run_id="$(MOBILE_BROWSER_RUN_ID)"; \
	image="$(MOBILE_BROWSER_IMAGE)"; \
	owned_image=0; \
	if [ -z "$$image" ]; then \
		image="durpdeploy-mobile-browser:$$run_id"; owned_image=1; \
	fi; \
	cleanup() { \
		result=$$?; trap - EXIT INT TERM; \
		if [ "$$owned_image" = 1 ]; then \
			docker image rm "$$image" >/dev/null || \
				echo "Could not remove mobile browser image $$image" >&2; \
		fi; \
		exit "$$result"; \
	}; \
	trap cleanup EXIT; trap 'exit 130' INT; trap 'exit 143' TERM; \
	mkdir -p artifacts/mobile && \
	docker build -f Dockerfile.mobile-browser -t "$$image" . && \
	docker run --rm --init \
		--entrypoint /usr/local/bin/mobile-browser-container \
		-e MOBILE_RUN_ID="$$run_id" \
		-e MOBILE_ARTIFACT_DIR=/artifacts \
		-v "$(CURDIR):/workspace" \
		-v "$(CURDIR)/artifacts/mobile:/artifacts" \
		"$$image"
