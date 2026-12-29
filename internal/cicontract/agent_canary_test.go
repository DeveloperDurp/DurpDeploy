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
	wantJobs := []string{
		"agent-canary-server", "agent-canary-pinned", "agent-canary-main",
	}
	for name := range jobs {
		if strings.HasPrefix(name, "agent-canary-") &&
			!slices.Contains(wantJobs, name) {
			t.Errorf("unexpected canary job %s", name)
		}
	}
	server, exists := jobs["agent-canary-server"]
	if !exists || server.allowsFailure() || server.Environment.Name != "" {
		t.Error("the canary server build must be required and unscoped")
	}
	for _, lane := range []string{"pinned", "main"} {
		runtime := jobs["agent-canary-"+lane]
		wantScript := []string{"bash scripts/ci_agent_canary.sh " + lane}
		if !slices.Equal(runtime.Script, wantScript) ||
			runtime.ResourceGroup != "agent-canary-runtime" ||
			runtime.Environment.Name != "" || runtime.allowsFailure() ||
			!runtime.needs("agent-canary-server") {
			t.Errorf(
				"%s canary must test its revision and fail the pipeline on error",
				lane,
			)
		}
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

func TestAgentE2ERequireContract(t *testing.T) {
	cmd := exec.Command("bash", "../../scripts/agent_e2e_test_test.sh")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("agent_e2e_test_test.sh failed: %v\n%s", err, output)
	}
}
