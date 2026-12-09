#!/usr/bin/env bash
# Run every scenario serially against one immutable agent build.
set -euo pipefail
umask 077
case ${1:-} in pinned|main) lane=$1 ;; *) exit 2 ;; esac
if [[ -v AGENT_CANARY_ISSUE_TOKEN ]]; then
  echo 'Issue reporting credentials must be scoped to the report job.' >&2
  exit 2
fi
bash scripts/ci_agent_image.sh canary-build "$lane"
evidence="$PWD/artifacts/agent-canary"
private=$(mktemp -d)
trap 'rm -rf -- "$private"' EXIT
: > "$evidence/results.txt"
chmod u+x artifacts/agent-canary-bin/{durpdeploy,agent-container.test}

# Chromium is installed by the job. Pass the same location into the clean environment.
browser_path=${PLAYWRIGHT_BROWSERS_PATH:-$HOME/.cache/ms-playwright}
runtime_env=(env -i "PATH=$PATH" "HOME=$HOME" "LANG=C.UTF-8"
  "XDG_CONFIG_HOME=$private/config" "DOCKER_CONFIG=$private/docker"
  "PLAYWRIGHT_BROWSERS_PATH=$browser_path" "NODE_PATH=${NODE_PATH:-}"
  'DURPDEPLOY_AGENT_E2E_HOST_PROCESS=1'
  "DURPDEPLOY_E2E_BINARY=$PWD/artifacts/agent-canary-bin/durpdeploy"
  "DURPDEPLOY_AGENT_E2E_BINARY=$PWD/artifacts/agent-build/agent"
  "AGENT_E2E_EVIDENCE_DIR=$private/scenarios")
status=0
run() {
  local scenario=$1 result=pass
  shift
  if ! "$@" 2>&1 | tee "$private/$scenario.log"; then
    result=fail
    status=1
  fi
  printf '%s=%s\n' "$scenario" "$result" | tee -a "$evidence/results.txt"
}
run happy "${runtime_env[@]}" bash scripts/agent_e2e_test.sh
run mixed "${runtime_env[@]}" bash scripts/agent_e2e_test.sh --mixed-interpreter
run faults "${runtime_env[@]}" bash scripts/agent_e2e_test.sh --failure-matrix
awk '/^[a-z-]+ exact-events=1 result=pass$|^FAIL [a-z-]+$/ && ++rows <= 32' \
  "$private/faults.log" > "$evidence/fault-outcomes.txt"
cancel_failure="$private/scenarios/failure-matrix/cancel-unconfirmed/failure.json"
if [[ -f $cancel_failure ]]; then
  # Keep only the synthetic actor's state, with no raw logs or browser output.
  head -c 1048576 "$cancel_failure" | jq -c '
    (.durableState // "") | split("\n") | map(select(test(
      "^run[|](waiting|claimed|started|cancel_requested|succeeded|failed|cancelled|lost|cancel_unconfirmed|cleanup_unconfirmed)$"
    ))) | .[:16]
  ' > "$evidence/cancel-unconfirmed-states.json" ||
    printf '[]\n' > "$evidence/cancel-unconfirmed-states.json"
fi

image=$(jq -er .image "$evidence/source.json")
run container "${runtime_env[@]}" "AGENT_TEST_RUNTIME=docker" \
  "AGENT_TEST_SOCKET=${DOCKER_HOST:?}" "AGENT_TEST_IMAGE=$image" \
  "DOCKER_HOST=$DOCKER_HOST" "GOTOOLCHAIN=${GOTOOLCHAIN:?}" \
  "GOFLAGS=${GOFLAGS:?}" "GOMAXPROCS=${GOMAXPROCS:?}" \
  "GOMODCACHE=${GOMODCACHE:?}" "GOCACHE=${GOCACHE:?}" \
  "TESTCONTAINERS_HUB_IMAGE_NAME_PREFIX=${TESTCONTAINERS_HUB_IMAGE_NAME_PREFIX:?}" \
  bash scripts/run_named_go_tests.sh \
  --binary "$PWD/artifacts/agent-canary-bin/agent-container.test" \
  --tags e2e,agentcontainer --timeout 8m --packages ./internal/agentserver \
  --tests TestAgentContainerAPIE2E --require TestAgentContainerAPIE2E
exit "$status"
