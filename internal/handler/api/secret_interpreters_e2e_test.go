//go:build e2e

package api_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"github.com/google/uuid"
)

func TestSecretCanaryInterpretersAPIWebE2E(t *testing.T) {
	f := newArtifactE2E(t)
	f.omitFailurePayloads = true
	f.client.Timeout = 2 * time.Minute
	canary := uuid.NewString()
	f.api(t, "POST", f.base()+"/variables", map[string]any{
		"name": "REDACTION_CANARY", "value": canary, "secret": true,
	}, 201)
	for _, step := range []struct {
		interpreter, image, script string
	}{
		{
			"bash",
			"harbor.durp.info/dockerhub/library/bash:5.2",
			`set -eu
test -n "$REDACTION_CANARY"
printf 'bash-canary=%s' "${REDACTION_CANARY:0:16}"
printf '%s\n' "${REDACTION_CANARY:16}"`,
		},
		{
			"python3",
			"harbor.durp.info/dockerhub/library/python:3.12-alpine",
			`import os
secret = os.environ["REDACTION_CANARY"]
assert secret
print("python3-canary=" + secret[:16], end="", flush=True)
print(secret[16:], flush=True)`,
		},
		{
			"pwsh",
			"harbor.durp.info/microsoft/powershell:latest",
			`$secret = $env:REDACTION_CANARY
if (!$secret) { exit 1 }
[Console]::Write("pwsh-canary=" + $secret.Substring(0, 16))
[Console]::WriteLine($secret.Substring(16))`,
		},
	} {
		f.api(t, "POST", f.base()+"/steps", map[string]any{
			"name": step.interpreter, "interpreter": step.interpreter,
			"container_image": step.image, "script_body": step.script,
			"variable_names": []string{"REDACTION_CANARY"},
		}, 201)
	}
	var release db.Release
	response := f.api(t, "POST", f.base()+"/releases",
		map[string]string{"version": "secret-interpreters"}, 201)
	if err := json.Unmarshal(response, &release); err != nil {
		t.Fatal("could not decode the release response")
	}
	var deployment db.Deployment
	response = f.api(t, "POST", f.base()+"/deployments", map[string]int64{
		"release_id": release.ID, "environment_id": f.environment.ID,
	}, 201)
	if err := json.Unmarshal(response, &deployment); err != nil {
		t.Fatal("could not decode the deployment response")
	}
	path := fmt.Sprintf("/deployments/%d", deployment.ID)
	apiPath := "/api/v1" + path
	live := f.api(t, "GET", apiPath+"/logs/stream?format=structured", nil, 200)
	assertInterpreterCanaryRedaction(t, "stream", string(live), canary)
	var status struct{ Status string }
	if err := json.Unmarshal(
		f.api(t, "GET", apiPath+"/status", nil, 200), &status,
	); err != nil || status.Status != "succeeded" {
		t.Fatal("canary deployment did not report success")
	}
	for _, suffix := range []string{
		"/logs", "/logs/page", "/logs.txt", "/logs/stream",
		"/logs/stream?format=ndjson",
	} {
		body := f.api(t, "GET", apiPath+suffix, nil, 200)
		assertInterpreterCanaryRedaction(t, suffix, string(body), canary)
	}
	for _, suffix := range []string{
		"/logs.txt", "/logs/stream?format=structured&preview=true",
	} {
		body := f.web(t, "GET", path+suffix, nil, 200)
		assertInterpreterCanaryRedaction(t, "browser "+suffix, body, canary)
	}
	anonymous := *f
	anonymous.token, anonymous.session = "", ""
	for _, suffix := range []string{"/logs", "/logs/stream", "/logs.txt"} {
		body := anonymous.api(t, "GET", apiPath+suffix, nil, 401)
		assertInterpreterCanaryAbsent(
			t,
			"anonymous "+suffix,
			string(body),
			canary,
		)
	}
	body := anonymous.web(t, "GET", path+"/logs.txt", nil, 303)
	assertInterpreterCanaryAbsent(t, "anonymous browser export", body, canary)
}

func assertInterpreterCanaryRedaction(
	t *testing.T, surface, body, canary string,
) {
	t.Helper()
	assertInterpreterCanaryAbsent(t, surface, body, canary)
	for _, interpreter := range []string{"bash", "python3", "pwsh"} {
		if !strings.Contains(body, interpreter+"-canary=[REDACTED]") {
			t.Fatalf("%s omitted the redacted %s marker", surface, interpreter)
		}
	}
}

func assertInterpreterCanaryAbsent(t *testing.T, surface, body, canary string) {
	t.Helper()
	for _, part := range []string{canary[:16], canary[16:]} {
		if strings.Contains(body, part) {
			t.Fatalf("%s exposed part of the synthetic canary", surface)
		}
	}
}
