#!/usr/bin/env bash
# Run one isolated test shard.
set -euo pipefail
started=$SECONDS
tests=()
skip=()
rollout_api_binary=${DURPDEPLOY_ROLLOUT_API_TEST_BINARY:-}

run_timed_rollout_test() {
  local minutes=$1
  shift
  if [[ $rollout_api_binary != /* || ! -f $rollout_api_binary || ! -x $rollout_api_binary ]]; then
    printf 'Expected an absolute path to an executable rollout API test binary: %s\n' "$rollout_api_binary" >&2
    return 1
  fi
  # Allow time for the test to print stacks and the wrapper to clean up.
  timeout --signal=TERM --kill-after=2m "$((minutes + 2))m" "$@"
}

run_named_rollout_api_tests() {
  local minutes=$1
  shift
  local -a command=(bash scripts/run_named_go_tests.sh --race --tags e2e
    --timeout "${minutes}m" --packages ./internal/handler/api "$@")
  if [[ -n $rollout_api_binary ]]; then
    run_timed_rollout_test "$minutes" "${command[@]}" --binary "$rollout_api_binary"
  else
    "${command[@]}"
  fi
}

run_rollout_api_tests() {
  local minutes=$1 selected=$2
  if [[ -n $rollout_api_binary ]]; then
    (
      wrapper="$PWD/scripts/go_test.sh"
      cd internal/handler/api
      run_timed_rollout_test "$minutes" bash "$wrapper" --binary "$rollout_api_binary" \
        -test.paniconexit0 -test.count=1 -test.timeout="${minutes}m" \
        -test.run "$selected" -test.skip 'BrowserE2E$'
    )
  else
    bash scripts/go_test.sh -tags=e2e -race -count=1 -timeout="${minutes}m" \
      -run "$selected" ./internal/handler/api
  fi
}

case ${1:?usage: ci_test_shard.sh SUITE} in
  rollout-contracts)
    bash "$0" rollout-contracts-1
    bash "$0" rollout-contracts-2
    bash "$0" rollout-contracts-3
    ;;
  rollout-contracts-1)
    make agent-rollout-gate
    ;;
  rollout-contracts-2)
    # Run the synchronous bulk fixtures once in Go coverage.
    bulk='RaisedArtifact(ByteAndMetadata|FileAndNode)Limits|TerraformReviewIgnoredStateAllocations|TerraformPreview(LargeSelectedValueAllocations|DepthAndAggregateBudget)'
    bash scripts/go_test.sh -race -count=1 -skip "^Test($bulk)$" ./internal/artifact
    # The coverage shards run the sequential API contracts.
    api_tests=(
      TestProjectUpdateAtomicAPIWebE2E
      TestTerminalRetryShutdownAPIWebE2E
      TestForeignKeyAdmissionRaceAPIWebE2E
      TestConcurrentLogDisconnectAPIWebE2E
    )
    required=$(IFS='|'; printf '%s' "${api_tests[*]}")
    run_named_rollout_api_tests 18 \
      --tests "$required" --require "$required"
    handler_tests=(
      TestUserUpdateAtomicAPIWebE2E
      TestRoleChangeRevocationAPIWebE2E
      TestReleaseCaptureConsistentAPIWebE2E
      TestLifecycleStageOrderAPIWebE2E
      TestLocalAdministrationAPIWebE2E
    )
    required=$(IFS='|'; printf '%s' "${handler_tests[*]}")
    bash scripts/run_named_go_tests.sh --race --tags e2e --timeout 25m \
      --packages ./internal/handler --tests "$required" --require "$required"
    ;;
  rollout-contracts-3)
    required='TestLifecycleReorderApprovalAPIWebE2E|TestLifecycleReorderAccessAPIWebE2E'
    api_tests=(
      'TestConfigured(RequestBody(APIWeb|Isolation)|PasswordCompatibility|ArtifactTimeoutsAPIWeb|ArtifactDownloadRemoteAPI|ArtifactSafety(APIWeb|RemoteAPI))E2E'
      'Test(PermissionGuidance(Deployment)?|UsersPhone|UsersDefaultRole|UsersFormAccessibility)APIWebE2E'
      "$required"
    )
    run_named_rollout_api_tests 13 \
      --tests "$(IFS='|'; printf '%s' "${api_tests[*]}")" \
      --require "$required"
    docker_tests=(
      'TestConfiguredStaging(CaptureAPIWeb|CapacityAPI|RemoteAPI|ApprovalResumeAPI)E2E'
      'TestConfigured(LogsAPIWeb|PendingLogsAPI)E2E'
      'TestEnvironmentQueue.*E2E'
      'TestDeploymentStepRetryAPIWebE2E'
    )
    selected=$(IFS='|'; printf '%s' "${docker_tests[*]}")
    DURPDEPLOY_CONTAINER_RUNTIME=docker \
      run_rollout_api_tests 15 "^($selected)$"
    ;;
  rollout-artifacts)
    # Repeat the asynchronous API paths with the race detector.
    artifact_tests=(
      TestArtifactGateApproveExactBytesE2E
      TestArtifactGateCancellationAcrossPublicationE2E
      TestArtifactGateCancellationAndAccessE2E
      TestArtifactGateDelayedNotificationE2E
      TestArtifactGateDispatchSurvivesDisconnectE2E
      TestArtifactGateEnvironmentQueueE2E
      TestArtifactGateImagePruneRetentionE2E
      TestArtifactGateMultipleReviewsE2E
      TestArtifactGateNoChangesAPIWebE2E
      TestArtifactGatePublicationAllowsWritesDuringPreparationE2E
      TestArtifactGatePublishingCancellationE2E
      TestArtifactGatePublishingRecoverySafetyE2E
      TestArtifactGateReadinessDuringCleanupE2E
      TestArtifactGateRestartConcurrentApprovalE2E
      TestArtifactGateScanAllowsConcurrentWritesE2E
      TestArtifactGateTerminalVerificationAndRerunE2E
    )
    required=$(IFS='|'; printf '%s' "${artifact_tests[*]}")
    DURPDEPLOY_CONTAINER_RUNTIME=docker \
      run_named_rollout_api_tests 20 --tests "$required" --require "$required"
    ;;
  rollout-verification)
    DURPDEPLOY_CONTAINER_RUNTIME=docker \
      run_rollout_api_tests 20 '^Test(Verification|Rollback).*E2E$'
    ;;
  browser-navigation)
    tests=(
      '^TestStaleFormBackBrowserE2E$'
      '^TestSwaggerTokensBrowserE2E$'
      '^TestStaticAssetsBrowserE2E$'
      '^Test(LoginDestination|LoginCrossOrigin|DeploymentNotes)BrowserE2E$'
      '^TestBrowserContextIsolationE2E$'
      '^TestScreenshotRenderingReadinessBrowserE2E$'
      '^TestVariableScopesBeforeDeploymentBrowserE2E$'
      '^Test(SwaggerInstance|SwaggerNavigation|ReleaseDeferredPackage|ReleaseRefreshConflictStaysOnPage|ReleaseCapture|ThemeStyles|PackageRepository|PackageRepositoryBack|BackNavigation|BackHistory|PageNavigation|PageNavigationExpiredSession|OIDCNavigation|FramingPolicy)BrowserE2E$'
      '^Test(DeploymentMobile|DeploymentListMobile|ResourceListMobile|HomeMobile|HomeRunningPoll|HomeChartTimer|SchedulePages|ScheduleTransitions|MainPagePattern)BrowserE2E$'
    )
    ;;
  browser-settings)
    tests=(
      '^TestDeploymentLogHistoryBrowserE2E$'
      '^TestConfiguredLogsBrowserE2E$'
      '^TestConfigured(RequestBody|ArtifactDownload|ArtifactSafety|DefaultTimeout|ExecutionLimits|ExecutionPrecision|StagingArchive)BrowserE2E$'
      '^TestSelfPasswordChange(MFAHandoff)?BrowserE2E$'
      '^TestSecurityRecoveryRegeneration(APIWeb|Browser)E2E$'
      '^Test(LifecycleVariables|LifecycleLiveScope|LifecyclePageNavigation|LifecycleStageOrder|NotificationCredentialForms|NotificationCardsViewer|NotificationValidationPreservesForm|NotificationRecipientValidation|SMTPPlaintextWarning)BrowserE2E$'
      '^TestAdminMetricsBrowserE2E$'
    )
    ;;
  browser-argocd)
    tests=(
      '^TestArgo.*BrowserE2E$'
      '^TestRunbookLogHistoryBrowserE2E$'
      # API coverage already runs the other ArgoCD tests.
      '^TestArgo(GrantReadRechecksBinding|LegacyGrantSaveRejectsReplacement)APIE2E$'
      '^TestArgo(ConnectionChangeDuringPreflight|StalePreflightCannotFinishSubmittedOperation)APIE2E$'
      '^TestArgoHelm(Package|ValueMappings)APIE2E$'
      '^TestArgoPackage(ConcurrentPreparation|RefreshDuringPreparation|RejectsConcurrentUpdate)APIE2E$'
      '^TestArgoPackageCancelWaitsForApplicationUpdateAPIE2E$'
      '^TestArgoPackageOwnedAppProjectUpdate(WaitsForWriteOnCancel|SerializesAdmissions|WithExistingNamespaces)APIE2E$'
    )
    ;;
  browser-resources)
    tests=(
      '^Test(Ansible.*|Credential.*|TemplateLibrary.*|ProjectGroups.*|ProjectTemplates.*|GitSteps)BrowserE2E$'
      '^Test(StepVariables|ReleaseProvenance|ProjectNames|PromotionGuidance|RunbookRetryVersion|RunbookHistoryPhone|ReleaseContent)BrowserE2E$'
      '^Test(VariableNames|VariableCancel|VariableGroupEdit|ReleaseDuplicateRecovery|ReleaseVariableGuidance|RerunInputs|StepFormActions|AuditIdentities|DeploymentStepSelectionAnsibleCheckModePreservation)BrowserE2E$'
      # Keep race coverage on asynchronous cancellation and concurrent requests.
      '^Test(AnsibleCancellationAPIE2E|ReleaseProvenance(IdempotencyAPIWeb|Execution)E2E)$'
    )
    # The API coverage shard exercises all backends. Keep SQLite in the race run.
    skip=(-test.skip '^TestReleaseProvenanceIdempotencyAPIWebE2E$/^(PostgreSQL|SQLServer)$')
    ;;
  browser-permissions)
    tests=(
      '^TestSharedEnvironment.*BrowserE2E$'
      '^TestGlobalVisibilityBrowserE2E$'
      '^TestSharedTemplateVisibilityBrowserE2E$'
      '^Test(APITokenTelemetry|UserUpdateAtomic|LastAdministrator|RoleChangeRevocation|ProjectPanelFailure|StepExecutionLimits|StepFields|PermissionGuidance(Deployment)?|UsersFormAccessibility|UsersDefaultRole|UsersPhone|ProjectStaleSave|ProjectMemberRoles|UserModalPermissionFeedback|MemberErrorFeedback|ProjectPanelScope|ProjectEditPage|ResourceCreateModal|ResourceEditModal|StepEditModal|StepAddModal|MobileFormFocus|RunbookEditor|AlpineEditForms|AlpineDialogs|RolePermissions)BrowserE2E$'
      '^TestRunbookDeletionBrowserE2E$'
      '^TestSecretExport(.*Browser|ConcurrentConsumption)E2E$'
      '^TestProjectTokens(ConcurrentScopeAudit|ConcurrentScopeEdit|BusyScopeEdit|StreamReauthorization)APIE2E$'
      '^Test(OpenLogStreamRevocation|StalledSMTPDelivery|NotificationDiagnostics|RunbookDeletionCleanup|BackupHealthRecovery)APIWebE2E$'
    )
    ;;
  browser-execution)
    tests=(
      '^TestQueuedCancellation(APIWeb|Browser)E2E$'
      '^TestDeploymentCancellation(Responses|WebReloadError)E2E$'
      '^Test(DeploymentStepLogs|DeploymentStepPanels|DeploymentStepLogsHistoricalQuiet|DeploymentStepSelection|TextLogExport|RunbookLogRevocation|DeploymentStagingFailure|LegacyRunbookStreamDrainsAfterTerminalBadge)BrowserE2E$'
      '^TestVerification(Rollback|Polling|CleanupRetry)BrowserE2E$'
      '^TestEnvironmentQueueBrowserE2E$'
      '^TestDeploymentStepRetry(Staging)?BrowserE2E$'
      '^Test(ArtifactGate.*|TerraformPlanColors)BrowserE2E$'
    )
    ;;
  browser-agents)
    build_commit=${CI_COMMIT_SHA:-$(git rev-parse HEAD)}
    build_info='TestBuildInfo(APIWeb|Browser)E2E'
    selected="$build_info|Test(AgentFleet|AgentDelete|DeploymentWaitingForAgents|AgentContainer)BrowserE2E"
    for version in v1.2.3+build.4 v0.0.0-dev.742+g0123456789ab; do
      bash scripts/go_test.sh -tags=e2e,agentbrowser -race -count=1 -timeout=10m \
        -ldflags "-X durpdeploy/internal/buildinfo.version=$version -X durpdeploy/internal/buildinfo.buildNumber=742 -X durpdeploy/internal/buildinfo.commit=$build_commit -X durpdeploy/internal/buildinfo.modified=false" \
        -v -run "^($selected)$" ./internal/handler/api
      selected=$build_info
    done
    ;;
  *) echo "Unknown CI test shard: $1" >&2; exit 2 ;;
esac

if ((${#tests[@]})); then
  selected=$(IFS='|'; printf '%s' "${tests[*]}")
  if [[ ${GITLAB_CI:-} == true ]]; then
    binary="$PWD/artifacts/browser-bin/api.test"
    if [[ ! -s $binary ]]; then
      printf 'Missing package browser test binary: %s\n' "$binary" >&2
      exit 1
    fi
    chmod u+x "$binary"
    (
      wrapper="$PWD/scripts/go_test.sh"
      cd internal/handler/api
      # Allow the test timeout to print stacks before stopping a wedged run.
      timeout --signal=TERM --kill-after=2m 22m \
        bash "$wrapper" --binary "$binary" \
        -test.paniconexit0 -test.count=1 -test.timeout=20m -test.v -test.run "$selected" "${skip[@]}"
    )
  else
    bash scripts/go_test.sh -tags=e2e,packagebrowser -race -count=1 \
      -timeout=20m -v -run "$selected" ./internal/handler/api
  fi
fi
printf 'CI_TIMING shard=%s seconds=%d\n' "$1" "$((SECONDS - started))"
