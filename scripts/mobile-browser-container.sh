#!/usr/bin/env bash
set -euo pipefail

artifact_dir=${MOBILE_ARTIFACT_DIR:-/artifacts}
run_id=${MOBILE_RUN_ID:-local-$(date -u +%Y%m%dT%H%M%SZ)-$$}
evidence_dir="$artifact_dir/$run_id"
receipt_name="mobile-readability-$run_id.json"
receipt_path=".omo/evidence/$receipt_name"
: "${MOBILE_BROWSER_NODE_MODULES:=/opt/mobile-browser/node_modules}"
export MOBILE_BROWSER_NODE_MODULES
export NODE_PATH="$MOBILE_BROWSER_NODE_MODULES"

copy_receipt() {
	if [[ -f "$receipt_path" ]]; then
		cp "$receipt_path" "$evidence_dir/$receipt_name"
	fi
}

trap copy_receipt EXIT

mkdir -p "$evidence_dir"
export MOBILE_EVIDENCE_DIR="$evidence_dir" MOBILE_EVIDENCE_FILE="$receipt_name"
if [[ ${GITLAB_CI:-} == true ]]; then
	binary="$PWD/artifacts/browser-bin/mobile.test"
	chmod u+x "$binary"
	(
		cd internal/handler
		"$binary" -test.paniconexit0 -test.count=1 -test.v -test.timeout=10m \
			-test.run '^TestMobileBrowserReadability$'
	)
	# A test binary exits successfully if the selected name no longer exists.
	jq -e 'keys == ["admin", "maintainer", "viewer"]' "$receipt_path" >/dev/null
	exit 0
fi

go tool templ generate
sh scripts/copy_swagger_ui.sh \
	"$MOBILE_BROWSER_NODE_MODULES/swagger-ui-dist" static/swagger-ui

go test -tags=mobilebrowser -run '^TestMobileBrowserReadability$' \
	-count=1 -v ./internal/handler
