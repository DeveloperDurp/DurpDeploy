#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
fixture=$(mktemp -d)
trap 'rm -rf -- "$fixture"' EXIT
cat >"$fixture/app" <<'EOF'
    login_resilience_e2e_test.go:79: RESILIENCE_LOGIN {"attempts":14,"throttled":4,"health_us":42,"elapsed_us":10000}
--- PASS: TestBoundedConcurrentLoginResilienceAPIWebE2E (0.01s)
    log_lifecycle_e2e_test.go:101: RESILIENCE_RESOURCE {"phase":"warm","fds":10,"rss_kib":100,"cpu_ticks":0,"health_p95_us":20}
    log_lifecycle_e2e_test.go:101: RESILIENCE_RESOURCE {"phase":"live","fds":42,"rss_kib":110,"cpu_ticks":1,"health_p95_us":0}
authorization: credential-canary
    log_lifecycle_e2e_test.go:101: RESILIENCE_RESOURCE {"phase":"recovered","fds":10,"rss_kib":105,"cpu_ticks":2,"health_p95_us":22}
    log_lifecycle_e2e_test.go:101: RESILIENCE_RESOURCE {"phase":"settled","fds":10,"rss_kib":104,"cpu_ticks":2,"health_p95_us":0}
--- PASS: TestConcurrentLogDisconnectAPIWebE2E (0.01s)
--- PASS: TestConfiguredRequestBodyAPIWebE2E (0.01s)
--- PASS: TestBoundedRequestRecoveryAPIWebE2E (0.01s)
EOF
printf '%s\n' '{"requests":10,"success":1,"status_codes":{"200":10},"latencies":{"95th":42000},"errors":["credential-canary"]}' >"$fixture/probes"
report() {
    jq -n --rawfile app "$fixture/app" --slurpfile probes "$fixture/probes" \
        --argjson attempt 2 -f .security/resilience-report.jq
}
report >"$fixture/report"
jq -e '.attempt == 2 and .login.throttled == 4 and .health_stream.p95_us == 42' \
    "$fixture/report" >/dev/null
if grep -Fq 'credential-canary' "$fixture/report"; then
    echo 'Resilience report retained sensitive input.' >&2
    exit 1
fi
cp "$fixture/app" "$fixture/complete"
sed -i '/"phase":"settled"/d' "$fixture/app"
if report > /dev/null 2>&1; then
    echo 'Resilience report accepted missing metrics.' >&2
    exit 1
fi
mv "$fixture/complete" "$fixture/app"
sed -i 's/"200":10/"200":9,"500":1/' "$fixture/probes"
if report > /dev/null 2>&1; then
    echo 'Resilience report accepted a health stream failure.' >&2
    exit 1
fi
printf 'Resilience report contract: PASS\n'
