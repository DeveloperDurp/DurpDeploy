package cicontract

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentArchiveRejectsWrongIdentityAndTampering(t *testing.T) {
	script, err := filepath.Abs("../../scripts/ci_agent_image.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, changed := range []string{
		"", "commit", "pipeline", "job", "version", "sum", "image", "image.tar", "agent",
	} {
		t.Run("changed="+changed, func(t *testing.T) {
			directory := agentArchiveFixture(t, changed)
			bin := fixtureCommand(t, "go", `
case "$*" in
  *Version*) echo v1.2.3 ;;
  *Sum*) echo h1:fixture ;;
  *) exit 1 ;;
esac
`)
			bin = fixtureCommand(t, "podman", `
printf '%s\n' "$*" >> "$CALLS"
`) + ":" + bin
			calls := filepath.Join(directory, "calls")
			command := exec.Command("bash", script, "load")
			command.Dir = directory
			command.Env = append(
				os.Environ(),
				"PATH="+bin+":"+os.Getenv("PATH"),
				"GITLAB_CI=true", "AGENT_BUILD_JOB_ID=43",
				"CI_COMMIT_SHA=fixture-commit",
				"CI_PIPELINE_ID=42",
				"DURPDEPLOY_CONTAINER_RUNTIME=podman",
				"CALLS="+calls,
			)
			output, err := command.CombinedOutput()
			valid := changed == ""
			_, calledErr := os.Stat(calls)
			if valid != (err == nil) || valid != (calledErr == nil) {
				t.Fatalf("archive valid=%t result=%v runtime=%v: %s",
					valid, err, calledErr, output)
			}
		})
	}
}

func TestAgentContainerChecksRunForTheExpectedInputs(t *testing.T) {
	script, err := filepath.Abs("../../scripts/ci_agent_image.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []struct {
		name, event, base, diff string
		upstream                bool
	}{
		{"unchanged lock", "merge_request_event", "base", "0", false},
		{"changed lock", "merge_request_event", "base", "1", true},
		{"unreadable base", "merge_request_event", "base", "128", true},
		{"manual", "web", "", "0", true},
		{"scheduled", "schedule", "", "0", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			root := agentArchiveFixture(t, "")
			for _, dir := range []string{"scripts", "artifacts/native-test-bin"} {
				if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			testBinary := filepath.Join(
				root, "artifacts/native-test-bin/agent-container.test",
			)
			if err := os.WriteFile(testBinary, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(
				filepath.Join(root, "scripts/run_named_go_tests.sh"),
				[]byte(`set -eu
test -x "$2"
test "$AGENT_TEST_RUNTIME" = podman
test "$AGENT_TEST_SOCKET" = unix:///fixture.sock
test "$AGENT_TEST_IMAGE" = localhost/durpdeploy-agent:gitlab-42
printf 'application %s\n' "$*"
`), 0o600,
			); err != nil {
				t.Fatal(err)
			}
			bin := strings.Join([]string{
				fixtureCommand(t, "go", `
case "$*" in
  *Version*) echo v1.2.3 ;;
  *Sum*) echo h1:fixture ;;
  *Dir*) echo "$CI_PROJECT_DIR" ;;
  'mod download '*) ;;
  *) exit 1 ;;
esac
`),
				fixtureCommand(t, "git", `
test "$*" = 'diff --quiet base fixture-commit -- go.mod go.sum' || exit 2
exit "$GIT_DIFF_RESULT"
`),
				fixtureCommand(t, "make", `printf 'upstream %s\n' "$*"`),
				fixtureCommand(t, "podman", "exit 0"),
				os.Getenv("PATH"),
			}, ":")
			cmd := exec.Command("bash", script, "test-container")
			cmd.Dir = root
			cmd.Env = append(os.Environ(),
				"PATH="+bin, "GITLAB_CI=true", "CI_PROJECT_DIR="+root,
				"CI_COMMIT_SHA=fixture-commit", "CI_PIPELINE_ID=42",
				"AGENT_BUILD_JOB_ID=43", "DURPDEPLOY_CONTAINER_RUNTIME=podman",
				"DOCKER_HOST=unix:///fixture.sock",
				"CI_PIPELINE_SOURCE="+scenario.event,
				"CI_MERGE_REQUEST_DIFF_BASE_SHA="+scenario.base,
				"GIT_DIFF_RESULT="+scenario.diff,
			)
			out, err := cmd.CombinedOutput()
			output := string(out)
			if err != nil || !strings.Contains(output,
				"--require TestAgentContainerAPIE2E") ||
				strings.Contains(output, "upstream -C ") != scenario.upstream {
				t.Fatalf("unexpected execution: %v\n%s", err, output)
			}
		})
	}
}

func agentArchiveFixture(t *testing.T, changed string) string {
	t.Helper()
	directory := t.TempDir()
	artifacts := filepath.Join(directory, "artifacts", "agent-build")
	if err := os.MkdirAll(artifacts, 0o700); err != nil {
		t.Fatal(err)
	}
	content := []byte("fixture")
	identity := map[string]any{
		"commit": "fixture-commit", "pipeline": 42, "job": 43,
		"version": "v1.2.3", "sum": "h1:fixture",
		"image":   "localhost/durpdeploy-agent:gitlab-42",
		"archive": fmt.Sprintf("%x", sha256.Sum256(content)),
		"binary":  fmt.Sprintf("%x", sha256.Sum256(content)),
	}
	for _, file := range []string{"image.tar", "agent"} {
		data := content
		if changed == file {
			data = []byte("tampered")
		}
		if err := os.WriteFile(filepath.Join(artifacts, file),
			data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := identity[changed]; ok {
		identity[changed] = "wrong"
	}
	data, err := json.Marshal(identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifacts, "source.json"),
		data, 0o600); err != nil {
		t.Fatal(err)
	}
	return directory
}
