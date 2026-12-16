#!/usr/bin/env bash
# Run the isolated recovery drill with the same checks used by PR CI.
set -euo pipefail

cd "$(dirname "$0")/.."
export DURPDEPLOY_RESTORE_BACKEND=${DURPDEPLOY_RESTORE_BACKEND:-sqlite}
case $DURPDEPLOY_RESTORE_BACKEND in
    sqlite) test_timeout=8m ;;
    postgres|mssql) test_timeout=20m ;;
    *) echo 'ERROR: set DURPDEPLOY_RESTORE_BACKEND to sqlite, postgres, or mssql.' >&2; exit 1 ;;
esac
if [[ $(uname -s) != Linux ]]; then
    echo 'ERROR: the backup restore drill requires Linux.' >&2
    exit 1
fi
if [[ $(uname -m) != x86_64 ]]; then
    echo 'ERROR: the backup restore drill requires Linux amd64.' >&2
    exit 1
fi
case ${DURPDEPLOY_CONTAINER_RUNTIME:-} in
    docker|podman) ;;
    *) echo 'ERROR: set DURPDEPLOY_CONTAINER_RUNTIME to docker or podman.' >&2; exit 1 ;;
esac
if [[ $DURPDEPLOY_CONTAINER_RUNTIME == podman && -z ${DURPDEPLOY_CONTAINER_URL:-} && -z ${DOCKER_HOST:-} ]]; then
    echo 'ERROR: select the Podman socket with DURPDEPLOY_CONTAINER_URL or DOCKER_HOST.' >&2
    exit 1
fi
if [[ -n ${DURPDEPLOY_CONTAINER_URL:-} ]]; then
    export DOCKER_HOST=$DURPDEPLOY_CONTAINER_URL
fi
if [[ -n ${DURPDEPLOY_CI_API_TEST_BINARY:-} ]]; then
    test -x "${DURPDEPLOY_RESTORE_SERVER_BINARY:?}"
    export DURPDEPLOY_RESTORE_SERVER_BINARY
    # Each drill owns its session, database and namespace. Keep SQL Server
    # serial so the cleanup fixture does not start another server under load.
    cleanup_pid=
    if [[ $DURPDEPLOY_RESTORE_BACKEND == postgres || $DURPDEPLOY_RESTORE_BACKEND == sqlite ]]; then
        bash scripts/test-backup-restore-cleanup.sh &
        cleanup_pid=$!
        trap 'kill -TERM "$cleanup_pid" 2>/dev/null || true; wait "$cleanup_pid" || true' EXIT
    fi
    (
        wrapper=$PWD/scripts/go_test.sh
        cd internal/handler/api
        bash "$wrapper" --binary "$DURPDEPLOY_CI_API_TEST_BINARY" \
            -test.paniconexit0 -test.count=1 -test.timeout="$test_timeout" \
            -test.v -test.run '^TestBackupRestoreAPIWebE2E$'
    )
    if [[ -n $cleanup_pid ]]; then
        status=0
        wait "$cleanup_pid" || status=$?
        trap - EXIT
        exit "$status"
    fi
else
    make templ-generate swagger-ui-copy

    # The interruption runs remove their session directories.
    build_dir=$(mktemp -d)
    trap 'rm -rf -- "$build_dir"' EXIT
    trap 'exit 129' HUP
    trap 'exit 130' INT
    trap 'exit 143' TERM
    DURPDEPLOY_RESTORE_SERVER_BINARY=$(CDPATH='' cd -- "$build_dir" && pwd)/durpdeploy
    export DURPDEPLOY_RESTORE_SERVER_BINARY
    go build -race -o "$DURPDEPLOY_RESTORE_SERVER_BINARY" ./cmd/server

    bash scripts/go_test.sh -tags=e2e,backuprestore -race -count=1 \
        "-timeout=$test_timeout" -v -run '^TestBackupRestoreAPIWebE2E$' ./internal/handler/api
fi
bash scripts/test-backup-restore-cleanup.sh
