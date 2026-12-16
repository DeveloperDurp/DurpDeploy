//go:build e2e

package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"github.com/google/uuid"
)

func TestArtifactCredentialRotationE2E(t *testing.T) {
	// Given: an immutable release pinned using the original bearer credential.
	f := newArtifactE2E(t)
	_, release := f.createArtifactRelease(
		t,
		`set -eu; test "$(cat "$ARTIFACT_PATH/app.txt")" = package; echo rotation-readable`,
	)
	pinPath := fmt.Sprintf("%s/releases/%d/artifact", f.base(), release.ID)
	before := f.api(t, "GET", pinPath, nil, 200)
	f.changeCredential("rotated-artifact-secret")

	// When: the public API rotates credentials and deploys that existing release.
	update := f.api(
		t,
		"PUT",
		f.base()+"/package-repository",
		map[string]string{
			"url_template": f.upstream + "/{version}.zip",
			"auth_type":    "bearer", "credential": "rotated-artifact-secret",
		},
		200,
	)
	body := f.api(t, "POST", f.base()+"/deployments", map[string]int64{
		"release_id": release.ID, "environment_id": f.environment.ID,
	}, 201)
	var deployment db.Deployment
	if err := json.Unmarshal(body, &deployment); err != nil {
		t.Fatal(err)
	}
	f.completion(t, deployment.ID, events.DeploymentSucceeded)

	// Then: the new credential works without changing the pin or exposing secrets.
	after := f.api(t, "GET", pinPath, nil, 200)
	if !bytes.Equal(before, after) {
		t.Fatal("credential rotation changed the immutable pin")
	}
	logs := f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/deployments/%d/logs", deployment.ID),
		nil,
		200,
	)
	if !strings.Contains(string(logs), "rotation-readable") {
		t.Fatal("pinned package was not read after rotation")
	}
	read := f.api(
		t,
		"GET",
		f.base()+"/package-repository",
		nil,
		200,
	)
	for _, response := range [][]byte{before, update, body, after, logs, read} {
		if bytes.Contains(response, []byte("artifact-secret")) {
			t.Fatal("repository credential exposed in API response or logs")
		}
	}
}

