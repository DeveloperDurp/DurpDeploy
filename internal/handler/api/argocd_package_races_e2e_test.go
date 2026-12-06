//go:build e2e

package api_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/artifact"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/testutil"
)

type argoPackageTransport func(*http.Request) (*http.Response, error)

func (transport argoPackageTransport) RoundTrip(
	r *http.Request,
) (*http.Response, error) {
	return transport(r)
}

type argoPreparationResult struct {
	plan repository.ArgoPackagePlan
	err  error
}

func holdArgoPackagePreparation(
	t *testing.T,
	f *artifactE2E,
	releaseID int64,
) (func(), <-chan argoPreparationResult) {
	t.Helper()
	started, resume, done := make(
		chan struct{},
	), make(
		chan struct{},
	), make(
		chan struct{},
	)
	release := sync.OnceFunc(func() { close(resume) })
	base := f.h.repo.ArtifactClient.HTTP.Transport
	var first atomic.Bool
	f.h.repo.ArtifactClient.HTTP.Transport = argoPackageTransport(
		func(request *http.Request) (*http.Response, error) {
			response, err := base.RoundTrip(request)
			if err != nil || request.Method != "GET" || first.Swap(true) {
				return response, err
			}
			close(started)
			select {
			case <-resume:
				return response, nil
			case <-request.Context().Done():
				testutil.Close(t, response.Body)
				return nil, request.Context().Err()
			}
		},
	)
	result := make(chan argoPreparationResult, 1)
	go func() {
		defer close(done)
		plan, err := f.h.repo.PrepareArgoPackage(
			t.Context(), f.project.ID, releaseID)
		result <- argoPreparationResult{plan, err}
	}()
	t.Cleanup(func() {
		release()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("package preparation did not stop")
		}
	})
	select {
	case <-started:
	case <-done:
		t.Fatal("package preparation stopped before its download")
	case <-time.After(5 * time.Second):
		t.Fatal("package preparation did not reach its download")
	}
	return release, result
}

func TestArgoPackageConcurrentPreparationAPIE2E(t *testing.T) {
	for _, different := range []bool{false, true} {
		t.Run(fmt.Sprint(different), func(t *testing.T) {
			testArgoPackageConcurrentPreparation(t, different)
		})
	}
}

func testArgoPackageConcurrentPreparation(t *testing.T, different bool) {
	t.Helper()
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "concurrent-preparation")
	resume, first := holdArgoPackagePreparation(t, f, release.ID)
	if different {
		f.changePackage("file:" + argoWorkloadZIP(t, "winning-package"))
	}
	winner := prepareArgoPackage(t, f, release.ID)
	resume()
	loser := <-first
	if different {
		if !errors.Is(loser.err, artifact.ErrChecksum) {
			t.Fatalf("different first pull: %v", loser.err)
		}
	} else if loser.err != nil ||
		loser.plan.PackageSHA256 != winner.PackageSHA256 ||
		loser.plan.ChartSHA256 != winner.ChartSHA256 {
		t.Fatal("same-byte preparation did not retain one generation")
	}
	pin, err := f.h.repo.Queries.GetReleaseArtifact(
		t.Context(),
		release.ID,
	)
	if err != nil || pin.Sha256 != winner.PackageSHA256 {
		t.Fatal("concurrent preparation changed the winning pin")
	}
	if x, y := upstream.ManagedWrites(); x != 0 || y != 0 ||
		upstream.Posts() != 0 {
		t.Fatal("preparation caused an external write")
	}
}

func TestArgoPackageRefreshDuringPreparationAPIE2E(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprint(changed), func(t *testing.T) {
			testArgoPackageRefreshDuringPreparation(t, changed)
		})
	}
}

