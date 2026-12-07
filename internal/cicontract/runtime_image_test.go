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
		"CI_RUNTIME_REFRESH=true", "CI_PIPELINE_SOURCE=web",
		"CI_COMMIT_REF_PROTECTED=true", "CI_COMMIT_BRANCH=main",
		"CI_DEFAULT_BRANCH=main", "CI_PROJECT_PATH=durfy/apps/durpdeploy",
	}
	if !rulesEnabled(t, jobs["ci-runtime"].Rules, protected) {
		t.Fatal("protected manual refresh is unavailable")
	}
	for _, override := range []string{
		"CI_PIPELINE_SOURCE=merge_request_event", "CI_PIPELINE_SOURCE=push",
		"CI_PIPELINE_SOURCE=schedule", "CI_COMMIT_REF_PROTECTED=false",
		"CI_COMMIT_BRANCH=feature", "CI_PROJECT_PATH=fork/durpdeploy",
		"CI_RUNTIME_REFRESH=false", "HTTPS_SECURITY_ONLY=true",
	} {
		if rulesEnabled(t, jobs["ci-runtime"].Rules,
			append(slices.Clone(protected), override)) {
			t.Errorf("%s can run the CI runtime refresh", override)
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
	dir := t.TempDir()
	digest := "registry.example/project/ci@sha256:" + strings.Repeat("a", 64)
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
		"GITLAB_CI=true", "CI_PIPELINE_SOURCE=web", "CI_RUNTIME_REFRESH=true",
		"CI_COMMIT_REF_PROTECTED=true", "CI_COMMIT_BRANCH=main",
		"CI_DEFAULT_BRANCH=main", "CI_PROJECT_PATH=durfy/apps/durpdeploy",
		"CI_REGISTRY_IMAGE=registry.example/project", "CI_REGISTRY=registry.example",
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
		"build --pull --platform linux/amd64 -f Dockerfile.mobile-browser",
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
	report, err := os.ReadFile(filepath.Join(dir, "artifacts", "runtime.env"))
	if err != nil || string(report) != "CI_RUNTIME_IMAGE="+digest+"\n" {
		t.Fatalf("wrong runtime report: %v %s", err, report)
	}
}
