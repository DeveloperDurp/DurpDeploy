package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const (
	transportOnly        = `$HTTPS_SECURITY_ONLY == "true"`
	resilienceOnly       = `$CI_RESILIENCE_ONLY == "true"`
	isolatedVerification = transportOnly + " || " + resilienceOnly
	canaryOnly           = `$CI_AGENT_CANARY == "true"`
	canonicalProject     = `$CI_PROJECT_PATH == "durfy/apps/durpdeploy"`
	protectedDefault     = `$CI_COMMIT_REF_PROTECTED == "true"` +
		` && $CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH`
	manualOrScheduled = `$CI_PIPELINE_SOURCE == "web"` +
		` || $CI_PIPELINE_SOURCE == "schedule"`
)

type ciRule struct {
	If        string            `yaml:"if"`
	When      string            `yaml:"when"`
	Needs     []string          `yaml:"needs"`
	Variables map[string]string `yaml:"variables"`
}

type ciJob struct {
	Rules     []ciRule `yaml:"rules"`
	Needs     []string `yaml:"needs"`
	Script    []string `yaml:"script"`
	Artifacts struct {
		Paths []string `yaml:"paths"`
	} `yaml:"artifacts"`
}

func TestTransportScanOnlyPipelineCannotIncludePublication(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".gitlab-ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var pipeline struct {
		Include []struct {
			Local string   `yaml:"local"`
			Rules []ciRule `yaml:"rules"`
		} `yaml:"include"`
		Runtime ciJob `yaml:"ci-runtime"`
		Publish ciJob `yaml:".publish"`
	}
	if err := yaml.Unmarshal(data, &pipeline); err != nil {
		t.Fatal(err)
	}
	found := make(map[string]bool)
	for _, include := range pipeline.Include {
		found[include.Local] = true
		assertVerificationInclude(t, include.Local, include.Rules)
	}
	if !found[".gitlab/ci/security.yml"] || !found[".gitlab/ci/release.yml"] ||
		!firstRuleDisables(pipeline.Publish.Rules, transportOnly) ||
		len(pipeline.Runtime.Rules) != 2 ||
		!firstRuleDisables(pipeline.Runtime.Rules, canaryOnly) ||
		!strings.Contains(pipeline.Runtime.Rules[1].If,
			`$HTTPS_SECURITY_ONLY != "true"`) {
		t.Fatal(
			"scan-only pipeline is missing its publication barrier",
		)
	}
}

func assertVerificationInclude(t *testing.T, path string, rules []ciRule) {
	t.Helper()
	if path == ".gitlab/ci/agent-canary.yml" {
		want := canaryOnly + " && " + canonicalProject + " && " +
			protectedDefault + ` && ($CI_PIPELINE_SOURCE == "schedule"` +
			` || $CI_PIPELINE_SOURCE == "web")`
		if len(rules) != 1 || rules[0].If != want || rules[0].When != "" {
			t.Fatal("the canary include must require explicit opt-in")
		}
		return
	}
	if !firstRuleDisables(rules, canaryOnly) {
		t.Fatalf("%s can overlap the agent canary", path)
	}
	rules = rules[1:]
	if path == ".gitlab/ci/security.yml" {
		if firstRuleDisables(rules, transportOnly) ||
			firstRuleDisables(rules, resilienceOnly) ||
			firstRuleDisables(rules, isolatedVerification) {
			t.Fatal("scan-only pipeline excluded its verification jobs")
		}
		return
	}
	if !firstRuleDisables(rules, isolatedVerification) {
		t.Fatal("scan-only pipeline can include unrelated or publishing jobs")
	}
	if path == ".gitlab/ci/cache-cleanup.yml" &&
		(len(rules) != 2 || rules[1].If != "" || rules[1].When != "always") {
		t.Fatal("scan-only rules must preserve cache-cleanup schedules")
	}
}

func firstRuleDisables(rules []ciRule, condition string) bool {
	return len(rules) > 0 &&
		rules[0].If == condition &&
		rules[0].When == "never"
}

