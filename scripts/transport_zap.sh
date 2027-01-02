#!/usr/bin/env bash
# Sourced by https_security_test.sh to prepare and analyze the isolated fixture.
# shellcheck disable=SC2034,SC2154 # Caller https_security_test.sh reads stage and provides private, app, stack, runtime, engine_args, run, and report.
prepare_transport_zap() {
    local role
    stage=passive-zap-setup
    HTTPS_SECURITY_FIXTURE="$private/fixture.json" HTTPS_SECURITY_ZAP_PROVISION="$private/zap-projects.json" \
        run_transport_tests 90s '^TestTransportZapProvisionRoles$' >"$private/zap-setup.log" 2>&1
    grep -Eq '^--- PASS: TestTransportZapProvisionRoles \(' "$private/zap-setup.log"
    for role in viewer deployer maintainer; do
        engine exec --user=10001 "$app" sh -c '
            DURPDEPLOY_SECRET_KEY=$(cat /data/secret-key); export DURPDEPLOY_SECRET_KEY
            exec /usr/local/bin/container-entrypoint tokens create --user "$1@transport.test" --name zap --scope global --role "$1"
        ' bootstrap "$role" >"$private/zap-$role.token" 2>"$private/zap-$role.log"
    done
}

run_transport_zap() {
    local name=$stack-zap
    local image=harbor.durp.info/github/zaproxy/zaproxy@sha256:e9421ba95e28b0a901738be36ef3bc5697844185b839e1ae12ff1089a85821bc
    local fixture_size
    stage=passive-zap
    [[ -s $private/fixture.har ]]
    fixture_size=$(wc -c < "$private/fixture.har")
    [[ $fixture_size -le 262144 ]]
    jq -e -L .security/zap 'include "coverage"; valid_fixture_requests' \
        "$private/fixture.har" >/dev/null
    cp .security/zap/passive.yml "$private/passive.yml"
    if ! engine image inspect "$image" >/dev/null 2>&1 &&
        ! timeout --signal=TERM --kill-after=5s 5m "$runtime" "${engine_args[@]}" \
            pull "$image" >"$private/zap-pull.log" 2>&1; then
        echo 'Could not pull the pinned ZAP image' >&2
        return 1
    fi

    containers+=("$name")
    engine create --interactive --name "$name" --label "io.durpdeploy.transport-run=$run" \
        --network none --hostname durpdeploy-zap --add-host durpdeploy-zap:127.0.0.1 \
        --cap-drop=ALL --security-opt=no-new-privileges --no-healthcheck \
        --user 1000:1000 --memory=640m --cpus=1 --pids-limit=128 \
        --entrypoint=/bin/sh "$image" -ec '
            umask 077
            tar -C /tmp -xf -
            mkdir /tmp/zap
            /zap/zap.sh -Xmx256m -cmd -silent -notel -dir /tmp/zap -autorun /tmp/passive.yml >&2
            test "$(wc -c < /tmp/findings.json)" -le 1048576
            cat /tmp/findings.json
        ' >/dev/null
    engine container inspect "$name" | jq -e '
        .[0] | .HostConfig.NetworkMode == "none" and .HostConfig.Privileged == false
        and .Config.User == "1000:1000"
        and ((.Mounts // []) | length == 0)
    ' >/dev/null
    if ! tar -C "$private" -cf - fixture.har passive.yml |
        timeout --signal=TERM --kill-after=5s 105s "$runtime" "${engine_args[@]}" \
            start --attach --interactive "$name" >"$private/zap.json" 2>"$private/zap.log"; then
        echo 'ZAP did not complete its offline plan' >&2
        return 1
    fi
    jq -e -s -L .security/zap --arg commit "$(git rev-parse HEAD)" -f .security/zap/summary.jq \
        "$private/zap.json" >"$private/zap-summary.json"
    mv "$private/zap-summary.json" "$report/passive-zap.json"
    jq -e '.passed' "$report/passive-zap.json" >/dev/null
}
