package cicontract

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func fixtureCommand(t *testing.T, name, body string) string {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, name),
		[]byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestAgentCIContractFollowsDispatcher(t *testing.T) {
	cmd := exec.Command("bash", "scripts/check-agent-ci-contract_test.sh")
	cmd.Dir = "../.."
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
}

func TestCoveragePartitionsEveryPackageOnce(t *testing.T) {
	t.Setenv("CI_COVERAGE_FULL", "true")
	checkPackagePartition(
		t,
		"ci_coverage_packages.sh",
		[]string{
			"api",
			"handlers",
			"repository",
			"migrations",
			"core",
			"core-server",
		},
	)
	t.Setenv("CI_COVERAGE_FULL", "false")
	checkPackagePartition(t, "ci_coverage_packages.sh",
		[]string{"api", "handlers", "repository", "migrations", "core"})
}

func TestCoverageIncludesEveryDefaultTestFile(t *testing.T) {
	files := func(tags string) map[string]bool {
		t.Helper()
		cmd := exec.Command("go", "list",
			"-json=ImportPath,TestGoFiles,XTestGoFiles", "-tags="+tags, "./...")
		cmd.Dir = "../.."
		output, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(strings.NewReader(string(output)))
		result := map[string]bool{}
		for {
			var pkg struct {
				ImportPath                string
				TestGoFiles, XTestGoFiles []string
			}
			if err := decoder.Decode(&pkg); err == io.EOF {
				break
			} else if err != nil {
				t.Fatal(err)
			}
			for _, file := range append(pkg.TestGoFiles, pkg.XTestGoFiles...) {
				result[pkg.ImportPath+"/"+file] = true
			}
		}
		return result
	}
	coverage := files("e2e")
	defaults := files("")
	if len(defaults) == 0 {
		t.Fatal("default test inventory is empty")
	}
	for file := range defaults {
		if !coverage[file] {
			t.Errorf("coverage suite omits default test file %s", file)
		}
	}
}

func checkPackagePartition(t *testing.T, script string, shards []string) {
	t.Helper()
	packages := []string{
		"durpdeploy/internal/handler/api",
		"durpdeploy/internal/handler",
		"durpdeploy/internal/agentserver",
		"durpdeploy/internal/repository",
		"durpdeploy/internal/migrate",
		"durpdeploy/cmd/server",
		"durpdeploy/internal/dispatch",
		"durpdeploy/internal/runner",
		"durpdeploy/internal/newpackage",
	}
	path := fixtureCommand(t, "go", `
if [ "$GO_LIST_FAIL" = 1 ]; then exit 9; fi
printf '%s\n' "$CI_TEST_PACKAGES"
`)
	seen := map[string]int{}
	for _, shard := range shards {
		output, err := packageShardCommand(
			path,
			script,
			shard,
			packages,
			"0",
		).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", shard, err, output)
		}
		for _, name := range strings.Fields(string(output)) {
			seen[name]++
		}
	}
	for _, name := range packages {
		if seen[name] != 1 {
			t.Errorf("%s selected %d times", name, seen[name])
		}
	}
	if len(seen) != len(packages) {
		t.Fatalf("unexpected package inventory: %v", seen)
	}
	for _, shard := range []string{"unknown", "core"} {
		cmd := packageShardCommand(path, script, shard, packages, "1")
		if output, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("%s accepted failed selection: %s", shard, output)
		}
	}
}

func packageShardCommand(
	path, script, shard string,
	packages []string,
	fail string,
) *exec.Cmd {
	cmd := exec.Command("bash", "../../scripts/"+script, shard)
	cmd.Env = append(os.Environ(), "PATH="+path+":"+os.Getenv("PATH"),
		"GO_LIST_FAIL="+fail, "CI_TEST_PACKAGES="+strings.Join(packages, "\n"))
	return cmd
}

