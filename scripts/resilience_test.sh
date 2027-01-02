#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."

smoke='TestBoundedConcurrentLoginResilienceAPIWebE2E|TestConcurrentLogDisconnectAPIWebE2E|TestBoundedRequestRecoveryAPIWebE2E'
if [[ ${1:-} == smoke && $# == 1 ]]; then
    unset DURPDEPLOY_RESILIENCE_PROFILE DURPDEPLOY_RESILIENCE_RUNTIME
    exec bash scripts/run_named_go_tests.sh --tags e2e --timeout 10s \
        --packages ./internal/handler/api --tests "$smoke" --require "$smoke"
fi
if [[ ${1:-} != full || $# != 1 || $(uname -s -m) != 'Linux x86_64' ]]; then
    echo 'Use resilience_test.sh smoke or run full on Linux AMD64.' >&2
    exit 2
fi

endpoint=${DOCKER_HOST:-unix:///var/run/docker.sock}
[[ $endpoint =~ ^unix:///[A-Za-z0-9_./-]+$ && -S ${endpoint#unix://} ]] ||
    { echo 'Use a local Docker socket.' >&2; exit 2; }
runtime=(docker "--host=$endpoint")
while IFS= read -r name; do
    if [[ $name == DURPDEPLOY_* ]]; then unset "$name"; fi
done < <(compgen -e)
unset BUILDX_BUILDER BUILDKIT_HOST DOCKER_CONTEXT TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE
export DOCKER_HOST=$endpoint DURPDEPLOY_CONTAINER_RUNTIME=docker DURPDEPLOY_CONTAINER_URL=$endpoint
export TESTCONTAINERS_HOST_OVERRIDE=127.0.0.1 TESTCONTAINERS_RYUK_DISABLED=true
work=$(mktemp -d "${TMPDIR:-/tmp}/durpdeploy-resilience.XXXXXXXX")
key=${work##*.}
owner="io.durpdeploy.resilience-owner=$key"
namespace="artifact-e2e-resilience-$key"
scope="io.durpdeploy.namespace=docker:$namespace"
image="localhost/durpdeploy-resilience:${key,,}"
deployment_image="localhost/durpdeploy-resilience:${key,,}-deployment"
reports="$PWD/artifacts/resilience/$key"
phase=prepare
attempt=0
removed_leftovers=0
monitored_pid=
launching=0
pending_signal=0

handle_signal() {
    local exit_status=$1
    if ((launching)); then
        pending_signal=$exit_status
    else
        exit "$exit_status"
    fi
}

stop_monitored() {
    local pid=$monitored_pid
    [[ -n $pid ]] || return 0
    kill -TERM -- "-$pid" 2>/dev/null || kill -TERM "$pid" 2>/dev/null || true
    for _ in {1..20}; do
        if ! kill -0 -- "-$pid" 2>/dev/null; then break; fi
        sleep 0.1
    done
    kill -KILL -- "-$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
    monitored_pid=
}

run_monitored() {
    local status=0
    launching=1
    setsid "$@" <&0 &
    monitored_pid=$!
    launching=0
    if ((pending_signal)); then exit "$pending_signal"; fi
    wait "$monitored_pid" || status=$?
    if ((status)); then stop_monitored; else monitored_pid=; fi
    return "$status"
}

prune_containers() {
    local label=$1 ids
    local -a container_ids
    ids=$(timeout --kill-after=2s 10s "${runtime[@]}" ps --all --quiet \
        --no-trunc --filter "label=$label") ||
        return 1
    if [[ -n $ids ]]; then
        removed_leftovers=1
        mapfile -t container_ids <<<"$ids"
        timeout --kill-after=2s 15s "${runtime[@]}" rm --force --volumes "${container_ids[@]}" \
            >/dev/null || return 1
    fi
}

cleanup() {
    local status=$? failed=0 volumes tags session directory group owned_image
    local -a volume_names sessions=()
    trap - EXIT
    trap '' HUP INT TERM
    stop_monitored
    if [[ -d $work/go-test ]]; then
        while IFS= read -r -d '' directory; do
            session=${directory##*/}
            [[ $session =~ ^durpdeploy-go-test\.[A-Za-z0-9]+$ ]] || continue
            sessions+=("$session")
            if [[ -f $directory/process-group ]] &&
                IFS= read -r group <"$directory/process-group" &&
                [[ $group =~ ^[1-9][0-9]+$ ]]; then
                kill -KILL -- "-$group" 2>/dev/null || true
            fi
        done < <(find "$work/go-test" -type d -name 'durpdeploy-go-test.*' -print0)
    fi
    prune_containers "$owner" || failed=1
    prune_containers "$scope" || failed=1
    for session in "${sessions[@]}"; do
        printf '%s\n' "$session" >>"$work/go-test-sessions" || failed=1
        prune_containers "org.testcontainers.sessionId=$session" || failed=1
    done
    volumes=$(timeout --kill-after=2s 10s "${runtime[@]}" volume ls --quiet \
        --filter "label=$scope") || failed=1
    if [[ -n $volumes ]]; then
        removed_leftovers=1
        mapfile -t volume_names <<<"$volumes"
        timeout --kill-after=2s 15s "${runtime[@]}" volume rm "${volume_names[@]}" >/dev/null || failed=1
    fi
    for owned_image in "$image" "$deployment_image"; do
        tags=$(timeout --kill-after=2s 10s "${runtime[@]}" image ls --quiet --filter "label=$owner" \
            --filter "reference=$owned_image") || failed=1
        if [[ -n $tags ]]; then
            timeout --kill-after=2s 15s "${runtime[@]}" image rm "$owned_image" >/dev/null || failed=1
        fi
    done
    # Discard all output that was outside the numeric evidence allowlist.
    find "$work" -mindepth 1 -maxdepth 1 ! -name owner ! -name go-test-sessions -exec rm -rf -- {} + ||
        failed=1
    if (( failed || (status == 0 && removed_leftovers) )); then status=1; fi
    jq -n --arg phase "$phase" --argjson attempt "$attempt" --argjson status "$status" \
        --argjson cleanup_failed "$failed" --argjson leftovers "$removed_leftovers" \
        '{phase:$phase,attempt:$attempt,exit_status:$status,
          cleanup_complete:($cleanup_failed==0),removed_leftovers:($leftovers==1)}' \
        >"$reports/outcome.json" || status=1
    if ((failed)); then
        printf 'Resilience fixture cleanup failed. Private records: %s\n' "$work" >&2
        exit 1
    fi
    rm -rf -- "$work"
    exit "$status"
}

mkdir -p "$work/root" "$work/deployment" "$work/go-test" "$reports"
printf 'socket=%s\ncontainer_label=%s\nworkload_label=%s\nimage=%s\ndeployment_image=%s\n' \
    "$endpoint" "$owner" "$scope" "$image" "$deployment_image" >"$work/owner"
trap cleanup EXIT
trap 'handle_signal 129' HUP
trap 'handle_signal 130' INT
trap 'handle_signal 143' TERM

chmod 755 "$work/root"
version=12.13.0
archive="vegeta_${version}_linux_amd64.tar.gz"
curl --proto '=https' --tlsv1.2 --fail --silent --show-error --location \
    --retry 2 --max-time 30 --output "$work/$archive" \
    "https://github.com/tsenart/vegeta/releases/download/v$version/$archive"
(
    cd "$work"
    printf '%s  %s\n' e8759ce45c14e18374bdccd3ba6068197bc3a9f9b7e484db3837f701b9d12e61 "$archive" |
        sha256sum --check --status -
)
tar -xOzf "$work/$archive" vegeta >"$work/root/vegeta"
chmod 755 "$work/root/vegeta"
curl --proto '=https' --tlsv1.2 --fail --silent --show-error --location \
    --retry 2 --max-time 30 --output "$work/root/VEGETA-LICENSE" \
    "https://raw.githubusercontent.com/tsenart/vegeta/v$version/LICENSE"
printf '%s  %s\n' bd735c25acac78c723de1120e5079faf4ca6d074df116330282c3beb3610838b \
    "$work/root/VEGETA-LICENSE" | sha256sum --check --status -
printf 'GET http://127.0.0.1:18080/api/v1/healthz\nUser-Agent: durpdeploy-resilience\n\n' >"$work/root/probe"
chmod 644 "$work/root/probe"
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 run_monitored go test -c -tags=e2e \
    -o "$work/root/app-test" ./internal/handler/api
chmod 755 "$work/root/app-test"
tar -C "$work/root" -cf "$work/root.tar" .
run_monitored timeout --kill-after=2s 60s "${runtime[@]}" image import \
    --change "LABEL $owner" - "$image" <"$work/root.tar" >/dev/null
cp -- "$work/root/app-test" scripts/resilience_workload_runtime.sh "$work/deployment/"
cat >"$work/deployment/Dockerfile" <<'EOF'
FROM harbor.durp.info/dockerhub/library/docker:29.10.1-cli@sha256:4e60c31615e83523afbb59773b25d055c0da9edcd5f80a4c6a6eebad49de1a25
COPY app-test /app-test
COPY resilience_workload_runtime.sh /checks/scripts/resilience_workload_runtime.sh
WORKDIR /checks/internal/handler/api
EOF
DOCKER_BUILDKIT=1 BUILDX_CONFIG="$work/buildx" \
    run_monitored timeout --kill-after=2s 180s "${runtime[@]}" build --builder=default \
    --network=none --label "$owner" --tag "$deployment_image" "$work/deployment" \
    >"$work/build.log" 2>&1 || { echo 'Could not build the owned deployment fixture image.' >&2; exit 1; }

app_tests="$smoke|TestConfiguredRequestBodyAPIWebE2E"
common=(--label="$owner" --pull=never --cpus=1 --pids-limit=256 --read-only \
    --user=65534:65534 --cap-drop=ALL --security-opt=no-new-privileges)
app_limits=(--memory=512m --memory-swap=512m '--tmpfs=/tmp:rw,nosuid,nodev,mode=1777,size=64m' \
    --env=GOMAXPROCS=1 --env=GOMEMLIMIT=384MiB --log-driver=local)
stop_at=$((SECONDS + 600))

scenario_command() {
    local seconds=$1 remaining=$((stop_at - SECONDS))
    shift
    if ((remaining <= 0)); then
        echo 'Resilience scenario budget expired.' >&2
        return 124
    fi
    if ((remaining < seconds)); then seconds=$remaining; fi
    run_monitored timeout --kill-after=2s "${seconds}s" "$@"
}

scenario_capture() {
    local -n result=$1
    shift
    scenario_command "$@" >"$work/command-output"
    # shellcheck disable=SC2034 # Writes through nameref result=$1.
    result=$(<"$work/command-output")
}

calibrate() {
    local attempt=$1 app probe state probe_state oom ready=0 report="$reports/attempt-$1.json"
    scenario_capture app 15 "${runtime[@]}" create "${common[@]}" --name="resilience-app-$key" \
        "${app_limits[@]}" --network=none \
        --env=DURPDEPLOY_RESILIENCE_PROFILE=controlled --env=DURPDEPLOY_EMBEDDED_AGENT_ENABLED=false \
        --entrypoint=/app-test "$image" -test.v -test.count=1 -test.timeout=95s \
        "-test.run=^($app_tests)$"
    scenario_command 15 "${runtime[@]}" start "$app" >/dev/null
    for ((check=0; check<40; check++)); do
        scenario_command 3 "${runtime[@]}" logs "$app" >"$work/app.log" 2>&1
        if grep -qE '^[[:blank:]]+log_lifecycle_e2e_test.go:[0-9]+: RESILIENCE_PROBE_READY$' "$work/app.log"; then
            ready=1
            break
        fi
        sleep 0.25
    done
    if ((!ready)); then
        echo 'Isolated SSE fixture did not reach probe readiness.' >&2
        return 1
    fi
    scenario_capture probe 15 "${runtime[@]}" create "${common[@]}" --name="resilience-probe-$key" \
        --network="container:$app" --memory=256m --memory-swap=256m \
        --entrypoint=/vegeta "$image" attack -targets=/probe -rate=2/1s -duration=5s \
        -workers=1 -max-workers=1 -connections=1 -max-connections=1 \
        -redirects=0 -keepalive=false -timeout=1s -max-body=0
    scenario_command 9 "${runtime[@]}" start --attach "$probe" >"$work/probes" 2>"$work/probe.log"
    scenario_capture probe_state 10 "${runtime[@]}" inspect --format '{{.State.OOMKilled}} {{.State.ExitCode}}' "$probe"
    [[ $probe_state == 'false 0' ]]
    scenario_command 10 "${runtime[@]}" run --rm --interactive "${common[@]}" \
        --network=none --memory=256m --memory-swap=256m --entrypoint=/vegeta "$image" \
        report -type=json <"$work/probes" >"$work/probes.json"
    scenario_capture state 100 "${runtime[@]}" wait "$app"
    scenario_command 5 "${runtime[@]}" logs "$app" >"$work/app.log" 2>&1
    scenario_capture oom 10 "${runtime[@]}" inspect --format '{{.State.OOMKilled}}' "$app"
    [[ $state == 0 && $oom == false ]] || {
        echo 'Controlled API fixture failed or was OOM-killed.' >&2
        return 1
    }
    scenario_command 5 jq -n --rawfile app "$work/app.log" --slurpfile probes "$work/probes.json" \
        --argjson attempt "$attempt" -f .security/resilience-report.jq >"$work/report"
    mv -- "$work/report" "$report"
    scenario_command 15 "${runtime[@]}" rm --volumes "$probe" "$app" >/dev/null
    printf 'Resilience calibration attempt %s passed.\n' "$attempt"
}

commit=$(git rev-parse HEAD)
changes=$(git status --porcelain)
dirty=false
if [[ -n $changes ]]; then dirty=true; fi
docker_version=''
scenario_capture docker_version 10 "${runtime[@]}" version --format '{{.Server.Version}}'
[[ $docker_version =~ ^[0-9]+\.[0-9]+\.[0-9]+([.+~-][0-9A-Za-z.+~-]+)?$ ]]
jq -n --arg commit "$commit" --argjson dirty "$dirty" --arg docker "$docker_version" --arg vegeta "$version" \
    --arg runner "$([[ ${GITLAB_CI:-} == true ]] && echo gitlab-amd64 || echo local-amd64)" \
    '{commit:$commit,dirty:$dirty,engine:"docker",docker:$docker,vegeta:$vegeta,runner_class:$runner,
      app:{cpus:1,memory_mib:512,pids:256},health_generator:{cpus:1,memory_mib:256,pids:256}}' \
    >"$reports/runner.json"

run_deployment() {
    local deployment state oom socket_gid
    socket_gid=$(stat -Lc %g -- "${endpoint#unix://}")
    scenario_capture deployment 15 "${runtime[@]}" create "${common[@]}" "${app_limits[@]}" \
        --network=none --group-add "$socket_gid" \
        --mount "type=bind,source=${endpoint#unix://},target=/runtime.sock,readonly" \
        --env=DOCKER_HOST=unix:///runtime.sock --env=DURPDEPLOY_CONTAINER_URL=unix:///runtime.sock \
        --env=DURPDEPLOY_RESILIENCE_RUNTIME=docker --env="DURPDEPLOY_RESILIENCE_NAMESPACE=$namespace" \
        --entrypoint=/app-test "$deployment_image" -test.v -test.count=1 -test.timeout=3m -test.parallel=2 \
        '-test.run=^TestBoundedDeploymentRecoveryAPIE2E$'
    scenario_command 15 "${runtime[@]}" start "$deployment" >/dev/null
    scenario_capture state 190 "${runtime[@]}" wait "$deployment"
    scenario_capture oom 10 "${runtime[@]}" inspect --format '{{.State.OOMKilled}}' "$deployment"
    scenario_command 10 "${runtime[@]}" logs "$deployment" >"$work/deployment.log" 2>&1
    if [[ $state != 0 || $oom != false ]] ||
        ! grep -q '^--- PASS: TestBoundedDeploymentRecoveryAPIE2E (' "$work/deployment.log"; then
        echo 'Capped deployment fixture failed, skipped coverage, or was OOM-killed.' >&2
        return 1
    fi
    scenario_command 15 "${runtime[@]}" rm --volumes "$deployment" >/dev/null
    jq -n '{phase:"deployment",exit_status:0}' >"$reports/deployment.json"
    echo 'Resilience deployment passed.'
}

run_owned_tests() {
    local phase=$1 package=$2 tests=$3 required=${4:-$3}
    local remaining=$((stop_at - SECONDS))
    ((remaining > 0)) || return 1
    local status=0
    DURPDEPLOY_GO_TEST_DIRECTORY="$work/go-test" DURPDEPLOY_GO_TEST_REQUIRED_DOCKER_HOST=$endpoint \
        run_monitored timeout --signal=TERM --kill-after=10s "${remaining}s" \
        bash scripts/run_named_go_tests.sh --tags e2e --timeout 3m \
        --packages "$package" --tests "$tests" --require "$required" \
        >"$work/$phase.log" 2>&1 || status=$?
    jq -n --arg phase "$phase" --argjson status "$status" \
        '{phase:$phase,exit_status:$status}' >"$reports/$phase.json"
    if ((status)); then
        printf 'Resilience %s phase failed (exit %d).\n' "$phase" "$status" >&2
        return "$status"
    fi
}

phase=deployment
run_deployment
phase=contention
DURPDEPLOY_RESILIENCE_PROFILE=controlled \
    run_owned_tests contention ./internal/repository \
        'TestEnvironmentQueueConcurrentAdmission|TestReleaseDeleteSerializesCreationAcrossDatabases' \
        'TestEnvironmentQueueConcurrentAdmission/SQLite|TestEnvironmentQueueConcurrentAdmission/PostgreSQL|TestEnvironmentQueueConcurrentAdmission/SQLServer|TestReleaseDeleteSerializesCreationAcrossDatabases/SQLite|TestReleaseDeleteSerializesCreationAcrossDatabases/PostgreSQL|TestReleaseDeleteSerializesCreationAcrossDatabases/SQLServer'
phase=calibration
for attempt in 1 2 3; do calibrate "$attempt"; done
attempt=0
phase=complete
