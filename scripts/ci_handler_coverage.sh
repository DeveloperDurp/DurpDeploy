#!/usr/bin/env bash
# Run both compiled coverage binaries concurrently, as go test -p=2 does.
set -euo pipefail
shard=${1:?missing handler coverage shard}
index=1
total=
case "$shard:${CI_COVERAGE_FULL:-false}" in
  handlers:true) total=2 ;;
  handlers-2:true) index=2; total=2 ;;
  handlers:*) ;;
  *) printf 'Invalid handler coverage shard: %s\n' "$shard" >&2; exit 2 ;;
esac

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
profiles=$(mktemp -d)
cleanup() {
  local -a running=()
  # Include a job started immediately before the shell received a signal.
  jobs -pr > "$profiles/running"
  mapfile -t running < "$profiles/running"
  if ((${#running[@]})); then
    kill -TERM "${running[@]}" 2>/dev/null || true
    wait "${running[@]}" 2>/dev/null || true
  fi
  rm -rf -- "$profiles"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

run_package() {
  local package=$1
  local binary="$root/artifacts/handler-coverage-bin/$package.test"
  chmod u+x "$binary"
  cd "$root/internal/$package"
  export CI_COVERAGE_SHARD_INDEX=$index CI_COVERAGE_SHARD_TOTAL=$total
  exec timeout --signal=TERM --kill-after=2m 33m \
    bash "$root/scripts/go_test.sh" --binary "$binary" \
    -test.paniconexit0 -test.count=1 -test.timeout=30m \
    -test.coverprofile="$profiles/$package.out"
}

run_package handler &
handler_pid=$!
run_package agentserver &
agentserver_pid=$!
status=0
wait "$handler_pid" || status=1
wait "$agentserver_pid" || status=1
((status == 0)) || exit "$status"

for package in handler agentserver; do
  test "$(head -n 1 "$profiles/$package.out")" = 'mode: set'
done
mkdir -p "$root/artifacts/coverage"
{
  cat "$profiles/handler.out"
  tail -n +2 "$profiles/agentserver.out"
} > "$root/artifacts/coverage/$shard.out"
