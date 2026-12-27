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
# Keep the original ordinal for unpinned entries, including future tests.
selected=$(printf '%s\n' "$tests" | awk -v shard="$shard" -v total="$total" -v profile="$profile" '
BEGIN {
  database["TestLifecycleStageOrderAPIWebE2E"] = 1
  database["TestLocalAdministrationAPIWebE2E"] = 1
  database["TestPasswordLoginRevocationParity"] = 1
  database["TestProjectUpdateLifecyclePermissionRace"] = 1
  database["TestReleaseAtomicGitImportBackendParityE2E"] = 1
  database["TestReleaseCaptureConsistentAPIWebE2E"] = 1
  database["TestRoleChangeRevocationAPIWebE2E"] = 1
  database["TestSecurityRecoveryBackendParity"] = 1
  database["TestUserUpdateAtomicAPIWebE2E"] = 1
  database["TestSQLServerConcurrentPollCapacityThroughAPI"] = 1
  database["TestSQLServerPollRecoversRolledBackClaimThroughAPI"] = 1

  pinned["TestArtifactGateEnvironmentQueueE2E"] = 1
  pinned["TestArtifactGateHistoricalIdentitySecretRedactionE2E"] = 1
  pinned["TestArtifactGateTerminalVerificationAndRerunE2E"] = 1
  pinned["TestArtifactSourceReplacementE2E"] = 1
  pinned["TestCredentialRotationAllReleasesAPIE2E"] = 1
  pinned["TestSecretCanaryInterpretersAPIWebE2E"] = 1
  pinned["TestStalledSMTPDeliveryAPIWebE2E"] = 1
  pinned["TestTemplateLibraryLanguageContainerE2E"] = 1
  pinned["TestAnsibleCancellationAPIE2E"] = 2
  pinned["TestAnsibleCompositionAPIE2E"] = 2
  pinned["TestAnsibleLegacyCheckModeAPIE2E"] = 2
  pinned["TestAnsibleLocalAPIE2E"] = 2
  pinned["TestAnsibleLocalPackageHandoffAPIE2E"] = 2
  pinned["TestAnsibleLocalRetryAPIE2E"] = 2
  pinned["TestAnsibleLocalURICheckModeAPIE2E"] = 2
  pinned["TestAnsibleMultiFileGitBundleLocalAndSSHE2E"] = 2
  pinned["TestConfiguredStagingApprovalResumeAPIE2E"] = 2
  pinned["TestAdminMetricsParityAcrossBackendsAPIE2E"] = 3
  pinned["TestAdminStatsCountsAPIE2E"] = 3
  pinned["TestGitRunbooksParityAPIWebE2E"] = 3
  pinned["TestGitStepCheckInFlightCoalescesAPIE2E"] = 3
  pinned["TestLifecycleReorderApprovalAPIWebE2E"] = 3
  pinned["TestNotificationDiagnosticsAPIWebE2E"] = 3
  pinned["TestOpenLogStreamRevocationAPIWebE2E"] = 3
  pinned["TestProjectTokensExecutionAPIE2E"] = 3
  pinned["TestProjectTokensPostgresSerializationAPIE2E"] = 3
  pinned["TestProjectTokensStreamReauthorizationAPIE2E"] = 3
  pinned["TestReleaseDeferredPackageAPIWebE2E"] = 3
  pinned["TestReleaseProvenanceIdempotencyAPIWebE2E"] = 3
  pinned["TestReleaseProvenanceProjectDefaultAPIE2E"] = 3
  pinned["TestTemplateLibrarySQLServerCaseConflictE2E"] = 3
  pinned["TestArtifactGateApproveExactBytesE2E"] = 4
  pinned["TestArtifactGateCaptureFailureLogsE2E"] = 4
  pinned["TestArtifactGateImagePruneRetentionE2E"] = 4
  pinned["TestArtifactGateLargeTerraformReviewE2E"] = 4
  pinned["TestArtifactGateScanAllowsConcurrentWritesE2E"] = 4
  pinned["TestConfiguredArtifactDownloadAPIWebE2E"] = 4
  pinned["TestConfiguredContainerPIDsAPIE2E"] = 4
  pinned["TestConfiguredDefaultTimeoutAPIE2E"] = 4
  pinned["TestVerificationHTTPHostnameCredentialE2E"] = 4
  pinned["TestVerificationHTTPMultilineQueryNameE2E"] = 4
  pinned["TestArtifactGateNoChangesAPIWebE2E"] = 5
  pinned["TestArtifactGateRestartConcurrentApprovalE2E"] = 5
  pinned["TestArtifactGateTerraformNetworkE2E"] = 5
  pinned["TestArtifactsAPIWebContainerE2E"] = 5
  pinned["TestConfiguredContainerResourcesAPIE2E"] = 5
  # Share the Caddy image and reaper while keeping each proxy isolated.
  pinned["TestDemoProxyHeadersAPIWebE2E"] = 5
  pinned["TestLoginCrossOriginAPIWebE2E"] = 5
  pinned["TestProxyBodyAPIWebE2E"] = 5
  pinned["TestTemplateLibraryDownloadDirectoryE2E"] = 5
  pinned["TestTemplateLibraryTerraformE2E"] = 5
  pinned["TestAnsibleAPIE2E"] = 6
  pinned["TestAnsibleRunbookCheckModeAPIE2E"] = 6
  pinned["TestArgoPackagePreflightDeadlineReleasesQueueAPIE2E"] = 6
  pinned["TestArtifactGateMultipleReviewsE2E"] = 6
  pinned["TestConfiguredArtifactApprovalResumeAPIE2E"] = 6
  pinned["TestConfiguredArtifactTimeoutsAPIWebE2E"] = 6
  pinned["TestVerificationAPIWebContainerE2E"] = 6
}
{
  assigned = (NR - 1) % total + 1
  if (profile == "handlers" && total == 2) {
    # Leave room for the database image pulls and server startup on shard 1.
    assigned = ($0 in database || (NR - 1) % 4 == 0) ? 1 : 2
  }
  if ((profile == "migrations" || profile == "repository") && total == 2) {
    if (shard == 1 && (profile == "migrations" ? $0 ~ /^Test(SQLServer|MSSQL)_/ : $0 ~ /SQLServer|MSSQL/)) next
    if (shard == 2 && $0 ~ /^Test(Postgres|SQLite)/) next
    print
    next
  }
  if (profile ~ /^api(-pinned|-rest)?$/ && total == 6) {
    if (profile == "api-pinned" && !($0 in pinned)) next
    if (profile == "api-rest" && ($0 in pinned)) next
    if ($0 in pinned) assigned = pinned[$0]
  }
  if (assigned == shard) print
}')
[[ -n $selected ]] || { echo 'Coverage shard is empty.' >&2; exit 1; }
printf '%s\n' "$selected"
