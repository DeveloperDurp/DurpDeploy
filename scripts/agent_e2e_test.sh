#!/usr/bin/env bash
set -euo pipefail

umask 077

ROOT=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
RUN_DIR=$(mktemp -d "${TMPDIR:-/tmp}/durpdeploy-agent-e2e.XXXXXX")
EVIDENCE_DIR=${AGENT_E2E_EVIDENCE_DIR:-"$ROOT/.omo/evidence/continue-remote-agent-rollout/${RUN_DIR##*/}"}
AGENT_SOURCE_REV=261682484e744e03afd76adc95b5fd6d68190357
MODE=happy
unset REQUIRE

cleanup() {
	local status=$?
	local residue removed=removed
	trap - EXIT
	trap '' HUP INT TERM
	residue=$(pgrep -f -- "$RUN_DIR/" || true)
	if [[ -n "$residue" ]]; then
		printf 'cleanup found task-owned process IDs: %s\n' "$residue" >&2
		status=1
		removed=retained
	elif ! rm -rf -- "$RUN_DIR"; then
		status=1
		removed=retained
	fi
	printf 'cleanup temporary-directory=%s processes=%s status=%d\n' \
		"$removed" "$([[ -z "$residue" ]] && printf none || printf found)" "$status"
	exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' HUP TERM

while (($#)); do
	case "$1" in
	--failure-matrix)
		MODE=failure
		shift
		;;
	--mixed-interpreter)
		MODE=mixed
		shift
		;;
	--smoke)
		MODE=smoke
		shift
		;;
	--require)
		[[ $# -ge 2 ]] || { printf '%s\n' 'ERROR: --require needs a value' >&2; exit 2; }
		REQUIRE=$2
		shift 2
		;;
	*)
		printf 'ERROR: unknown argument: %s\n' "$1" >&2
		exit 2
		;;
	esac
done

EXPECTED=(
	wrong-token duplicate-poll pre-start-loss post-start-loss cancel-unconfirmed
	crash-before-first-pair-request lost-first-phase-response
	crash-before-server-activation crash-before-cleanup-ack
	lost-cleanup-ack-response lost-poll-response lost-start-response
	lost-heartbeat-response lost-logs-response lost-result-response
	lost-cancelled-response
)

default_require() {
	local joined=
	local name
	for name in "$@"; do
		joined+="${joined:+|}$name"
	done
	printf '%s' "$joined"
}

verify_require() {
	local value=${REQUIRE-$(default_require "$@")}
	local -a provided=()
	local -a expected=("$@")
	if [[ -n $value ]]; then
		IFS='|' read -r -d '' -a provided < <(printf '%s\0' "$value")
		[[ $value != *'|' ]] || provided+=("")
	fi
	[[ ${#provided[@]} -eq ${#expected[@]} ]] || {
		printf 'ERROR: --require has %d events, want %d\n' "${#provided[@]}" "${#expected[@]}" >&2
		return 1
	}
	local index
	for index in "${!expected[@]}"; do
		[[ ${provided[$index]} == "${expected[$index]}" ]] || {
			printf 'ERROR: required event %d is %q, want %q\n' \
				"$index" "${provided[$index]}" "${expected[$index]}" >&2
			return 1
		}
	done
}

verify_events() {
	local output=$1
	local expected_event=$2
	node --input-type=module - "$output" "$expected_event" <<'JS'
import { readFile } from "node:fs/promises";
import { verifyExactEvents } from "./scripts/agent_e2e_verify.mjs";

const [, , path, expected] = process.argv;
verifyExactEvents(await readFile(path, "utf8"), [expected]);
console.log(`${expected} exact-events=1 result=pass`);
JS
}

run_scenario() {
	local expected_event=$1 evidence=$2
	shift 2
	local output="$RUN_DIR/$expected_event.txt" status=0
	# Let Playwright and Podman finish their own cleanup before the wrapper exits.
	TMPDIR="$RUN_DIR" node scripts/agent_admin_browser_proof.mjs "$@" \
		--evidence-dir "$EVIDENCE_DIR/$evidence" >"$output" 2>&1 || status=$?
	cat "$output" || return 1
	if ((status == 0)); then
		verify_events "$output" "$expected_event" || status=$?
	fi
	if ((status != 0)); then
		printf 'FAIL %s\n' "$expected_event" >&2
		return "$status"
	fi
}

prepare_agent() {
	local binary=${DURPDEPLOY_AGENT_E2E_BINARY:-}
	if [[ -n $binary ]]; then
		[[ $binary == /* && -f $binary && -x $binary ]] || {
			printf 'ERROR: use an absolute executable agent binary path: %s\n' "$binary" >&2
			return 1
		}
		return 0
	fi
	local agent_root=${DURPDEPLOY_AGENT_WORKTREE:-}
	if [[ -z $agent_root ]]; then
		agent_root="$RUN_DIR/agent-source"
		git init -q "$agent_root"
		git -C "$agent_root" remote add origin \
			https://github.com/DeveloperDurp/durpdeploy-agent.git
		git -C "$agent_root" fetch -q --depth=1 origin "$AGENT_SOURCE_REV"
		git -C "$agent_root" checkout -q --detach FETCH_HEAD
	fi
	[[ -f "$agent_root/go.mod" ]] || {
		printf 'ERROR: standalone agent source not found: %s\n' "$agent_root" >&2
		return 1
	}
	export DURPDEPLOY_AGENT_WORKTREE=$agent_root
}

run_failure_matrix() {
	verify_require "${EXPECTED[@]}"
	node --test scripts/agent_fault_proxy_test.mjs
	prepare_agent || return 1
	local matrix_status=0
	local scenario lifecycle_flag
	for scenario in "${EXPECTED[@]}"; do
		case "$scenario" in
		crash-before-first-pair-request|lost-first-phase-response|crash-before-server-activation|crash-before-cleanup-ack|lost-cleanup-ack-response)
			lifecycle_flag=
			;;
		*)
			lifecycle_flag=--lifecycle
			;;
		esac
		if ! run_scenario "$scenario" "failure-matrix/$scenario" \
			${lifecycle_flag:+"$lifecycle_flag"} --fault-scenario "$scenario"; then
			matrix_status=1
		fi
	done
	return "$matrix_status"
}

run_mixed_scenario() {
	run_scenario mixed-interpreter mixed-interpreter --lifecycle --mixed-interpreter "$@"
	printf '%s\n' 'agent E2E mixed-interpreter remote deployment: PASS'
}

run_happy() {
	if [[ $MODE == smoke ]]; then
		verify_require lifecycle mixed-interpreter
	else
		verify_require lifecycle default-agent-port
	fi
	prepare_agent || return 1
	run_scenario lifecycle browser --lifecycle
	if [[ $MODE == smoke ]]; then
		run_mixed_scenario --default-agent-port
	else
		run_scenario default-agent-port default-agent-port \
			--lifecycle --default-agent-port
	fi
	printf '%s\n' 'agent E2E SQLite paired remote lifecycle: PASS'
}

run_mixed() {
	verify_require mixed-interpreter
	prepare_agent || return 1
	run_mixed_scenario
}

cd "$ROOT"
case "$MODE" in
failure) run_failure_matrix ;;
happy|smoke) run_happy ;;
mixed) run_mixed ;;
esac
