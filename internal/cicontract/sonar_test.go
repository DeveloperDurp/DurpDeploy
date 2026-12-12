package cicontract

import (
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestSonarPipelineEventsAndDependencies(t *testing.T) {
	data, err := os.ReadFile("../../.gitlab-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		Include []struct {
			Local string
			Rules []rule
		}
	}
	if err := yaml.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	jobs := pipeline(t)
	for _, fixture := range []struct {
		name            string
		env             []string
		coverage, sonar bool
	}{
		{"main", nil, true, true},
		{"renamed-default", []string{"CI_DEFAULT_BRANCH=trunk", "CI_COMMIT_BRANCH=trunk"}, true, true},
		{"unprotected-default", []string{"CI_COMMIT_REF_PROTECTED=false"}, false, false},
		{"mr", []string{"CI_PIPELINE_SOURCE=merge_request_event"}, true, true},
		{"full-mr", []string{"CI_PIPELINE_SOURCE=merge_request_event", "CI_MERGE_REQUEST_LABELS=ci,full-ci,review"}, true, true},
		{"fork-mr", []string{"CI_PIPELINE_SOURCE=merge_request_event", "CI_MERGE_REQUEST_SOURCE_PROJECT_ID=4"}, true, false},
		{"full-fork-mr", []string{"CI_PIPELINE_SOURCE=merge_request_event", "CI_MERGE_REQUEST_LABELS=full-ci", "CI_MERGE_REQUEST_SOURCE_PROJECT_ID=4"}, true, false},
		{"fork-main", []string{"CI_PROJECT_PATH=someone/durpdeploy", "CI_PROJECT_ID=4"}, false, false},
		{"feature", []string{"CI_COMMIT_BRANCH=feature"}, false, false},
		{"tag", []string{"CI_COMMIT_BRANCH=", "CI_COMMIT_TAG=v1.0.0"}, false, false},
		{"web", []string{"CI_PIPELINE_SOURCE=web"}, false, false},
		{"schedule", []string{"CI_PIPELINE_SOURCE=schedule"}, false, false},
		{"agent-canary", []string{"CI_PIPELINE_SOURCE=schedule", "CI_AGENT_CANARY=true"}, false, false},
		{"full-web", []string{"CI_PIPELINE_SOURCE=web", "CI_FULL_TESTS=true"}, true, false},
		{"full-schedule", []string{"CI_PIPELINE_SOURCE=schedule", "CI_FULL_TESTS=true"}, true, false},
		{"runtime-refresh", []string{"CI_PIPELINE_SOURCE=web", "CI_RUNTIME_REFRESH=true", "CI_FULL_TESTS=true"}, false, false},
		{"runtime-refresh-api", []string{"CI_PIPELINE_SOURCE=api", "CI_RUNTIME_REFRESH=true", "CI_FULL_TESTS=true"}, false, false},
		{"security-web", []string{"CI_PIPELINE_SOURCE=web", "HTTPS_SECURITY_ONLY=true"}, false, false},
		{"security-schedule", []string{"CI_PIPELINE_SOURCE=schedule", "HTTPS_SECURITY_ONLY=true"}, false, false},
		{"resilience-web", []string{"CI_PIPELINE_SOURCE=web", "CI_RESILIENCE_ONLY=true", "CI_FULL_TESTS=true"}, false, false},
		{"resilience-schedule", []string{"CI_PIPELINE_SOURCE=schedule", "CI_RESILIENCE_ONLY=true", "CI_FULL_TESTS=true"}, false, false},
		{"cleanup", []string{"CI_PIPELINE_SOURCE=schedule", "CI_CACHE_CLEANUP=true"}, false, false},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			env := append([]string{
				"CI_PIPELINE_SOURCE=push", "CI_COMMIT_BRANCH=main",
				"CI_DEFAULT_BRANCH=main", "CI_PROJECT_ID=3",
				"CI_PROJECT_PATH=durfy/apps/durpdeploy",
				"CI_MERGE_REQUEST_SOURCE_PROJECT_ID=3",
				"CI_COMMIT_REF_PROTECTED=true",
			}, fixture.env...)
			extended := strings.HasPrefix(fixture.name, "full-")
			included := map[string]bool{}
			for _, include := range root.Include {
				addIncludedJobs(t, include.Local, include.Rules, env, included)
			}
			for name, want := range map[string]bool{
				"coverage":                  fixture.coverage,
				"coverage-api":              fixture.coverage,
				"coverage-repository":       fixture.coverage,
				"coverage-handlers":         fixture.coverage,
				"coverage-migrations":       fixture.coverage,
				"coverage-handler-binaries": fixture.coverage,
				"ansible-test-image":        fixture.coverage,
				"coverage-test-binaries":    fixture.coverage,
				"browser-test-binary":       extended,
				"sonarcloud":                fixture.sonar,
			} {
				checkSonarEventJob(t, name, want, jobs, included, env)
			}
			if !fixture.coverage {
				return
			}
			want := []string{
				"api-1", "api-2", "handlers", "repository", "migrations", "core",
			}
			if extended {
				want = append(want,
					"api-3", "api-4", "api-5", "api-6",
					"handlers-2", "repository-2", "core-server")
			}
			got := enabledCoverageShards(t, jobs, env)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("scheduled shards %v, want %v", got, want)
			}
		})
	}
	for _, name := range []string{
		"coverage", "coverage-api", "coverage-repository", "sonarcloud",
		"coverage-test-binaries", "coverage-handlers", "coverage-handler-binaries",
		"coverage-migrations",
		"ansible-test-image",
	} {
		if jobs[name].allowsFailure() {
			t.Errorf("%s must block failures", name)
		}
	}
	if jobs["sonarcloud"].Environment.Name != "sonar" ||
		!jobs["sonarcloud"].needs("coverage") ||
		!jobs["sonarcloud"].needs("coverage-api") ||
		!jobs["sonarcloud"].needs("coverage-handlers") ||
		!jobs["sonarcloud"].needs("coverage-migrations") ||
		!jobs["sonarcloud"].needs("coverage-repository") {
		t.Fatal("scanner must use the existing credential scope and coverage")
	}
}

