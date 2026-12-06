#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
private=$(mktemp -d)
trap 'rm -rf -- "$private"' EXIT
mkdir -p "$private/scripts" "$private/input directory"
cp "$root/scripts/ci_build_diagnostics.sh" "$private/scripts/"
mkdir -m 0700 -p "$private/artifacts/ci-build-diagnostics"
touch "$private/artifacts/ci-build-diagnostics/before.txt"
chmod 0600 "$private/artifacts/ci-build-diagnostics/before.txt"
for phase in before failure; do
    CI_BUILDS_DIR="$private/input directory" \
        SONAR_TOKEN=privateprivateprivateprivate \
        CI_JOB_TOKEN=privateprivateprivateprivate \
        bash "$private/scripts/ci_build_diagnostics.sh" "$phase" >"$private/output"
    cmp "$private/output" "$private/artifacts/ci-build-diagnostics/$phase.txt"
    [[ $(stat -c %a "$private/artifacts/ci-build-diagnostics") == 755 ]]
    [[ $(stat -c %a "$private/artifacts/ci-build-diagnostics/$phase.txt") == 644 ]]
    if grep -Fq privateprivateprivateprivate "$private/output"; then
        echo 'CI diagnostic output disclosed an environment value' >&2
        exit 1
    fi
    awk '
        !/^[a-z0-9_]+=(before|failure|max|unavailable|[0-9]+)$/ {bad=1}
        END {exit bad}
    ' "$private/output"
    grep -q '^eth0_mtu=' "$private/output"
    grep -q '^docker0_mtu=' "$private/output"
    grep -q '^memory_max=' "$private/output"
done
mkdir "$private/bin"
printf '#!/usr/bin/env bash\nexec sleep 30\n' >"$private/bin/df"
chmod +x "$private/bin/df"
PATH="$private/bin:$PATH" bash "$private/scripts/ci_build_diagnostics.sh" failure >"$private/delayed"
grep -q '^disk_available_kb=unavailable$' "$private/delayed"
for phase in ../escape before/escape; do
    status=0
    bash "$private/scripts/ci_build_diagnostics.sh" "$phase" >"$private/rejected" 2>&1 || status=$?
    [[ $status == 2 && ! -s $private/rejected ]]
done
[[ ! -e $private/artifacts/escape.txt ]]
echo 'CI build diagnostic schema, credential isolation, and phase validation: PASS'