func TestTestShardsPropagateFailure(t *testing.T) {
	path := fixtureCommand(t, "bash", "exit 9\n")
	path = fixtureCommand(t, "make", "exit 9\n") + ":" + path
	for _, shard := range []string{
		"rollout-contracts", "rollout-contracts-1", "rollout-contracts-2",
		"rollout-contracts-3", "rollout-artifacts", "rollout-verification",
		"browser-navigation", "browser-settings", "browser-resources",
		"browser-permissions", "browser-execution", "browser-agents",
		"browser-argocd", "unknown",
	} {
		cmd := exec.Command("bash", "../../scripts/ci_test_shard.sh", shard)
		cmd.Env = append(os.Environ(),
			"PATH="+path+":"+os.Getenv("PATH"), "GITLAB_CI=false")
		output, err := cmd.CombinedOutput()
		want := 9
		if shard == "unknown" {
			want = 2
		}
		if exit, ok := err.(*exec.ExitError); !ok ||
			exit.ExitCode() != want {
			t.Fatalf("%s: exit=%v want=%d: %s", shard, err, want, output)
		}
	}
}

func TestBrowserShardRunsCompiledBinaryInPackageDirectory(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "internal", "handler", "api")
	binary := filepath.Join(dir, "artifacts", "browser-bin", "api.test")
	for _, path := range []string{pkg, filepath.Dir(binary)} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	script, err := filepath.Abs("../../scripts/ci_test_shard.sh")
	if err != nil {
		t.Fatal(err)
	}
	path := fixtureCommand(
		t,
		"timeout",
		`printf '%s\n' "$PWD" "$@" > "$STATE/$$"`,
	)
	state := t.TempDir()
	run := func() ([]byte, error) {
		cmd := exec.Command("bash", script, "browser-settings")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"PATH="+path+":"+os.Getenv("PATH"), "GITLAB_CI=true",
			"STATE="+state)
		return cmd.CombinedOutput()
	}
	if output, err := run(); err == nil ||
		!strings.Contains(
			string(output),
			"Missing package browser test binary",
		) {
		t.Fatalf("missing binary accepted: %v: %s", err, output)
	}
	if err := os.WriteFile(binary, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := run()
	if err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	info, err := os.Stat(binary)
	if err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("binary is not executable: %v", err)
	}
	prefix := []string{
		pkg, "--signal=TERM", "--kill-after=2m", "22m", "bash",
		filepath.Join(dir, "scripts", "go_test.sh"), "--binary", binary,
		"-test.paniconexit0", "-test.count=1", "-test.timeout=20m",
		"-test.v", "-test.run",
	}
	checkSettingsShardCalls(t, state, prefix)
}

func checkSettingsShardCalls(t *testing.T, state string, prefix []string) {
	t.Helper()
	calls, err := os.ReadDir(state)
	if err != nil || len(calls) != 2 {
		t.Fatalf("want two test processes, got %d: %v", len(calls), err)
	}
	var selected []string
	for _, call := range calls {
		data, err := os.ReadFile(filepath.Join(state, call.Name()))
		if err != nil {
			t.Fatal(err)
		}
		args := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(args) != len(prefix)+1 ||
			!slices.Equal(args[:len(prefix)], prefix) {
			t.Fatalf("unexpected compiled-browser invocation: %q", args)
		}
		filter := regexp.MustCompile(args[len(prefix)])
		const recovery = "TestSecurityRecoveryRegeneration"
		browser := filter.MatchString(recovery + "BrowserE2E")
		api := filter.MatchString(recovery + "APIWebE2E")
		switch {
		case browser && !api &&
			filter.MatchString("TestSelfPasswordChangeBrowserE2E"):
			selected = append(selected, "browser")
		case api && !browser &&
			filter.MatchString("TestStalledSMTPDeliveryAPIWebE2E"):
			selected = append(selected, "api")
		}
	}
	slices.Sort(selected)
	if !slices.Equal(selected, []string{"api", "browser"}) {
		t.Fatalf("unexpected settings groups: %q", selected)
	}
}

