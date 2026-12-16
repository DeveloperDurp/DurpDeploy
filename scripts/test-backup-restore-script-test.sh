#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
make_marker='make called'
test_dir=$(mktemp -d)
trap 'rm -rf -- "$test_dir"' EXIT
mkdir "$test_dir/bin"
cat > "$test_dir/bin/uname" <<'UNAME'
#!/bin/sh
case "$1" in
    -s) printf '%s\n' "$RESTORE_TEST_OS" ;;
    -m) printf '%s\n' "$RESTORE_TEST_ARCH" ;;
    *) exit 64 ;;
esac
UNAME
cat > "$test_dir/bin/make" <<'MAKE'
#!/bin/sh
printf 'make called\n'
MAKE
cat > "$test_dir/bin/go" <<'GO'
#!/bin/sh
set -eu
if [ "$*" = 'run scripts/go_test_cleanup.go --host' ]; then
    printf '%s\n' "${DOCKER_HOST:-unix:///discovered/runtime.sock}"
    exit 0
fi
[ "$#" -eq 5 ] && [ "$1" = build ] && [ "$2" = -race ] &&
    [ "$3" = -o ] && [ "$5" = ./cmd/server ] || exit 64
printf 'build=%s\n' "$4"
: > "$4"
chmod +x "$4"
GO
cat > "$test_dir/bin/bash" <<'BASH'
#!/bin/sh
set -e
[ -x "$DURPDEPLOY_RESTORE_SERVER_BINARY" ]
printf 'server=%s\n' "$DURPDEPLOY_RESTORE_SERVER_BINARY"
printf 'runtime=%s provider=%s\n' "$DURPDEPLOY_CONTAINER_URL" "$DOCKER_HOST"
printf 'backend=%s\n' "$DURPDEPLOY_RESTORE_BACKEND"
printf '%s\n' "$@"
BASH
chmod +x "$test_dir/bin/"*

