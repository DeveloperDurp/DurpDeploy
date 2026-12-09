package cicontract

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestAgentCanaryIncludes(t *testing.T) {
	data, err := os.ReadFile("../../.gitlab-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		Includes []struct {
			Local string `yaml:"local"`
			Rules []rule `yaml:"rules"`
		} `yaml:"include"`
	}
	if err := yaml.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	canary := false
	for _, include := range root.Includes {
		if include.Local == ".gitlab/ci/agent-canary.yml" {
			canary = true
			assertCanaryIncludeRules(t, include.Rules)
			continue
		}
		if len(include.Rules) == 0 || include.Rules[0] != (rule{
			If: `$CI_AGENT_CANARY == "true"`, When: "never",
		}) {
			t.Errorf("%s overlaps the dedicated agent canary", include.Local)
		}
	}
	if !canary {
		t.Fatal("canary configuration is missing")
	}
}

func assertCanaryIncludeRules(t *testing.T, rules []rule) {
	t.Helper()
	if len(rules) != 1 {
		t.Fatal("canary must have a single inclusion rule")
	}
	for _, part := range []string{
		`$CI_AGENT_CANARY == "true"`,
		`$CI_PROJECT_PATH == "durfy/apps/durpdeploy"`,
		`$CI_COMMIT_REF_PROTECTED == "true"`,
		`$CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH`,
		`$CI_PIPELINE_SOURCE == "schedule"`,
		`$CI_PIPELINE_SOURCE == "web"`,
	} {
		if !strings.Contains(rules[0].If, part) {
			t.Errorf("canary inclusion lacks %s", part)
		}
	}
}

func TestAgentCanaryPipeline(t *testing.T) {
	jobs := pipeline(t)
	refresh := jobs["ci-runtime"].Rules
	if len(refresh) == 0 || refresh[0] != (rule{
		If: `$CI_AGENT_CANARY == "true"`, When: "never",
	}) {
		t.Fatal("a canary must not select the runtime registry publisher")
	}
	for _, lane := range []string{"pinned", "main"} {
		runtime := jobs["agent-canary-"+lane]
		wantScript := []string{"bash scripts/ci_agent_canary.sh " + lane}
		if !slices.Equal(runtime.Script, wantScript) ||
			runtime.ResourceGroup != "agent-canary-runtime" ||
			runtime.Environment.Name != "" || runtime.allowsFailure() ||
			!runtime.needs("agent-canary-server") {
			t.Errorf(
				"%s canary must run its own revision without issue credentials",
				lane,
			)
		}
	}
	report := jobs["agent-canary-report"]
	if report.When != "always" || report.ResourceGroup == "" ||
		report.Environment.Name != "agent-canary-report" ||
		report.Dependencies == nil || len(report.Dependencies) != 0 ||
		report.Needs != nil || report.Variables["CI_RUNTIME"] != "none" {
		t.Fatal("report must wait for both lanes without downloading artifacts")
	}
}

func TestAgentCanaryReport(t *testing.T) {
	for _, scenario := range []struct {
		name, jobs, issues, wantWrite string
		wantError                     bool
	}{
		{"both succeed", `[
{"name":"agent-canary-pinned","status":"success"},
{"name":"agent-canary-main","status":"success"}]`, `[]`, "", false},
		{"missing main creates issue", `[
{"name":"agent-canary-pinned","status":"success"}]`,
			`[{"iid":31,"title":"Agent canary failed (main)","author":{"id":12},
"description":"<!-- durpdeploy-agent-canary:main -->"}]`,
			"POST https://gitlab.durp.info/api/v4/projects/3/issues", true},
		{"failed main updates bot issue", `[
{"name":"agent-canary-pinned","status":"success"},
{"name":"agent-canary-main","status":"failed"}]`,
			`[{"iid":31,"title":"Agent canary failed (main)","author":{"id":11},
"description":"<!-- durpdeploy-agent-canary:main -->"}]`,
			"PUT https://gitlab.durp.info/api/v4/projects/3/issues/31", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			bin := fixtureCommand(t, "curl", `
for argument do endpoint=$argument; done
case "$endpoint" in
  */pipelines/42/jobs\?*) printf '%s\n' "$JOBS" ;;
  */api/v4/user) echo '{"id":11}' ;;
  */issues\?*) printf '%s\n' "$ISSUES" ;;
  */issues|*/issues/31)
    while [ "$1" != --request ]; do shift; done
    printf '%s %s\n' "$2" "$endpoint" > "$WRITES"
    cat >> "$WRITES"
    ;;
  *) exit 5 ;;
esac
`)
			writes := filepath.Join(t.TempDir(), "writes")
			cmd := exec.Command(
				"bash",
				"../../scripts/ci_agent_canary_report.sh",
			)
			cmd.Env = append(
				os.Environ(),
				"PATH="+bin+":"+os.Getenv("PATH"),
				"GITLAB_CI=true",
				"CI_PIPELINE_ID=42",
				"CI_DEBUG_TRACE=false",
				"CI_COMMIT_SHA="+strings.Repeat("a", 40),
				"AGENT_CANARY_ISSUE_TOKEN=test-only-credential",
				"WRITES="+writes,
				"JOBS="+scenario.jobs,
				"ISSUES="+scenario.issues,
			)
			output, err := cmd.CombinedOutput()
			if (err != nil) != scenario.wantError ||
				strings.Contains(string(output), "test-only-credential") {
				t.Fatalf("unexpected report result: %v: %s", err, output)
			}
			contents, err := os.ReadFile(writes)
			if scenario.wantWrite == "" && os.IsNotExist(err) {
				return
			}
			if scenario.wantWrite == "" || err != nil ||
				!strings.HasPrefix(string(contents), scenario.wantWrite+"\n") ||
				!strings.Contains(string(contents), "/-/pipelines/42") {
				t.Fatalf("unexpected issue write: %v: %s", err, contents)
			}
		})
	}
}

func TestAgentFixtureReportsInvalidScenarioEvidence(t *testing.T) {
	bin := fixtureCommand(t, "node", `
case "$1" in
  scripts/agent_admin_browser_proof.mjs)
    printf '%s\n' 'PASS mixed-interpreter' 'PASS mixed-interpreter'
    ;;
  --input-type=module) cat >/dev/null; exit 49 ;;
  *) exit 2 ;;
esac
`)
	agent := filepath.Join(bin, "node")
	cmd := exec.Command("bash", "../../scripts/agent_e2e_test.sh",
		"--mixed-interpreter")
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"),
		"DURPDEPLOY_AGENT_E2E_BINARY="+agent)
	output, err := cmd.CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 49 ||
		!strings.Contains(string(output), "FAIL mixed-interpreter\n") {
		t.Fatalf("missing fixture failure evidence: %v: %s", err, output)
	}
}
