#!/usr/bin/env bash
set -euo pipefail
# Real API/web flow with an HTTPS fixture and the configured runtime endpoint.
# Requires Docker/Podman and a non-loopback interface.
make templ-generate swagger-ui-copy
tests=(
    TestReleaseDeferredPackageAPIWebE2E
    TestArtifactsAPIWebContainerE2E
    TestArtifactCredentialRotationE2E
    TestArtifactCredentialRejectionDiagnosticsE2E
    TestArtifactSourceReplacementE2E
    TestDeploymentStagingCleanupE2E
    TestSecretCanaryInterpretersAPIWebE2E
)
required=$(IFS='|'; printf '%s' "${tests[*]}")
exec bash scripts/run_named_go_tests.sh --tags e2e --timeout 10m \
    --packages ./internal/handler/api --tests "$required" --require "$required"
