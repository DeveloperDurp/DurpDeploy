//go:build e2e

package api_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

func startRunningArgoSync(
	t *testing.T,
) (*artifactE2E, *argocdtest.Fixture, db.Deployment) {
	t.Helper()
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	release := argoRelease(t, f)
	upstream.SetMode("running")

	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/argocd/sync",
			argoInput(t, f, release),
			201,
		),
		&deployment,
	)
	waitArgoState(t, f, deployment.ID, "observing")
	return f, upstream, deployment
}

func TestArgoDeploymentWaitsForHealthyApprovedRevisionE2E(t *testing.T) {
	f, upstream, deployment := startRunningArgoSync(t)

	// Sync operation finishes while ArgoCD still reports Progressing.
	upstream.Edit(func(app map[string]any) {
		app["status"].(map[string]any)["health"].(map[string]any)["status"] = "Progressing"
	})
	upstream.Complete("Succeeded")
	pollArgoNow(t, f, deployment, f.h.runner)
	assertArgoWaitingForHealth(t, f, deployment.ID)

	page := f.web(
		t,
		"GET",
		fmt.Sprintf(
			"/projects/%d/argocd/syncs/%d",
			f.project.ID,
			deployment.ID,
		),
		nil,
		200,
	)
	if !strings.Contains(page, "Waiting for ArgoCD health") {
		t.Fatal("deployment page did not show Waiting for ArgoCD health")
	}

	// Transient Degraded during rollout keeps waiting and logs only once.
	upstream.Edit(func(app map[string]any) {
		app["status"].(map[string]any)["health"].(map[string]any)["status"] = "Degraded"
	})
	pollArgoNow(t, f, deployment, f.h.runner)
	assertArgoWaitingForHealth(t, f, deployment.ID)
	logs := argoDeploymentLogs(t, f, deployment.ID)
	if strings.Count(logs, "Waiting for ArgoCD to report healthy status") != 1 {
		t.Fatalf("expected one health wait log line, got logs:\n%s", logs)
	}

	// Healthy with pre-sync reconciledAt waits for post-sync reconciliation.
	now := time.Now().UTC().Truncate(time.Second)
	upstream.Edit(func(app map[string]any) {
		status := app["status"].(map[string]any)
		status["health"].(map[string]any)["status"] = "Healthy"
		status["reconciledAt"] = now.Add(-10 * time.Second).Format(time.RFC3339)
		status["operationState"].(map[string]any)["finishedAt"] = now.Format(
			time.RFC3339,
		)
	})
	pollArgoNow(t, f, deployment, f.h.runner)
	assertArgoWaitingForHealth(t, f, deployment.ID)

	// Non-prune OutOfSync blocks success even when Healthy and reconciled.
	upstream.Edit(func(app map[string]any) {
		status := app["status"].(map[string]any)
		status["reconciledAt"] = now.Format(time.RFC3339)
		status["sync"].(map[string]any)["status"] = "OutOfSync"
	})
	pollArgoNow(t, f, deployment, f.h.runner)
	assertArgoWaitingForHealth(t, f, deployment.ID)

	// OutOfSync from leftover unpruned resources only succeeds when Healthy.
	upstream.Edit(func(app map[string]any) {
		status := app["status"].(map[string]any)
		status["resources"] = append(
			status["resources"].([]any),
			map[string]any{
				"kind": "ConfigMap", "name": "removed",
				"namespace": "application-dev", "status": "OutOfSync",
				"requiresPruning": true,
			},
		)
	})
	pollArgoNow(t, f, deployment, f.h.runner)
	assertArgoStatus(t, f, deployment.ID, "succeeded")
	if upstream.Posts() != 1 {
		t.Fatal("health wait replayed the ArgoCD sync submission")
	}
}

func TestArgoDeploymentHealthTimeoutAndCancelE2E(t *testing.T) {
	staleFinish := time.Now().Add(-11 * time.Minute).UTC().Format(time.RFC3339)
	t.Run("degraded timeout fails", func(t *testing.T) {
		f, upstream, deployment := startRunningArgoSync(t)
		upstream.Complete("Succeeded")
		upstream.Edit(func(app map[string]any) {
			status := app["status"].(map[string]any)
			status["health"].(map[string]any)["status"] = "Degraded"
			status["operationState"].(map[string]any)["finishedAt"] = staleFinish
		})
		pollArgoNow(t, f, deployment, f.h.runner)
		assertArgoStatus(t, f, deployment.ID, "failed")
		logs := argoDeploymentLogs(t, f, deployment.ID)
		if !strings.Contains(logs, "Degraded health instead of Healthy") {
			t.Fatalf("missing health timeout failure log: %s", logs)
		}
		if strings.Contains(logs, argocdtest.PrivateValue) {
			t.Fatal("health timeout failure log leaked ArgoCD health message")
		}
	})

	t.Run("revision mismatch timeout fails", func(t *testing.T) {
		f, upstream, deployment := startRunningArgoSync(t)
		upstream.Complete("Succeeded")
		upstream.Edit(func(app map[string]any) {
			status := app["status"].(map[string]any)
			status["sync"].(map[string]any)["revision"] = strings.Repeat(
				"c",
				40,
			)
			status["operationState"].(map[string]any)["finishedAt"] = staleFinish
		})
		pollArgoNow(t, f, deployment, f.h.runner)
		assertArgoStatus(t, f, deployment.ID, "failed")
		logs := argoDeploymentLogs(t, f, deployment.ID)
		if !strings.Contains(
			logs,
			"did not report current status for the approved revision",
		) {
			t.Fatalf("missing revision mismatch failure log: %s", logs)
		}
	})

	t.Run("cancel during health wait finishes cancelled", func(t *testing.T) {
		f, upstream, deployment := startRunningArgoSync(t)
		upstream.Edit(func(app map[string]any) {
			app["status"].(map[string]any)["health"].(map[string]any)["status"] = "Progressing"
		})
		upstream.Complete("Succeeded")
		pollArgoNow(t, f, deployment, f.h.runner)
		assertArgoWaitingForHealth(t, f, deployment.ID)
		f.api(
			t,
			"POST",
			fmt.Sprintf("/api/v1/deployments/%d/cancel", deployment.ID),
			nil,
			200,
		)
		pollArgoNow(t, f, deployment, f.h.runner)
		assertArgoStatus(t, f, deployment.ID, "cancelled")
	})
}

func argoDeploymentLogs(
	t *testing.T,
	f *artifactE2E,
	deploymentID int64,
) string {
	t.Helper()
	return string(
		f.api(
			t,
			"GET",
			fmt.Sprintf("/api/v1/deployments/%d/logs", deploymentID),
			nil,
			200,
		),
	)
}

func assertArgoStatus(
	t *testing.T,
	f *artifactE2E,
	deploymentID int64,
	want string,
) {
	t.Helper()
	current, err := f.h.repo.Queries.GetDeployment(t.Context(), deploymentID)
	if err != nil || current.Status != want {
		t.Fatalf("expected status %s, got %q (%v)", want, current.Status, err)
	}
}

func assertArgoWaitingForHealth(
	t *testing.T,
	f *artifactE2E,
	deploymentID int64,
) {
	t.Helper()
	var record repository.ArgoSyncRecord
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"GET",
			fmt.Sprintf("%s/argocd/syncs/%d", f.base(), deploymentID),
			nil,
			200,
		),
		&record,
	)
	if record.Status != "running" || record.State != "observing" ||
		record.Phase != "Waiting for health" {
		t.Fatalf("unexpected sync record while waiting for health: %+v", record)
	}
}