func TestRolloutContractsWaitForBothGroups(t *testing.T) {
	path := fixtureCommand(t, "timeout", `
set -eu
case "$*" in
  *" --require TestLifecycleReorderApprovalAPIWebE2E|"*) name=api; other=docker ;;
  *" -test.run "*"TestConfiguredStaging"*) name=docker; other=api ;;
  *) exit 8 ;;
esac
touch "$STATE/$name"
for _ in $(seq 1 200); do
  [ ! -e "$STATE/$other" ] || break
  sleep .01
done
[ -e "$STATE/$other" ] || exit 8
if [ "$name" = "$FAULT" ]; then exit 9; fi
`)
	for _, fault := range []string{"none", "api", "docker"} {
		cmd := exec.Command(
			"bash", "scripts/ci_test_shard.sh", "rollout-contracts-3",
		)
		cmd.Dir = "../.."
		cmd.Env = append(os.Environ(), "PATH="+path+":"+os.Getenv("PATH"),
			"STATE="+t.TempDir(), "FAULT="+fault, "GITLAB_CI=true",
			"DURPDEPLOY_ROLLOUT_API_TEST_BINARY=/bin/true")
		out, err := cmd.CombinedOutput()
		want := 9
		if fault == "none" {
			want = 0
		}
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != want {
			t.Fatalf("fault=%s: %v: %s", fault, err, out)
		}
	}
}

func TestRolloutContractsPreserveEveryCommandAndFlag(t *testing.T) {
	t.Setenv("DURPDEPLOY_CONTAINER_URL", "")
	// Keep the grouped race checks and their required-test assertions.
	data, err := os.ReadFile("testdata/rollout_contract_commands.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	for decoder.More() {
		var call struct {
			Command string
			Args    []string
			Runtime string
		}
		if err := decoder.Decode(&call); err != nil {
			t.Fatal(err)
		}
		want = append(want, fmt.Sprintf("%s %s|runtime=%s",
			call.Command, strings.Join(call.Args, " "), call.Runtime))
	}
	if len(want) != 6 {
		t.Fatalf("contract inventory has %d commands", len(want))
	}
	body := `printf '%s %s|runtime=%s\n' "${0##*/}" "$*" "${DURPDEPLOY_CONTAINER_RUNTIME:-}" >> "$FIXTURE_COMMANDS"`
	path := fixtureCommand(
		t,
		"bash",
		body,
	) + ":" + fixtureCommand(
		t,
		"make",
		body,
	)
	commands := filepath.Join(t.TempDir(), "commands")
	jobs := pipeline(t)
	gate := jobs["agent-rollout-gate"]
	gateCommands := []string{
		"make ci-coverage-database",
		"bash scripts/ci_test_shard.sh rollout-contracts-1",
	}
	if gate.allowsFailure() || !gate.needs("lint") ||
		gate.needs("browser-test-binary") ||
		!slices.Equal(gate.Script, gateCommands) {
		t.Fatal("prepare database images before running the rollout gate")
	}
	shards := []string{"contracts-1"}
	for _, name := range []string{"agent-rollout-handler", "agent-rollout"} {
		j := jobs[name]
		if j.allowsFailure() || !j.needs("lint") ||
			!slices.Equal(j.Script, jobs["agent-rollout"].Script) {
			t.Fatalf("%s must run the blocking rollout commands", name)
		}
		shards = append(shards, j.Parallel.Matrix[0]["ROLLOUT_SHARD"]...)
	}
	count := 0
	for _, shard := range shards {
		if !strings.HasPrefix(shard, "contracts-") {
			continue
		}
		count++
		cmd := exec.Command(
			"bash",
			"../../scripts/ci_test_shard.sh",
			"rollout-"+shard,
		)
		cmd.Env = append(os.Environ(), "PATH="+path+":"+os.Getenv("PATH"),
			"FIXTURE_COMMANDS="+commands, "DURPDEPLOY_CONTAINER_RUNTIME=")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", shard, err, output)
		}
	}
	if count != 3 {
		t.Fatalf("want three contract groups, got %d", count)
	}
	data, err = os.ReadFile(commands)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("contract commands changed:\ngot %q\nwant %q", got, want)
	}
}

