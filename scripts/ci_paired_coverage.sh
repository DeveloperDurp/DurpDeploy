#!/usr/bin/env bash
# Run two isolated coverage processes, as go test -p=2 does.
set -euo pipefail
shard=${1:?missing coverage shard}
packages=(internal/handler internal/agentserver)
index=1
total=
case "$shard:${CI_COVERAGE_FULL:-false}" in
  handlers:true) total=2 ;;
  handlers-2:true) index=2; total=2 ;;
  handlers:*) ;;
  core-server:true) packages=(cmd/server internal/runner) ;;
  migrations:*) packages=(migrations-pg migrations-mssql); total=2 ;;
  repository:*) packages=(repository-pg repository-mssql); total=2 ;;
  api-[1-6]:*) packages=(api-pinned api-rest); index=${shard#api-}; total=6 ;;
  *) printf 'Invalid coverage shard: %s\n' "$shard" >&2; exit 2 ;;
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
  local directory=$1
  local package=${directory##*/}
  local binary="$root/artifacts/handler-coverage-bin/$package.test"
  local flags=()
  if [[ $shard == migrations ]]; then
    export CI_COVERAGE_SHARD_PROFILE=migrations
    # The cleanup executable needs a path outside the noexec tmpfs.
    export TMPDIR=/dev/shm DURPDEPLOY_GO_TEST_DIRECTORY=/tmp
    directory=internal/migrate
    binary="$root/artifacts/handler-coverage-bin/migrate.test"
    if [[ $package == migrations-pg ]]; then
      index=1
      flags+=(-test.skip='^.*/(SQLServer|mssql)$')
    else
      index=2
      flags+=(-test.skip='^.*/(SQLite|PostgreSQL|sqlite)$')
    fi
  elif [[ $shard == repository ]]; then
    export CI_COVERAGE_SHARD_PROFILE=repository
    directory=internal/repository
    binary="$root/artifacts/coverage-bin/repository.test"
    flags+=(-test.parallel=2)
    if [[ $package == repository-pg ]]; then
      index=1
      flags+=(-test.skip='^.*/(SQLServer|mssql)$')
    else
      index=2
      flags+=(-test.skip='^.*/(SQLite|PostgreSQL|sqlite|postgres)$')
    fi
  elif [[ $total == 2 ]]; then
    export CI_COVERAGE_SHARD_PROFILE=handlers
  elif [[ $shard == api-* ]]; then
    export CI_COVERAGE_SHARD_PROFILE=$package
    # Only the pinned process owns the api-3 database fixtures.
    if [[ $package == api-rest ]]; then unset COVERAGE_SHARD; fi
    directory=internal/handler/api
    binary="$root/artifacts/coverage-bin/api.test"
    if [[ ${CI_COVERAGE_FULL:-} == true ]]; then flags+=(-test.v); fi
  fi
  chmod u+x "$binary"
  cd "$root/$directory"
  export CI_COVERAGE_SHARD_INDEX=$index CI_COVERAGE_SHARD_TOTAL=$total
  exec timeout --signal=TERM --kill-after=2m 33m \
    bash "$root/scripts/go_test.sh" --binary "$binary" \
    -test.paniconexit0 -test.count=1 -test.timeout=30m \
    -test.coverprofile="$profiles/$package.out" "${flags[@]}"
}

run_package "${packages[0]}" &
first_pid=$!
status=0
if [[ $shard == api-* ]]; then
  # Limit each API pod to one container-heavy test process at a time.
  wait "$first_pid" || status=1
  if ((status == 0)); then
    run_package "${packages[1]}" &
    second_pid=$!
    wait "$second_pid" || status=1
  fi
else
  run_package "${packages[1]}" &
  second_pid=$!
  wait "$first_pid" || status=1
  wait "$second_pid" || status=1
fi
((status == 0)) || exit "$status"

for package in "${packages[@]}"; do
  [[ $(head -n 1 "$profiles/${package##*/}.out") == 'mode: set' ]]
done
mkdir -p "$root/artifacts/coverage"
LC_ALL=C awk -f "$root/scripts/ci_merge_coverage.awk" \
  "$profiles/${packages[0]##*/}.out" "$profiles/${packages[1]##*/}.out" \
  > "$root/artifacts/coverage/$shard.out"
