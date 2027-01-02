#!/usr/bin/env bash
E2E_PORT_RESERVATION_PID=

e2e_release_port() {
    if [[ -n $E2E_PORT_RESERVATION_PID ]]; then
        kill "$E2E_PORT_RESERVATION_PID" 2>/dev/null || true
        wait "$E2E_PORT_RESERVATION_PID" 2>/dev/null || true
        E2E_PORT_RESERVATION_PID=
    fi
}

# Keep the chosen port bound until immediately before the owned server starts.
e2e_reserve_port() {
    local file
    file=$(mktemp "$1/port.XXXXXX")
    python3 - "$file" <<'PY' &
import os
from pathlib import Path
import socket
import sys
import time

with socket.socket() as listener:
    listener.bind(("127.0.0.1", 0))
    listener.listen()
    pending = Path(sys.argv[1] + ".pending")
    pending.write_text(str(listener.getsockname()[1]))
    os.replace(pending, sys.argv[1])
    while True:
        time.sleep(60)
PY
    E2E_PORT_RESERVATION_PID=$!
    for _ in {1..120}; do
        if [[ -s $file ]]; then
            # shellcheck disable=SC2034 # Read by sourced E2E callers.
            E2E_RESERVED_PORT=$(cat "$file")
            return 0
        fi
        kill -0 "$E2E_PORT_RESERVATION_PID" 2>/dev/null || break
        sleep 0.05
    done
    echo 'FAIL: could not reserve an E2E port' >&2
    e2e_release_port
    return 1
}

# The caller owns the process and log; only that process's bound port is ready.
e2e_wait_for_server() {
    local pid=$1 log=$2 base
    for _ in {1..120}; do
        if ! kill -0 "$pid" 2>/dev/null; then
            echo "FAIL: owned E2E server exited before readiness" >&2
            return 1
        fi
        base=$(python3 - "$log" <<'PY'
import json
import sys

try:
    log = open(sys.argv[1])
except FileNotFoundError:
    sys.exit(0)

with log:
    for line in log:
        if not line.startswith("{") or not line.endswith("\n"):
            continue
        record = json.loads(line)
        if record.get("msg") == "server starting":
            print("http://localhost:" + record["addr"].rsplit(":", 1)[1])
            break
PY
        ) || return 1
        if [[ -n $base ]] && curl -fsS --max-time 2 "$base/healthz" >/dev/null 2>&1; then
            kill -0 "$pid" 2>/dev/null || return 1
            printf '%s\n' "$base"
            return 0
        fi
        sleep 0.25
    done
    echo "FAIL: owned E2E server did not become ready" >&2
    return 1
}

check_timeout_deployment() {
  local id=$1 started=$SECONDS elapsed status='' logs remaining
  local terminal="data-deployment-status=\"($TERMINAL_STATUS_PATTERN|cleanup_unconfirmed)\""
  while (( (remaining = 25 - (SECONDS - started)) > 0 )); do
    status=$(curl_body --fail --show-error --max-time "$((remaining < 5 ? remaining : 5))" "$BASE/deployments/$id/status")
    [[ $status =~ $terminal ]] && break
    sleep 0.2
  done
  elapsed=$((SECONDS - started))
  logs=$(curl_body --fail --show-error --max-time 10 "$BASE/deployments/$id/logs.txt") ||
      logs='Timeout deployment log export unavailable.'
  if [[ $status != *'data-deployment-status="failed"'* || $elapsed -ge 25 ||
        $logs != *'[TimeoutStep] step "TimeoutStep": attempt 1 timed out after 5s'* ]]; then
    printf 'FAIL: deployment #%s did not confirm its step timeout (%ss)\n%s\n%s\n' \
        "$id" "$elapsed" "$status" "$logs" >&2
    exit 1
  fi
  if [[ $logs == *'[TimeoutStep] timeout-fixture-started'* ]]; then
    # shellcheck disable=SC2034 # Read by sourced E2E callers.
    TIMEOUT_SCRIPT_STARTED=true
  fi
  printf '  Per-step timeout confirmed: OK (deployment #%s failed in %ss)\n' "$id" "$elapsed"
}

# The harness supplies BASE and its authenticated api_get helper.
wait_running_deployment() {
    local id=$1 wanted=$2 timeout=${3:-90} remaining status=
    local deadline=$((SECONDS + timeout))
    local url="$BASE/api/v1/deployments/$id"
    while (( (remaining = deadline - SECONDS) > 0 )); do
        if ! status=$(api_get --fail --show-error --max-time "$remaining" "$url/status" |
            python3 -c 'import json,sys; print(json.load(sys.stdin)["status"])'); then
            status=
            break
        fi
        case "$status" in
            succeeded|failed|cancelled|rejected|expired|cleanup_unconfirmed) break ;;
        esac
        sleep 0.25
    done
    [[ "$status" == "$wanted" ]] && return 0
    printf 'FAIL: deployment %s=%s, want %s\n' "$id" "${status:-unknown}" "$wanted" >&2
    echo "=== Deployment #$id: redacted log export ===" >&2
    api_get --fail --show-error --max-time 10 "$url/logs.txt" >&2 ||
        echo "WARN: deployment log export unavailable" >&2
    return 1
}

# A busy runner can spend most of the wait on container startup.
wait_runbook_execution() {
    local id=$1 name=$2 deadline=$((SECONDS + 90)) remaining status=
    local url="$BASE/api/v1/projects/$API_PROJECT_ID/runbook-executions/$id"
    while (( (remaining = deadline - SECONDS) > 0 )); do
        status=$(api_get --fail --show-error --max-time "$remaining" "$url" |
            python3 -c '
import json, sys
row = json.load(sys.stdin)
if row["id"] != int(sys.argv[1]) or row["runbook_name"] != sys.argv[2]:
    sys.exit("unexpected runbook execution")
print(row["status"])' "$id" "$name") || return 1
        case "$status" in
            succeeded) return 0 ;;
            queued|pending|running) sleep 0.25 ;;
            *) break ;;
        esac
    done
    printf 'FAIL: runbook execution %s=%s, want succeeded\n' "$id" "${status:-unknown}" >&2
    return 1
}
