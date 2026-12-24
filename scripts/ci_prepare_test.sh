#!/usr/bin/env bash
# Exercise CI setup with command stubs, without a daemon or host network writes.
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
private=$(mktemp -d)
trap 'rm -rf -- "$private"' EXIT
export CI_TEST_DOCKER_ARGS=$private/args CI_TEST_DOCKER_READY=$private/ready
git() { [[ $* == 'remote set-url origin https://ci.invalid/project.git' ]]; }
uname() {
    local option=$1
    [[ $option == -m ]]
    printf 'x86_64\n'
}
cat() {
    local file=$1
    if [[ $file == /sys/class/net/eth0/mtu ]]; then printf '%s\n' "$CI_TEST_MTU";
    else command cat "$@"; fi
}
dockerd() { printf '%s\n' "$@" > "$CI_TEST_DOCKER_ARGS"; touch "$CI_TEST_DOCKER_READY"; }
docker() {
    local operation=$1
    [[ $operation == info && -f $CI_TEST_DOCKER_READY ]]
}
timeout() { return 42; }
export -f git uname cat dockerd docker timeout
export GITLAB_CI=true CI_RUNTIME=docker CI_PROJECT_URL=https://ci.invalid/project
export CI_JOB_TEMP=$private/temp CI_BUILDS_DIR=$private/builds
for mtu in 68 1450 1500 65535; do
    rm -f "$CI_TEST_DOCKER_ARGS" "$CI_TEST_DOCKER_READY"
    (cd "$private"; CI_TEST_MTU=$mtu bash "$root/scripts/ci_prepare.sh") > "$private/output" 2>&1
    grep -Fxq -- "--mtu=$mtu" "$CI_TEST_DOCKER_ARGS"
    grep -Fxq -- "bridge=com.docker.network.driver.mtu=$mtu" "$CI_TEST_DOCKER_ARGS"
    grep -Fxq -- '--host=unix:///var/run/docker.sock' "$CI_TEST_DOCKER_ARGS"
    grep -Fxq -- "--data-root=$CI_BUILDS_DIR/.durpdeploy-ci-docker" "$CI_TEST_DOCKER_ARGS"
    grep -Fq 'CI build diagnostics unavailable' "$private/output"
done
for mtu in 0 67 65536 -1 01450 invalid '1450 --host=tcp://0.0.0.0:2375'; do
    rm -f "$CI_TEST_DOCKER_ARGS" "$CI_TEST_DOCKER_READY"
    status=0
    (cd "$private"; CI_TEST_MTU=$mtu bash "$root/scripts/ci_prepare.sh") > "$private/output" 2>&1 || status=$?
    [[ $status == 2 && ! -e $CI_TEST_DOCKER_ARGS ]]
done
rm -f "$CI_TEST_DOCKER_ARGS" "$CI_TEST_DOCKER_READY"
(cd "$private"; CI_RUNTIME=none bash "$root/scripts/ci_prepare.sh") > "$private/output" 2>&1
[[ ! -e $CI_TEST_DOCKER_ARGS ]]
grep -Fq 'CI build diagnostics unavailable' "$private/output"
rm -f "$CI_TEST_DOCKER_ARGS" "$CI_TEST_DOCKER_READY"
(cd "$private"; unset CI_RUNTIME; bash "$root/scripts/ci_prepare.sh") > "$private/output" 2>&1
[[ ! -e $CI_TEST_DOCKER_ARGS ]]
grep -Fq 'CI build diagnostics unavailable' "$private/output"
echo 'CI pod MTU propagation, invalid input, default runtime, and optional diagnostic failure: PASS'
