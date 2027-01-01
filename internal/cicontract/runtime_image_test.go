package cicontract

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestRuntimeIsPinnedAndRefreshedOnlyFromProtectedMain(t *testing.T) {
	data, err := os.ReadFile("../../.gitlab-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		Variables map[string]string
		Default   struct{ Image string }
		Include   []struct {
			Local     string
			Component string
			Rules     []rule
		}
		Workflow struct{ Rules []rule }
	}
	if err := yaml.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	if root.Default.Image != "$CI_RUNTIME_IMAGE" || !regexp.MustCompile(
		`^registry\.durp\.info/durfy/apps/durpdeploy/ci@sha256:[a-f0-9]{64}$`,
	).MatchString(root.Variables["CI_RUNTIME_IMAGE"]) {
		t.Fatal("jobs must share the pinned CI runtime image")
	}
	jobs := pipeline(t)
	protected := []string{
		"CI_RUNTIME_REFRESH=true", "CI_COMMIT_REF_PROTECTED=true",
		"CI_COMMIT_BRANCH=main", "CI_DEFAULT_BRANCH=main",
		"CI_PROJECT_PATH=durfy/apps/durpdeploy",
	}
	for _, source := range []string{"web", "api"} {
		for _, extra := range [][]string{
			nil,
			{"CI_FULL_TESTS=true", "CI_CACHE_CLEANUP=true"},
		} {
			env := append(slices.Clone(protected),
				"CI_PIPELINE_SOURCE="+source)
			env = append(env, extra...)
			if !rulesEnabled(t, root.Workflow.Rules, env) {
				t.Fatalf("workflow rejected protected %s refresh (%v)",
					source, extra)
			}
			included := map[string]bool{"ci-runtime": true}
			for _, inc := range root.Include {
				if inc.Local == "" && inc.Component != "" {
					continue
				}
				addIncludedJobs(t, inc.Local, inc.Rules, env, included)
			}
			var enabled []string
			for name, job := range jobs {
				if strings.HasPrefix(name, ".") || !included[name] {
					continue
				}
				if rulesEnabled(t, job.Rules, env) {
					enabled = append(enabled, name)
				}
			}
			slices.Sort(enabled)
			if !slices.Equal(enabled, []string{"ci-runtime"}) {
				t.Fatalf("%s refresh (%v) scheduled %v, want [ci-runtime]",
					source, extra, enabled)
			}
		}
	}
	for _, source := range []string{"merge_request_event", "push", "schedule"} {
		env := append(slices.Clone(protected), "CI_PIPELINE_SOURCE="+source)
		if rulesEnabled(t, jobs["ci-runtime"].Rules, env) {
			t.Errorf("source %s can run the CI runtime refresh", source)
		}
	}
	for _, tc := range []struct {
		name      string
		overrides []string
		blockAPI  bool
	}{
		{"unprotected", []string{"CI_COMMIT_REF_PROTECTED=false"}, true},
		{"non-default", []string{"CI_COMMIT_BRANCH=feature"}, true},
		{"fork", []string{"CI_PROJECT_PATH=fork/durpdeploy"}, true},
		{"tag", []string{"CI_COMMIT_BRANCH=", "CI_COMMIT_TAG=v1.0.0"}, true},
		{"refresh-off", []string{"CI_RUNTIME_REFRESH=false"}, true},
		{"https-only", []string{"HTTPS_SECURITY_ONLY=true"}, true},
		{"resilience-only", []string{"CI_RESILIENCE_ONLY=true"}, true},
		{"agent-canary", []string{"CI_AGENT_CANARY=true"}, true},
	} {
		for _, source := range []string{"web", "api"} {
			env := append(slices.Clone(protected),
				"CI_PIPELINE_SOURCE="+source)
			env = append(env, tc.overrides...)
			if rulesEnabled(t, jobs["ci-runtime"].Rules, env) {
				t.Errorf("%s (%s) can run the CI runtime refresh",
					tc.name, source)
			}
			if source == "api" && tc.blockAPI &&
				rulesEnabled(t, root.Workflow.Rules, env) {
				t.Errorf("%s (api) passes workflow rules", tc.name)
			}
		}
	}
	for name, job := range jobs {
		if job.needs("ci-runtime") ||
			slices.Contains(job.Dependencies, "ci-runtime") {
			t.Errorf("%s waits on an explicit runtime refresh", name)
		}
	}
}