func testArgoPackageRefreshDuringPreparation(t *testing.T, changed bool) {
	t.Helper()
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "refresh-preparation")
	stale := prepareArgoPackage(t, f, release.ID)
	resume, pending := holdArgoPackagePreparation(t, f, release.ID)
	if changed {
		f.changePackage(
			"file:" + argoWorkloadZIP(t, "refreshed-package"),
		)
	}
	f.api(
		t,
		"POST",
		fmt.Sprintf("%s/releases/%d/refresh", f.base(), release.ID),
		nil,
		200,
	)
	fresh := prepareArgoPackage(t, f, release.ID)
	resume()
	if result := <-pending; !errors.Is(
		result.err,
		repository.ErrArtifactRepositoryPinned,
	) {
		t.Fatalf("old preparation survived refresh: %v", result.err)
	}
	if changed {
		if fresh.PackageSHA256 == stale.PackageSHA256 ||
			fresh.ChartSHA256 == stale.ChartSHA256 {
			t.Fatal("refresh did not capture the new package")
		}
	} else if fresh.PackageSHA256 != stale.PackageSHA256 ||
		fresh.ChartSHA256 != stale.ChartSHA256 {
		t.Fatal("unchanged package bytes did not remain stable")
	}
	f.api(
		t,
		"POST",
		f.base()+"/argocd/sync",
		argoPackageInput(stale),
		409,
	)
	f.web(
		t,
		"POST",
		fmt.Sprintf(
			"/projects/%d/releases/%d/refresh",
			f.project.ID,
			release.ID,
		),
		nil,
		303,
	)
	f.api(
		t,
		"POST",
		f.base()+"/argocd/sync",
		argoPackageInput(fresh),
		409,
	)
	pin, err := f.h.repo.Queries.GetReleaseArtifact(
		t.Context(),
		release.ID,
	)
	if err != nil || pin.Sha256 != fresh.PackageSHA256 {
		t.Fatal("old pull replaced the refreshed package checksum")
	}
	if x, y := upstream.ManagedWrites(); x != 0 || y != 0 ||
		upstream.Posts() != 0 {
		t.Fatal("stale preparation caused an external write")
	}
}

func argoFixtureJSON(t *testing.T, upstream *argocdtest.Fixture) []byte {
	t.Helper()
	var encoded []byte
	upstream.Edit(func(app map[string]any) {
		var err error
		encoded, err = json.Marshal(app)
		if err != nil {
			t.Fatal(err)
		}
	})
	return encoded
}

func TestArgoPackageRejectsInitialCollisionAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManagedCollision(t)
	before := argoFixtureJSON(t, upstream)
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "name-collision")
	f.api(t, "POST", f.base()+"/argocd/application-plan",
		map[string]int64{"release_id": release.ID}, 409)
	if !bytes.Equal(before, argoFixtureJSON(t, upstream)) ||
		upstream.Posts() != 0 {
		t.Fatal("preparation adopted or changed an unrelated Application")
	}
	if x, y := upstream.ManagedWrites(); x != 0 || y != 0 {
		t.Fatal("initial collision attempted an ArgoCD write")
	}
}

func TestArgoPackageRejectsConcurrentUpdateAPIE2E(t *testing.T) {
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManaged(t)
	setupArgoPackage(t, f, upstream)
	release := verificationRelease(t, f, "initial-update")
	plan := prepareArgoPackage(t, f, release.ID)
	var deployment db.Deployment
	decodeStepLogTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	settleArgoPackage(t, f, deployment, "succeeded")
	var expected map[string]any
	if err := json.Unmarshal(argoFixtureJSON(t, upstream), &expected); err != nil {
		t.Fatal(err)
	}
	expected["metadata"].(map[string]any)["resourceVersion"] = "external-update"
	expected["spec"].(map[string]any)["destination"].(map[string]any)["namespace"] = "external-namespace"
	encoded, err := json.Marshal(expected)
	if err != nil {
		t.Fatal(err)
	}
	f.changePackage("file:" + argoWorkloadZIP(t, "changed-update"))
	release = verificationRelease(t, f, "competing-update")
	plan = prepareArgoPackage(t, f, release.ID)
	upstream.SetMode("conflict-config")
	decodeStepLogTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(plan), 201), &deployment)
	settleArgoPackage(t, f, deployment, "failed")
	if !bytes.Equal(encoded, argoFixtureJSON(t, upstream)) {
		t.Fatal("stale write overwrote the competing Application update")
	}
	if x, y := upstream.ManagedWrites(); x != 1 || y != 2 ||
		upstream.Posts() != 1 {
		t.Fatal("conflicting update was retried or synchronized")
	}
}
