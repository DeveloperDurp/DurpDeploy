#!/usr/bin/env bash
set -euo pipefail

# Each invocation owns a unique Testcontainers session, including on Podman
# where Ryuk may be disabled. Never prune resources from another test or demo.
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
if [[ -n ${DURPDEPLOY_DOCKERHUB_MIRROR:-} && -z ${TESTCONTAINERS_HUB_IMAGE_NAME_PREFIX:-} ]]; then
    export TESTCONTAINERS_HUB_IMAGE_NAME_PREFIX=${DURPDEPLOY_DOCKERHUB_MIRROR%/}
fi

session_dir=$(mktemp -d \
    "${DURPDEPLOY_GO_TEST_DIRECTORY:-${TMPDIR:-/tmp}}/durpdeploy-go-test.XXXXXXXX")
export DURPDEPLOY_GO_TEST_DIRECTORY=$session_dir
export TESTCONTAINERS_SESSION_ID=${session_dir##*/}
test_pid=
provider_ready=0
required_host=${DURPDEPLOY_GO_TEST_REQUIRED_DOCKER_HOST:-}
cleanup_provider=1

cleanup() {
    local status=$? directory child_pid session changed cleanup_status=0
    local known_sessions=' ' known_groups=" $test_pid "
    local -a sessions=()
    trap - EXIT HUP INT TERM
    if [[ -n $test_pid ]]; then
        # Stop the whole test process group before removing its containers.
        kill -KILL -- "-$test_pid" 2>/dev/null || true
        wait "$test_pid" 2>/dev/null || true
    fi
    # Nested runners live beneath this run's directory. Their process groups
    # and sessions also belong to this run if interruption skips their traps.
    # A detached nested group can create another runner during discovery.
    # Rescan after stopping new groups until no unprocessed sessions/groups remain.
    while :; do
        changed=0
        while IFS= read -r -d '' directory; do
            session=${directory##*/}
            case $known_sessions in
            *" $session "*) ;;
            *)
                sessions+=("$session")
                known_sessions+="$session "
                changed=1
                ;;
            esac
            if [[ -f $directory/process-group ]] && \
                read -r child_pid < "$directory/process-group"; then
                case $known_groups in
                *" $child_pid "*) ;;
                *)
                    known_groups+="$child_pid "
                    changed=1
                    kill -KILL -- "-$child_pid" 2>/dev/null || true
                    ;;
                esac
            fi
        done < <(find "$session_dir" -type d -name 'durpdeploy-go-test.*' -print0)
        if ((changed == 0)); then break; fi
    done
    if ((cleanup_provider)) && [[ -x $session_dir/cleanup ]]; then
        "$session_dir/cleanup" "${sessions[@]}" >&2 || cleanup_status=$?
        # Unit-only runs can work without a provider. A provider that was
        # reachable before testing must remain reachable for cleanup.
        if ((status == 0 && cleanup_status != 0 && (cleanup_status != 2 || provider_ready))); then
            status=1
        fi
        if [[ -n $required_host ]] && ((cleanup_status != 0)); then
            # An owning harness can retry removal using these session directories.
            exit "$status"
        fi
    fi
    rm -rf -- "$session_dir"
    exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# CI ships the helper with compiled suites and shared inputs. Keep a private copy
# so cleanup still works if the test changes or removes its build directory.
if [[ ${GITLAB_CI:-} == true && ${1:-} == --binary && ${2:-} == /* &&
      -f ${2%/*}/go-test-cleanup ]]; then
    install -m 700 "${2%/*}/go-test-cleanup" "$session_dir/cleanup"
elif [[ ${GITLAB_CI:-} == true &&
        ${CI_PROJECT_DIR:-} == /* && -f $CI_PROJECT_DIR/bin/ci/go-test-cleanup ]]; then
    install -m 700 "$CI_PROJECT_DIR/bin/ci/go-test-cleanup" "$session_dir/cleanup"
else
    go build -o "$session_dir/cleanup" "$script_dir/go_test_cleanup.go"
fi
unset DURPDEPLOY_TEST_SQLITE_TEMPLATE
if [[ ${GITLAB_CI:-} == true && ( ${CI_USE_SQLITE_TEMPLATE:-} == true ||
      ( ${1:-} == --binary && ${2:-} == "${CI_PROJECT_DIR:-}/artifacts/browser-bin/api.test" ) ) ]]; then
    [[ -s ${CI_PROJECT_DIR:?}/artifacts/browser-bin/api.test.db ]] ||
        { echo 'Missing SQLite test database template.' >&2; exit 1; }
    export DURPDEPLOY_TEST_SQLITE_TEMPLATE=true
fi
if provider_host=$("$session_dir/cleanup" --host); then
    if [[ -n $required_host && $required_host != "$provider_host" ]]; then
        cleanup_provider=0
        echo 'Go tests resolved a different Docker endpoint.' >&2
        exit 1
    fi
    export DOCKER_HOST=$provider_host
    provider_ready=1
elif [[ -n $required_host ]]; then
    cleanup_provider=0
    echo 'Go tests could not verify the required Docker endpoint.' >&2
    exit 1
fi

# Bash job control gives go and its test binaries their own process group.
set -m
bash -c '
    runner_pid=$1
    exec_script=$2
    shift 2
    attempts=0
    # Tests cannot start until the parent has published this detached group.
    # If it dies before registration, this child exits without creating resources.
    while [[ ! -f $DURPDEPLOY_GO_TEST_DIRECTORY/process-group ]]; do
        if ! kill -0 "$runner_pid" 2>/dev/null || ((attempts >= 100)); then exit 1; fi
        sleep 0.05
        attempts=$((attempts + 1))
    done
    if [[ ${1:-} == --binary ]]; then
        shift
        binary=${1:?missing compiled Go test binary}
        if [[ ! -f $binary || ! -x $binary ]]; then
            printf "Compiled Go test binary is not executable: %s\n" "$binary" >&2
            exit 1
        fi
        exec bash "$exec_script" "$@"
    fi
    exec go test -exec "bash \"$exec_script\"" "$@"
' bash "$$" "$script_dir/go_test_exec.sh" "$@" &
test_pid=$!
printf '%s\n' "$test_pid" > "$session_dir/process-group.tmp"
mv "$session_dir/process-group.tmp" "$session_dir/process-group"
status=0
wait "$test_pid" || status=$?
exit "$status"
