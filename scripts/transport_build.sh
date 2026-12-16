#!/usr/bin/env bash
# Keep the cache boundary around compilation, before the fixture or tests run.
set -euo pipefail
private=${1:?missing transport build directory}
CGO_ENABLED=0 go build -ldflags=-w -o "$private/transportcheck" ./scripts/transportcheck
CGO_ENABLED=0 go test -c -ldflags=-w -tags=e2e,transportsecurity,packagebrowser \
    -o "$private/transport-browser.test" ./internal/handler/api
go test -c -ldflags=-w -tags=e2e,transportsecurity,forwardingsecurity,framingsecurity \
    -o "$private/transport-api.test" ./internal/handler/api
if [[ ${GITLAB_CI:-} == true ]]; then
    go build -ldflags=-w -o "$private/go-test-cleanup" scripts/go_test_cleanup.go
fi
