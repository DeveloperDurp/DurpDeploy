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

func TestFullAPICoverageMovesOnlyTheLongCases(t *testing.T) {
	pinned := map[string]int{
		"TestArtifactGateEnvironmentQueueE2E":           1,
		"TestArtifactSourceReplacementE2E":              1,
		"TestStalledSMTPDeliveryAPIWebE2E":              1,
		"TestAnsibleCompositionAPIE2E":                  2,
		"TestConfiguredDefaultTimeoutAPIE2E":            2,
		"TestProjectTokensStreamReauthorizationAPIE2E":  2,
		"TestAdminStatsCountsAPIE2E":                    3,
		"TestAnsibleRunbookCheckModeAPIE2E":             3,
		"TestProjectTokensPostgresSerializationAPIE2E":  3,
		"TestReleaseProvenanceIdempotencyAPIWebE2E":     3,
		"TestReleaseProvenanceProjectDefaultAPIE2E":     3,
		"TestTemplateLibrarySQLServerCaseConflictE2E":   3,
		"TestAnsibleCancellationAPIE2E":                 4,
		"TestAnsibleLocalAPIE2E":                        4,
		"TestAnsibleLocalRetryAPIE2E":                   4,
		"TestArtifactGateApproveExactBytesE2E":          4,
		"TestArtifactGateImagePruneRetentionE2E":        4,
		"TestArtifactGateScanAllowsConcurrentWritesE2E": 4,
		"TestConfiguredArtifactDownloadAPIWebE2E":       4,
		"TestConfiguredContainerPIDsAPIE2E":             4,
		"TestConfiguredStagingApprovalResumeAPIE2E":     4,
		"TestAnsibleLegacyCheckModeAPIE2E":              5,
		"TestArtifactGateRestartConcurrentApprovalE2E":  5,
		"TestOpenLogStreamRevocationAPIWebE2E":          5,
		"TestAnsibleAPIE2E":                             6,
		"TestArtifactGateMultipleReviewsE2E":            6,
		"TestArtifactGateTerraformNetworkE2E":           6,
	}
	names := []string{
		"ExampleAPI", "FuzzAPI", "TestAPIA", "TestAPIB", "TestAPIC",
		"TestAPID", "TestAPIE", "TestAPIF", "TestAPIG", "TestAPIH",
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
			cmd := inventoryShardCommand(
				t, strconv.Itoa(shard), strconv.Itoa(total), inventory, "api",
			)
			output, err := cmd.CombinedOutput()
			if err != nil ||
				!slices.Equal(strings.Fields(string(output)), want) {
				t.Fatalf(
					"%d of %d: got %q (%v), want %v",
					shard,
					total,
					output,
					err,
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
	for _, fixture := range []struct {
		job, variable string
		want          []string
	}{
		{"coverage-api", "COVERAGE_SHARD", []string{
			"api-1", "api-2", "api-3", "api-4", "api-5", "api-6",
		}},
		{"coverage", "COVERAGE_SHARD", []string{
			"core", "core-server",
		}},
		{"coverage-migrations", "COVERAGE_SHARD", []string{"migrations"}},
		{"coverage-handlers", "COVERAGE_SHARD", []string{
			"handlers", "handlers-2",
		}},
		{"coverage-repository", "COVERAGE_SHARD", []string{
			"repository", "repository-2",
		}},
		{"package-browser", "BROWSER_SHARD", []string{
			"argocd", "execution", "navigation", "permissions", "settings",
		}},
		{"agent-rollout", "ROLLOUT_SHARD", []string{
			"contracts-2", "contracts-3", "artifacts", "verification",
		}},
		{"artifact-stress", "STRESS_CASE", []string{
			"capacity", "crash-recovery",
		}},
		{"agent-container-podman", "PODMAN_SHARD", []string{
			"contracts", "capacity", "staging",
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
