//go:build e2e && agentcontainer

package agentserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/server"
	agentstate "github.com/DeveloperDurp/durpdeploy-agent/state"
	agenttls "github.com/DeveloperDurp/durpdeploy-agent/transport"
	"github.com/google/uuid"
	"github.com/robfig/cron/v3"
)

const (
	bashImage = "harbor.durp.info/dockerhub/library/bash@" +
		"sha256:b8d61f2a2e6424fb50ebd5f4f2bfe24943dbf4bf139ef49c709ea7798090c94f"
	pythonImage = "harbor.durp.info/dockerhub/library/python@" +
		"sha256:f78d4aeebc7903c6a445e7480e2d765dc0f67e6d235564e66f1f556172e60612"
	powerShellImage = "harbor.durp.info/microsoft/powershell@" +
		"sha256:810c4f1e0c9d23022c3ec18c50a6205ee4b60766f1739d329b2948df1fd7d5b0"
)

func TestAgentContainerAPIE2E(t *testing.T) {
	// Real public API, mTLS polling, pinned agent image, and mounted local engine socket.
	runtime := os.Getenv("AGENT_TEST_RUNTIME")
	image := os.Getenv("AGENT_TEST_IMAGE")
	socket, err := url.Parse(os.Getenv("AGENT_TEST_SOCKET"))
	if err != nil || socket.Scheme != "unix" ||
		(runtime != "podman" && runtime != "docker") ||
		image == "" {
		t.Fatal(
			"set AGENT_TEST_RUNTIME, AGENT_TEST_SOCKET, and AGENT_TEST_IMAGE",
		)
	}
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv(
		"DURPDEPLOY_CONTAINER_NAMESPACE",
		fmt.Sprintf("issue99-api-%d", os.Getpid()),
	)
	f := newAgentFixture(t)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	f.repo.SetSecretBox(box)
	state, err := agentstate.New(
		f.server.URL,
		[]agenttls.Fingerprint{f.serverIdentity.Fingerprint},
		"test-agent",
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := agentstate.NewStore(f.identityDir).Save(state); err != nil {
		t.Fatal(err)
	}
	canary := uuid.NewString()
	startAgentContainerAndWait(t, f, runtime, image, socket, canary)
	user, err := f.repo.Queries.CreateUser(t.Context(), db.CreateUserParams{
		Email:        "container@test.local",
		Name:         "Container E2E",
		PasswordHash: "unused",
		Role:         "admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	token, prefix, hash, err := auth.MintApiToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.Queries.CreateApiToken(
		t.Context(),
		db.CreateApiTokenParams{
			ID:          "container-e2e",
			UserID:      user.ID,
			Name:        "container-e2e",
			TokenPrefix: prefix,
			TokenHash:   hash,
			Scope:       "global",
		},
	); err != nil {
		t.Fatal(err)
	}
	deploymentRunner := runner.New(f.repo, f.broker)
	t.Cleanup(deploymentRunner.KillAll)
	app := httptest.NewServer(server.NewRouter(
		f.repo,
		deploymentRunner,
		cron.NewParser(
			cron.Minute|cron.Hour|cron.Dom|cron.Month|cron.Dow,
		),
		handler.NewAuthHandler(f.repo),
	))
	t.Cleanup(app.Close)
	client := &http.Client{Timeout: 30 * time.Second}
	request := func(method, path string, body any, status int) []byte {
		t.Helper()
		var raw []byte
		if body != nil {
			var err error
			raw, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req, err := http.NewRequestWithContext(
			t.Context(),
			method,
			app.URL+"/api/v1"+path,
			bytes.NewReader(raw),
		)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		const responseLimit = 1 << 20
		data, err := io.ReadAll(io.LimitReader(response.Body, responseLimit+1))
		if len(data) > responseLimit {
			t.Fatal("agent fixture response exceeded its limit")
		}
		if err != nil || response.StatusCode != status {
			t.Fatalf(
				"%s %s status=%d error=%v",
				method,
				path,
				response.StatusCode,
				err,
			)
		}
		assertNoRemoteCanary(t, "API response", data, canary)
		return data
	}
	var project, environment struct{ ID int64 }
	if err := json.Unmarshal(
		request(
			"POST",
			"/projects",
			map[string]string{"name": "remote-container"},
			201,
		),
		&project,
	); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(
		request(
			"POST",
			"/environments",
			map[string]string{"name": "remote-container"},
			201,
		),
		&environment,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.Queries.AddAgentEnvironmentLabel(
		t.Context(),
		db.AddAgentEnvironmentLabelParams{
			AgentID: "test-agent", EnvironmentID: environment.ID,
		},
	); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("/projects/%d", project.ID)
	request(
		"POST",
		base+"/variables",
		map[string]string{"name": "SELECTED", "value": "selected"},
		201,
	)
	request(
		"POST",
		base+"/variables",
		map[string]string{"name": "UNRELATED", "value": "unrelated"},
		201,
	)
	request("POST", base+"/variables", map[string]any{
		"name": "REDACTION_CANARY", "value": canary, "secret": true,
	}, 201)
	selected := []string{"SELECTED", "REDACTION_CANARY"}
	for _, step := range []struct {
		interpreter, image, script string
		variables                  []string
	}{
		{"bash", bashImage, `set -eu
test "$SELECTED" = selected
test "${UNRELATED-unset}" = unset
test -n "$REDACTION_CANARY"
printf 'bash-ok=%s' "${REDACTION_CANARY:0:16}"
printf '%s\n' "${REDACTION_CANARY:16}"`, selected},
		{"python3", pythonImage, `import os
assert os.environ['SELECTED'] == 'selected' and 'UNRELATED' not in os.environ
canary = os.environ['REDACTION_CANARY']
assert canary
print('python-ok=' + canary[:16], end='', flush=True)
print(canary[16:], flush=True)`, selected},
		{"pwsh", powerShellImage, `if ($env:SELECTED -ne 'selected' -or $env:UNRELATED) { exit 1 }
$canary = $env:REDACTION_CANARY
if (!$canary) { exit 1 }
[Console]::Write('pwsh-ok=' + $canary.Substring(0, 16))
[Console]::WriteLine($canary.Substring(16))`, selected},
		{"bash", bashImage, `test "$SELECTED" = selected; test "$UNRELATED" = unrelated; printf 'all-ok\n'`, []string{}},
	} {
		request("POST", base+"/steps", map[string]any{
			"name":                 step.interpreter,
			"script_body":          step.script,
			"interpreter":          step.interpreter,
			"execution_target":     "agent",
			"agent_execution_mode": "container",
			"container_image":      step.image,
			"variable_names":       step.variables,
			"timeout_seconds":      120,
		}, 201)
	}
	var release, deployment struct{ ID int64 }
	if err := json.Unmarshal(
		request(
			"POST",
			base+"/releases",
			map[string]string{"version": "v1"},
			201,
		),
		&release,
	); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(
		request("POST", base+"/deployments", map[string]int64{
			"release_id": release.ID, "environment_id": environment.ID,
		}, 201),
		&deployment,
	); err != nil {
		t.Fatal(err)
	}
	assertAgentContainerDeploymentLogs(t, f, request, deployment.ID)
	// A later edit cannot change the release/deployment's execution mode.
	request(
		"PUT",
		base+"/steps/1",
		map[string]string{
			"name":             "host",
			"script_body":      "echo host",
			"execution_target": "agent",
		},
		200,
	)
	snapshots, err := f.repo.Queries.ListDeploymentSteps(
		t.Context(),
		deployment.ID,
	)
	if err != nil || len(snapshots) != 4 ||
		snapshots[0].AgentExecutionMode != "container" {
		t.Fatalf("snapshots=%+v error=%v", snapshots, err)
	}
}

func startAgentContainerAndWait(
	t *testing.T,
	f agentFixture,
	runtime, image string,
	socket *url.URL,
	canary string,
) {
	t.Helper()
	name := fmt.Sprintf("issue99-agent-%s-%d", runtime, os.Getpid())
	clientArgs := []string{"--host=" + socket.String()}
	if runtime == "podman" {
		clientArgs = []string{"--remote", "--url=" + socket.String()}
	}
	if os.Getenv("GITLAB_CI") == "true" {
		fixtures := []string{bashImage, pythonImage, powerShellImage}
		for _, fixture := range fixtures {
			args := []string{
				"../../scripts/ensure_fixture_image.sh", fixture, runtime,
			}
			cmd := exec.CommandContext(t.Context(), "bash",
				append(args, clientArgs...)...)
			cmd.Stderr = os.Stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("prepare %s: %v", fixture, err)
			}
		}
	}
	args := append(
		clientArgs,
		"run",
		"--detach",
		"--name="+name,
		"--network=host",
		"--read-only",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges",
		"--security-opt=label=disable",
		fmt.Sprintf("--user=%d:%d", os.Getuid(), os.Getgid()),
		"--tmpfs=/tmp:size=64m,mode=1777",
		"--volume="+f.identityDir+":/var/lib/durpdeploy-agent",
		"--volume="+socket.Path+":/run/durpdeploy/runtime.sock:ro",
		"--env=DURPDEPLOY_AGENT_CONTAINER_ENABLED=true",
		"--env=DURPDEPLOY_AGENT_CONTAINER_RUNTIME="+runtime,
		"--env=DURPDEPLOY_AGENT_CONTAINER_SOCKET=unix:///run/durpdeploy/runtime.sock",
	)
	if runtime == "podman" {
		args = append(args, "--userns=keep-id")
	}
	info, err := os.Stat(socket.Path)
	if err != nil {
		t.Fatal(err)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		args = append(args, fmt.Sprintf("--group-add=%d", stat.Gid))
	}
	args = append(args, image)
	if output, err := exec.Command(runtime, args...).
		CombinedOutput(); err != nil {
		t.Fatalf("start agent: %v: %s", err, output)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		output, err := exec.CommandContext(ctx,
			runtime, append(clientArgs, "logs", name)...).CombinedOutput()
		if err != nil {
			t.Errorf("read agent diagnostics: %v", err)
		}
		assertNoRemoteCanary(t, "agent diagnostics", output, canary)
		if output, err := exec.Command(runtime, append(clientArgs, "rm", "--force", "--volumes", name)...).
			CombinedOutput(); err != nil {
			t.Errorf("remove agent: %v: %s", err, output)
		}
	})
	deadline := time.Now().Add(time.Minute)
	for {
		agent, err := f.repo.Queries.GetAgent(t.Context(), "test-agent")
		if err != nil {
			t.Fatal(err)
		}
		if agent.AgentProtocol.String == "agent/3" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("agent did not report v3 readiness")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func assertAgentContainerDeploymentLogs(
	t *testing.T,
	f agentFixture,
	request func(method, path string, body any, status int) []byte,
	deploymentID int64,
) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Minute)
	for {
		var result struct{ Status string }
		if err := json.Unmarshal(
			request(
				"GET",
				fmt.Sprintf("/deployments/%d", deploymentID),
				nil,
				200,
			),
			&result,
		); err != nil {
			t.Fatal(err)
		}
		if result.Status == "succeeded" {
			break
		}
		if result.Status == "failed" ||
			result.Status == "cleanup_unconfirmed" ||
			time.Now().After(deadline) {
			runs, err := f.repo.Queries.ListRemoteStepRunsByDeployment(
				t.Context(), deploymentID,
			)
			if err != nil {
				t.Logf("read remote step states: %v", err)
			}
			for _, run := range runs {
				t.Logf("remote step[%d] state=%s", run.StepIndex, run.State)
			}
			t.Fatalf("container deployment status=%s", result.Status)
		}
		time.Sleep(100 * time.Millisecond)
	}
	path := fmt.Sprintf("/deployments/%d", deploymentID)
	for _, surface := range []string{
		"/logs", "/logs.txt", "/logs/stream", "/logs/stream?format=structured",
		"/logs/stream?format=ndjson",
	} {
		logs := request("GET", path+surface, nil, 200)
		for _, marker := range []string{
			"bash-ok=[REDACTED]", "python-ok=[REDACTED]", "pwsh-ok=[REDACTED]", "all-ok",
		} {
			if !bytes.Contains(logs, []byte(marker)) {
				t.Fatalf("missing %s in %s", marker, surface)
			}
		}
	}
}

func assertNoRemoteCanary(
	t *testing.T,
	surface string,
	data []byte,
	canary string,
) {
	t.Helper()
	for _, fragment := range []string{canary[:16], canary[16:]} {
		if bytes.Contains(data, []byte(fragment)) {
			t.Errorf("%s exposed part of the synthetic canary", surface)
			return
		}
	}
}