func TestRolloutHandlerRequiresSetupAndRaceChecks(t *testing.T) {
	const worker = `
case "$*" in
  "ci-coverage-database") name=setup ;;
  *" ./internal/artifact") name=artifact ;;
  *" ./internal/handler/api "*) name=api ;;
  *" ./internal/handler "*) name=handler ;;
  *) exit 8 ;;
esac
echo "$name"
if [ "$name" = "$FAULT" ]; then exit 9; fi
`
	path := fixtureCommand(t, "make", worker) + ":" +
		fixtureCommand(t, "bash", worker)
	for _, fault := range []string{"none", "setup", "artifact", "api"} {
		cmd := exec.Command("bash", "../../scripts/ci_test_shard.sh",
			"rollout-contracts-2")
		cmd.Env = append(os.Environ(), "GITLAB_CI=true", "FAULT="+fault,
			"PATH="+path+":"+os.Getenv("PATH"),
			"DURPDEPLOY_ROLLOUT_API_TEST_BINARY=/bin/true")
		out, err := cmd.CombinedOutput()
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		want := 9
		if fault == "none" {
			want = 0
		}
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != want ||
			len(lines) < 3 || slices.Contains(lines, "handler") != (want == 0) {
			t.Fatalf("fault=%s: %v: %s", fault, err, out)
		}
		slices.Sort(lines[:3])
		if strings.Join(lines[:3], " ") != "api artifact setup" {
			t.Fatalf("fault=%s: unexpected rollout order: %s", fault, out)
		}
	}
}

func TestSonarRequiresEveryCoverageReport(t *testing.T) {
	jobs := pipeline(t)
	script := strings.Join(jobs["sonarcloud"].Script, "\n")
	path := fixtureCommand(t, "sonar-scanner", `
printf '%s\n' "$@" > "$SCANNER_ARGS"
for arg; do
  case "$arg" in
    -Dsonar.go.coverage.reportPaths=*)
      cat -- "${arg#*=}" > "$SCANNER_ARGS.profile"
      ;;
  esac
done
`)
	for _, mode := range []struct{ source, full string }{
		{"push", "false"}, {"merge_request_event", "false"},
		{"merge_request_event", "true"},
	} {
		shards := coverageFixtureShards(t, jobs, mode.full == "true")
		for _, missing := range append([]string{""}, shards...) {
			t.Run(
				mode.source+"/full="+mode.full+"/missing="+missing,
				func(t *testing.T) {
					dir := t.TempDir()
					coverageReportFixture(t, dir, shards, missing)
					args := filepath.Join(dir, "scanner-args")
					cmd := exec.Command(
						"bash",
						"-euo",
						"pipefail",
						"-c",
						script,
					)
					cmd.Dir = dir
					cmd.Env = append(
						metadataEnvironment(),
						"PATH="+path+":"+os.Getenv("PATH"),
						"SCANNER_ARGS="+args,
						"TMPDIR=.",
						"SONAR_TOKEN=cicontract-fixture",
						"CI_PIPELINE_SOURCE="+mode.source,
						"CI_COVERAGE_FULL="+mode.full,
						"CI_COMMIT_BRANCH=main",
						"CI_MERGE_REQUEST_IID=64",
						"CI_MERGE_REQUEST_SOURCE_BRANCH_NAME=improvement/gitlab-ci",
						"CI_MERGE_REQUEST_TARGET_BRANCH_NAME=main",
					)
					output, err := cmd.CombinedOutput()
					checkSonarReportResult(
						t,
						missing,
						args,
						output,
						err,
						shards,
					)
					if missing == "" {
						checkSonarAnalysisMode(t, mode.source, args)
					}
				},
			)
		}
	}
}

