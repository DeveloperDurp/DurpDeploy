package cicontract

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestGoCoverageMergePreservesBlocksAndHits(t *testing.T) {
	const prefix = "mode: set\n"
	const first = "app/first.go:10.1,12.2 2 "
	const second = "app/first.go:15.1,16.2 1 "
	const third = "app/second.go:7.1,8.2 1 "
	path := t.TempDir()
	for _, tc := range []struct {
		name, other, want string
	}{
		{"merge", prefix + first + "1\n" + third + "0\n",
			prefix + first + "1\n" + second + "1\n" + third + "0\n"},
		{"repeated package blocks", prefix + third + "1\n" + third + "0\n",
			prefix + first + "0\n" + second + "1\n" + third + "1\n"},
		{"wrong mode", "mode: count\n" + first + "1\n", ""},
		{"different size", prefix + "app/first.go:10.1,12.2 1 1\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := filepath.Join(path, "source.out")
			other := filepath.Join(path, "other.out")
			if err := os.WriteFile(
				source, []byte(prefix+first+"0\n"+second+"1\n"), 0o600,
			); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(other, []byte(tc.other), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command(
				"awk",
				"-f",
				"../../scripts/ci_merge_coverage.awk",
				source,
				other,
			).CombinedOutput()
			if tc.want == "" {
				if err == nil {
					t.Fatalf("accepted malformed profile: %s", out)
				}
			} else if err != nil || string(out) != tc.want {
				t.Fatalf("merge got %q (%v), want %q", out, err, tc.want)
			}
		})
	}
}

func inventoryShardCommand(
	t *testing.T,
	shard, total, inventory, profile string,
) *exec.Cmd {
	t.Helper()
	path := fixtureCommand(t, "tests", `
[ "$#" = 2 ] && [ "$1" = -test.list ] && [ "$2" = . ] || exit 2
[ "$LIST_FAIL" != 1 ] || exit 9
printf '%s\n' "$TEST_INVENTORY"
`)
	cmd := exec.Command("bash", "../../scripts/ci_coverage_tests.sh",
		path+"/tests", shard, total, profile)
	cmd.Env = append(os.Environ(),
		"LIST_FAIL=0", "TEST_INVENTORY="+inventory)
	return cmd
}

func TestCoverageShardsSelectEveryCompiledEntryOnce(t *testing.T) {
	names := []string{
		"Test",
		"TestAlpha",
		"TestÜnicode",
		"Example",
		"ExampleAPI_case",
		"FuzzAPI",
	}
	counts := map[string]int{}
	for _, shard := range []string{"1", "2", "3", "4", "5"} {
		inventory := "noise\nBenchmarkIgnored\n" + strings.Join(
			names,
			"\n",
		) + "\nok package\n"
		output, err := inventoryShardCommand(
			t,
			shard,
			"5",
			inventory,
			"",
		).CombinedOutput()
		if err != nil {
			t.Fatalf("shard %s: %v: %s", shard, err, output)
		}
		for _, name := range strings.Fields(string(output)) {
			counts[name]++
		}
	}
	if len(counts) != len(names) {
		t.Fatalf("unexpected inventory: %v", counts)
	}
	for _, name := range names {
		if counts[name] != 1 {
			t.Fatalf("%s selected %d times", name, counts[name])
		}
	}
}

func TestHandlerShardsKeepDatabaseFixturesTogether(t *testing.T) {
	database := []string{
		"TestLifecycleStageOrderAPIWebE2E",
		"TestLocalAdministrationAPIWebE2E",
		"TestPasswordLoginRevocationParity",
		"TestProjectUpdateLifecyclePermissionRace",
		"TestReleaseAtomicGitImportBackendParityE2E",
		"TestReleaseCaptureConsistentAPIWebE2E",
		"TestRoleChangeRevocationAPIWebE2E",
		"TestSecurityRecoveryBackendParity",
		"TestUserUpdateAtomicAPIWebE2E",
		"TestSQLServerConcurrentPollCapacityThroughAPI",
		"TestSQLServerPollRecoversRolledBackClaimThroughAPI",
	}
	// Without the database rule, the Git import test must land on shard 2.
	names := append(slices.Clone(database),
		"TestAlpha", "TestBravo", "TestCharlie", "Example", "FuzzHandler")
	inventory := strings.Join(names, "\n")
	var got []string
	for _, shard := range []string{"1", "2"} {
		cmd := inventoryShardCommand(t, shard, "2", inventory, "handlers")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("handler shard %s: %v: %s", shard, err, output)
		}
		for _, name := range strings.Fields(string(output)) {
			if shard == "2" && slices.Contains(database, name) {
				t.Errorf("second shard runs %s", name)
			}
			got = append(got, name)
		}
	}
	slices.Sort(got)
	slices.Sort(names)
	if !slices.Equal(got, names) {
		t.Fatalf("got %v, want %v", got, names)
	}
}