for platform in Darwin:x86_64 Linux:aarch64; do
    if RESTORE_TEST_OS=${platform%%:*} RESTORE_TEST_ARCH=${platform#*:} \
        PATH="$test_dir/bin:$PATH" \
        /usr/bin/bash "$root/scripts/test-backup-restore.sh" > "$test_dir/output" 2>&1; then
        echo 'FAIL: unsupported recovery platform passed.' >&2
        exit 1
    fi
    grep -q 'requires Linux' "$test_dir/output"
    if grep -Fq "$make_marker" "$test_dir/output"; then
        echo 'FAIL: unsupported platform started the drill.' >&2
        exit 1
    fi
done

RESTORE_TEST_OS=Linux RESTORE_TEST_ARCH=x86_64 \
    DURPDEPLOY_CONTAINER_RUNTIME=docker \
    DURPDEPLOY_CONTAINER_URL=unix:///configured/runtime.sock \
    DOCKER_HOST=unix:///other/runtime.sock PATH="$test_dir/bin:$PATH" \
    /usr/bin/bash "$root/scripts/test-backup-restore.sh" > "$test_dir/output" 2>&1
[[ $(sed -n '1p' "$test_dir/output") == "$make_marker" ]]
[[ $(grep -c '^runtime=unix:///configured/runtime.sock provider=unix:///configured/runtime.sock$' "$test_dir/output") == 2 ]]
echo 'Recovery platform rejection and selected runtime: PASS'
[[ $(grep -c '^build=' "$test_dir/output") == 1 ]]
binary=$(sed -n 's/^build=//p' "$test_dir/output")
[[ $binary == /* ]]
[[ $(grep -Fxc -- "server=$binary" "$test_dir/output") == 2 ]]
[[ ! -e ${binary%/*} ]]
echo 'One recovery server is shared and removed: PASS'

for backend in sqlite postgres mssql; do
    RESTORE_TEST_OS=Linux RESTORE_TEST_ARCH=x86_64 \
        DURPDEPLOY_RESTORE_BACKEND=$backend DURPDEPLOY_CONTAINER_RUNTIME=docker \
        DURPDEPLOY_CONTAINER_URL=unix:///configured/runtime.sock \
        PATH="$test_dir/bin:$PATH" \
        /usr/bin/bash "$root/scripts/test-backup-restore.sh" > "$test_dir/output" 2>&1
    [[ $(grep -c "^backend=$backend$" "$test_dir/output") == 2 ]]
    expected_timeout=20m
    if [[ $backend == sqlite ]]; then expected_timeout=8m; fi
    grep -Fxq -- "-timeout=$expected_timeout" "$test_dir/output"
done
for script in test-backup-restore.sh test-backup-restore-cleanup.sh; do
    if DURPDEPLOY_RESTORE_BACKEND=invalid PATH="$test_dir/bin:$PATH" \
        /usr/bin/bash "$root/scripts/$script" > "$test_dir/output" 2>&1; then
        echo 'FAIL: invalid recovery backend passed.' >&2
        exit 1
    fi
    if grep -Fq "$make_marker" "$test_dir/output"; then
        echo 'FAIL: invalid backend started the drill.' >&2
        exit 1
    fi
done
echo 'Recovery backend selection and early rejection: PASS'

for runtime in '' invalid; do
    if RESTORE_TEST_OS=Linux RESTORE_TEST_ARCH=x86_64 \
        DURPDEPLOY_CONTAINER_RUNTIME=$runtime PATH="$test_dir/bin:$PATH" \
        /usr/bin/bash "$root/scripts/test-backup-restore.sh" > "$test_dir/output" 2>&1; then
        echo 'FAIL: unspecified or invalid runtime passed.' >&2
        exit 1
    fi
    grep -q 'set DURPDEPLOY_CONTAINER_RUNTIME' "$test_dir/output"
    if grep -Fq "$make_marker" "$test_dir/output"; then
        echo 'FAIL: invalid runtime started the drill.' >&2
        exit 1
    fi
done

for script in test-backup-restore.sh test-backup-restore-cleanup.sh; do
    if RESTORE_TEST_OS=Linux RESTORE_TEST_ARCH=x86_64 \
        DURPDEPLOY_CONTAINER_RUNTIME=podman DURPDEPLOY_CONTAINER_URL='' DOCKER_HOST='' \
        PATH="$test_dir/bin:$PATH" \
        /usr/bin/bash "$root/scripts/$script" > "$test_dir/output" 2>&1; then
        echo 'FAIL: Podman without a selected socket passed.' >&2
        exit 1
    fi
    grep -q 'select the Podman socket' "$test_dir/output"
    if grep -Fq "$make_marker" "$test_dir/output"; then
        echo 'FAIL: missing Podman socket started the drill.' >&2
        exit 1
    fi
done

cat > "$test_dir/bin/podman" <<'PODMAN'
#!/bin/sh
printf 'provider=%s application=%s\n' "$DOCKER_HOST" "$DURPDEPLOY_CONTAINER_URL" > "$RESTORE_TEST_ENGINE_LOG"
printf '%s\n' "$@" >> "$RESTORE_TEST_ENGINE_LOG"
exit 64
PODMAN
chmod +x "$test_dir/bin/podman"
cp "$test_dir/bin/podman" "$test_dir/bin/docker"

for selection in configured provider discovered; do
    configured='' provider='' expected=unix:///discovered/runtime.sock runtime=podman
    if [[ $selection == configured ]]; then
        configured=unix:///configured/runtime.sock
        provider=unix:///other/runtime.sock
        expected=$configured
    elif [[ $selection == provider ]]; then
        provider=unix:///provider/runtime.sock
        expected=$provider
    else
        runtime=docker
    fi
    status=0
    DURPDEPLOY_CONTAINER_URL=$configured DOCKER_HOST=$provider \
        DURPDEPLOY_CONTAINER_RUNTIME=$runtime \
        RESTORE_TEST_ENGINE_LOG="$test_dir/engine" PATH="$test_dir/bin:$PATH" \
        /usr/bin/bash "$root/scripts/test-backup-restore-cleanup.sh" || status=$?
    [[ $status == 64 ]]
    grep -Fxq "provider=$expected application=$expected" "$test_dir/engine"
    if [[ $runtime == podman ]]; then
        grep -Fxq -- '--remote' "$test_dir/engine"
        grep -Fxq -- "--url=$expected" "$test_dir/engine"
    else
        grep -Fxq -- "--host=$expected" "$test_dir/engine"
    fi
done
test_status=0
DURPDEPLOY_CONTAINER_URL='' DOCKER_HOST=unix:///docker/runtime.sock \
    DURPDEPLOY_CONTAINER_RUNTIME=docker \
    RESTORE_TEST_ENGINE_LOG="$test_dir/engine" PATH="$test_dir/bin:$PATH" \
    /usr/bin/bash "$root/scripts/test-backup-restore-cleanup.sh" || test_status=$?
[[ $test_status == 64 ]]
grep -Fxq -- '--host=unix:///docker/runtime.sock' "$test_dir/engine"
if grep -Fxq -- '--remote' "$test_dir/engine"; then
    echo 'FAIL: Docker selection invoked Podman arguments.' >&2
    exit 1
fi
echo 'Cleanup runtime selection and SDK discovery: PASS'

# Each concurrent check waits for its peer. Either failure must block CI.
cat > "$test_dir/bin/bash" <<'BASH'
#!/usr/bin/bash
set -eu
case "$1" in
    */go_test.sh) job=restore; peer=cleanup ;;
    scripts/test-backup-restore-cleanup.sh) job=cleanup; peer=restore ;;
    *) exit 64 ;;