func TestZAPPlanOnlyAnalyzesRecordedTraffic(t *testing.T) {
	path := filepath.Join("..", "..", ".security", "zap", "passive.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var plan struct {
		Env struct {
			Parameters struct {
				MaxDuration *int `yaml:"maxDuration"`
			} `yaml:"parameters"`
		} `yaml:"env"`
		Jobs []struct {
			Type       string `yaml:"type"`
			Parameters struct {
				Type         string `yaml:"type"`
				FileName     string `yaml:"fileName"`
				SendRequests *bool  `yaml:"sendRequests"`
				MaxMessages  int    `yaml:"maxMessages"`
				MaxDuration  *int   `yaml:"maxDuration"`
			} `yaml:"parameters"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &plan); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"passiveScan-config",
		"import",
		"passiveScan-wait",
		"report",
	}
	if len(plan.Jobs) != len(want) {
		t.Fatal("unexpected number of jobs in the offline ZAP plan")
	}
	for i, name := range want {
		if plan.Jobs[i].Type != name {
			t.Fatalf("unexpected offline ZAP job at position %d", i)
		}
	}
	params := plan.Jobs[1].Parameters
	if params.Type != "har" || params.FileName != "/tmp/fixture.har" ||
		params.SendRequests == nil || *params.SendRequests ||
		params.MaxMessages != 4 {
		t.Fatal("ZAP must analyze four recorded messages without sending them")
	}
	waitLimit := plan.Jobs[2].Parameters.MaxDuration
	if plan.Env.Parameters.MaxDuration != nil ||
		waitLimit == nil || *waitLimit != 0 {
		t.Fatal("ZAP must wait until the passive queue drains")
	}
}

func TestTransportScanOnlyPipelineRetainsEvidenceAndExcludesCredentials(
	t *testing.T,
) {
	data, err := os.ReadFile(
		filepath.Join("..", "..", ".gitlab", "ci", "security.yml"),
	)
	if err != nil {
		t.Fatal(err)
	}
	var jobs map[string]yaml.Node
	if err := yaml.Unmarshal(data, &jobs); err != nil {
		t.Fatal(err)
	}
	node, ok := jobs["transport-security"]
	if !ok {
		t.Fatal("transport-security job is missing")
	}
	var job ciJob
	if err := node.Decode(&job); err != nil {
		t.Fatal(err)
	}
	runZAP := "HTTPS_SECURITY_PASSIVE_ZAP=true " +
		`bash scripts/https_security_test.sh "$TRANSPORT_MODE"`
	if len(job.Needs) != 0 || !slices.Contains(job.Script, runZAP) ||
		!slices.Equal(job.Artifacts.Paths, []string{"artifacts/transport/"}) {
		t.Fatal("transport must run passive ZAP and retain sanitized evidence")
	}
	// Match the protected-main rule as written in security.yml.
	quick := `$CI_PIPELINE_SOURCE == "merge_request_event"` +
		` || ($CI_PIPELINE_SOURCE == "push"` +
		` && $CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH` +
		` && $CI_COMMIT_REF_PROTECTED == "true" && $CI_COMMIT_TAG == null` +
		" && " + canonicalProject + ")"
	if len(job.Rules) != 3 || !firstRuleDisables(job.Rules, resilienceOnly) ||
		job.Rules[1].If != quick ||
		job.Rules[1].Variables["TRANSPORT_MODE"] != "quick" ||
		!slices.Equal(job.Rules[1].Needs, []string{"version", "images"}) ||
		job.Rules[2].If != manualOrScheduled ||
		job.Rules[2].Variables["TRANSPORT_MODE"] != "full" ||
		len(job.Rules[2].Needs) != 0 {
		t.Fatal("only quick transport checks need the built image")
	}
	assertUnrelatedScannersExcluded(t, jobs)
	var raw map[string]any
	if err := node.Decode(&raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["environment"]; ok {
		t.Fatal(
			"transport checks must not select credential-scoped environments",
		)
	}
}

func assertUnrelatedScannersExcluded(t *testing.T, jobs map[string]yaml.Node) {
	t.Helper()
	for _, name := range []string{"security-scan", "container-security"} {
		node, ok := jobs[name]
		if !ok {
			t.Fatalf("%s job is missing", name)
		}
		var scanner ciJob
		if err := node.Decode(&scanner); err != nil {
			t.Fatal(err)
		}
		if !firstRuleDisables(scanner.Rules, isolatedVerification) {
			t.Fatal("scan-only pipeline admitted an unrelated scanner")
		}
	}
}
