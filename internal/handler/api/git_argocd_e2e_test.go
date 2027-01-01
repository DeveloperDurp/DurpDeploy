package api_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gitargocd"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/handler/api"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/server"
	"durpdeploy/internal/testutil/gitfixture"

	"github.com/robfig/cron/v3"
)

type gitArgoFixture struct {
	router    http.Handler
	token     string
	path      string
	projectID int64
	envID     int64
}

type gitArgoSourceResponse struct {
	Source                gitsteps.Source `json:"source"`
	HasCredential         bool            `json:"has_credential"`
	CheckedAt             int64           `json:"checked_at"`
	PendingSHA            string          `json:"pending_sha"`
	AppliedSHA            string          `json:"applied_sha"`
	AppliedArgoCDRevision string          `json:"applied_argocd_revision"`
	Drifted               bool            `json:"drifted"`
	StepsDrifted          bool            `json:"steps_drifted"`
	ArgoCDDrifted         bool            `json:"argocd_drifted"`
	LastError             string          `json:"last_error"`
}

type gitArgoPreviewSummaryResponse struct {
	WorkloadPath  string                   `json:"workload_path"`
	ArchiveSHA256 string                   `json:"archive_sha256"`
	TargetChanges []gitargocd.TargetChange `json:"target_changes"`
	FileChanges   []gitargocd.FileChange   `json:"file_changes"`
	Inspections   []struct {
		Environment   string `json:"environment"`
		ManifestPath  string `json:"manifest_path"`
		Mode          string `json:"mode"`
		ChartName     string `json:"chart_name"`
		ChartVersion  string `json:"chart_version"`
		ResourceCount int    `json:"resource_count"`
	} `json:"inspections"`
	ArgoCDRevision string `json:"argocd_revision"`
}

type gitArgoPreviewResponse struct {
	RepositoryURL        string                         `json:"repository_url"`
	Branch               string                         `json:"branch"`
	Folder               string                         `json:"folder"`
	CommitSHA            string                         `json:"commit_sha"`
	Changes              []map[string]any               `json:"changes"`
	ArgoCD               *gitArgoPreviewSummaryResponse `json:"argocd"`
	RequiresConfirmation bool                           `json:"requires_confirmation"`
	PreviewToken         string                         `json:"preview_token"`
}

func newGitArgoAPI(
	t *testing.T,
	remote gitfixture.Remote,
) (gitArgoFixture, *harness) {
	t.Helper()
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	h := newAPIHarness(t)
	box, err := secret.NewBox([]byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal(err)
	}
	h.repo.SetSecretBox(box)
	h.repo.ArtifactClient.HTTP.Transport = remote.Transport
	user := seedAPIUser(t, h.repo, "git-argo@example.com", "admin")
	_, token := seedAPIToken(t, h.repo, user.ID)
	parser := cron.NewParser(
		cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow,
	)
	router := server.NewRouter(
		h.repo,
		h.runner,
		parser,
		handler.NewAuthHandler(h.repo),
	)
	f := gitArgoFixture{router: router, token: token, path: "/api/v1/projects"}
	var created struct{ ID int64 }
	f.expect(
		t,
		"POST",
		"",
		map[string]string{"name": "Git ArgoCD Project"},
		201,
		&created,
	)
	f.projectID = created.ID
	f.path = fmt.Sprintf("/api/v1/projects/%d", created.ID)

	env, err := h.repo.Queries.CreateEnvironment(
		t.Context(),
		db.CreateEnvironmentParams{Name: "dev"},
	)
	if err != nil {
		t.Fatal(err)
	}
	f.envID = env.ID

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		api.NewStepHandler(h.repo).RunGitStepChecks(ctx)
	}()
	queueDone := make(chan struct{})
	go func() {
		defer close(queueDone)
		h.runner.ServeQueue(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done; <-queueDone })
	return f, h
}

func (f gitArgoFixture) requestAs(
	t *testing.T,
	token, method, path string,
	body []byte,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(
		t.Context(),
		method,
		f.path+path,
		bytes.NewReader(body),
	)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	rr := httptest.NewRecorder()
	f.router.ServeHTTP(rr, req)
	return rr
}

func (f gitArgoFixture) request(
	t *testing.T,
	method, path string,
	body []byte,
) *httptest.ResponseRecorder {
	return f.requestAs(t, f.token, method, path, body)
}

func (f gitArgoFixture) expect(
	t *testing.T,
	method, path string,
	input any,
	wantCode int,
	output any,
) {
	t.Helper()
	var body []byte
	if input != nil {
		var err error
		body, err = json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
	}
	rr := f.request(t, method, path, body)
	if rr.Code != wantCode {
		t.Fatalf("%s %s = %d, want %d: %s",
			method, path, rr.Code, wantCode, rr.Body.String())
	}
	if output != nil {
		if err := json.Unmarshal(rr.Body.Bytes(), output); err != nil {
			t.Fatalf(
				"unmarshal %s %s: %v (%s)",
				method,
				path,
				err,
				rr.Body.String(),
			)
		}
	}
}