esac
touch "$RESTORE_TEST_DIR/$job"
until [[ -e $RESTORE_TEST_DIR/$peer ]]; do sleep 0.02; done
if [[ $job == "$RESTORE_TEST_FAIL" ]]; then exit 9; fi
BASH
for backend in postgres sqlite; do
    for failure in none restore cleanup; do
        mkdir "$test_dir/$backend-$failure"
        status=0
        RESTORE_TEST_OS=Linux RESTORE_TEST_ARCH=x86_64 RESTORE_TEST_FAIL=$failure \
            RESTORE_TEST_DIR="$test_dir/$backend-$failure" PATH="$test_dir/bin:$PATH" \
            DURPDEPLOY_RESTORE_BACKEND=$backend DURPDEPLOY_CONTAINER_RUNTIME=docker \
            DURPDEPLOY_CI_API_TEST_BINARY="$test_dir/bin/go" \
            DURPDEPLOY_RESTORE_SERVER_BINARY="$test_dir/bin/go" \
            timeout 10s /usr/bin/bash "$root/scripts/test-backup-restore.sh" || status=$?
        expected=9
        if [[ $failure == none ]]; then expected=0; fi
        [[ $status == "$expected" ]]
    done
    echo "Concurrent $backend recovery and cleanup failures: PASS"
done

cat > "$test_dir/bin/bash" <<'BASH'
#!/usr/bin/bash
set -eu
for arg in "$@"; do
    if [[ $arg == -timeout=* ]]; then timeout=${arg#-timeout=}; fi
done
printf '%s\n' "$timeout" >> "$RESTORE_TEST_ENGINE_LOG/attempts"
trap 'exit 143' TERM
printf '%s\n' 'restore-interrupt-timing startup=40s'
printf 'restore-interrupt-ready pid=%s namespace=fixture session=%s startup_seconds=40\n' "$$" "$timeout"
deadline=$((SECONDS + 30))
while ((SECONDS < deadline)); do
    if [[ $timeout != 240s && -f $RESTORE_TEST_ENGINE_LOG/$timeout ]]; then
        printf 'panic: test timed out after %s\n' "$timeout"
        exit 1
    fi
    sleep 0.1
done
exit 64
BASH
cat > "$test_dir/bin/docker" <<'DOCKER'
#!/usr/bin/bash
set -eu
shift # SDK host option.
case "$*" in
    'run '*) echo unrelated ;;
    'ps --all --quiet --filter label=org.testcontainers.sessionId='*)
        session=${5##*=}
        marker=$RESTORE_TEST_ENGINE_LOG/$session
        if [[ ! -f $marker ]]; then
            echo database
            touch "$marker"
        fi
        ;;
    'inspect '*database) echo database-volume ;;
    'inspect '*unrelated) echo true ;;
    'ps --all --quiet --filter label=io.durpdeploy.namespace=fixture'|\
    'volume ls --quiet --filter label=io.durpdeploy.namespace=fixture'|\
    "volume ls --format {{.Name}}"|\
    'rm --force unrelated') ;;
    *) exit 64 ;;
esac
DOCKER

for term_only in 1 0 ''; do
    rm -rf -- "$test_dir/cleanup"
    mkdir "$test_dir/cleanup"
    DURPDEPLOY_RESTORE_BACKEND=postgres DURPDEPLOY_RESTORE_CLEANUP_TERM_ONLY=$term_only \
        DURPDEPLOY_CONTAINER_RUNTIME=docker DURPDEPLOY_CONTAINER_URL=unix:///docker/runtime.sock \
        RESTORE_TEST_ENGINE_LOG="$test_dir/cleanup" PATH="$test_dir/bin:$PATH" \
        /usr/bin/bash "$root/scripts/test-backup-restore-cleanup.sh" > "$test_dir/output" 2>&1
    grep -Fxq 'Backup restore TERM cleanup: PASS' "$test_dir/output"
    expected_attempts=240s
    if [[ $term_only != 1 ]]; then
        grep -Fxq 'Backup restore timeout cleanup: PASS' "$test_dir/output"
        expected_attempts=$'240s\n85s'
    fi
    [[ $(cat "$test_dir/cleanup/attempts") == "$expected_attempts" ]]
done
echo 'Cleanup TERM-only selection and adaptive default timeout: PASS'