func TestRuntimeRefreshPublishesOnlyTheFinalImage(t *testing.T) {
	path, err := filepath.Abs("../../scripts/ci_build_runtime.sh")
	if err != nil {
		t.Fatal(err)
	}
	digest := "registry.example/project/ci@sha256:" + strings.Repeat("a", 64)
	for _, source := range []string{"web", "api"} {
		t.Run(source, func(t *testing.T) {
			dir := t.TempDir()
			bin := fixtureCommand(t, "docker", `
printf '%s\n' "$*" >> "$HOME/commands"
case "$1 $2" in
    'login '*) cat >/dev/null ;;
    'image inspect') printf '%s\n' "$REFRESH_DIGEST" ;;
esac
`)
			cmd := exec.Command("bash", path)
			cmd.Dir = dir
			cmd.Env = []string{
				"HOME=" + dir, "PATH=" + bin + ":" + os.Getenv("PATH"),
				"GITLAB_CI=true", "CI_PIPELINE_SOURCE=" + source,
				"CI_RUNTIME_REFRESH=true", "CI_COMMIT_REF_PROTECTED=true",
				"CI_COMMIT_BRANCH=main", "CI_DEFAULT_BRANCH=main",
				"CI_PROJECT_PATH=durfy/apps/durpdeploy",
				"CI_REGISTRY_IMAGE=registry.example/project",
				"CI_REGISTRY=registry.example",
				"CI_REGISTRY_USER=fixture", "CI_REGISTRY_PASSWORD=fixture",
				"CI_COMMIT_SHORT_SHA=abcdef12", "CI_PIPELINE_ID=42",
				"REFRESH_DIGEST=" + digest,
			}
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("refresh failed: %v\n%s", err, output)
			}
			commands, err := os.ReadFile(filepath.Join(dir, "commands"))
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{
				"build --pull --platform linux/amd64" +
					" -f Dockerfile.mobile-browser",
				"--build-arg BROWSER_IMAGE=durpdeploy-ci-browser:local",
				"\npush registry.example/project/ci:toolchain-abcdef12-42\n",
			} {
				if !strings.Contains(string(commands), want) {
					t.Errorf("refresh omits %q:\n%s", want, commands)
				}
			}
			if strings.Count(string(commands), "\npush ") != 1 ||
				strings.Contains(string(commands), "--push") {
				t.Fatalf("refresh pushes intermediate images:\n%s", commands)
			}
			report, err := os.ReadFile(
				filepath.Join(dir, "artifacts", "runtime.env"),
			)
			if err != nil || string(report) != "CI_RUNTIME_IMAGE="+digest+"\n" {
				t.Fatalf("wrong runtime report: %v %s", err, report)
			}
		})
	}
}

func TestRuntimeRefreshScriptRejectsUnauthorizedContext(t *testing.T) {
	path, err := filepath.Abs("../../scripts/ci_build_runtime.sh")
	if err != nil {
		t.Fatal(err)
	}
	baseEnv := func(dir, bin, source string) []string {
		return []string{
			"HOME=" + dir, "PATH=" + bin + ":" + os.Getenv("PATH"),
			"GITLAB_CI=true", "CI_PIPELINE_SOURCE=" + source,
			"CI_RUNTIME_REFRESH=true", "CI_COMMIT_REF_PROTECTED=true",
			"CI_COMMIT_BRANCH=main", "CI_DEFAULT_BRANCH=main",
			"CI_PROJECT_PATH=durfy/apps/durpdeploy",
		}
	}
	cases := []struct {
		name     string
		source   string
		override string
	}{
		{"source-push", "push", ""},
		{"source-schedule", "schedule", ""},
		{"source-empty", "", ""},
	}
	for _, source := range []string{"web", "api"} {
		for _, tc := range []struct {
			name     string
			override string
		}{
			{"not-gitlab-ci", "GITLAB_CI=false"},
			{"refresh-off", "CI_RUNTIME_REFRESH=false"},
			{"unprotected", "CI_COMMIT_REF_PROTECTED=false"},
			{"non-default", "CI_COMMIT_BRANCH=feature"},
			{"fork", "CI_PROJECT_PATH=fork/durpdeploy"},
		} {
			cases = append(cases, struct {
				name     string
				source   string
				override string
			}{source + "-" + tc.name, source, tc.override})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := fixtureCommand(t, "docker",
				"printf '%s\\n' \"$*\" >> \"$HOME/commands\"\n")
			cmd := exec.Command("bash", path)
			cmd.Dir = dir
			env := baseEnv(dir, bin, tc.source)
			if tc.override != "" {
				env = append(env, tc.override)
			}
			cmd.Env = env
			if output, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("expected rejection for %s, got success:\n%s",
					tc.name, output)
			}
			if commands, err := os.ReadFile(
				filepath.Join(dir, "commands"),
			); err == nil {
				t.Fatalf("rejected run invoked docker:\n%s", commands)
			}
		})
	}
}