func (f gitArgoFixture) awaitPreview(
	t *testing.T,
	sha string,
) gitArgoPreviewResponse {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		rr := f.request(t, "GET", "/steps/git-preview", nil)
		if rr.Code == 200 {
			var result gitArgoPreviewResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.CommitSHA == sha && result.PreviewToken != "" {
				return result
			}
		} else if rr.Code != 409 {
			t.Fatalf("unexpected git-preview status: %d %s", rr.Code, rr.Body.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	status := f.request(t, "GET", "/steps/git-source", nil)
	t.Fatalf("poller did not stage %s: %s", sha, status.Body.String())
	return gitArgoPreviewResponse{}
}

func (f gitArgoFixture) awaitError(t *testing.T, substr string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var status gitArgoSourceResponse
		f.expect(t, "GET", "/steps/git-source", nil, 200, &status)
		if strings.Contains(status.LastError, substr) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	var status gitArgoSourceResponse
	f.expect(t, "GET", "/steps/git-source", nil, 200, &status)
	t.Fatalf(
		"expected last_error containing %q, got %q",
		substr,
		status.LastError,
	)
}

func (f gitArgoFixture) putTarget(
	t *testing.T,
	cfg argocd.Config,
	revision int64,
	manifestPath, namespace string,
) repository.ArgoPackageSettings {
	t.Helper()
	var out repository.ArgoPackageSettings
	f.expect(t, "PUT", "/argocd/application", repository.ArgoPackageInput{
		Config:        cfg,
		Revision:      revision,
		EnvironmentID: f.envID,
		ManifestPath:  manifestPath,
		Destination: argocd.Destination{
			Server:    "https://kubernetes.default.svc",
			Namespace: namespace,
		},
	}, 200, &out)
	return out
}

func (f gitArgoFixture) importCommit(
	t *testing.T,
	sha string,
) gitArgoPreviewResponse {
	t.Helper()
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	prev := f.awaitPreview(t, sha)
	f.expect(t, "POST", "/steps/git-import", map[string]any{
		"preview_token":       prev.PreviewToken,
		"confirm_replacement": true,
	}, 200, nil)
	return prev
}

func (f gitArgoFixture) planRelease(
	t *testing.T,
	releaseID int64,
) repository.ArgoPackagePlan {
	t.Helper()
	var plan repository.ArgoPackagePlan
	f.expect(t, "POST", "/argocd/application-plan", map[string]any{
		"release_id":     releaseID,
		"environment_id": f.envID,
	}, 200, &plan)
	return plan
}

func (f gitArgoFixture) expectStaleSync(
	t *testing.T,
	plan repository.ArgoPackagePlan,
) {
	t.Helper()
	f.expect(t, "POST", "/argocd/sync", repository.ArgoSyncInput{
		PlanID:             plan.ID,
		ReleaseID:          plan.ReleaseID,
		EnvironmentID:      plan.EnvironmentID,
		ConnectionRevision: plan.ConnectionRevision,
		Fingerprint:        plan.Fingerprint,
	}, 409, nil)
}

func gitArgoWorkloadFiles(replicas int, secretVal string) map[string]string {
	return map[string]string{
		".durpdeploy/steps.yaml":            "version: 1\nsteps: [{name: ExistingStep, script: run.sh, container_image: bash:5.2}]\n",
		".durpdeploy/run.sh":                "echo keep\n",
		".durpdeploy/argocd.yaml":           "version: 1\nworkload_path: workloads\ntargets:\n  dev:\n    manifest_path: overlays/dev\n",
		"workloads/overlays/manual/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: manual-cm\n",
		"workloads/overlays/dev/app.yaml": fmt.Sprintf(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: git-web
spec:
  replicas: %d
  selector:
    matchLabels: {app: git-web}
  template:
    metadata:
      labels: {app: git-web}
    spec:
      containers:
        - name: web
          image: example.invalid/web:1.0.0
---
apiVersion: v1
kind: Secret
metadata:
  name: git-secret
stringData:
  token: %s
---
apiVersion: traefik.io/v1alpha1
kind: IngressRoute
metadata: {name: route}
spec: {routes: [{middlewares: [{name: limit-buffering}]}]}
---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata: {name: limit-buffering}
spec: {buffering: {maxRequestBodyBytes: 10000000000}}
`, replicas, secretVal),
	}
}

func TestGitArgoCDWorkloadByteLimitAPIE2E(t *testing.T) {
	remote := gitfixture.Start(t)
	const manifest = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n"
	padding := strings.Repeat("x", gitargocd.MaxWorkloadBytes-len(manifest))
	sha := remote.Commit(t, map[string]string{
		".durpdeploy/argocd.yaml": "version: 1\nworkload_path: workloads\n",
		"workloads/cm.yaml":       manifest,
		"workloads/pad":           padding,
		"workloads/trailing":      "",
	})
	f, _ := newGitArgoAPI(t, remote)
	f.expect(t, "PUT", "/steps/git-source", map[string]string{
		"repository_url": remote.URL, "branch": "main",
	}, 204, nil)
	preview := f.awaitPreview(t, sha).ArgoCD
	empty := gitargocd.FileChange{Path: "trailing", Action: "added"}
	if preview == nil || !slices.Contains(preview.FileChanges, empty) {
		t.Fatal("missing empty file at the workload byte limit")
	}

	remote.Commit(t, map[string]string{"workloads/trailing": "x"})
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	f.awaitError(t, gitargocd.ErrWorkloadInvalid.Error())
}

func TestGitArgoCDFullLifecycleAndAuthorizationAPIE2E(t *testing.T) {
	const (
		gitUser = "argo-git-user"
		gitPass = "argo-git-secret"
	)
	remote := gitfixture.StartPrivate(t, gitUser, gitPass)
	remoteURL, err := url.Parse(remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	wantMR := "https://" + remoteURL.Host + "/team/workloads/-/merge_requests/88"
	remote.EnableMergeRequestPushOptions(t, wantMR)
	sha1 := remote.Commit(t, gitArgoWorkloadFiles(2, "top-secret-v1"))

	f, h := newGitArgoAPI(t, remote)
	upstream := argocdtest.NewManaged(t)

	// Configure a DurpDeploy-managed ArgoCD package target (no ZIP repo needed!).
	var settings repository.ArgoPackageSettings
	f.expect(t, "PUT", "/argocd/application", repository.ArgoPackageInput{
		Config:        upstream.Config,
		EnvironmentID: f.envID,
		ManifestPath:  ".",
		Destination: argocd.Destination{
			Server:    "https://kubernetes.default.svc",
			Namespace: "application-dev",
		},
	}, 200, &settings)

	// Seed Viewer, Deployer, and Maintainer project members.
	viewer := seedAPIUser(t, h.repo, "git-argo-viewer@example.com", "viewer")
	_, viewerToken := seedAPIToken(t, h.repo, viewer.ID)
	deployer := seedAPIUser(
		t,
		h.repo,
		"git-argo-deployer@example.com",
		"deployer",
	)
	_, deployerToken := seedAPIToken(t, h.repo, deployer.ID)
	maintainer := seedAPIUser(
		t,
		h.repo,
		"git-argo-maintainer@example.com",
		"maintainer",
	)
	_, maintainerToken := seedAPIToken(t, h.repo, maintainer.ID)
	for _, m := range []struct {
		userID int64
		role   string
	}{
		{viewer.ID, "viewer"},
		{deployer.ID, "deployer"},
		{maintainer.ID, "maintainer"},
	} {
		if err := h.repo.Queries.AddProjectMember(
			t.Context(),
			db.AddProjectMemberParams{
				ProjectID: f.projectID, UserID: m.userID, Role: m.role,
			},
		); err != nil {
			t.Fatal(err)
		}
	}

	// Non-admin roles cannot configure Git source.
	sourceBody, _ := json.Marshal(map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
		"username":       gitUser,
		"password":       gitPass,
	})
	for _, tok := range []string{viewerToken, deployerToken, maintainerToken} {
		if rr := f.requestAs(t, tok, "PUT", "/steps/git-source", sourceBody); rr.Code != 403 {
			t.Fatalf(
				"expected 403 for non-admin PUT git-source, got %d",
				rr.Code,
			)
		}
	}

	// Project admin connects private HTTPS Git source (unified for steps + ArgoCD).
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
		"username":       gitUser,
		"password":       gitPass,
	}, 204, nil)

	// Viewer can read source status (without credentials) and preview (with secrets redacted).
	preview1 := f.awaitPreview(t, sha1)
	if len(preview1.Changes) != 1 || preview1.ArgoCD == nil ||
		preview1.ArgoCD.WorkloadPath != "workloads" ||
		len(preview1.ArgoCD.TargetChanges) != 1 ||
		preview1.ArgoCD.TargetChanges[0].AfterManifestPath != "overlays/dev" {
		t.Fatalf("unexpected preview1: %+v", preview1)
	}
	if len(preview1.ArgoCD.Inspections) != 1 ||
		preview1.ArgoCD.Inspections[0].Mode != "yaml" ||
		preview1.ArgoCD.Inspections[0].ResourceCount != 4 {
		t.Fatalf("unexpected inspections: %+v", preview1.ArgoCD.Inspections)
	}
	viewerPreview := f.requestAs(
		t,
		viewerToken,
		"GET",
		"/steps/git-preview",
		nil,
	)
	if viewerPreview.Code != 200 {
		t.Fatalf("viewer GET git-preview = %d", viewerPreview.Code)
	}
	if strings.Contains(viewerPreview.Body.String(), "top-secret-v1") {
		t.Fatal("git-preview leaked Kubernetes Secret body to viewer")
	}
	var viewerPreviewData gitArgoPreviewResponse
	if err := json.Unmarshal(viewerPreview.Body.Bytes(), &viewerPreviewData); err != nil {
		t.Fatalf("decode viewer preview: %v", err)
	}
	if viewerPreviewData.ArgoCD == nil ||
		len(viewerPreviewData.ArgoCD.FileChanges) == 0 {
		t.Fatal("expected viewer preview file change metadata")
	}
	for _, fc := range viewerPreviewData.ArgoCD.FileChanges {
		if fc.Diff != "" {
			t.Fatalf(
				"viewer preview exposed raw file diff for %s: %q",
				fc.Path,
				fc.Diff,
			)
		}
	}
	deployerPreview := f.requestAs(
		t,
		deployerToken,
		"GET",
		"/steps/git-preview",
		nil,
	)
	if deployerPreview.Code != 200 {
		t.Fatalf("deployer GET git-preview = %d", deployerPreview.Code)
	}
	var deployerPreviewData gitArgoPreviewResponse
	if err := json.Unmarshal(deployerPreview.Body.Bytes(), &deployerPreviewData); err != nil {
		t.Fatalf("decode deployer preview: %v", err)
	}
	for _, fc := range deployerPreviewData.ArgoCD.FileChanges {
		if fc.Diff != "" {
			t.Fatalf(
				"deployer preview exposed raw file diff for %s: %q",
				fc.Path,
				fc.Diff,
			)
		}
	}
	// Verify preview caused zero ArgoCD writes.
	if repoW, appW := upstream.ManagedWrites(); repoW != 0 || appW != 0 {
		t.Fatalf("preview issued ArgoCD writes: repo=%d app=%d", repoW, appW)
	}

	// Viewer and Deployer cannot check or import.
	if rr := f.requestAs(t, viewerToken, "POST", "/steps/git-check", nil); rr.Code != 403 {
		t.Fatalf("viewer POST git-check = %d, want 403", rr.Code)
	}
	if rr := f.requestAs(t, deployerToken, "POST", "/steps/git-import",
		[]byte(`{"preview_token":"x","confirm_replacement":true}`)); rr.Code != 403 {
		t.Fatalf("deployer POST git-import = %d, want 403", rr.Code)
	}

	// Missing confirmation must return 409 when target manifest_path changes.
	f.expect(t, "POST", "/steps/git-import", map[string]any{
		"preview_token": preview1.PreviewToken,
	}, 409, nil)

	// Maintainer approves and applies commit sha1 (steps + ArgoCD) atomically.
	applyBody, _ := json.Marshal(map[string]any{
		"preview_token":       preview1.PreviewToken,
		"confirm_replacement": true,
	})
	rr := f.requestAs(
		t,
		maintainerToken,
		"POST",
		"/steps/git-import",
		applyBody,
	)
	if rr.Code != 200 {
		t.Fatalf(
			"maintainer POST git-import = %d: %s",
			rr.Code,
			rr.Body.String(),
		)
	}

	// Both project steps and ArgoCD target manifest_path were updated atomically.
	var stepsResp struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	f.expect(t, "GET", "/steps", nil, 200, &stepsResp)
	if len(stepsResp.Items) != 1 || stepsResp.Items[0].Name != "ExistingStep" {
		t.Fatalf(
			"expected ExistingStep from unified import, got %+v",
			stepsResp,
		)
	}
	f.expect(t, "GET", "/argocd/application", nil, 200, &settings)
	if settings.ManifestPath != "overlays/dev" {
		t.Fatalf("manifest_path = %q, want overlays/dev", settings.ManifestPath)
	}
	var status gitArgoSourceResponse
	f.expect(t, "GET", "/steps/git-source", nil, 200, &status)
	if !status.HasCredential || status.AppliedSHA != sha1 || status.Drifted {
		t.Fatalf("unexpected applied status: %+v", status)
	}

	// Create release 1.0.0 — freezes commit sha1 into release_argocd_git_snapshots.
	var rel1 db.Release
	f.expect(
		t,
		"POST",
		"/releases",
		map[string]string{"version": "1.0.0"},
		201,
		&rel1,
	)
	if rel1.CommitSha != sha1 || rel1.RepositoryUrl != remote.URL {
		t.Fatalf("release provenance mismatch: %+v", rel1)
	}

	// Commit a new revision sha2 (with updated replicas) and approve it.
	sha2 := remote.Commit(t, gitArgoWorkloadFiles(5, "top-secret-v2"))
	if rr := f.requestAs(t, maintainerToken, "POST", "/steps/git-check", nil); rr.Code != 202 {
		t.Fatalf(
			"maintainer POST git-check = %d: %s",
			rr.Code,
			rr.Body.String(),
		)
	}
	preview2 := f.awaitPreview(t, sha2)
	f.expect(t, "POST", "/steps/git-import", map[string]any{
		"preview_token":       preview2.PreviewToken,
		"confirm_replacement": true,
	}, 200, nil)

	// Preparing release 1.0.0 MUST still freeze sha1 (immutable release snapshot!).
	var plan1 repository.ArgoPackagePlan
	f.expect(t, "POST", "/argocd/application-plan", map[string]any{
		"release_id":     rel1.ID,
		"environment_id": f.envID,
	}, 200, &plan1)
	if len(plan1.Resources) != 4 || plan1.Resources[3].Kind != "Middleware" ||
		plan1.GitCommitSHA != sha1 ||
		plan1.GitRepositoryURL != remote.URL {
		t.Fatalf("expected frozen sha1 in plan1, got %+v", plan1)
	}

	// Deployer can prepare and submit ArgoCD sync for frozen release 1.0.0.
	syncBody, _ := json.Marshal(repository.ArgoSyncInput{
		PlanID:             plan1.ID,
		ReleaseID:          plan1.ReleaseID,
		EnvironmentID:      plan1.EnvironmentID,
		ConnectionRevision: plan1.ConnectionRevision,
		Fingerprint:        plan1.Fingerprint,
	})
	syncRR := f.requestAs(t, deployerToken, "POST", "/argocd/sync", syncBody)
	if syncRR.Code != 201 {
		t.Fatalf(
			"deployer POST argocd/sync = %d: %s",
			syncRR.Code,
			syncRR.Body.String(),
		)
	}
	var dep db.Deployment
	if err := json.Unmarshal(syncRR.Body.Bytes(), &dep); err != nil {
		t.Fatal(err)
	}
	// Drive ArgoCD package deployment to completion against fake ArgoCD.
	deadline := time.Now().Add(15 * time.Second)
	settled := false
	for time.Now().Before(deadline) {
		if reqRow, reqErr := h.repo.Queries.GetArgoSyncRequest(
			t.Context(), dep.ID,
		); reqErr == nil {
			_, _ = h.repo.Queries.UpdateArgoSyncObservation(
				t.Context(),
				db.UpdateArgoSyncObservationParams{
					DeploymentID:  dep.ID,
					State:         reqRow.State,
					Phase:         reqRow.Phase,
					LastCheckedAt: 0,
					ExpectedState: reqRow.State,
				},
			)
		}
		h.runner.Run(t.Context(), dep.ID, dep.ReleaseID, dep.EnvironmentID)
		got, err := h.repo.Queries.GetDeployment(t.Context(), dep.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status == "succeeded" {
			settled = true
			break
		}
		if got.Status == "failed" || got.Status == "cancelled" {
			t.Fatalf("ArgoCD Git deployment ended in %s", got.Status)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !settled {
		t.Fatal("ArgoCD Git deployment did not settle as succeeded")
	}

	// Manual manifest_path edit triggers drift warning.
	f.expect(t, "PUT", "/argocd/application", repository.ArgoPackageInput{
		Config:        upstream.Config,
		Revision:      settings.Connection.Revision,
		EnvironmentID: f.envID,
		ManifestPath:  "overlays/manual",
		Destination: argocd.Destination{
			Server:    "https://kubernetes.default.svc",
			Namespace: "application-dev",
		},
	}, 200, &settings)
	f.expect(t, "GET", "/steps/git-source", nil, 200, &status)
	if !status.Drifted || !status.ArgoCDDrifted {
		t.Fatalf(
			"expected drifted=true after manual manifest_path edit: %+v",
			status,
		)
	}

	// Unified Export ZIP includes both steps.yaml and argocd.yaml + workloads.
	zipRR := f.request(t, "GET", "/steps/git-export", nil)
	if zipRR.Code != 200 {
		t.Fatalf("GET git-export = %d: %s", zipRR.Code, zipRR.Body.String())
	}
	zr, err := zip.NewReader(
		bytes.NewReader(zipRR.Body.Bytes()),
		int64(zipRR.Body.Len()),
	)
	if err != nil {
		t.Fatalf("invalid git-export zip: %v", err)
	}
	var sawSteps, sawManifest bool
	for _, zf := range zr.File {
		if zf.Name == ".durpdeploy/steps.yaml" {
			sawSteps = true
		}
		if zf.Name == ".durpdeploy/argocd.yaml" {
			sawManifest = true
		}
	}
	if !sawSteps || !sawManifest {
		t.Fatalf(
			"exported ZIP missing manifests: steps=%v argocd=%v",
			sawSteps, sawManifest,
		)
	}

	// Unified Export push creates a new branch + auto-MR with both steps.yaml and argocd.yaml.
	var pushRes gitsteps.PushResult
	f.expect(t, "POST", "/steps/git-export/push", map[string]any{
		"branch":               "durpdeploy/argocd-drift-export",
		"create_merge_request": true,
	}, 201, &pushRes)
	if pushRes.Branch != "durpdeploy/argocd-drift-export" ||
		pushRes.MergeRequestURL != wantMR ||
		pushRes.MergeRequestStatus != "created" {
		t.Fatalf("unexpected push result: %+v", pushRes)
	}
	if got := remote.ReadBranchFile(t, pushRes.Branch, ".durpdeploy/steps.yaml"); !strings.Contains(
		got,
		"ExistingStep",
	) {
		t.Fatalf("push missing ExistingStep in .durpdeploy/steps.yaml: %q", got)
	}
	if got := remote.ReadBranchFile(t, pushRes.Branch, ".durpdeploy/argocd.yaml"); !strings.Contains(
		got,
		"overlays/manual",
	) {
		t.Fatalf("exported argocd.yaml missing manual manifest_path: %q", got)
	}

	// Commit unauthorized target environment name — must fail validation (no
	// privilege escalation) without leaking the raw manifest key in last_error.
	remote.Commit(t, map[string]string{
		".durpdeploy/argocd.yaml": "version: 1\nworkload_path: workloads\ntargets:\n  prod-unauthorized:\n    manifest_path: overlays/dev\n",
	})
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	f.awaitError(t, "unauthorized")
	var errStatus gitArgoSourceResponse
	f.expect(t, "GET", "/steps/git-source", nil, 200, &errStatus)
	if strings.Contains(errStatus.LastError, "prod-unauthorized") {
		t.Fatalf(
			"last_error leaked manifest target key: %q",
			errStatus.LastError,
		)
	}

	// Commit Helm chart with non-SemVer version: latest — must fail inspection.
	remote.Commit(t, map[string]string{
		".durpdeploy/argocd.yaml":         "version: 1\nworkload_path: chart\ntargets:\n  dev:\n    manifest_path: .\n",
		"chart/Chart.yaml":                "apiVersion: v2\nname: demo-chart\nversion: latest\n",
		"chart/templates/deployment.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n",
	})
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	f.awaitError(t, "failed validation")

	// Commit a valid Helm chart — static inspection validates Chart.yaml + values.yaml.
	shaHelm := remote.Commit(t, map[string]string{
		".durpdeploy/argocd.yaml":         "version: 1\nworkload_path: chart\ntargets:\n  dev:\n    manifest_path: .\n",
		"chart/Chart.yaml":                "apiVersion: v2\nname: demo-chart\nversion: 0.2.0\n",
		"chart/values.yaml":               "replicaCount: 2\n",
		"chart/templates/deployment.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n",
	})
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	helmPreview := f.awaitPreview(t, shaHelm)
	if helmPreview.ArgoCD == nil ||
		len(helmPreview.ArgoCD.Inspections) != 1 ||
		helmPreview.ArgoCD.Inspections[0].Mode != "helm" ||
		helmPreview.ArgoCD.Inspections[0].ChartName != "demo-chart" {
		t.Fatalf(
			"unexpected Helm preview inspection: %+v",
			helmPreview.ArgoCD,
		)
	}

	// Audit log contains the unified Git action names.
	audits, err := h.repo.Queries.ListAuditLogs(t.Context(), 100)
	if err != nil {
		t.Fatal(err)
	}
	seenActions := map[string]bool{}
	for _, entry := range audits {
		seenActions[entry.Action] = true
	}
	for _, want := range []string{
		"set_git_step_source",
		"check_git_steps",
		"import_git_steps",
		"export_git_steps_push",
	} {
		if !seenActions[want] {
			t.Fatalf("audit log missing action %q (saw %v)", want, seenActions)
		}
	}

	// Disconnect preserves targets, releases, and deployment history.
	f.expect(t, "DELETE", "/steps/git-source", nil, 204, nil)
	f.expect(t, "GET", "/steps/git-source", nil, 404, nil)
	f.expect(t, "GET", "/argocd/application", nil, 200, &settings)
	if _, err := h.repo.Queries.GetReleaseArgoGitSnapshot(t.Context(), rel1.ID); err != nil {
		t.Fatalf("disconnect removed frozen release snapshot: %v", err)
	}
}

func TestGitArgoCDRejectsExistingExternalApplication(t *testing.T) {
	remote := gitfixture.Start(t)
	remote.Commit(t, map[string]string{
		".durpdeploy/argocd.yaml": "version: 1\nworkload_path: workloads\n",
		"workloads/cm.yaml":       "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n",
	})
	f, _ := newGitArgoAPI(t, remote)
	upstream := argocdtest.New(t)
	f.expect(t, "PUT", "/argocd/connection", struct {
		argocd.Config
		Revision      int64 `json:"revision"`
		EnvironmentID int64 `json:"environment_id"`
	}{
		Config:        upstream.Config,
		EnvironmentID: f.envID,
	}, 200, nil)
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
	}, 204, nil)
	f.awaitError(t, "DurpDeploy-managed Applications")
}

func TestGitArgoCDReleaseImmutabilityRefreshAndDeleteAPIE2E(t *testing.T) {
	remote := gitfixture.Start(t)
	shaA := remote.Commit(t, map[string]string{
		".durpdeploy/argocd.yaml":        "version: 1\nworkload_path: workloads\ntargets:\n  dev:\n    manifest_path: overlays/v1\n",
		"workloads/overlays/v1/cm.yaml":  "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app-v1\n",
		"workloads/overlays/alt/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app-alt\n",
	})
	f, h := newGitArgoAPI(t, remote)
	upstream := argocdtest.NewManaged(t)
	settings := f.putTarget(t, upstream.Config, 0, ".", "application-dev")

	var variable struct{ ID int64 }
	f.expect(t, "POST", "/variables", map[string]any{
		"name":  "app.name",
		"value": "val-v1",
	}, 201, &variable)
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
	}, 204, nil)
	f.importCommit(t, shaA)

	// Create releases covering inferred vs explicit provenance.
	var relFrozen, relAuto, relCustom, relEqual db.Release
	f.expect(t, "POST", "/releases", map[string]any{
		"version": "1.0.0",
	}, 201, &relFrozen)
	f.expect(t, "POST", "/releases", map[string]any{
		"version": "1.1.0",
	}, 201, &relAuto)
	const customSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	f.expect(t, "POST", "/releases", map[string]any{
		"version":        "1.2.0",
		"repository_url": "https://custom.example/repo.git",
		"commit_sha":     customSHA,
	}, 201, &relCustom)
	f.expect(t, "POST", "/releases", map[string]any{
		"version":        "1.3.0",
		"repository_url": remote.URL,
		"commit_sha":     shaA,
	}, 201, &relEqual)
	if relAuto.CommitSha != shaA {
		t.Fatalf("relAuto.CommitSha = %q, want %q", relAuto.CommitSha, shaA)
	}

	// Variable-only refresh invalidates a prepared plan.
	varPlan := f.planRelease(t, relAuto.ID)
	f.expect(t, "PUT", fmt.Sprintf("/variables/%d", variable.ID),
		map[string]any{"name": "app.name", "value": "val-v2"}, 200, nil)
	f.expect(t, "POST", fmt.Sprintf("/releases/%d/refresh", relAuto.ID),
		nil, 200, &relAuto)
	f.expectStaleSync(t, varPlan)

	// Same-commit manifest_path refresh invalidates a prepared plan.
	f.expect(t, "GET", "/argocd/application", nil, 200, &settings)
	settings = f.putTarget(
		t, upstream.Config, settings.Connection.Revision,
		"overlays/alt", "application-dev",
	)
	pathPlan := f.planRelease(t, relAuto.ID)
	f.expect(t, "POST", fmt.Sprintf("/releases/%d/refresh", relAuto.ID),
		nil, 200, &relAuto)
	f.expectStaleSync(t, pathPlan)

	// Commit B moves dev to overlays/v2 and removes overlays/v1.
	shaB := remote.Commit(t, map[string]string{
		".durpdeploy/argocd.yaml":         "version: 1\nworkload_path: workloads\ntargets:\n  dev:\n    manifest_path: overlays/v2\n",
		"workloads/overlays/v2/cm.yaml":   "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app-v2\n",
		"workloads/overlays/prod/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app-prod\n",
	})
	f.importCommit(t, shaB)

	// Frozen release still plans from overlays/v1.
	planFrozen := f.planRelease(t, relFrozen.ID)
	if planFrozen.GitCommitSHA != shaA || len(planFrozen.Resources) != 1 ||
		planFrozen.Resources[0].Name != "app-v1" {
		t.Fatalf("unexpected frozen plan after path move: %+v", planFrozen)
	}

	// Refresh updates inferred provenance and snapshot; preserves explicit.
	var refreshedAuto, refreshedCustom, refreshedEqual db.Release
	f.expect(t, "POST", fmt.Sprintf("/releases/%d/refresh", relAuto.ID),
		nil, 200, &refreshedAuto)
	if refreshedAuto.CommitSha != shaB {
		t.Fatalf("refreshedAuto.CommitSha = %q, want %q",
			refreshedAuto.CommitSha, shaB)
	}
	planAuto := f.planRelease(t, relAuto.ID)
	if planAuto.GitCommitSHA != shaB || len(planAuto.Resources) != 1 ||
		planAuto.Resources[0].Name != "app-v2" {
		t.Fatalf("unexpected refreshed plan: %+v", planAuto)
	}
	f.expect(t, "POST", fmt.Sprintf("/releases/%d/refresh", relCustom.ID),
		nil, 200, &refreshedCustom)
	if refreshedCustom.CommitSha != customSHA ||
		refreshedCustom.RepositoryUrl != "https://custom.example/repo.git" {
		t.Fatalf("caller provenance overwritten: %+v", refreshedCustom)
	}
	f.expect(t, "POST", fmt.Sprintf("/releases/%d/refresh", relEqual.ID),
		nil, 200, &refreshedEqual)
	if refreshedEqual.CommitSha != shaA ||
		refreshedEqual.RepositoryUrl != remote.URL {
		t.Fatalf("explicit equal provenance overwritten: %+v", refreshedEqual)
	}
	if snap, err := h.repo.Queries.GetReleaseArgoGitSnapshot(
		t.Context(), relEqual.ID,
	); err != nil || snap.CommitSha != shaB {
		t.Fatalf("relEqual snapshot not refreshed: %+v, err=%v", snap, err)
	}

	// Project default_repository_url takes precedence for release provenance
	// even when only version is provided, while ArgoCD snapshot stays frozen.
	f.expect(t, "PUT", "", map[string]any{
		"name":                   "Git Argo Project",
		"default_repository_url": "https://app.example/service.git",
	}, 200, nil)
	var relDefaultRepo db.Release
	f.expect(t, "POST", "/releases", map[string]any{
		"version": "1.3.5",
	}, 201, &relDefaultRepo)
	if relDefaultRepo.RepositoryUrl != "https://app.example/service.git" ||
		relDefaultRepo.CommitSha != "" {
		t.Fatalf(
			"default_repository_url bypassed by ArgoCD provenance: %+v",
			relDefaultRepo,
		)
	}
	if snap, err := h.repo.Queries.GetReleaseArgoGitSnapshot(
		t.Context(), relDefaultRepo.ID,
	); err != nil || snap.RepositoryUrl != remote.URL || snap.CommitSha != shaB {
		t.Fatalf(
			"ArgoCD snapshot not frozen with default_repository_url: %+v, err=%v",
			snap,
			err,
		)
	}
	appOnlySHA := strings.Repeat("b", 40)
	var relSHAOnly, relRepoOnly db.Release
	f.expect(t, "POST", "/releases", map[string]any{
		"version": "1.4.0", "commit_sha": appOnlySHA,
	}, 201, &relSHAOnly)
	if relSHAOnly.RepositoryUrl != "https://app.example/service.git" ||
		relSHAOnly.CommitSha != appOnlySHA {
		t.Fatalf("commit_sha-only provenance mixed: %+v", relSHAOnly)
	}
	f.expect(t, "POST", "/releases", map[string]any{
		"version": "1.5.0", "repository_url": "https://other.example/app.git",
	}, 201, &relRepoOnly)
	if relRepoOnly.RepositoryUrl != "https://other.example/app.git" ||
		relRepoOnly.CommitSha != "" {
		t.Fatalf("repo-only provenance attached Argo SHA: %+v", relRepoOnly)
	}

	// Rename environment "dev" -> "dev-renamed": frozen, new, and refreshed
	// releases keep resolving their approved target path by environment ID.
	envReq := httptest.NewRequest(
		"PUT", fmt.Sprintf("/api/v1/environments/%d", f.envID),
		strings.NewReader(`{"name":"dev-renamed"}`),
	)
	envReq.Header.Set("Authorization", "Bearer "+f.token)
	envReq.Header.Set("Content-Type", "application/json")
	envRR := httptest.NewRecorder()
	f.router.ServeHTTP(envRR, envReq)
	if envRR.Code != 200 {
		t.Fatalf("rename environment = %d: %s", envRR.Code, envRR.Body.String())
	}
	if plan := f.planRelease(t, relFrozen.ID); plan.GitCommitSHA != shaA ||
		len(plan.Resources) != 1 || plan.Resources[0].Name != "app-v1" {
		t.Fatalf("rename broke frozen release plan: %+v", plan)
	}
	var relAfterRename db.Release
	f.expect(t, "POST", "/releases", map[string]any{
		"version": "1.6.0",
	}, 201, &relAfterRename)
	if plan := f.planRelease(t, relAfterRename.ID); plan.GitCommitSHA != shaB ||
		len(plan.Resources) != 1 || plan.Resources[0].Name != "app-v2" {
		t.Fatalf("new release after rename deployed wrong overlay: %+v", plan)
	}

	// Disconnecting preserves frozen snapshots on refresh, invalidates stale
	// plans on variable refresh, and allows deleting the project cleanly.
	planBeforeDisconnect := f.planRelease(t, relFrozen.ID)
	f.expect(t, "DELETE", "/steps/git-source", nil, 204, nil)
	f.expect(t, "PUT", fmt.Sprintf("/variables/%d", variable.ID),
		map[string]any{"name": "app.name", "value": "val-v3"}, 200, nil)
	var afterDisconnect db.Release
	f.expect(t, "POST", fmt.Sprintf("/releases/%d/refresh", relFrozen.ID),
		nil, 200, &afterDisconnect)
	if afterDisconnect.CommitSha != shaA ||
		afterDisconnect.RepositoryUrl != remote.URL {
		t.Fatalf("refresh after disconnect altered provenance: %+v",
			afterDisconnect)
	}
	f.expectStaleSync(t, planBeforeDisconnect)
	if plan := f.planRelease(t, relFrozen.ID); plan.GitCommitSHA != shaA ||
		len(plan.Resources) != 1 || plan.Resources[0].Name != "app-v1" {
		t.Fatalf("refresh after disconnect lost frozen workload: %+v", plan)
	}
	f.expect(t, "DELETE", "", nil, 204, nil)
}

func TestGitArgoCDHelmVariableRefreshInvalidatesPreparedPlan(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("DURPDEPLOY_REQUIRE_HELM") == "1" {
			t.Fatal(err)
		}
		t.Skip("Helm renderer is not installed")
	}
	remote := gitfixture.Start(t)
	sha := remote.Commit(t, map[string]string{
		".durpdeploy/argocd.yaml":     "version: 1\nworkload_path: workloads\ntargets:\n  dev:\n    manifest_path: chart\n",
		"workloads/chart/Chart.yaml":  "apiVersion: v2\nname: demo\nversion: 0.1.0\n",
		"workloads/chart/values.yaml": "app:\n  name: default\n",
		"workloads/chart/templates/middleware.yaml": `apiVersion: v1
kind: List
items:
  - apiVersion: traefik.io/v1alpha1
    kind: Middleware
    metadata:
      name: {{ .Values.app.name | quote }}
    spec: {buffering: {maxRequestBodyBytes: 10000000000}}
`,
	})
	f, _ := newGitArgoAPI(t, remote)
	upstream := argocdtest.NewManaged(t)
	f.putTarget(t, upstream.Config, 0, "chart", "application-dev")
	var variable struct{ ID int64 }
	f.expect(t, "POST", "/variables", map[string]any{
		"name": "app.name", "value": "helm-v1",
	}, 201, &variable)
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL, "branch": "main",
	}, 204, nil)
	f.importCommit(t, sha)

	var rel db.Release
	f.expect(t, "POST", "/releases", map[string]any{
		"version": "1.0.0",
	}, 201, &rel)
	plan1 := f.planRelease(t, rel.ID)
	if len(plan1.Resources) != 1 || plan1.Resources[0].Name != "helm-v1" ||
		plan1.Resources[0].Kind != "Middleware" {
		t.Fatalf("unexpected initial Helm plan: %+v", plan1)
	}

	// Update Helm variable and refresh (both connected and post-disconnect).
	for _, tc := range []struct {
		disconnect bool
		val        string
	}{
		{false, "helm-v2"},
		{true, "helm-v3"},
	} {
		if tc.disconnect {
			f.expect(t, "DELETE", "/steps/git-source", nil, 204, nil)
		}
		f.expect(t, "PUT", fmt.Sprintf("/variables/%d", variable.ID),
			map[string]any{"name": "app.name", "value": tc.val}, 200, nil)
		f.expect(t, "POST", fmt.Sprintf("/releases/%d/refresh", rel.ID),
			nil, 200, nil)
		f.expectStaleSync(t, plan1)
		plan1 = f.planRelease(t, rel.ID)
		if len(plan1.Resources) != 1 || plan1.Resources[0].Name != tc.val {
			t.Fatalf(
				"unexpected refreshed Helm plan for %s: %+v",
				tc.val,
				plan1,
			)
		}
	}
}

type zipRoutingTransport struct {
	zipHost  string
	zipBytes []byte
	routes   map[string]http.RoundTripper
	fallback http.RoundTripper
}

func (z zipRoutingTransport) RoundTrip(
	req *http.Request,
) (*http.Response, error) {
	if req.URL.Host == z.zipHost {
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"application/zip"}},
			Body:       io.NopCloser(bytes.NewReader(z.zipBytes)),
			Request:    req,
		}, nil
	}
	if rt, ok := z.routes[req.URL.Host]; ok {
		return rt.RoundTrip(req)
	}
	return z.fallback.RoundTrip(req)
}

func TestGitArgoCDLegacyZIPAndSourceSwitchGuardsAPIE2E(t *testing.T) {
	remote := gitfixture.Start(t)
	remote.EnablePush(t)
	shaBase := remote.Commit(t, map[string]string{
		".durpdeploy/argocd.yaml":  "version: 1\nworkload_path: workloads\ntargets:\n  dev:\n    manifest_path: legacy\n",
		"workloads/legacy/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: git-base\n",
	})
	remote.Branch(t, "base")
	if err := os.Remove(remote.Directory + "/workloads/legacy/cm.yaml"); err != nil {
		t.Fatal(err)
	}
	shaMain := remote.Commit(t, map[string]string{
		".durpdeploy/argocd.yaml":        "version: 1\nworkload_path: workloads\ntargets:\n  dev:\n    manifest_path: overlays/dev\n",
		"workloads/overlays/dev/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: git-main\n",
		".durpdeploy-alt/argocd.yaml":    "version: 1\nworkload_path: alt-workloads\ntargets:\n  dev:\n    manifest_path: apps\n",
		"alt-workloads/apps/alt.yaml":    "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: git-alt\n",
	})

	remoteOther := gitfixture.Start(t)
	remoteOther.EnablePush(t)
	remoteOther.Commit(t, map[string]string{"README.md": "other repo\n"})

	f, h := newGitArgoAPI(t, remote)
	legacyZIP, _, err := gitargocd.BuildWorkloadZIP(map[string][]byte{
		"legacy/cm.yaml": []byte(
			"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: legacy-zip-cm\n",
		),
	})
	if err != nil {
		t.Fatal(err)
	}
	remoteOtherURL, err := url.Parse(remoteOther.URL)
	if err != nil {
		t.Fatal(err)
	}
	h.repo.ArtifactClient.HTTP.Transport = zipRoutingTransport{
		zipHost:  "packages.example",
		zipBytes: legacyZIP,
		routes: map[string]http.RoundTripper{
			remoteOtherURL.Host: remoteOther.Transport,
		},
		fallback: remote.Transport,
	}
	f.expect(t, "PUT", "/package-repository", map[string]string{
		"url_template": "https://packages.example/{version}.zip",
		"auth_type":    "noauth",
	}, 200, nil)
	upstream := argocdtest.NewManaged(t)
	f.putTarget(t, upstream.Config, 0, "legacy", "application-dev")

	// Pre-Git ZIP release and pre-import ZIP plan.
	var relZIP db.Release
	f.expect(t, "POST", "/releases", map[string]any{
		"version": "1.0.0",
	}, 201, &relZIP)
	preImportPlan := f.planRelease(t, relZIP.ID)

	// First import on "base" keeps manifest_path="legacy": preserves the
	// pre-import ZIP plan and records legacy_manifest_path.
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL, "branch": "base",
	}, 204, nil)
	f.importCommit(t, shaBase)
	curSettings, err := h.repo.ArgoPackageSettings(
		t.Context(), f.projectID, f.envID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.repo.ArgoPackageReview(
		t.Context(), curSettings, relZIP.ID, preImportPlan.ID,
	); err != nil {
		t.Fatalf("unchanged first import invalidated ZIP plan: %v", err)
	}

	// Switch source to "main" WITHOUT importing: gap release keeps "base"
	// baseline, and preview requires confirmation against retained baseline.
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL, "branch": "main",
	}, 204, nil)
	var relGap db.Release
	f.expect(t, "POST", "/releases", map[string]any{
		"version": "1.1.0-gap",
	}, 201, &relGap)
	gapSnap, err := h.repo.Queries.GetReleaseArgoGitSnapshot(
		t.Context(), relGap.ID,
	)
	if err != nil || gapSnap.Branch != "base" || gapSnap.CommitSha != shaBase {
		t.Fatalf("gap release snapshot = %+v, err=%v", gapSnap, err)
	}
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	prevMain := f.awaitPreview(t, shaMain)
	if !prevMain.RequiresConfirmation {
		t.Fatalf("source-switch preview did not require confirmation: %+v",
			prevMain)
	}
	f.expect(t, "POST", "/steps/git-import", map[string]any{
		"preview_token": prevMain.PreviewToken, "confirm_replacement": false,
	}, 409, nil)
	f.expect(t, "POST", "/steps/git-import", map[string]any{
		"preview_token": prevMain.PreviewToken, "confirm_replacement": true,
	}, 200, nil)

	// Older ZIP release still plans from "legacy"; new Git release plans from
	// "overlays/dev".
	planZIP := f.planRelease(t, relZIP.ID)
	if planZIP.GitCommitSHA != "" || len(planZIP.Resources) != 1 ||
		planZIP.Resources[0].Name != "legacy-zip-cm" {
		t.Fatalf("Git import broke legacy ZIP release plan: %+v", planZIP)
	}
	var relGit db.Release
	f.expect(t, "POST", "/releases", map[string]any{
		"version": "2.0.0",
	}, 201, &relGit)
	planGit := f.planRelease(t, relGit.ID)
	if planGit.GitCommitSHA != shaMain || len(planGit.Resources) != 1 ||
		planGit.Resources[0].Name != "git-main" {
		t.Fatalf("new Git release plan mismatch: %+v", planGit)
	}

	// Same-SHA folder switch stages a new preview; changing target destination
	// rotates preview_token.
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
		"folder":         ".durpdeploy-alt",
	}, 204, nil)
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	prevAlt := f.awaitPreview(t, shaMain)
	if prevAlt.Folder != ".durpdeploy-alt" || !prevAlt.RequiresConfirmation {
		t.Fatalf("same-SHA folder switch preview mismatch: %+v", prevAlt)
	}
	var curTarget repository.ArgoPackageSettings
	f.expect(t, "GET", "/argocd/application", nil, 200, &curTarget)
	curTarget = f.putTarget(
		t, upstream.Config, curTarget.Connection.Revision,
		curTarget.ManifestPath, "application-dev-changed",
	)
	f.expect(t, "POST", "/steps/git-import", map[string]any{
		"preview_token": prevAlt.PreviewToken, "confirm_replacement": true,
	}, 409, nil)
	var prevAltRefreshed gitArgoPreviewResponse
	f.expect(t, "GET", "/steps/git-preview", nil, 200, &prevAltRefreshed)
	if prevAltRefreshed.PreviewToken == prevAlt.PreviewToken {
		t.Fatal("preview_token did not rotate after target namespace change")
	}

	// Manual edit to a nonexistent target folder does not poison new Git
	// releases, and blocks exporting an invalid manifest (409).
	f.putTarget(
		t, upstream.Config, curTarget.Connection.Revision,
		"nonexistent/manual", "application-dev-changed",
	)
	var relDrifted db.Release
	f.expect(t, "POST", "/releases", map[string]any{
		"version": "2.1.0",
	}, 201, &relDrifted)
	if plan := f.planRelease(t, relDrifted.ID); plan.GitCommitSHA != shaMain ||
		len(plan.Resources) != 1 || plan.Resources[0].Name != "git-main" {
		t.Fatalf("manual edit poisoned Git release snapshot: %+v", plan)
	}
	if rr := f.request(t, "GET", "/steps/git-export", nil); rr.Code != 409 {
		t.Fatalf("GET git-export with missing folder = %d: %s",
			rr.Code, rr.Body.String())
	}
	f.expect(t, "POST", "/steps/git-export/push", map[string]any{
		"branch":         "durpdeploy/invalid-target-blocked",
		"commit_message": "should fail validation",
	}, 409, nil)

	// Setting manifest folder to overlap applied workload_path ("workloads")
	// blocks export push (409).
	f.putTarget(
		t, upstream.Config, curTarget.Connection.Revision+1,
		"overlays/dev", "application-dev-changed",
	)
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
		"folder":         "workloads",
	}, 204, nil)
	f.expect(t, "POST", "/steps/git-export/push", map[string]any{
		"branch":         "durpdeploy/folder-overlap-blocked",
		"commit_message": "should fail folder overlap",
	}, 409, nil)

	// Switching source to a different repository blocks cross-repo push (409)
	// before a revision from the new repository is approved.
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remoteOther.URL, "branch": "main",
	}, 204, nil)
	f.expect(t, "POST", "/steps/git-export/push", map[string]any{
		"branch":         "durpdeploy/cross-repo-blocked",
		"commit_message": "should fail",
	}, 409, nil)

	// Refreshing relZIP attaches a Git snapshot and invalidates stale planZIP;
	// disconnecting restores displayed legacy path while keeping Git release.
	f.expect(t, "POST", fmt.Sprintf("/releases/%d/refresh", relZIP.ID),
		nil, 200, nil)
	f.expectStaleSync(t, planZIP)
	f.expect(t, "DELETE", "/steps/git-source", nil, 204, nil)
	var restored repository.ArgoPackageSettings
	f.expect(t, "GET", "/argocd/application", nil, 200, &restored)
	if restored.ManifestPath != "legacy" {
		t.Fatalf("disconnect manifest_path = %q, want legacy",
			restored.ManifestPath)
	}
	if plan := f.planRelease(t, relGit.ID); plan.GitCommitSHA != shaMain ||
		len(plan.Resources) != 1 || plan.Resources[0].Name != "git-main" {
		t.Fatalf("disconnect broke frozen Git release plan: %+v", plan)
	}
}

func TestGitUnifiedCoexistenceAndSecurityGuardsAPIE2E(t *testing.T) {
	remote := gitfixture.Start(t)
	remote.EnablePush(t)

	// Commit with:
	// - folder-a: mixed steps.yaml + argocd.yaml
	// - folder-b: steps.yaml only (same commit SHA!)
	// - root: steps.yaml referencing a Kubernetes Secret inside workloads/
	// - folder-bad: argocd.yaml with >MaxWorkloadFiles or invalid workload tree
	files := map[string]string{
		"folder-a/steps.yaml":             "version: 1\nsteps: [{name: StepA, script: a.sh, container_image: bash:5.2}]\n",
		"folder-a/a.sh":                   "echo A\n",
		"folder-a/argocd.yaml":            "version: 1\nworkload_path: workloads\ntargets:\n  dev:\n    manifest_path: overlays/dev\n",
		"folder-b/steps.yaml":             "version: 1\nsteps: [{name: StepB, script: b.sh, container_image: bash:5.2}]\n",
		"folder-b/b.sh":                   "echo B\n",
		"workloads/overlays/dev/app.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app-cm\n",
		"workloads/overlays/dev/sec.yaml": "apiVersion: v1\nkind: Secret\nmetadata:\n  name: app-sec\nstringData:\n  token: super-secret-root-ref\n",
		"steps.yaml":                      "version: 1\nsteps: [{name: LeakStep, script: workloads/overlays/dev/sec.yaml, container_image: bash:5.2}]\n",
		"argocd.yaml":                     "version: 1\nworkload_path: workloads\ntargets:\n  dev:\n    manifest_path: overlays/dev\n",
	}
	sha := remote.Commit(t, files)

	f, h := newGitArgoAPI(t, remote)
	upstream := argocdtest.NewManaged(t)
	f.putTarget(t, upstream.Config, 0, "overlays/dev", "application-dev")

	// 1a. Non-ZIP managed ArgoCD target (no applied snapshot yet) includes
	// bootstrap argocd.yaml on push by default.
	f.expect(t, "POST", "/steps", map[string]any{
		"name":             "ZipOnlyStep",
		"script_body":      "echo hi\n",
		"execution_target": "local",
		"container_image":  "bash:5.2",
	}, 201, nil)
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
		"folder":         "deploy-steps",
	}, 204, nil)
	var bootstrapPush gitsteps.PushResult
	f.expect(t, "POST", "/steps/git-export/push", map[string]any{
		"branch":               "durpdeploy/argo-bootstrap-push",
		"create_merge_request": false,
	}, 201, &bootstrapPush)
	if got := remote.ReadBranchFile(
		t, bootstrapPush.Branch, "deploy-steps/argocd.yaml",
	); !strings.Contains(got, "overlays/dev") {
		t.Fatalf("non-ZIP bootstrap push missing argocd.yaml: %q", got)
	}

	// 1b. ZIP-backed ArgoCD target (no applied Git ArgoCD yet) pushes Steps
	// without synthesizing argocd.yaml and preserves existing workload files.
	f.expect(t, "PUT", "/package-repository", map[string]string{
		"url_template": "https://packages.example/{version}.zip",
		"auth_type":    "noauth",
	}, 200, nil)
	var zipStepsPush gitsteps.PushResult
	f.expect(t, "POST", "/steps/git-export/push", map[string]any{
		"branch":               "durpdeploy/zip-argo-steps-only",
		"create_merge_request": false,
	}, 201, &zipStepsPush)
	if got := remote.ReadBranchFile(
		t, zipStepsPush.Branch, "deploy-steps/steps.yaml",
	); !strings.Contains(got, "ZipOnlyStep") {
		t.Fatalf("ZIP-backed project Steps push missing ZipOnlyStep: %q", got)
	}
	if got := remote.ReadBranchFile(
		t, zipStepsPush.Branch, "workloads/overlays/dev/app.yaml",
	); !strings.Contains(got, "app-cm") {
		t.Fatalf("Steps push altered existing workload file: %q", got)
	}

	// 1c. ZIP-backed Steps-only push whose folder overlaps a workload tree
	// declared by argocd.yaml on the base commit must fail (409) instead of
	// deleting tracked workload files.
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
		"folder":         "workloads",
	}, 204, nil)
	f.expect(t, "POST", "/steps/git-export/push", map[string]any{
		"branch":               "durpdeploy/zip-overlap-blocked",
		"create_merge_request": false,
	}, 409, nil)

	// 2. Root-folder steps.yaml referencing a file inside workload_path must be
	// rejected before reading/staging Secret contents.
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
		"folder":         ".",
	}, 204, nil)
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	f.awaitError(t, "must not reference ArgoCD workload path")
	var status gitArgoSourceResponse
	f.expect(t, "GET", "/steps/git-source", nil, 200, &status)
	if strings.Contains(status.LastError, "super-secret-root-ref") ||
		strings.Contains(status.LastError, "sec.yaml") {
		t.Fatalf("last_error leaked workload secret path: %q", status.LastError)
	}

	// 3. Same-SHA folder switch: approve folder-a (mixed), switch to folder-b
	// (steps-only) and approve at the SAME SHA, then switch back to folder-a —
	// poller MUST stage folder-a again rather than skipping because of retained
	// applied_argocd_source_json.
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
		"folder":         "folder-a",
	}, 204, nil)
	f.importCommit(t, sha)

	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
		"folder":         "folder-b",
	}, 204, nil)
	f.importCommit(t, sha)

	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
		"folder":         "folder-a",
	}, 204, nil)
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	prevBackToA := f.awaitPreview(t, sha)
	if prevBackToA.Folder != "folder-a" || len(prevBackToA.Changes) == 0 {
		t.Fatalf(
			"switching back to folder-a at same SHA missed step preview: %+v",
			prevBackToA,
		)
	}

	// 4. Deleting the last step when ArgoCD is active must still export
	// steps.yaml (with steps: []) rather than leaving stale steps on the branch.
	f.expect(t, "POST", "/steps/git-import", map[string]any{
		"preview_token":       prevBackToA.PreviewToken,
		"confirm_replacement": true,
	}, 200, nil)
	stepsList, err := h.repo.Queries.ListStepsByProject(
		t.Context(), f.projectID,
	)
	if err != nil || len(stepsList) != 1 {
		t.Fatalf(
			"expected 1 step before deletion, got %d (%v)",
			len(stepsList),
			err,
		)
	}
	f.expect(
		t, "DELETE", fmt.Sprintf("/steps/%d", stepsList[0].ID), nil, 204, nil,
	)
	var emptyStepsPush gitsteps.PushResult
	f.expect(t, "POST", "/steps/git-export/push", map[string]any{
		"branch":               "durpdeploy/delete-last-step",
		"create_merge_request": false,
	}, 201, &emptyStepsPush)
	exportedSteps := remote.ReadBranchFile(
		t, emptyStepsPush.Branch, "folder-a/steps.yaml",
	)
	if !strings.Contains(exportedSteps, "steps: []") {
		t.Fatalf(
			"deleting last step did not export empty steps.yaml: %q",
			exportedSteps,
		)
	}

	// 5. Root-folder commit omitting argocd.yaml while applied_argocd_snapshot
	// is active must STILL reject steps.yaml referencing the applied workload_path.
	if err := os.Remove(remote.Directory + "/argocd.yaml"); err != nil {
		t.Fatal(err)
	}
	remote.Commit(t, map[string]string{
		"steps.yaml": "version: 1\nsteps: [{name: LeakAppliedStep, script: workloads/overlays/dev/sec.yaml, container_image: bash:5.2}]\n",
	})
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
		"folder":         ".",
	}, 204, nil)
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	f.awaitError(t, "must not reference ArgoCD workload path")

	// 6. Workload tree error must NOT leak raw workload_path in last_error.
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
		"folder":         "folder-a",
	}, 204, nil)
	badFiles := map[string]string{
		"folder-a/argocd.yaml": "version: 1\nworkload_path: secret-internal-dir\ntargets:\n  dev:\n    manifest_path: .\n",
	}
	for i := range gitargocd.MaxWorkloadFiles + 2 {
		badFiles[fmt.Sprintf("secret-internal-dir/f-%03d.yaml", i)] = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n"
	}
	remote.Commit(t, badFiles)
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	f.awaitError(t, "invalid workload")
	f.expect(t, "GET", "/steps/git-source", nil, 200, &status)
	if strings.Contains(status.LastError, "secret-internal-dir") {
		t.Fatalf(
			"last_error leaked private workload_path: %q",
			status.LastError,
		)
	}
}

func TestGitImportAtomicWithReleaseAPIE2E(t *testing.T) {
	remote := gitfixture.Start(t)
	sha1 := remote.Commit(t, map[string]string{
		".durpdeploy/steps.yaml":         "version: 1\nsteps: [{name: StepV1, script: steps/v1.sh, container_image: bash:5.2}]\n",
		".durpdeploy/steps/v1.sh":        "echo v1\n",
		".durpdeploy/argocd.yaml":        "version: 1\nworkload_path: workloads\ntargets:\n  dev:\n    manifest_path: overlays/dev\n",
		"workloads/overlays/dev/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: release-v1\n",
	})
	f, h := newGitArgoAPI(t, remote)
	upstream := argocdtest.NewManaged(t)

	// 1. Set up new Application opens directly even before Git or ZIP setup.
	adminUser := seedAPIUser(t, h.repo, "atomic-rel-admin@example.com", "admin")
	adminSID := rand.Text()
	adminCSRF := rand.Text()
	if _, err := h.repo.Queries.CreateSession(
		t.Context(),
		db.CreateSessionParams{
			ID:        adminSID,
			UserID:    adminUser.ID,
			CsrfToken: adminCSRF,
			ExpiresAt: time.Now().Add(time.Hour).Unix(),
		},
	); err != nil {
		t.Fatal(err)
	}
	reqApp := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		fmt.Sprintf("/projects/%d/argocd/application", f.projectID),
		nil,
	)
	reqApp.AddCookie(&http.Cookie{Name: "session", Value: adminSID})
	recApp := httptest.NewRecorder()
	f.router.ServeHTTP(recApp, reqApp)
	if recApp.Code != http.StatusOK ||
		!strings.Contains(recApp.Body.String(), "data-argocd-package-form") ||
		!strings.Contains(
			recApp.Body.String(),
			"/edit?section=git#git-steps",
		) ||
		!strings.Contains(
			recApp.Body.String(),
			"/package-repository/edit?from=argocd",
		) {
		t.Fatalf(
			"GET /argocd/application without source = %d %s",
			recApp.Code,
			recApp.Body.String(),
		)
	}

	// 2. Configure target and Git source; wait for initial preview.
	f.putTarget(t, upstream.Config, 0, ".", "application-dev")
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
	}, 204, nil)
	preview1 := f.awaitPreview(t, sha1)

	// Validation errors (422) and stale token / missing confirmation (409).
	f.expect(t, "POST", "/releases", map[string]any{
		"version":           "bad-combo",
		"steps_revision":    "rev",
		"git_preview_token": preview1.PreviewToken,
	}, 422, nil)
	f.expect(t, "POST", "/releases", map[string]any{
		"version":                 "bad-confirm",
		"confirm_git_replacement": true,
	}, 422, nil)
	f.expect(t, "POST", "/releases", map[string]any{
		"version":           "stale-tok",
		"git_preview_token": "not-the-current-token",
	}, 409, nil)
	if preview1.RequiresConfirmation {
		var errBody map[string]string
		f.expect(t, "POST", "/releases", map[string]any{
			"version":           "needs-confirm",
			"git_preview_token": preview1.PreviewToken,
		}, 409, &errBody)
		if !strings.Contains(errBody["error"], "confirm_git_replacement") {
			t.Fatalf(
				"expected confirm_git_replacement in 409 error, got %+v",
				errBody,
			)
		}
	}

	// Admin Project Settings -> Git must emit exactly one #git-status-panel.
	reqEdit := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		fmt.Sprintf("/projects/%d/edit?section=git", f.projectID),
		nil,
	)
	reqEdit.AddCookie(&http.Cookie{Name: "session", Value: adminSID})
	recEdit := httptest.NewRecorder()
	f.router.ServeHTTP(recEdit, reqEdit)
	if recEdit.Code != http.StatusOK ||
		strings.Count(recEdit.Body.String(), `id="git-status-panel"`) != 1 {
		t.Fatalf(
			"GET /edit?section=git status=%d panel count=%d",
			recEdit.Code,
			strings.Count(recEdit.Body.String(), `id="git-status-panel"`),
		)
	}

	// Existing release version collides (409) and MUST roll back Git import
	// without recording a git_imported audit entry.
	f.expect(t, "POST", "/releases", map[string]any{
		"version": "1.0.0",
	}, 201, nil)
	f.expect(t, "POST", "/releases", map[string]any{
		"version":                 "1.0.0",
		"git_preview_token":       preview1.PreviewToken,
		"confirm_git_replacement": true,
	}, 409, nil)
	var statusAfterDup gitArgoSourceResponse
	f.expect(t, "GET", "/steps/git-source", nil, 200, &statusAfterDup)
	if statusAfterDup.AppliedSHA != "" || statusAfterDup.PendingSHA != sha1 {
		t.Fatalf(
			"duplicate release version did not roll back Git import: %+v",
			statusAfterDup,
		)
	}
	assertGitImportAuditCount(t, h.repo, sha1, 0)

	// 3. Atomic import + release creation via public API with Idempotency-Key.
	var rel1 db.Release
	apiPayload := map[string]any{
		"version":                 "1.1.0",
		"git_preview_token":       preview1.PreviewToken,
		"confirm_git_replacement": true,
	}
	rawPayload, _ := json.Marshal(apiPayload)
	doIdempotentRelease := func() *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			fmt.Sprintf("/api/v1/projects/%d/releases", f.projectID),
			bytes.NewReader(rawPayload),
		)
		req.Header.Set("Authorization", "Bearer "+f.token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "atomic-git-release-1-1-0")
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		return rec
	}
	recRel1 := doIdempotentRelease()
	if recRel1.Code != http.StatusCreated {
		t.Fatalf(
			"atomic API release = %d %s",
			recRel1.Code,
			recRel1.Body.String(),
		)
	}
	if err := json.Unmarshal(recRel1.Body.Bytes(), &rel1); err != nil {
		t.Fatal(err)
	}
	if rel1.CommitSha != sha1 || !strings.Contains(rel1.StepsJson, "StepV1") {
		t.Fatalf(
			"atomic API release did not capture imported revision: %+v",
			rel1,
		)
	}
	snap1, err := h.repo.Queries.GetReleaseArgoGitSnapshot(t.Context(), rel1.ID)
	if err != nil || snap1.CommitSha != sha1 {
		t.Fatalf(
			"release 1.1.0 missing Git ArgoCD snapshot: %+v %v",
			snap1,
			err,
		)
	}
	assertGitImportAuditCount(t, h.repo, sha1, 1)

	// Idempotent replay returns 201 + Idempotency-Replayed and no second audit.
	recReplay := doIdempotentRelease()
	if recReplay.Code != http.StatusCreated ||
		recReplay.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatalf(
			"idempotent replay = %d hdr=%q body=%s",
			recReplay.Code,
			recReplay.Header().Get("Idempotency-Replayed"),
			recReplay.Body.String(),
		)
	}
	assertGitImportAuditCount(t, h.repo, sha1, 1)

	// 4. Push commit 2 and re-save UNCHANGED Git source -> must schedule check
	// immediately and stage sha2 without clicking Check Git Now.
	sha2 := remote.Commit(t, map[string]string{
		".durpdeploy/steps.yaml":         "version: 1\nsteps: [{name: StepV2, script: steps/v2.sh, container_image: bash:5.2}]\n",
		".durpdeploy/steps/v2.sh":        "echo v2\n",
		".durpdeploy/argocd.yaml":        "version: 1\nworkload_path: workloads\ntargets:\n  dev:\n    manifest_path: overlays/dev\n",
		"workloads/overlays/dev/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: release-v2\n",
	})
	f.expect(t, "PUT", "/steps/git-source", map[string]any{
		"repository_url": remote.URL,
		"branch":         "main",
	}, 204, nil)
	preview2 := f.awaitPreview(t, sha2)

	// Initial GET /releases/new must be strictly read-only (no DB write/audit)
	// and emit HTMX load POST to /steps/git-check?view=release when idle.
	rowBeforeGet, err := h.repo.Queries.GetProjectGitSteps(
		t.Context(),
		f.projectID,
	)
	if err != nil {
		t.Fatal(err)
	}
	reqNewInit := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		fmt.Sprintf("/projects/%d/releases/new", f.projectID),
		nil,
	)
	reqNewInit.AddCookie(&http.Cookie{Name: "session", Value: adminSID})
	recNewInit := httptest.NewRecorder()
	f.router.ServeHTTP(recNewInit, reqNewInit)
	rowAfterGet, err := h.repo.Queries.GetProjectGitSteps(
		t.Context(),
		f.projectID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if rowAfterGet.NextCheckAt != rowBeforeGet.NextCheckAt {
		t.Fatalf(
			"GET /releases/new mutated next_check_at: %d -> %d",
			rowBeforeGet.NextCheckAt,
			rowAfterGet.NextCheckAt,
		)
	}
	if recNewInit.Code != http.StatusOK ||
		!strings.Contains(
			recNewInit.Body.String(),
			`id="release-git-review"`,
		) ||
		!strings.Contains(
			recNewInit.Body.String(),
			fmt.Sprintf(
				`hx-post="/projects/%d/steps/git-check?view=release"`,
				f.projectID,
			),
		) ||
		!strings.Contains(recNewInit.Body.String(), `hx-trigger="load"`) {
		t.Fatalf(
			"GET /releases/new missing read-only HTMX auto-check card: %d %s",
			recNewInit.Code,
			recNewInit.Body.String(),
		)
	}

	// Fresh GET navigation and GET poll must NEVER preselect approval from
	// query params; live checkbox state is preserved via token-scoped hx-preserve.
	reqPollNav := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		fmt.Sprintf(
			"/projects/%d/releases/new?git_poll=1&git_preview_token=%s&approve_git_revision=true&confirm_git_replacement=true",
			f.projectID,
			url.QueryEscape(preview2.PreviewToken),
		),
		nil,
	)
	reqPollNav.AddCookie(&http.Cookie{Name: "session", Value: adminSID})
	recPollNav := httptest.NewRecorder()
	f.router.ServeHTTP(recPollNav, reqPollNav)
	pollBody2 := recPollNav.Body.String()
	if recPollNav.Code != http.StatusOK ||
		!strings.Contains(pollBody2, `id="release-git-approval-`) ||
		!strings.Contains(pollBody2, `hx-preserve`) ||
		strings.Contains(
			pollBody2,
			`name="approve_git_revision" value="true" checked`,
		) ||
		strings.Contains(
			pollBody2,
			`name="confirm_git_replacement" value="true" checked`,
		) {
		t.Fatalf(
			"GET /releases/new must start unchecked with hx-preserve: %d %s",
			recPollNav.Code,
			pollBody2,
		)
	}

	// 5. Push commit 3 so preview2 becomes stale; stale error re-render and
	// stale poll MUST clear both checkboxes instead of transferring approval.
	sha3 := remote.Commit(t, map[string]string{
		".durpdeploy/steps.yaml":         "version: 1\nsteps: [{name: StepV3, script: steps/v3.sh, container_image: bash:5.2}]\n",
		".durpdeploy/steps/v3.sh":        "echo v3\n",
		".durpdeploy/argocd.yaml":        "version: 1\nworkload_path: workloads\ntargets:\n  dev:\n    manifest_path: overlays/dev\n",
		"workloads/overlays/dev/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: release-v3\n",
	})
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	preview3 := f.awaitPreview(t, sha3)

	staleForm := url.Values{
		"csrf_token":              {adminCSRF},
		"version":                 {"1.2.0"},
		"git_preview_token":       {preview2.PreviewToken},
		"approve_git_revision":    {"true"},
		"confirm_git_replacement": {"true"},
	}
	reqStale := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		fmt.Sprintf("/projects/%d/releases", f.projectID),
		strings.NewReader(staleForm.Encode()),
	)
	reqStale.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqStale.AddCookie(&http.Cookie{Name: "session", Value: adminSID})
	recStale := httptest.NewRecorder()
	f.router.ServeHTTP(recStale, reqStale)
	staleBody := recStale.Body.String()
	if recStale.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(staleBody, preview3.PreviewToken) ||
		strings.Contains(
			staleBody,
			`name="approve_git_revision" value="true" checked`,
		) ||
		strings.Contains(
			staleBody,
			`name="confirm_git_replacement" value="true" checked`,
		) {
		t.Fatalf(
			"stale preview re-render transferred approval checkboxes: %d %s",
			recStale.Code,
			staleBody,
		)
	}

	// Valid web submission approving preview3 succeeds and records audit.
	form := url.Values{
		"csrf_token":           {adminCSRF},
		"version":              {"1.2.0"},
		"git_preview_token":    {preview3.PreviewToken},
		"approve_git_revision": {"true"},
	}
	if preview3.RequiresConfirmation {
		form.Set("confirm_git_replacement", "true")
	}
	reqPost := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		fmt.Sprintf("/projects/%d/releases", f.projectID),
		strings.NewReader(form.Encode()),
	)
	reqPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqPost.AddCookie(&http.Cookie{Name: "session", Value: adminSID})
	recPost := httptest.NewRecorder()
	f.router.ServeHTTP(recPost, reqPost)
	if recPost.Code != http.StatusSeeOther {
		t.Fatalf(
			"POST /releases with approve_git_revision = %d %s",
			recPost.Code,
			recPost.Body.String(),
		)
	}
	var statusAfterWeb gitArgoSourceResponse
	f.expect(t, "GET", "/steps/git-source", nil, 200, &statusAfterWeb)
	if statusAfterWeb.AppliedSHA != sha3 || statusAfterWeb.PendingSHA != "" {
		t.Fatalf("web atomic release did not apply sha3: %+v", statusAfterWeb)
	}
	assertGitImportAuditCount(t, h.repo, sha3, 1)
}

func assertGitImportAuditCount(
	t *testing.T,
	repo *repository.Repository,
	commitSHA string,
	want int,
) {
	t.Helper()
	logs, err := repo.Queries.ListAuditLogs(t.Context(), 200)
	if err != nil {
		t.Fatal(err)
	}
	got := 0
	for _, entry := range logs {
		if entry.Action == "create_release" && entry.Details.Valid &&
			strings.Contains(entry.Details.String, `"git_imported":true`) &&
			strings.Contains(
				entry.Details.String,
				fmt.Sprintf(`"git_imported_sha":%q`, commitSHA),
			) {
			got++
		}
	}
	if got != want {
		t.Fatalf(
			"create_release git_imported audit count for %s = %d, want %d",
			commitSHA,
			got,
			want,
		)
	}
}
