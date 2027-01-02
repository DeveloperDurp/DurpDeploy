#!/usr/bin/env bash
set -euo pipefail

root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
commit=0000000000000000000000000000000000000000
report() { jq -e -s -L .security/zap --arg commit "$commit" -f .security/zap/summary.jq; }

fixture=$(jq -nc -L .security/zap 'include "coverage"; {
    log: {entries: [fixture_requests[] | {
      request: {method: .[0], url: .[1]}, response: {status: .[2]}
    }]}
}')
validate_fixture() { jq -e -L .security/zap 'include "coverage"; valid_fixture_requests'; }
validate_fixture <<<"$fixture" >/dev/null
if jq 'del(.log.entries[6])' <<<"$fixture" | validate_fixture >/dev/null; then
    echo 'Incomplete role coverage must fail' >&2
    exit 1
fi

controls=$(jq -nc '
    ["10010","10011","10021","10054"] | map({
      pluginid:., riskcode:"1", confidence:"2",
      instances:[{method:"GET",uri:"https://durpdeploy-fixture.invalid/detection-fixture"}]
    })
')
finding='{"pluginid":"10020","riskcode":"2","confidence":"2","instances":[
  {"method":"GET","uri":"https://durpdeploy-fixture.invalid/roles/viewer/projects","evidence":"private-value"}
]}'
sample() {
    local alerts=$1
    jq -n --argjson alerts "$alerts" '{"@version":"2.17.1","site":[{alerts:$alerts}]}'
}
sample "$controls" | report | jq -e '
    .passed and .detection_control and .findings == [] and (.coverage | length == 17)
    and ([.coverage[].role] | unique == ["admin", "deployer", "maintainer", "viewer"])
' >/dev/null
sample "$(jq -c --argjson finding "$finding" '. + [$finding]' <<<"$controls")" | report | jq -e '
    .passed == false and .findings == [
      {id:"10020", risk:2, confidence:2, role:"viewer", route:"/projects", count:1}
    ]' >/dev/null
if sample "$(jq -c '.[1:]' <<<"$controls")" | report >/dev/null 2>&1; then
    echo 'A missing detection control must fail' >&2
    exit 1
fi
if sample "$controls" | jq '.site[0].alerts[0].instances[0].uri += "?credential=sentinel"' |
    report >/dev/null 2>&1; then
    echo 'An unexpected finding URL must fail' >&2
    exit 1
fi
if printf '%s\n' '{}' | report >/dev/null 2>&1; then
    echo 'A malformed scanner report must fail' >&2
    exit 1
fi
echo 'Passive report contract passed'