func TestMigrationShardsSeparateEngineSpecificSuites(t *testing.T) {
	pgOnly := []string{
		"TestPostgres_MigrationsRun",
		"TestSQLite_OIDCMigrationRollsBackAndReapplies",
	}
	mssqlOnly := []string{
		"TestSQLServer_MigrationsAndQueries",
		"TestMSSQL_MFASchemaParity",
	}
	shared := []string{
		"TestArgoCDInstanceMigration",
		"TestRemoteAgentMSSQLSchema",
	}
	names := slices.Concat(pgOnly, mssqlOnly, shared)
	inventory := strings.Join(names, "\n")
	want := [][]string{
		slices.Concat(pgOnly, shared),
		slices.Concat(mssqlOnly, shared),
	}
	for index, shard := range []string{"1", "2"} {
		cmd := inventoryShardCommand(t, shard, "2", inventory, "migrations")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("migration shard %s: %v: %s", shard, err, output)
		}
		got := strings.Fields(string(output))
		slices.Sort(got)
		slices.Sort(want[index])
		if !slices.Equal(got, want[index]) {
			t.Fatalf("shard %s: got %v, want %v", shard, got, want[index])
		}
	}
}

func TestRepositoryShardsSeparateEngineSpecificSuites(t *testing.T) {
	pgOnly := []string{
		"TestPostgres_RepositoryWithTx",
		"TestSQLiteQueueMaintenanceReservesWriterOnEmptyQueue",
	}
	mssqlOnly := []string{
		"TestPollRetriesRolledBackSQLServerClaims",
		"TestEnvironmentQueueSQLServerPayloadRevocationLocks",
	}
	shared := []string{
		"TestRepositoryDatabaseIsolation",
		"TestSecretExportDatabaseParity",
	}
	names := slices.Concat(pgOnly, mssqlOnly, shared)
	inventory := strings.Join(names, "\n")
	want := [][]string{
		slices.Concat(pgOnly, shared),
		slices.Concat(mssqlOnly, shared),
	}
	for index, shard := range []string{"1", "2"} {
		cmd := inventoryShardCommand(t, shard, "2", inventory, "repository")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("repository shard %s: %v: %s", shard, err, output)
		}
		got := strings.Fields(string(output))
		slices.Sort(got)
		slices.Sort(want[index])
		if !slices.Equal(got, want[index]) {
			t.Fatalf("shard %s: got %v, want %v", shard, got, want[index])
		}
	}
}