func checkSonarAnalysisMode(t *testing.T, source, args string) {
	t.Helper()
	data, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	arguments := strings.Split(strings.TrimSpace(string(data)), "\n")
	want := []string{"-Dsonar.branch.name=main"}
	forbidden := "sonar.pullrequest."
	if source == "merge_request_event" {
		want = []string{
			"-Dsonar.pullrequest.key=gitlab-64",
			"-Dsonar.pullrequest.branch=improvement/gitlab-ci",
			"-Dsonar.pullrequest.base=main",
		}
		forbidden = "sonar.branch.name"
	}
	for _, argument := range want {
		if !slices.Contains(arguments, argument) {
			t.Errorf("missing %s: %s", argument, data)
		}
	}
	if strings.Contains(string(data), forbidden) {
		t.Fatalf("unexpected %s: %s", forbidden, data)
	}
}

func coverageReportFixture(
	t *testing.T,
	dir string,
	shards []string,
	missing string,
) {
	t.Helper()
	coverage := filepath.Join(dir, "artifacts", "coverage")
	if err := os.MkdirAll(coverage, 0o700); err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile("../../scripts/ci_merge_coverage.awk")
	if err != nil {
		t.Fatal(err)
	}
	scripts := filepath.Join(dir, "scripts")
	if err := os.MkdirAll(scripts, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(scripts, "ci_merge_coverage.awk"), program, 0o600,
	); err != nil {
		t.Fatal(err)
	}
	for _, shard := range shards {
		if shard == missing {
			continue
		}
		if err := os.WriteFile(filepath.Join(coverage, shard+".out"),
			[]byte("mode: set\n"+coverageFixtureBlock(shard)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(coverage, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(coverage, 0o700); err != nil {
			t.Error(err)
		}
	})
}

func coverageFixtureBlock(shard string) string {
	return "durpdeploy/fixture/" + shard + ".go:1.1,2.2 1 1\n"
}

func checkSonarReportResult(
	t *testing.T,
	missing, args string,
	output []byte,
	runErr error,
	shards []string,
) {
	t.Helper()
	if missing != "" {
		if runErr == nil {
			t.Fatalf("missing %s was accepted: %s", missing, output)
		}
		if _, err := os.Stat(args); !os.IsNotExist(err) {
			t.Fatal("scanner ran with missing coverage")
		}
		return
	}
	if runErr != nil {
		t.Fatalf("%v: %s", runErr, output)
	}
	data, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "-Dsonar.qualitygate.wait=true") {
		t.Fatal("scanner does not wait for its quality gate")
	}
	const coverageOption = "-Dsonar.go.coverage.reportPaths="
	var profiles []string
	for _, arg := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.HasPrefix(arg, coverageOption) {
			profiles = append(profiles, strings.TrimPrefix(arg, coverageOption))
		}
	}
	if len(profiles) != 1 {
		t.Fatalf("scanner received %d coverage options", len(profiles))
	}
	scratch, err := filepath.EvalSymlinks(filepath.Dir(args))
	if err != nil {
		t.Fatal(err)
	}
	merged := profiles[0]
	if !filepath.IsAbs(merged) || filepath.Dir(merged) != scratch {
		t.Fatalf("scanner received unexpected coverage path %q", merged)
	}
	if _, err := os.Stat(merged); !os.IsNotExist(err) {
		t.Fatalf("temporary coverage profile was not removed: %v", err)
	}
	profile, err := os.ReadFile(args + ".profile")
	if err != nil {
		t.Fatal(err)
	}
	mode, body, ok := strings.Cut(string(profile), "\n")
	if !ok || mode != "mode: set" {
		t.Fatalf("merged profile has invalid mode %q", mode)
	}
	got := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	want := make([]string, 0, len(shards))
	for _, shard := range shards {
		want = append(
			want,
			strings.TrimSuffix(coverageFixtureBlock(shard), "\n"),
		)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("merged profile got %q, want %q", got, want)
	}
}