func TestArtifactCredentialRejectionDiagnosticsE2E(t *testing.T) {
	canary := uuid.NewString()
	probe := &artifactCredentialLogProbe{canary: canary}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(probe, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previous)
		if !probe.observed.Load() {
			t.Error("no artifact request diagnostic reached the probe")
		}
		if probe.exposed.Load() {
			t.Error(
				"an application diagnostic exposed the synthetic credential",
			)
		}
	})
	f := newArtifactE2E(t)
	f.omitFailurePayloads = true
	f.changeCredential(canary)
	apiPath := f.base() + "/package-repository"
	webPath := strings.TrimPrefix(apiPath, "/api/v1")
	sourceURL := f.upstream + "/{version}.zip"
	settings := map[string]string{
		"url_template": sourceURL, "auth_type": "bearer", "credential": canary,
	}
	saved := f.api(t, "PUT", apiPath, settings, 200)
	assertInterpreterCanaryAbsent(t, "saved repository", string(saved), canary)
	before, err := f.h.repo.Queries.GetProjectArtifactRepository(
		t.Context(),
		f.project.ID,
	)
	if err != nil {
		t.Fatal("could not capture the saved repository state")
	}
	version := map[string]string{"version": "credential-check"}
	good := f.api(t, "POST", apiPath+"/test", version, 200)
	assertInterpreterCanaryAbsent(
		t,
		"successful download",
		string(good),
		canary,
	)

	settings["url_template"] = sourceURL + "?credential=" + canary
	apiError := f.api(t, "PUT", apiPath, settings, 422)
	webError := f.web(t, "POST", webPath, url.Values{
		"url_template": {settings["url_template"]}, "auth_type": {"bearer"},
		"credential": {canary},
	}, 422)
	assertInterpreterCanaryAbsent(
		t,
		"rejected API URL",
		string(apiError),
		canary,
	)
	assertInterpreterCanaryAbsent(t, "rejected browser URL", webError, canary)
	webError = f.web(t, "POST", webPath, url.Values{
		"url_template": {sourceURL}, "auth_type": {"bearer"},
		"username": {"unexpected-bearer-username"}, "credential": {canary},
	}, 422)
	if !strings.Contains(webError, sourceURL) {
		t.Fatal("authentication error cleared a valid repository URL")
	}
	assertInterpreterCanaryAbsent(
		t,
		"browser authentication error",
		webError,
		canary,
	)
	apiRead := f.api(t, "GET", apiPath, nil, 200)
	if !bytes.Equal(saved, apiRead) {
		t.Fatal("rejected settings changed the active repository")
	}
	after, err := f.h.repo.Queries.GetProjectArtifactRepository(
		t.Context(),
		f.project.ID,
	)
	if err != nil || after != before {
		t.Fatal(
			"rejected settings changed stored repository credentials or metadata",
		)
	}
	webRead := f.web(
		t,
		"GET",
		webPath+"/edit",
		nil,
		200,
		func(r *http.Request) {
			r.URL.RawQuery = url.Values{"probe": {canary}}.Encode()
			r.Header.Set("Authorization", "Bearer "+canary)
		},
	)
	assertInterpreterCanaryAbsent(t, "saved browser settings", webRead, canary)

	f.changeCredential(uuid.NewString())
	apiError = f.api(t, "POST", apiPath+"/test", version, 502)
	webError = f.web(t, "POST", webPath+"/test", url.Values{
		"version": {version["version"]},
	}, 200)
	if !strings.Contains(
		webError,
		"Could not retrieve and validate this ZIP.",
	) {
		t.Fatal("browser did not report the failed download")
	}
	assertInterpreterCanaryAbsent(
		t,
		"API download error",
		string(apiError),
		canary,
	)
	assertInterpreterCanaryAbsent(t, "browser download error", webError, canary)
}

type artifactCredentialLogProbe struct {
	canary   string
	observed atomic.Bool
	exposed  atomic.Bool
}

func (p *artifactCredentialLogProbe) Write(record []byte) (int, error) {
	if bytes.Contains(record, []byte(`"msg":"request"`)) &&
		bytes.Contains(record, []byte("/package-repository/edit")) {
		p.observed.Store(true)
	}
	for _, fragment := range []string{p.canary[:16], p.canary[16:]} {
		if bytes.Contains(record, []byte(fragment)) {
			p.exposed.Store(true)
			break
		}
	}
	return len(record), nil
}

const artifactWorkloadImage = "harbor.durp.info/dockerhub/library/bash:5.2"

func (f *artifactE2E) createArtifactRelease(
	t *testing.T,
	script string,
) (db.PackageRepository, db.Release) {
	t.Helper()
	// A pinned package needs both a staging container and a Bash workload.
	f.completionTimeout = max(f.completionTimeout, time.Minute)
	body := f.api(
		t,
		"PUT",
		f.base()+"/package-repository",
		map[string]string{
			"url_template": f.upstream + "/{version}.zip",
			"auth_type":    "bearer", "credential": "artifact-secret",
		},
		200,
	)
	var source db.PackageRepository
	if err := json.Unmarshal(body, &source); err != nil {
		t.Fatal(err)
	}
	f.api(t, "POST", f.base()+"/steps", map[string]string{
		"name": "read", "script_body": script, "interpreter": "bash",
		"container_image": artifactWorkloadImage,
	}, 201)
	body = f.api(
		t,
		"POST",
		f.base()+"/releases",
		map[string]string{"version": "1.0"},
		201,
	)
	var release db.Release
	if err := json.Unmarshal(body, &release); err != nil {
		t.Fatal(err)
	}
	// These scenarios start with a validated pin, independent of lazy creation.
	f.api(
		t,
		"POST",
		fmt.Sprintf("%s/releases/%d/refresh", f.base(), release.ID),
		nil,
		200,
	)
	return source, release
}
