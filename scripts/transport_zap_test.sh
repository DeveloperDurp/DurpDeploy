#!/usr/bin/env bash
set -euo pipefail

root=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
commit=0000000000000000000000000000000000000000
report() { jq -e -s --arg commit "$commit" -f .security/zap/summary.jq; }

controls=$(jq -nc '
    ["10010","10011","10021","10054"] | map({
      pluginid:., riskcode:"1", confidence:"2",
      instances:[{method:"GET",uri:"https://durpdeploy-fixture.invalid/detection-fixture"}]
    })
')
finding='{"pluginid":"10020","riskcode":"2","confidence":"2","instances":[
  {"method":"GET","uri":"https://durpdeploy-fixture.invalid/","evidence":"private-value"}
]}'
sample() {
    local alerts=$1
    jq -n --argjson alerts "$alerts" '{"@version":"2.17.1","site":[{alerts:$alerts}]}'
}
sample "$controls" | report | jq -e '.passed and .detection_control and .findings == []' >/dev/null
sample "$(jq -c --argjson finding "$finding" '. + [$finding]' <<<"$controls")" | report | jq -e '
    .passed == false and .findings == [
      {id:"10020", risk:2, confidence:2, route:"/", count:1}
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
