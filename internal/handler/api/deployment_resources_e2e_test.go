//go:build e2e

package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/events"
)

func TestDeploymentStepResourcesE2E(t *testing.T) {
	for _, scenario := range []string{"ordinary", "artifact_handoff"} {
		t.Run(scenario, func(t *testing.T) {
			// Given: API-created steps block so their live limits can be read.
			f := newArtifactE2E(t)
			names := []string{"producer"}
			if scenario == "artifact_handoff" {
				names = append(names, "consumer")
			}
			createDeploymentResourceProbeSteps(t, f, names)
			// When: the public API runs the release and each step.
			release := verificationRelease(t, f, "resources")
			deployment := verificationDeploy(t, f, release)
			path := fmt.Sprintf("/api/v1/deployments/%d", deployment.ID)
			for _, name := range names {
				verifyRunningDeploymentStepResources(t, f, path, name)
			}
			f.completion(t, deployment.ID, events.DeploymentSucceeded)
			logs := f.api(t, "GET", path+"/logs", nil, 200)
			if !strings.Contains(
				string(logs),
				names[len(names)-1]+"-complete",
			) {
				t.Fatalf("step did not finish: %s", logs)
			}
		})
	}
}

func verifyRunningDeploymentStepResources(
	t *testing.T,
	f *artifactE2E,
	path, name string,
) {
	t.Helper()
	waitVerificationLog(t, f, path, name+"-ready")
	id := waitDeploymentStepContainer(t, f, path, name)
	// Then: no RAM/CPU ceiling, with PID/root isolation retained.
	raw := stagingRuntime(t, "inspect",
		"--format={{json .HostConfig}}", id)
	var limits struct {
		Memory         int64
		NanoCPUs       int64
		CPUQuota       int64
		PidsLimit      int64
		ReadonlyRootfs bool
	}
	if err := json.Unmarshal([]byte(raw), &limits); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s runtime limits: %+v", name, limits)
	if limits.Memory != 0 || limits.NanoCPUs != 0 ||
		limits.CPUQuota > 0 {
		t.Fatalf("step resource ceilings: %+v", limits)
	}
	if limits.PidsLimit != 128 || !limits.ReadonlyRootfs {
		t.Fatalf("step isolation changed: %+v", limits)
	}
	// The step can exit as soon as the marker exists.
	stagingRuntime(t, "exec", "--detach", id, "touch", "/tmp/finish")
}

func waitDeploymentStepContainer(
	t *testing.T, f *artifactE2E, path, name string,
) string {
	t.Helper()
	engine := os.Getenv("DURPDEPLOY_CONTAINER_RUNTIME")
	scope := engine + ":" + os.Getenv("DURPDEPLOY_CONTAINER_NAMESPACE")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		ids := strings.Fields(stagingRuntimeCommand(t, ctx, engine,
			"ps", "--quiet", "--filter=label=io.durpdeploy.namespace="+scope,
			"--filter=label=io.durpdeploy.attempt"))
		switch len(ids) {
		case 0:
			time.Sleep(50 * time.Millisecond)
		case 1:
			return ids[0]
		default:
			t.Fatalf("%s has multiple running step containers: %v", name, ids)
		}
	}
	logs := f.api(t, "GET", path+"/logs", nil, 200)
	t.Fatalf(
		"%s has no running step container; deployment logs: %s", name, logs,
	)
	return ""
}

func createDeploymentResourceProbeSteps(
	t *testing.T,
	f *artifactE2E,
	names []string,
) {
	t.Helper()
	for index, name := range names {
		script := "printf payload > \"$DURPDEPLOY_STAGE_DIR/data\"\n"
		if name == "consumer" {
			script = "test \"$(cat \"$DURPDEPLOY_STAGE_DIR/data\")\" = payload\n"
		}
		script += fmt.Sprintf(`echo %s-ready
while [ ! -e /tmp/finish ]; do sleep 0.05; done
echo %s-complete
`, name, name)
		f.api(t, "POST", f.base()+"/steps", map[string]any{
			"name": name, "sort_order": index,
			"script_body":     "set -eu\n" + script,
			"container_image": "harbor.durp.info/dockerhub/library/bash:5.2",
		}, 201)
	}
}
