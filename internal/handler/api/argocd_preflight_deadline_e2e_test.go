//go:build e2e

package api_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
)

func TestArgoPackagePreflightDeadlineReleasesQueueAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	setupArgoPackage(t, f, upstream)
	firstPlan := prepareArgoPackage(t, f, verificationRelease(t, f, "1.0.0").ID)
	nextPlan := prepareArgoPackage(t, f, verificationRelease(t, f, "1.0.1").ID)
	var first, next db.Deployment
	syncPath := f.base() + "/argocd/sync"
	decodeLifecycleTest(
		t, f.api(t, "POST", syncPath, argoPackageInput(firstPlan), 201), &first,
	)
	waitArgoState(t, f, first.ID, "submitting")

	// Neither request runs for the client's 15-second HTTP timeout. The second
	// request instead reaches the poll's 20-second aggregate deadline.
	clusterStarted, resumeCluster := upstream.PauseNextClusterGet(t)
	defer resumeCluster()
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		pollArgoNow(t, f, first, f.h.runner)
	}()
	select {
	case <-clusterStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("preflight did not check the cluster")
	}
	clusterDelay := time.NewTimer(11 * time.Second)
	defer clusterDelay.Stop()
	decodeLifecycleTest(
		t, f.api(t, "POST", syncPath, argoPackageInput(nextPlan), 201), &next,
	)
	if next.Status != "queued" {
		t.Fatalf("successor status = %q, want queued", next.Status)
	}
	appStarted, resumeApp := upstream.PauseNextGet(t)
	defer resumeApp()
	<-clusterDelay.C
	resumeCluster()
	select {
	case <-appStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("preflight did not check the Application")
	}
	select {
	case <-pollDone:
	case <-time.After(15 * time.Second):
		t.Fatal("preflight deadline did not end the poll")
	}
	path := fmt.Sprintf("/api/v1/deployments/%d", first.ID)
	var result db.Deployment
	decodeLifecycleTest(t, f.api(t, "GET", path, nil, 200), &result)
	if result.Status != "failed" {
		t.Fatalf("deployment status = %q, want failed", result.Status)
	}
	logs := f.api(t, "GET", path+"/logs", nil, 200)
	if !strings.Contains(string(logs), "deployment prerequisite deadline") {
		t.Fatal("deployment log omitted the preflight deadline")
	}
	repositories, applications := upstream.ManagedWrites()
	if upstream.AppProjectWrites() != 0 || repositories != 0 ||
		applications != 0 || upstream.Posts() != 0 {
		t.Fatal("timed-out preflight sent an ArgoCD write")
	}
	settleArgoPackage(t, f, next, "succeeded")
	if upstream.Posts() != 1 {
		t.Fatal("queued successor did not submit synchronization once")
	}
}
