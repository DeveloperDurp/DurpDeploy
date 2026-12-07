#!/usr/bin/env bash
# Split the compiled test inventory without dropping tests, examples, or fuzz seeds.
set -euo pipefail
binary=${1:?usage: ci_coverage_tests.sh TEST_BINARY SHARD TOTAL}
shard=${2:?missing shard number}
total=${3:?missing shard total}
profile=${4:-}
if [[ ! $shard =~ ^[1-9][0-9]?$ || ! $total =~ ^[1-9][0-9]?$ ]] || ((shard > total)); then
  echo "Invalid coverage shard: $shard of $total" >&2
  exit 2
fi
if ! inventory=$("$binary" -test.list .); then
  printf '%s\n' "$inventory" >&2
  exit 1
fi
tests=$(printf '%s\n' "$inventory" | sed -n '/^\(Test\|Example\|Fuzz\)[^[:space:]]*$/p' | LC_ALL=C sort)
[[ -n $tests ]] || { echo 'No coverage tests found.' >&2; exit 1; }
[[ -z $(printf '%s\n' "$tests" | uniq -d) ]] || {
  echo 'Duplicate test names cannot be sharded safely.' >&2
  exit 1
}
# Distribute long API cases based on full pipeline timings.
# Keep the original ordinal for all other entries, including future tests.
selected=$(printf '%s\n' "$tests" | awk -v shard="$shard" -v total="$total" -v profile="$profile" '
BEGIN {
  pinned["TestArtifactGateEnvironmentQueueE2E"] = 1
  pinned["TestArtifactSourceReplacementE2E"] = 1
  pinned["TestStalledSMTPDeliveryAPIWebE2E"] = 1
  pinned["TestAnsibleCompositionAPIE2E"] = 2
  pinned["TestConfiguredDefaultTimeoutAPIE2E"] = 2
  pinned["TestProjectTokensStreamReauthorizationAPIE2E"] = 2
  pinned["TestAdminStatsCountsAPIE2E"] = 3
  pinned["TestAnsibleRunbookCheckModeAPIE2E"] = 3
  pinned["TestProjectTokensPostgresSerializationAPIE2E"] = 3
  pinned["TestReleaseProvenanceIdempotencyAPIWebE2E"] = 3
  pinned["TestReleaseProvenanceProjectDefaultAPIE2E"] = 3
  pinned["TestTemplateLibrarySQLServerCaseConflictE2E"] = 3
  pinned["TestAnsibleCancellationAPIE2E"] = 4
  pinned["TestAnsibleLocalAPIE2E"] = 4
  pinned["TestAnsibleLocalRetryAPIE2E"] = 4
  pinned["TestArtifactGateApproveExactBytesE2E"] = 4
  pinned["TestArtifactGateImagePruneRetentionE2E"] = 4
  pinned["TestArtifactGateScanAllowsConcurrentWritesE2E"] = 4
  pinned["TestConfiguredArtifactDownloadAPIWebE2E"] = 4
  pinned["TestConfiguredContainerPIDsAPIE2E"] = 4
  pinned["TestConfiguredStagingApprovalResumeAPIE2E"] = 4
  pinned["TestAnsibleLegacyCheckModeAPIE2E"] = 5
  pinned["TestArtifactGateRestartConcurrentApprovalE2E"] = 5
  pinned["TestOpenLogStreamRevocationAPIWebE2E"] = 5
  pinned["TestAnsibleAPIE2E"] = 6
  pinned["TestArtifactGateMultipleReviewsE2E"] = 6
  pinned["TestArtifactGateTerraformNetworkE2E"] = 6
}
{
  assigned = (NR - 1) % total + 1
  if (profile == "api" && total == 6 && pinned[$0]) assigned = pinned[$0]
  if (assigned == shard) print
}')
[[ -n $selected ]] || { echo 'Coverage shard is empty.' >&2; exit 1; }
printf '%s\n' "$selected"
