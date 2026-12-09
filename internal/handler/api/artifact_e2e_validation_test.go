//go:build e2e

package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
)

func (f *artifactE2E) verifyRemoteSnapshotAcceptance(
	t *testing.T,
) {
	t.Helper()
	for _, version := range []string{".", ".."} {
		f.api(
			t,
			"POST",
			f.base()+"/releases",
			map[string]string{"version": version},
			422,
		)
	}
	f.changePackage("long-name")
	rejectInvalidArtifactPull(t, f, "path-rejected", artifact.ErrInvalid)
	f.changePackage("package")
	// Keep the previously executed release snapshot frozen.
	unused := verificationRelease(t, f, "refresh-validation")
	steps, err := f.h.repo.Queries.ListStepsByProject(t.Context(), f.project.ID)
	if err != nil || len(steps) == 0 {
		t.Fatalf("missing steps: %v", err)
	}
	placement := db.SetStepExecutionTargetParams{
		ID:              steps[0].ID,
		ExecutionTarget: "agent",
	}
	if _, err := f.h.repo.DB.ExecContext(
		t.Context(),
		"UPDATE steps SET agent_execution_mode='container' WHERE id=?",
		steps[0].ID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.Queries.SetStepExecutionTarget(
		t.Context(),
		placement,
	); err != nil {
		t.Fatal(err)
	}
	f.api(
		t,
		"POST",
		f.base()+"/releases",
		map[string]string{"version": "remote-accepted"},
		201,
	)
	f.api(
		t,
		"POST",
		fmt.Sprintf("%s/releases/%d/refresh", f.base(), unused.ID),
		nil,
		200,
	)
	webBase := fmt.Sprintf("/projects/%d", f.project.ID)
	f.web(
		t,
		"POST",
		webBase+"/releases",
		url.Values{"version": {"web-remote-accepted"}},
		303,
	)
	f.web(
		t,
		"POST",
		fmt.Sprintf("%s/releases/%d/refresh", webBase, unused.ID),
		nil,
		303,
	)
	placement.ExecutionTarget = "local"
	if _, err := f.h.repo.Queries.SetStepExecutionTarget(
		t.Context(),
		placement,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.DB.ExecContext(t.Context(),
		"UPDATE steps SET agent_execution_mode='host' WHERE id=?", steps[0].ID,
	); err != nil {
		t.Fatal(err)
	}
}

func rejectInvalidArtifactPull(
	t *testing.T,
	f *artifactE2E,
	version string,
	reason error,
) {
	t.Helper()
	body := f.api(
		t,
		"POST",
		f.base()+"/releases",
		map[string]string{"version": version},
		201,
	)
	var release db.Release
	if err := json.Unmarshal(body, &release); err != nil {
		t.Fatal(err)
	}
	pinPath := fmt.Sprintf("%s/releases/%d/artifact", f.base(), release.ID)
	pendingPin := f.api(t, "GET", pinPath, nil, 200)
	if !bytes.Contains(pendingPin, []byte(`"pending":true`)) {
		t.Fatal("invalid archive fixture did not start with a pending pin")
	}
	workspace := f.h.repo.ArtifactClient.TempDir
	boundary := filepath.Dir(workspace)
	sentinel := filepath.Join(boundary, "outside-archive-workspace")
	const sentinelText = "owned fixture sentinel"
	if err := os.WriteFile(sentinel, []byte(sentinelText), 0600); err != nil {
		t.Fatal(err)
	}
	assertUnaffected := unchangedArchiveDirectory(t, boundary)
	assertClean := unchangedArchiveDirectory(t, workspace)
	body = f.api(t, "POST", f.base()+"/deployments", map[string]int64{
		"release_id": release.ID, "environment_id": f.environment.ID,
	}, 201)
	var deployment db.Deployment
	if err := json.Unmarshal(body, &deployment); err != nil {
		t.Fatal(err)
	}
	f.completion(t, deployment.ID, events.DeploymentFailed)
	if after := f.api(t, "GET", pinPath, nil, 200); !bytes.Equal(
		after,
		pendingPin,
	) {
		t.Fatal("rejected archive changed the pending release pin")
	}
	assertClean()
	assertUnaffected()
	if contents, err := os.ReadFile(sentinel); err != nil ||
		string(contents) != sentinelText {
		t.Fatal("rejected archive changed the file outside its workspace")
	}
	data := f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/deployments/%d/logs", deployment.ID),
		nil,
		200,
	)
	var logs []struct{ Line string }
	if err := json.Unmarshal(data, &logs); err != nil {
		t.Fatal("could not decode rejected artifact logs")
	}
	want := "Artifact staging failed: " + reason.Error()
	if !slices.ContainsFunc(logs, func(entry struct{ Line string }) bool {
		return entry.Line == want
	}) {
		t.Fatalf("%s did not report its expected archive rejection", version)
	}
}

func unchangedArchiveDirectory(t *testing.T, dir string) func() {
	t.Helper()
	before, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		after, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.EqualFunc(before, after, func(a, b os.DirEntry) bool {
			return a.Name() == b.Name() && a.Type() == b.Type()
		}) {
			t.Fatal("rejected archive changed a fixture directory")
		}
	}
}
