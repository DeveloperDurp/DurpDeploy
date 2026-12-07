#!/usr/bin/env bash
set -euo pipefail

# Separate package binaries must not adopt each other's expiring Ryuk reaper.
# The outer runner owns this directory and sweeps its session on every exit.
package_dir=$(mktemp -d \
    "${DURPDEPLOY_GO_TEST_DIRECTORY:?}/durpdeploy-go-test.XXXXXXXX")
export DURPDEPLOY_GO_TEST_DIRECTORY=$package_dir
export TESTCONTAINERS_SESSION_ID=${package_dir##*/}

if [[ -n ${CI_COVERAGE_SHARD_TOTAL:-} ]]; then
    # Use the instrumented binary directly and keep listing data out of its report.
    tests=$(GOCOVERDIR=$package_dir \
        bash "$(dirname "${BASH_SOURCE[0]}")/ci_coverage_tests.sh" \
        "$1" "${CI_COVERAGE_SHARD_INDEX:?}" "$CI_COVERAGE_SHARD_TOTAL" \
        "${CI_COVERAGE_SHARD_PROFILE:-}")
    unset CI_COVERAGE_SHARD_INDEX CI_COVERAGE_SHARD_TOTAL CI_COVERAGE_SHARD_PROFILE
    expression=${tests//$'\n'/|}
    set -- "$@" "-test.run=^($expression)$"
fi
exec "$@"