func TestFullAPICoverageMovesOnlyTheLongCases(t *testing.T) {
	pinned := map[string]int{
		"TestArtifactGateEnvironmentQueueE2E":                  1,
		"TestArtifactGateHistoricalIdentitySecretRedactionE2E": 1,
		"TestArtifactGateTerminalVerificationAndRerunE2E":      1,
		"TestArtifactSourceReplacementE2E":                     1,
		"TestCredentialRotationAllReleasesAPIE2E":              1,
		"TestSecretCanaryInterpretersAPIWebE2E":                1,
		"TestStalledSMTPDeliveryAPIWebE2E":                     1,
		"TestTemplateLibraryLanguageContainerE2E":              1,
		"TestAnsibleCancellationAPIE2E":                        2,
		"TestAnsibleCompositionAPIE2E":                         2,
		"TestAnsibleLegacyCheckModeAPIE2E":                     2,
		"TestAnsibleLocalAPIE2E":                               2,
		"TestAnsibleLocalPackageHandoffAPIE2E":                 2,
		"TestAnsibleLocalRetryAPIE2E":                          2,
		"TestAnsibleLocalURICheckModeAPIE2E":                   2,
		"TestAnsibleMultiFileGitBundleLocalAndSSHE2E":          2,
		"TestConfiguredStagingApprovalResumeAPIE2E":            2,
		"TestAdminMetricsParityAcrossBackendsAPIE2E":           3,
		"TestAdminStatsCountsAPIE2E":                           3,
		"TestGitRunbooksParityAPIWebE2E":                       3,
		"TestGitStepCheckInFlightCoalescesAPIE2E":              3,
		"TestLifecycleReorderApprovalAPIWebE2E":                3,
		"TestNotificationDiagnosticsAPIWebE2E":                 3,
		"TestOpenLogStreamRevocationAPIWebE2E":                 3,
		"TestProjectTokensExecutionAPIE2E":                     3,
		"TestProjectTokensPostgresSerializationAPIE2E":         3,
		"TestProjectTokensStreamReauthorizationAPIE2E":         3,
		"TestReleaseDeferredPackageAPIWebE2E":                  3,
		"TestReleaseProvenanceIdempotencyAPIWebE2E":            3,
		"TestReleaseProvenanceProjectDefaultAPIE2E":            3,
		"TestTemplateLibrarySQLServerCaseConflictE2E":          3,
		"TestArtifactGateApproveExactBytesE2E":                 4,
		"TestArtifactGateCaptureFailureLogsE2E":                4,
		"TestArtifactGateImagePruneRetentionE2E":               4,
		"TestArtifactGateLargeTerraformReviewE2E":              4,
		"TestArtifactGateScanAllowsConcurrentWritesE2E":        4,
		"TestConfiguredArtifactDownloadAPIWebE2E":              4,
		"TestConfiguredContainerPIDsAPIE2E":                    4,
		"TestConfiguredDefaultTimeoutAPIE2E":                   4,
		"TestVerificationHTTPHostnameCredentialE2E":            4,
		"TestVerificationHTTPMultilineQueryNameE2E":            4,
		"TestArtifactGateNoChangesAPIWebE2E":                   5,
		"TestArtifactGateRestartConcurrentApprovalE2E":         5,
		"TestArtifactGateTerraformNetworkE2E":                  5,
		"TestArtifactsAPIWebContainerE2E":                      5,
		"TestConfiguredContainerResourcesAPIE2E":               5,
		"TestDemoProxyHeadersAPIWebE2E":                        5,
		"TestLoginCrossOriginAPIWebE2E":                        5,
		"TestProxyBodyAPIWebE2E":                               5,
		"TestTemplateLibraryDownloadDirectoryE2E":              5,
		"TestTemplateLibraryTerraformE2E":                      5,
		"TestAnsibleAPIE2E":                                    6,
		"TestAnsibleRunbookCheckModeAPIE2E":                    6,
		"TestArgoPackagePreflightDeadlineReleasesQueueAPIE2E":  6,
		"TestArtifactGateMultipleReviewsE2E":                   6,
		"TestConfiguredArtifactApprovalResumeAPIE2E":           6,
		"TestConfiguredArtifactTimeoutsAPIWebE2E":              6,
		"TestVerificationAPIWebContainerE2E":                   6,
	}
	names := []string{
		"ExampleAPI", "FuzzAPI", "TestAPIA", "TestAPIB", "TestAPIC",
		"TestAPID", "TestAPIE", "TestAPIF", "TestAPIG", "TestAPIH",
		"TestLifecycleVariablesAPIWebE2E", "TestRollbackAPIWebContainerE2E",
		// These cases use round-robin assignment even with six shards.
		"TestConfiguredStagingCapacityAPIE2E",
		"TestDeploymentStepResourcesE2E",
		"TestVerificationEncryptedTargetsE2E",
	}
	for name := range pinned {
		names = append(names, name)
	}
	inventory := strings.Join(names, "\n")
	slices.Sort(names)
	for _, total := range []int{2, 6} {
		for shard := 1; shard <= total; shard++ {
			var want []string
			for index, name := range names {
				assigned := index%total + 1
				if override, ok := pinned[name]; total == 6 && ok {
					assigned = override
				}
				if assigned == shard {
					want = append(want, name)
				}
			}
			profiles := []string{"api"}
			if total == 6 {
				profiles = []string{"api-pinned", "api-rest"}
			}
			var got []string
			for _, profile := range profiles {
				cmd := inventoryShardCommand(t, strconv.Itoa(shard),
					strconv.Itoa(total), inventory, profile)
				output, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%s: %v: %s", profile, err, output)
				}
				for _, name := range strings.Fields(string(output)) {
					_, fixed := pinned[name]
					if total == 6 && fixed != (profile == "api-pinned") {
						t.Fatalf("%s ran in %s", name, profile)
					}
					got = append(got, name)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Fatalf(
					"%d of %d: got %v, want %v",
					shard,
					total,
					got,
					want,
				)
			}
		}
	}
}

