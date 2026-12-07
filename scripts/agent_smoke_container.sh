#!/usr/bin/env bash
set -euo pipefail

if [[ -z ${DURPDEPLOY_E2E_BINARY:-} ]]; then
	make templ-generate swagger-ui-copy
else
	make ci-browser-prepare
fi
exec make agent-smoke-test
