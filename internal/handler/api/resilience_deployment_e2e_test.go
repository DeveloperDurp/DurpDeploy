//go:build e2e

package api_test

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"durpdeploy/internal/config"
	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
)

func TestBoundedDeploymentRecoveryAPIE2E(t *testing.T) {
	if os.Getenv("DURPDEPLOY_RESILIENCE_RUNTIME") != "docker" {
		t.Skip("run with make resilience-full for the capped Docker fixture")
	}
	const socket = "unix:///runtime.sock"
	if os.Getenv("DOCKER_HOST") != socket ||
		os.Getenv("DURPDEPLOY_CONTAINER_URL") != socket {
		t.Fatal("deployment fixture requires its mounted local Docker socket")
	}
	namespace := os.Getenv("DURPDEPLOY_RESILIENCE_NAMESPACE")
	if !regexp.MustCompile(`^artifact-e2e-resilience-[A-Za-z0-9]+$`).
		MatchString(namespace) {
		t.Fatal("the resilience wrapper must supply an owned namespace")
	}
	runtime, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("DURPDEPLOY_CONTAINER_RUNTIME", "docker")
	t.Setenv("DURPDEPLOY_RESILIENCE_DOCKER", runtime)
	binary, err := filepath.Abs(
		"../../../scripts/resilience_workload_runtime.sh",
	)
	if err != nil {
		t.Fatal(err)
	}
	limits := config.Defaults().Limits.Container
	limits.PIDs = 64
	f := newNamespacedArtifactE2E(t, namespace, &limits, binary)
	f.client.Timeout = 5 * time.Second
	f.omitFailurePayloads = true
	go f.h.runner.ServeQueue(t.Context())
	head, tail := createResilienceReleases(t, f)

	active := verificationDeploy(t, f, head)
	activePath := fmt.Sprintf("/api/v1/deployments/%d", active.ID)
	waitVerificationLog(t, f, activePath, "resilience-ready")
	id := waitDeploymentStepContainer(t, f, activePath, "resilience")
	if got := stagingRuntime(t, "inspect", "--format={{.HostConfig.NanoCpus}} "+
		"{{.HostConfig.Memory}} {{.HostConfig.PidsLimit}}", id); got !=
		"250000000 134217728 64" {
		t.Fatalf("unexpected test workload resource limits: %q", got)
	}

	var queued [2]db.Deployment
	var requests atomic.Int32
	dispatch := make(chan struct{})
	gateway := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == int32(len(queued)) {
				close(dispatch)
			}
			select {
			case <-dispatch:
				f.server.Config.Handler.ServeHTTP(w, r)
			case <-r.Context().Done():
			}
		}))
	t.Cleanup(gateway.Close)
	concurrent := *f
	concurrent.baseURL = gateway.URL
	t.Run("concurrent submissions", func(t *testing.T) {
		for index := range queued {
			t.Run(fmt.Sprint(index), func(t *testing.T) {
				t.Parallel()
				queued[index] = verificationDeploy(t, &concurrent, tail)
			})
		}
	})
	for _, deployment := range queued {
		if deployment.ID <= 0 || deployment.Status != "queued" {
			t.Fatalf("concurrent deployment did not queue: %d %s",
				deployment.ID, deployment.Status)
		}
	}
	if queued[0].ID == queued[1].ID {
		t.Fatal("concurrent submissions returned the same deployment")
	}
	slices.SortFunc(queued[:], func(a, b db.Deployment) int {
		return cmp.Compare(a.ID, b.ID)
	})
	cancelledPath := fmt.Sprintf("/api/v1/deployments/%d", queued[0].ID)
	f.api(t, http.MethodPost, cancelledPath+"/cancel", nil, http.StatusOK)
	waitVerificationStatus(t, f, queued[0].ID, "cancelled")
	f.api(t, http.MethodPost, activePath+"/cancel", nil, http.StatusOK)
	waitVerificationStatus(t, f, active.ID, "cancelled")
	f.completion(t, queued[1].ID, events.DeploymentSucceeded)
	if logs := f.api(t, http.MethodGet, cancelledPath+"/logs", nil,
		http.StatusOK); strings.Contains(string(logs), "resilience-queued") {
		t.Fatal("the cancelled queued workload executed")
	}

	assertResilienceDeploymentCleanup(t, f, active.ID, queued)
}

func createResilienceReleases(
	t *testing.T,
	f *artifactE2E,
) (db.Release, db.Release) {
	t.Helper()
	const image = "harbor.durp.info/dockerhub/library/bash:5.2"
	var step struct {
		ID int64 `json:"id"`
	}
	decodeStepLogTest(t, f.api(t, http.MethodPost, f.base()+"/steps",
		map[string]string{
			"name": "resilience active",
			"script_body": "printf ready > \"$DURPDEPLOY_STAGE_DIR/ready\"\n" +
				"echo resilience-ready\nsleep 30",
			"container_image": image,
		}, http.StatusCreated), &step)
	active := verificationRelease(t, f, "resilience-active")
	f.api(t, http.MethodDelete, fmt.Sprintf("%s/steps/%d", f.base(), step.ID),
		nil, http.StatusNoContent)
	f.api(t, http.MethodPost, f.base()+"/steps", map[string]string{
		"name": "resilience queued", "script_body": "echo resilience-queued",
		"container_image": image,
	}, http.StatusCreated)
	return active, verificationRelease(t, f, "resilience-queued")
}

func assertResilienceDeploymentCleanup(
	t *testing.T, f *artifactE2E, active int64, queued [2]db.Deployment,
) {
	t.Helper()
	for _, id := range []int64{active, queued[0].ID, queued[1].ID} {
		_, err := f.h.repo.Queries.GetDeploymentSlot(t.Context(), id)
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("deployment %d retained its lane: %v", id, err)
		}
	}
	logs, err := f.h.repo.Queries.ListAuditLogsFiltered(t.Context(),
		db.ListAuditLogsFilteredParams{
			FAction:   sql.NullString{String: "cancel_deployment", Valid: true},
			PageLimit: 3,
		})
	if err != nil || len(logs) != 2 || !logs[0].UserID.Valid ||
		logs[0].UserID != logs[1].UserID ||
		logs[0].EntityID.Int64 != active ||
		logs[1].EntityID.Int64 != queued[0].ID {
		t.Fatal(
			"cancellations are missing their actor or deployment attribution",
		)
	}
	filter := "--filter=label=io.durpdeploy.namespace=docker:" +
		os.Getenv("DURPDEPLOY_CONTAINER_NAMESPACE")
	if stagingRuntime(t, "ps", "--all", "--quiet", filter) != "" ||
		stagingRuntime(t, "volume", "ls", "--quiet", filter) != "" {
		t.Fatal("terminal deployments left a workload or staging volume")
	}
}
