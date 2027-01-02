#!/usr/bin/env bash
set -euo pipefail

repo_root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
real_node=$(command -v node)
work=$(mktemp -d "${TMPDIR:-/tmp}/durpdeploy-agent-e2e-test.XXXXXX")
trap 'rm -rf -- "$work"' EXIT

mkdir -p "$work/bin" "$work/evidence"
cat >"$work/bin/node" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[[ ${1:-} != --input-type=module ]] || exec "$REAL_NODE" "$@"
printf '%s\n' "$*" >>"$AGENT_TEST_LOG"
[[ ${1:-} != --test ]] || exit 0
[[ ${1:-} == scripts/agent_admin_browser_proof.mjs ]] || exit 2
if [[ -n ${AGENT_TEST_FORCE_OUTPUT:-} ]]; then
	printf '%s\n' "$AGENT_TEST_FORCE_OUTPUT"
	exit 0
fi
event=lifecycle
while (($#)); do
	case "$1" in
	--fault-scenario) event=$2; break ;;
	--mixed-interpreter) event=mixed-interpreter ;;
	--default-agent-port) [[ $event == mixed-interpreter ]] || event=default-agent-port ;;
	esac
	shift
done
printf 'PASS %s\n' "$event"
SH
chmod +x "$work/bin/node"

run_wrapper() {
	: >"$work/calls.log"
	env \
		PATH="$work/bin:$PATH" \
		REAL_NODE="$real_node" \
		AGENT_TEST_LOG="$work/calls.log" \
		AGENT_TEST_FORCE_OUTPUT="${AGENT_TEST_FORCE_OUTPUT:-}" \
		DURPDEPLOY_AGENT_E2E_BINARY="$work/bin/node" \
		AGENT_E2E_EVIDENCE_DIR="$work/evidence" \
		bash "$repo_root/scripts/agent_e2e_test.sh" "$@"
}

expect_pass() {
	local expected_calls=$1 out calls
	shift
	out=$(run_wrapper "$@" 2>&1) || {
		printf 'expected pass for (%s), failed:\n%s\n' "$*" "$out" >&2
		exit 1
	}
	calls=$(wc -l <"$work/calls.log")
	((calls == expected_calls)) || {
		printf 'expected %d node calls for (%s), got %d:\n%s\n' \
			"$expected_calls" "$*" "$calls" "$(cat "$work/calls.log")" >&2
		exit 1
	}
}

expect_reject_early() {
	local out
	if out=$(run_wrapper "$@" 2>&1); then
		printf 'expected rejection for (%s), got pass:\n%s\n' "$*" "$out" >&2
		exit 1
	fi
	[[ ! -s $work/calls.log ]] || {
		printf 'rejected args (%s) still invoked node:\n%s\n' \
			"$*" "$(cat "$work/calls.log")" >&2
		exit 1
	}
}

# Happy mode defaults and explicit --require validation.
expect_pass 2
expect_pass 2 --require 'lifecycle|default-agent-port'
REQUIRE=wrong expect_pass 2
for bad in 'lifecycle' 'default-agent-port|lifecycle' 'lifecycle|wrong' \
	'lifecycle|default-agent-port|' '' $'lifecycle\ndefault-agent-port'; do
	expect_reject_early --require "$bad"
done

# Unsatisfied scenario event fails verification in happy mode.
if AGENT_TEST_FORCE_OUTPUT='PASS wrong' run_wrapper \
	--require 'lifecycle|default-agent-port' >/dev/null 2>&1; then
	printf 'expected unsatisfied scenario output to fail in happy mode\n' >&2
	exit 1
fi

# Smoke mode validates lifecycle|mixed-interpreter up front.
expect_pass 2 --smoke
expect_pass 2 --smoke --require 'lifecycle|mixed-interpreter'
grep -Fq -- '--mixed-interpreter --default-agent-port' "$work/calls.log" || {
	printf 'smoke mode did not pass --default-agent-port to mixed scenario\n' >&2
	exit 1
}
for bad in 'mixed-interpreter' 'lifecycle|default-agent-port' 'lifecycle|wrong' ''; do
	expect_reject_early --smoke --require "$bad"
done

# Mixed and failure-matrix modes enforce --require up front.
expect_pass 1 --mixed-interpreter --require 'mixed-interpreter'
expect_reject_early --mixed-interpreter --require 'lifecycle|mixed-interpreter'
expect_reject_early --mixed-interpreter --require ''
expect_reject_early --failure-matrix --require 'wrong-token'

printf 'agent_e2e_test --require contract: PASS\n'