func TestAPICoverageDownloadsOnlyItsTestArtifacts(t *testing.T) {
	jobs := pipeline(t)
	coverage := jobs["coverage-api"]
	if !coverage.needs("lint") || !coverage.needs("coverage-test-binaries") ||
		!coverage.needs("ansible-test-image") || len(coverage.Needs) != 3 {
		t.Fatal(
			"API coverage must wait for lint, the compiled test, and Ansible",
		)
	}
	if coverage.Cache.Kind != yaml.SequenceNode ||
		len(coverage.Cache.Content) != 0 {
		t.Fatal("API coverage must skip the Go build cache download")
	}
	paths := []string{"artifacts/coverage/", "artifacts/ci-build-diagnostics/"}
	for _, name := range []string{
		"coverage-api", "coverage-repository", "coverage-handlers", "coverage",
		"coverage-migrations",
	} {
		artifacts := jobs[name].Artifacts
		if artifacts.When != "always" || !slices.Equal(artifacts.Paths, paths) {
			t.Errorf("%s must upload only coverage and diagnostics", name)
		}
	}
}

func addIncludedJobs(
	t *testing.T,
	path string,
	rules []rule,
	env []string,
	included map[string]bool,
) {
	t.Helper()
	if !rulesEnabled(t, rules, env) {
		return
	}
	content, err := os.ReadFile("../../" + path)
	if err != nil {
		t.Fatal(err)
	}
	var names map[string]yaml.Node
	if err := yaml.Unmarshal(content, &names); err != nil {
		t.Fatal(err)
	}
	for name := range names {
		included[name] = true
	}
}

func checkSonarEventJob(
	t *testing.T,
	name string,
	want bool,
	jobs map[string]job,
	included map[string]bool,
	env []string,
) {
	t.Helper()
	got := included[name] && rulesEnabled(t, jobs[name].Rules, env)
	if got != want {
		t.Errorf("%s enabled=%t, want %t", name, got, want)
	}
	if !got {
		return
	}
	for _, dependency := range jobs[name].Needs {
		if !included[dependency.Job] ||
			!rulesEnabled(t, jobs[dependency.Job].Rules, env) {
			t.Errorf("%s needs excluded %s", name, dependency.Job)
		}
	}
}

var ruleRegex = regexp.MustCompile(` =~ /([^/]+)/`)
var ruleNull = regexp.MustCompile(`\$([A-Z0-9_]+) == null`)

// Evaluate the fixture rules without using variables from the host environment.
func rulesEnabled(t *testing.T, rules []rule, env []string) bool {
	t.Helper()
	for _, rule := range rules {
		if rule.If != "" {
			expression := ruleRegex.ReplaceAllString(rule.If, " =~ $1")
			expression = ruleNull.ReplaceAllString(expression, "! -v $1")
			cmd := exec.Command("bash", "-c", "[[ "+expression+" ]]")
			cmd.Env = env
			if output, err := cmd.CombinedOutput(); err != nil {
				if exit, ok := err.(*exec.ExitError); !ok ||
					exit.ExitCode() != 1 {
					t.Fatalf("rule %s: %v: %s", rule.If, err, output)
				}
				continue
			}
		}
		return rule.When != "never"
	}
	return rules == nil
}

func coverageFixtureShards(
	t *testing.T,
	jobs map[string]job,
	full bool,
) []string {
	t.Helper()
	env := []string{"CI_PIPELINE_SOURCE=merge_request_event"}
	if full {
		env = append(env, "CI_MERGE_REQUEST_LABELS=full-ci")
	}
	return enabledCoverageShards(t, jobs, env)
}

func enabledCoverageShards(
	t *testing.T, jobs map[string]job, env []string,
) []string {
	t.Helper()
	shards := []string{}
	for _, name := range []string{
		"coverage-api", "coverage-repository", "coverage-handlers", "coverage",
		"coverage-migrations",
	} {
		coverage := jobs[name]
		for _, matrix := range coverage.Parallel.Matrix {
			for _, shard := range matrix["COVERAGE_SHARD"] {
				if rulesEnabled(t, coverage.Rules,
					append(env, "COVERAGE_SHARD="+shard)) {
					shards = append(shards, shard)
				}
			}
		}
	}
	return shards
}

func TestSonarFailurePropagates(t *testing.T) {
	dir := t.TempDir()
	jobs := pipeline(t)
	shards := coverageFixtureShards(t, jobs, false)
	coverageReportFixture(t, dir, shards, "")
	path := fixtureCommand(t, "sonar-scanner", "exit 42\n")
	cmd := exec.Command(
		"bash",
		"-euo",
		"pipefail",
		"-c",
		strings.Join(jobs["sonarcloud"].Script, "\n"),
	)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + path + ":" + os.Getenv("PATH"),
		"TMPDIR=" + dir,
		"SONAR_TOKEN=cicontract-fixture",
		"CI_PIPELINE_SOURCE=push",
		"CI_COMMIT_BRANCH=main",
	}
	if output, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("scanner failure was ignored: %s", output)
	} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 42 {
		t.Fatalf("want scanner failure 42, got %v: %s", err, output)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "durpdeploy-coverage.") {
			t.Fatalf(
				"scanner failure left temporary coverage: %s",
				entry.Name(),
			)
		}
	}
}
