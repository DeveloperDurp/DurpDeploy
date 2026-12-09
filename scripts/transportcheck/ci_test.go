package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"go.yaml.in/yaml/v3"
)

const (
	transportOnly        = `$HTTPS_SECURITY_ONLY == "true"`
	resilienceOnly       = `$CI_RESILIENCE_ONLY == "true"`
	isolatedVerification = transportOnly + " || " + resilienceOnly
)

type ciRule struct {
	If    string   `yaml:"if"`
	When  string   `yaml:"when"`
	Needs []string `yaml:"needs"`
}

type ciJob struct {
	Rules     []ciRule `yaml:"rules"`
	Needs     []string `yaml:"needs"`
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
		len(pipeline.Runtime.Rules) != 1 {
		t.Fatal(
			"scan-only pipeline is missing its publication barrier",
		)
	}
}

func assertVerificationInclude(t *testing.T, path string, rules []ciRule) {
	t.Helper()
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
	if len(job.Needs) != 0 ||
		len(
			job.Artifacts.Paths,
		) != 1 || job.Artifacts.Paths[0] != "artifacts/transport/" {
		t.Fatal("transport job must retain only its sanitized evidence")
	}
	if len(job.Rules) != 3 || job.Rules[0].If != resilienceOnly ||
		job.Rules[0].When != "never" ||
		job.Rules[1].If != `$CI_PIPELINE_SOURCE == "merge_request_event"` ||
		!slices.Equal(job.Rules[1].Needs, []string{"version", "images"}) ||
		job.Rules[2].If != `$CI_PIPELINE_SOURCE == "web" || $CI_PIPELINE_SOURCE == "schedule"` ||
		len(job.Rules[2].Needs) != 0 {
		t.Fatal("only the merge request transport job needs the built image")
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