func TestCoverageShardsRejectFailedOrEmptyInventories(t *testing.T) {
	for _, fixture := range []struct{ shard, total, inventory, fail string }{
		{"unknown", "2", "", "0"}, {"3", "2", "TestOnly", "0"},
		{"1", "0", "TestOnly", "0"}, {"1", "2", "noise", "0"},
		{"2", "2", "TestOnly", "0"}, {"1", "2", "TestPartial", "1"},
		{"1", "2", "TestDuplicate\nTestDuplicate", "0"},
	} {
		cmd := inventoryShardCommand(
			t,
			fixture.shard,
			fixture.total,
			fixture.inventory,
			"",
		)
		cmd.Env = append(cmd.Env, "LIST_FAIL="+fixture.fail)
		if output, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("accepted failed inventory: %s", output)
		}
	}
}

func TestEveryPackageAndArtifactShardIsScheduled(t *testing.T) {
	jobs := pipeline(t)
	argo := jobs["package-browser-argocd"]
	if argo.Variables["BROWSER_SHARD"] != "argocd" ||
		len(argo.Parallel.Matrix) != 0 {
		t.Fatal("run the ArgoCD browser shard once in its own job")
	}
	for _, fixture := range []struct {
		job, variable string
		want          []string
	}{
		{"coverage-api", "COVERAGE_SHARD", []string{
			"api-2", "api-4", "api-6",
		}},
		{"coverage-api-no-ansible", "COVERAGE_SHARD", []string{
			"api-1", "api-3", "api-5",
		}},
		{"coverage", "COVERAGE_SHARD", []string{"core"}},
		{"backup-restore-native", "DURPDEPLOY_RESTORE_BACKEND", []string{
			"mssql", "postgres",
		}},
		{"backup-restore", "DURPDEPLOY_RESTORE_BACKEND", []string{
			"sqlite",
		}},
		{"coverage-server", "COVERAGE_SHARD", []string{"core-server"}},
		{"coverage-migrations", "COVERAGE_SHARD", []string{"migrations"}},
		{"coverage-handlers", "COVERAGE_SHARD", []string{
			"handlers", "handlers-2",
		}},
		{"coverage-repository", "COVERAGE_SHARD", []string{"repository"}},
		{"package-browser", "BROWSER_SHARD", []string{
			"execution", "navigation", "permissions", "settings",
		}},
		{"agent-rollout", "ROLLOUT_SHARD", []string{
			"contracts-3", "artifacts", "verification",
		}},
		{"agent-rollout-handler", "ROLLOUT_SHARD", []string{"contracts-2"}},
		{"artifact-stress", "STRESS_CASE", []string{
			"capacity", "crash-recovery",
		}},
		{"agent-container-podman", "PODMAN_SHARD", []string{
			"capacity", "staging",
		}},
		{"agent-container-podman-contracts", "PODMAN_SHARD", []string{
			"contracts",
		}},
	} {
		var actual []string
		for _, entry := range jobs[fixture.job].Parallel.Matrix {
			actual = append(actual, entry[fixture.variable]...)
		}
		slices.Sort(actual)
		slices.Sort(fixture.want)
		if !slices.Equal(actual, fixture.want) {
			t.Fatalf(
				"%s scheduled shards %v, want %v",
				fixture.job,
				actual,
				fixture.want,
			)
		}
	}
}
