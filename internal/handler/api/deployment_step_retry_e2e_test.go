//go:build e2e

package api_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/config"
	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/verification"
)

func e2ePinnedBashImage() string {
	return config.DockerHubImage(
		verification.BashImage,
		os.Getenv("DURPDEPLOY_DOCKERHUB_MIRROR"),
	)
}

func TestDeploymentStepRetryAPIWebE2E(t *testing.T) {
	t.Run(
		"abc independent retry immutable inputs and lineage",
		testStepRetryABCImmutable,
	)
	t.Run(
		"standalone first step and refusal cases",
		testStepRetryRefusalsAndFirstStep,
	)
	t.Run(
		"permissions cross-project viewer and web csrf",
		testStepRetryPermissionsAndWeb,
	)
	t.Run(
		"two-agent fan-out pinning cleanup barrier and cancel",
		testStepRetryRemoteFanoutAndCancel,
	)
}

type stepRetryAPIResponse struct {
	ID            int64                                    `json:"id"`
	Status        string                                   `json:"status"`
	Note          sql.NullString                           `json:"note"`
	StepRetry     *repository.DeploymentStepRetryInfo      `json:"step_retry"`
	StepRetries   []repository.DeploymentStepRetryInfo     `json:"step_retries"`
	StepSelection []repository.DeploymentStepSelectionInfo `json:"step_selection"`
}

func testStepRetryABCImmutable(t *testing.T) {
	f := newArtifactE2E(t)
	pinnedImage := e2ePinnedBashImage()

	// Seed a regular variable and an enrolled credential secret.
	var varResp struct {
		ID int64 `json:"id"`
	}
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/variables", map[string]any{
			"name":   "APP_CONFIG",
			"value":  "original-v1",
			"secret": false,
		}, 201),
		&varResp,
	)

	var credResp struct {
		ID   int64  `json:"id"`
		Kind string `json:"kind"`
	}
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/credentials", map[string]any{
			"name":  "DEPLOY_CRED",
			"value": "cred-secret-v1",
		}, 201),
		&credResp,
	)

	// Step A (index 0): writes marker file in stage dir.
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "Step A",
		"container_image": pinnedImage,
		"network_mode":    "none",
		"script_body":     `echo "MARKER_A_RAN" && touch "$DURPDEPLOY_STAGE_DIR/step_a_ran"`,
	}, 201)
	// Step B (index 1): writes marker file in stage dir.
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "Step B",
		"container_image": pinnedImage,
		"network_mode":    "none",
		"script_body":     `echo "MARKER_B_RAN" && touch "$DURPDEPLOY_STAGE_DIR/step_b_ran"`,
	}, 201)
	// Step C (index 2): explicitly independent of previous staging.
	// Fails when Step A's stage marker exists (initial full deployment),
	// succeeds when retried alone, and asserts original variable + credential capture.
	stepCScript := strings.Join([]string{
		`if [ "$APP_CONFIG" != "original-v1" ]; then echo "WRONG_VAR=$APP_CONFIG"; exit 2; fi`,
		`if [ "$DEPLOY_CRED" != "cred-secret-v1" ]; then echo "WRONG_CRED"; exit 3; fi`,
		`if [ -f "$DURPDEPLOY_STAGE_DIR/step_a_ran" ]; then echo "STEP_C_FAIL_INITIAL"; exit 1; fi`,
		`echo "MARKER_C_RETRY_SUCCEEDED"`,
	}, "\n")
	var stepCCreated struct {
		RequiresPreviousStaging bool `json:"requires_previous_staging"`
	}
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":                      "Step C",
		"container_image":           pinnedImage,
		"network_mode":              "none",
		"requires_previous_staging": false,
		"script_body":               stepCScript,
	}, 201), &stepCCreated)
	if stepCCreated.RequiresPreviousStaging {
		t.Fatal("Step C requires_previous_staging = true, want false")
	}

	release := verificationRelease(t, f, "retry-abc-1")
	source := verificationDeploy(t, f, release)
	f.completion(t, source.ID, events.DeploymentFailed)

	// Record source logs before retry to prove immutability.
	origLogs := fetchDeploymentLogsText(t, f, source.ID)
	if !strings.Contains(origLogs, "MARKER_A_RAN") ||
		!strings.Contains(origLogs, "MARKER_B_RAN") ||
		!strings.Contains(origLogs, "STEP_C_FAIL_INITIAL") {
		t.Fatalf("unexpected source logs:\n%s", origLogs)
	}

	// Mutate project variable, rotate credential, and refresh release after failure.
	f.api(
		t,
		"PUT",
		fmt.Sprintf("%s/variables/%d", f.base(), varResp.ID),
		map[string]any{
			"name":   "APP_CONFIG",
			"value":  "mutated-v2",
			"secret": false,
		},
		200,
	)
	f.api(
		t,
		"POST",
		fmt.Sprintf(
			"%s/credentials/%s/%d/rotate",
			f.base(),
			credResp.Kind,
			credResp.ID,
		),
		map[string]any{"value": "cred-secret-rotated-v2"},
		200,
	)
	f.api(
		t,
		"POST",
		fmt.Sprintf("%s/releases/%d/refresh", f.base(), release.ID),
		nil,
		200,
	)

	// Retry Step C with an Idempotency-Key.
	retryPath := fmt.Sprintf("/api/v1/deployments/%d/steps/2/retry", source.ID)
	idempKey := "step-retry-abc-key-1"
	req1 := apiRequestWithHeaders(
		t,
		f,
		"POST",
		retryPath,
		nil,
		map[string]string{
			"Idempotency-Key": idempKey,
		},
	)
	resp1, _ := doAPIRequest(t, req1, 201)
	var child stepRetryAPIResponse
	decodeLifecycleTest(t, resp1, &child)
	if child.StepRetry == nil ||
		child.StepRetry.SourceDeploymentID != source.ID ||
		child.StepRetry.RootDeploymentID != source.ID ||
		child.StepRetry.OriginalStepIndex != 2 ||
		child.StepRetry.RetrySequence != 1 {
		t.Fatalf("unexpected step_retry metadata: %+v", child.StepRetry)
	}
	if len(child.StepSelection) != 3 ||
		child.StepSelection[0].Included || child.StepSelection[0].SkipReason != "outside_retry" ||
		child.StepSelection[1].Included || child.StepSelection[1].SkipReason != "outside_retry" ||
		!child.StepSelection[2].Included || child.StepSelection[2].SkipReason != "" {
		t.Fatalf("unexpected step_selection: %+v", child.StepSelection)
	}

	var childDetail repository.DeploymentAPIResponse
	decodeLifecycleTest(t, f.api(
		t, "GET", fmt.Sprintf("/api/v1/deployments/%d", child.ID), nil, 200,
	), &childDetail)
	selection := childDetail.StepSelection
	if selection == nil || !selection.Partial ||
		!slices.Equal(selection.IncludedIndices, []int{2}) ||
		len(childDetail.Steps) != 3 ||
		childDetail.Steps[0].SkipReason != repository.StepSkipOutsideRetry ||
		childDetail.Steps[1].SkipReason != repository.StepSkipOutsideRetry ||
		!childDetail.Steps[2].Included {
		t.Fatalf(
			"unexpected retry detail: %+v, steps %+v",
			selection,
			childDetail.Steps,
		)
	}

	// Idempotent replay returns same child with Idempotency-Replayed header.
	reqReplay := apiRequestWithHeaders(
		t,
		f,
		"POST",
		retryPath,
		nil,
		map[string]string{
			"Idempotency-Key": idempKey,
		},
	)
	respReplay, replayHeaders := doAPIRequest(t, reqReplay, 201)
	if replayHeaders.Get("Idempotency-Replayed") != "true" {
		t.Fatalf(
			"expected Idempotency-Replayed=true, got %q",
			replayHeaders.Get("Idempotency-Replayed"),
		)
	}
	var replayed stepRetryAPIResponse
	decodeLifecycleTest(t, respReplay, &replayed)
	if replayed.ID != child.ID {
		t.Fatalf("replayed child ID = %d, want %d", replayed.ID, child.ID)
	}
	// Validate BOTH creation and idempotency-replay responses against
	// internal/swagger/spec.json DeploymentStepRetryResponse schema.
	validateStepRetrySwaggerSchema(t, resp1)
	validateStepRetrySwaggerSchema(t, respReplay)

	f.completion(t, child.ID, events.DeploymentSucceeded)

	// Verify child logs ran ONLY Step C and never reran A or B, and redacted secret.
	childLogs := fetchDeploymentLogsText(t, f, child.ID)
	if strings.Contains(childLogs, "MARKER_A_RAN") ||
		strings.Contains(childLogs, "MARKER_B_RAN") {
		t.Fatalf("earlier steps ran on retry:\n%s", childLogs)
	}
	if !strings.Contains(childLogs, "MARKER_C_RETRY_SUCCEEDED") {
		t.Fatalf("child logs missing Step C success marker:\n%s", childLogs)
	}
	if strings.Contains(childLogs, "cred-secret-v1") {
		t.Fatalf("secret leaked in child logs:\n%s", childLogs)
	}

	// Verify original deployment stays failed with unchanged logs and shows child lineage.
	var sourceDetail struct {
		Status      string                               `json:"status"`
		StepRetries []repository.DeploymentStepRetryInfo `json:"step_retries"`
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"GET",
			fmt.Sprintf("/api/v1/deployments/%d", source.ID),
			nil,
			200,
		),
		&sourceDetail,
	)
	if sourceDetail.Status != "failed" {
		t.Fatalf(
			"source status changed to %q, want failed",
			sourceDetail.Status,
		)
	}
	if len(sourceDetail.StepRetries) != 1 ||
		sourceDetail.StepRetries[0].ChildDeploymentID != child.ID ||
		sourceDetail.StepRetries[0].ChildStatus != "succeeded" {
		t.Fatalf("source step_retries = %+v", sourceDetail.StepRetries)
	}
	afterLogs := fetchDeploymentLogsText(t, f, source.ID)
	if afterLogs != origLogs {
		t.Fatalf("source logs changed after retry")
	}

	// Whole-deployment redeploy from a succeeded step-retry child must be
	// rejected (422) on API and web, and the child detail page must hide Re-run
	// while the original deployment retains it.
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/redeploy", child.ID),
		nil,
		422,
	)
	_, _, adminSess := createUserTokenSession(
		t,
		f,
		"retry-repeat-admin@example.com",
		"admin",
		f.project.ID,
		"admin",
	)
	postWebForm(
		t,
		f,
		adminSess,
		fmt.Sprintf("/deployments/%d/redeploy", child.ID),
		nil,
		422,
	)
	childPage := getWebPage(
		t,
		f,
		adminSess,
		fmt.Sprintf("/deployments/%d", child.ID),
		200,
	)
	if strings.Contains(
		childPage,
		fmt.Sprintf("/deployments/%d/redeploy", child.ID),
	) {
		t.Fatalf("step-retry child page unexpectedly rendered Re-run button")
	}
	sourcePage := getWebPage(
		t,
		f,
		adminSess,
		fmt.Sprintf("/deployments/%d", source.ID),
		200,
	)
	if !strings.Contains(
		sourcePage,
		fmt.Sprintf("/deployments/%d/redeploy", source.ID),
	) {
		t.Fatalf("original source page missing Re-run button")
	}

	// Verify audit provenance recorded retry_deployment_step.
	var auditPage struct {
		Items []struct {
			Action  string         `json:"action"`
			Details sql.NullString `json:"details"`
		} `json:"items"`
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"GET",
			"/api/v1/admin/audit?action=retry_deployment_step",
			nil,
			200,
		),
		&auditPage,
	)
	foundAudit := false
	for _, item := range auditPage.Items {
		details := item.Details.String
		if item.Action == "retry_deployment_step" &&
			strings.Contains(
				details,
				fmt.Sprintf(`"source_deployment_id":%d`, source.ID),
			) &&
			strings.Contains(
				details,
				fmt.Sprintf(`"child_deployment_id":%d`, child.ID),
			) {
			foundAudit = true
			break
		}
	}
	if !foundAudit {
		t.Fatalf(
			"missing retry_deployment_step audit provenance: %+v",
			auditPage.Items,
		)
	}
}

func deployStepRetryStagingExample(t *testing.T, f *artifactE2E) db.Deployment {
	t.Helper()
	project := createProjectForRetryTest(t, f, "Retry with staging")
	path := fmt.Sprintf("/api/v1/projects/%d/steps", project.ID)
	image := e2ePinnedBashImage()
	f.api(t, "POST", path, map[string]any{
		"name": "Produce input", "container_image": image,
		"network_mode": "none",
		"script_body": `set -eu
printf original > "$DURPDEPLOY_STAGE_DIR/input"
echo PRODUCER_RAN`,
	}, 201)
	f.api(t, "POST", path, map[string]any{
		"name": "Consume input", "container_image": image,
		"network_mode": "none", "requires_previous_staging": true,
		"script_body": `set -eu
value=$(cat "$DURPDEPLOY_STAGE_DIR/input")
printf 'STAGED_INPUT=%s\n' "$value"
printf changed > "$DURPDEPLOY_STAGE_DIR/input"
exit 1`,
	}, 201)
	release := createReleaseForProject(t, f, project.ID, "staging-1")
	deployment := deployReleaseForProject(
		t,
		f,
		project.ID,
		release.ID,
		f.environment.ID,
	)
	f.completion(t, deployment.ID, events.DeploymentFailed)
	return deployment
}

func testStepRetryRefusalsAndFirstStep(t *testing.T) {
	f := newArtifactE2E(t)
	pinnedImage := e2ePinnedBashImage()

	// 1. Floating container image fails -> retry refused with 422.
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "Floating step",
		"container_image": e2eBashImage(),
		"network_mode":    "none",
		"script_body":     "echo floating-fail && exit 1",
	}, 201)
	relFloat := verificationRelease(t, f, "retry-float-1")
	depFloat := verificationDeploy(t, f, relFloat)
	f.completion(t, depFloat.ID, events.DeploymentFailed)
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/steps/0/retry", depFloat.ID),
		nil,
		422,
	)

	depDep := deployStepRetryStagingExample(t, f)
	retryPath := fmt.Sprintf("/api/v1/deployments/%d/steps/1/retry", depDep.ID)
	var retry stepRetryAPIResponse
	decodeLifecycleTest(t, f.api(t, "POST", retryPath, nil, 201), &retry)
	f.completion(t, retry.ID, events.DeploymentFailed)
	logs := f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/deployments/%d/logs.txt", retry.ID),
		nil,
		200,
	)
	if !bytes.Contains(logs, []byte("STAGED_INPUT=original")) ||
		bytes.Contains(logs, []byte("PRODUCER_RAN")) {
		t.Fatalf(
			"retry did not isolate the step with its original staging: %s",
			logs,
		)
	}

	// An expired input is purged and can no longer be used by new retries.
	if err := f.h.repo.Queries.UpdateDeploymentStatus(t.Context(),
		db.UpdateDeploymentStatusParams{
			ID: depDep.ID, Status: "failed", StartedAt: depDep.StartedAt,
			FinishedAt: sql.NullInt64{Int64: time.Now().Add(-25 * time.Hour).Unix(), Valid: true},
		}); err != nil {
		t.Fatal(err)
	}
	f.api(t, "POST", retryPath, nil, 422)
	if err := f.h.repo.PurgeExpiredRetryStaging(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.Queries.GetStagingSnapshot(t.Context(),
		db.GetStagingSnapshotParams{DeploymentID: depDep.ID, StepIndex: 1},
	); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expired retry staging lookup = %v, want no rows", err)
	}
	// Step 0 succeeded -> 409.
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/steps/0/retry", depDep.ID),
		nil,
		409,
	)
	// Out-of-range step index -> 422.
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/steps/5/retry", depDep.ID),
		nil,
		422,
	)
	// Unexpected agent_id for local step -> 422.
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/steps/1/retry", depDep.ID),
		map[string]any{"agent_id": "agent-unexpected"},
		422,
	)

	// Standalone first step that fails -> retry allowed (201) even with default requires_previous_staging=true!
	pFirst := createProjectForRetryTest(t, f, "Retry Standalone First")
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/projects/%d/steps", pFirst.ID),
		map[string]any{
			"name":            "Standalone first",
			"container_image": pinnedImage,
			"network_mode":    "none",
			"script_body":     "echo standalone-first && exit 1",
		},
		201,
	)
	relFirst := createReleaseForProject(t, f, pFirst.ID, "1.0.0")
	depFirst := deployReleaseForProject(
		t,
		f,
		pFirst.ID,
		relFirst.ID,
		f.environment.ID,
	)
	f.completion(t, depFirst.ID, events.DeploymentFailed)
	var firstRetry stepRetryAPIResponse
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			fmt.Sprintf("/api/v1/deployments/%d/steps/0/retry", depFirst.ID),
			nil,
			201,
		),
		&firstRetry,
	)
	f.completion(t, firstRetry.ID, events.DeploymentFailed)
	// Both responses describe the included step on a standalone retry.
	if len(firstRetry.StepSelection) != 1 ||
		!firstRetry.StepSelection[0].Included {
		t.Fatalf(
			"POST 1-step step_selection = %+v, want 1 included",
			firstRetry.StepSelection,
		)
	}
	var firstRetryGet repository.DeploymentAPIResponse
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"GET",
			fmt.Sprintf("/api/v1/deployments/%d", firstRetry.ID),
			nil,
			200,
		),
		&firstRetryGet,
	)
	if firstRetryGet.StepSelection == nil ||
		firstRetryGet.StepSelection.Partial ||
		len(firstRetryGet.Steps) != 1 ||
		!firstRetryGet.Steps[0].Included {
		t.Fatalf(
			"GET 1-step retry = %+v, want 1 included",
			firstRetryGet,
		)
	}

	// 3. Artifact-gated suffix refused with 422 (even if requires_previous_staging=false).
	pGate := createProjectForRetryTest(t, f, "Retry Artifact Gate")
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/projects/%d/steps", pGate.ID),
		map[string]any{
			"name":                      "Plan gate",
			"container_image":           pinnedImage,
			"network_mode":              "none",
			"approval_artifact_path":    "plan.bin",
			"approval_review_path":      "review.json",
			"approval_review_format":    "summary",
			"requires_previous_staging": false,
			"script_body":               "echo plan-fail && exit 1",
		},
		201,
	)
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/projects/%d/steps", pGate.ID),
		map[string]any{
			"name":                      "Apply suffix",
			"container_image":           pinnedImage,
			"network_mode":              "none",
			"requires_previous_staging": false,
			"script_body":               "echo apply",
		},
		201,
	)
	relGate := createReleaseForProject(t, f, pGate.ID, "1.0.0")
	depGate := deployReleaseForProject(
		t,
		f,
		pGate.ID,
		relGate.ID,
		f.environment.ID,
	)
	f.completion(t, depGate.ID, events.DeploymentFailed)
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/steps/0/retry", depGate.ID),
		nil,
		422,
	)

	// 4. Authorized runbook execution retry refused with 422; unauthorized gets 404.
	var runbookResp struct {
		Runbook struct {
			ID int64 `json:"id"`
		} `json:"runbook"`
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			fmt.Sprintf("/api/v1/projects/%d/runbooks", pFirst.ID),
			map[string]any{
				"name": "Diag runbook",
				"steps": []map[string]any{{
					"name":            "Diag step",
					"container_image": pinnedImage,
					"network_mode":    "none",
					"script_body":     "echo diag && exit 1",
				}},
			},
			201,
		),
		&runbookResp,
	)
	var runbookExec struct {
		ID           int64 `json:"id"`
		DeploymentID int64 `json:"deployment_id"`
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			fmt.Sprintf(
				"/api/v1/projects/%d/runbooks/%d/executions",
				pFirst.ID,
				runbookResp.Runbook.ID,
			),
			map[string]any{"environment_id": f.environment.ID},
			201,
		),
		&runbookExec,
	)
	f.completion(t, runbookExec.DeploymentID, events.RunbookFailed)
	f.api(
		t,
		"POST",
		fmt.Sprintf(
			"/api/v1/deployments/%d/steps/0/retry",
			runbookExec.DeploymentID,
		),
		nil,
		422,
	)
	otherProj := createProjectForRetryTest(t, f, "Runbook Outsider")
	_, outsiderTok, _ := createUserTokenSession(
		t,
		f,
		"runbook-outsider@example.com",
		"deployer",
		otherProj.ID,
		"deployer",
	)
	doTokenRequest(
		t,
		f,
		outsiderTok,
		"POST",
		fmt.Sprintf(
			"/api/v1/deployments/%d/steps/0/retry",
			runbookExec.DeploymentID,
		),
		nil,
		404,
	)
}

func testStepRetryPermissionsAndWeb(t *testing.T) {
	f := newArtifactE2E(t)
	pinnedImage := e2ePinnedBashImage()

	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "Fail step",
		"container_image": pinnedImage,
		"network_mode":    "none",
		"script_body":     "echo fail-perm && exit 1",
	}, 201)
	rel := verificationRelease(t, f, "retry-perm-1")
	source := verificationDeploy(t, f, rel)
	f.completion(t, source.ID, events.DeploymentFailed)

	// Create viewer, project deployer, and unrelated project user.
	viewerUser, viewerToken, viewerSession := createUserTokenSession(
		t, f, "retry-viewer@example.com", "viewer", f.project.ID, "viewer",
	)
	_ = viewerUser
	_, deployerToken, deployerSession := createUserTokenSession(
		t,
		f,
		"retry-deployer@example.com",
		"deployer",
		f.project.ID,
		"deployer",
	)
	otherProject := createProjectForRetryTest(t, f, "Unrelated Project")
	_, outsiderToken, _ := createUserTokenSession(
		t,
		f,
		"retry-outsider@example.com",
		"deployer",
		otherProject.ID,
		"deployer",
	)

	retryAPIPath := fmt.Sprintf(
		"/api/v1/deployments/%d/steps/0/retry",
		source.ID,
	)

	// Outsider gets 404 (inaccessible source hidden).
	doTokenRequest(t, f, outsiderToken, "POST", retryAPIPath, nil, 404)
	// Viewer gets 403.
	doTokenRequest(t, f, viewerToken, "POST", retryAPIPath, nil, 403)

	// Viewer web page hides Retry step button; direct web POST rejected.
	viewerPage := getWebPage(
		t,
		f,
		viewerSession,
		fmt.Sprintf("/deployments/%d", source.ID),
		200,
	)
	if strings.Contains(viewerPage, "data-step-retry-btn") {
		t.Fatal("viewer deployment page rendered Retry step button")
	}
	postWebForm(
		t,
		f,
		viewerSession,
		fmt.Sprintf("/deployments/%d/steps/0/retry", source.ID),
		nil,
		403,
	)

	// Global deployer with project viewer membership: HTMX POST receives
	// 200 permission toast and MUST NOT record a retry_deployment_step audit entry!
	_, _, projViewerSess := createUserTokenSession(
		t,
		f,
		"retry-global-deployer-proj-viewer@example.com",
		"deployer",
		f.project.ID,
		"viewer",
	)
	var auditBefore struct {
		Items []struct {
			Action string `json:"action"`
		} `json:"items"`
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"GET",
			"/api/v1/admin/audit?action=retry_deployment_step",
			nil,
			200,
		),
		&auditBefore,
	)
	htmxReq, err := http.NewRequestWithContext(
		t.Context(),
		"POST",
		f.baseURL+fmt.Sprintf("/deployments/%d/steps/0/retry", source.ID),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	htmxReq.AddCookie(
		&http.Cookie{Name: "session", Value: projViewerSess.cookie},
	)
	htmxReq.Header.Set("X-CSRF-Token", projViewerSess.csrf)
	htmxReq.Header.Set("HX-Request", "true")
	htmxResp, err := (&http.Client{}).Do(htmxReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = htmxResp.Body.Close()
	if htmxResp.StatusCode != 200 ||
		!strings.Contains(htmxResp.Header.Get("HX-Trigger"), "makeToast") {
		t.Fatalf(
			"project viewer HTMX retry status=%d hx-trigger=%q, want 200 + makeToast",
			htmxResp.StatusCode,
			htmxResp.Header.Get("HX-Trigger"),
		)
	}
	var auditAfter struct {
		Items []struct {
			Action string `json:"action"`
		} `json:"items"`
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"GET",
			"/api/v1/admin/audit?action=retry_deployment_step",
			nil,
			200,
		),
		&auditAfter,
	)
	if len(auditAfter.Items) != len(auditBefore.Items) {
		t.Fatalf(
			"denied HTMX retry created audit entries: before=%d after=%d",
			len(auditBefore.Items),
			len(auditAfter.Items),
		)
	}

	// Deployer web page shows Retry step button and CSRF-protected POST redirects 303 to child.
	deployerPage := getWebPage(
		t,
		f,
		deployerSession,
		fmt.Sprintf("/deployments/%d", source.ID),
		200,
	)
	if !strings.Contains(deployerPage, `data-step-retry-btn="0"`) {
		t.Fatal("deployer deployment page missing Retry step button")
	}
	loc := postWebForm(
		t,
		f,
		deployerSession,
		fmt.Sprintf("/deployments/%d/steps/0/retry", source.ID),
		nil,
		303,
	)
	if !strings.HasPrefix(loc, "/deployments/") {
		t.Fatalf("web step retry redirect = %q, want /deployments/<id>", loc)
	}
	var webChildID int64
	if _, err := fmt.Sscanf(loc, "/deployments/%d", &webChildID); err != nil ||
		webChildID <= source.ID {
		t.Fatalf("unexpected child redirect %q", loc)
	}
	f.completion(t, webChildID, events.DeploymentFailed)

	// Deployer API retry also succeeds (201) after first child finishes.
	resp := doTokenRequest(t, f, deployerToken, "POST", retryAPIPath, nil, 201)
	var apiChild stepRetryAPIResponse
	decodeLifecycleTest(t, resp, &apiChild)
	f.completion(t, apiChild.ID, events.DeploymentFailed)

	// Whole-deployment API retry on a failed step-retry child must be rejected (422).
	doTokenRequest(
		t,
		f,
		deployerToken,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/retry", apiChild.ID),
		nil,
		422,
	)
}

func saveStepRetryFixtureInput(
	t *testing.T, f *artifactE2E, key db.GetStagingSnapshotParams,
) {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "staging-input")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	writer := tar.NewWriter(file)
	if err := writer.WriteHeader(&tar.Header{
		Name: "input", Mode: 0644, Size: 8, Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, "original"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.h.repo.SaveStaging(t.Context(), repository.StagingWrite{
		Key: key, Source: file,
	}); err != nil {
		t.Fatal(err)
	}
}

func testStepRetryRemoteFanoutAndCancel(t *testing.T) {
	f := newArtifactE2E(t)
	ctx := t.Context()

	// Seed two eligible host-mode agents in the project environment.
	for _, agentID := range []string{"agent-ok", "agent-bad"} {
		certPin := sha256.Sum256([]byte("cert-pin-" + agentID))
		agentPin := sha256.Sum256([]byte("agent-pin-" + agentID))
		serverPin := sha256.Sum256([]byte("server-pin-" + agentID))
		if _, err := f.h.repo.DB.ExecContext(
			ctx,
			`INSERT INTO agents
			 (id, name, endpoint, status, certificate_pem, certificate_fingerprint, encrypted_identity)
			 VALUES (?, ?, ?, 'active', 'certificate', ?, 'cipher')`,
			agentID, agentID, fmt.Sprintf("https://%s.example:23187", agentID),
			hex.EncodeToString(certPin[:]),
		); err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.repo.DB.ExecContext(
			ctx,
			`INSERT INTO agent_pairings
			 (agent_id, pairing_code_hash, agent_public_identity, agent_pin,
			  server_public_identity, server_pin, encrypted_identity, state, expires_at, paired_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, 'paired', 4102444800, 100)`,
			agentID, agentPin[:], "pub-"+agentID, hex.EncodeToString(agentPin[:]),
			"srv-"+agentID, hex.EncodeToString(serverPin[:]), "cipher",
		); err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.repo.Queries.AddAgentEnvironmentLabel(
			ctx,
			db.AddAgentEnvironmentLabelParams{AgentID: agentID, EnvironmentID: f.environment.ID},
		); err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.repo.Queries.AddAgentLabel(
			ctx,
			db.AddAgentLabelParams{AgentID: agentID, Label: "tier=web"},
		); err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.repo.DB.ExecContext(
			ctx,
			"INSERT INTO agent_interpreters (agent_id, interpreter) VALUES (?, 'bash')",
			agentID,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.repo.DB.ExecContext(
			ctx,
			"INSERT INTO agent_execution_modes (agent_id, execution_mode) VALUES (?, 'host')",
			agentID,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.repo.DB.ExecContext(
			ctx,
			"INSERT INTO agent_staging_capabilities (agent_id) VALUES (?)",
			agentID,
		); err != nil {
			t.Fatal(err)
		}
	}

	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name": "Prepare remote input", "container_image": e2ePinnedBashImage(),
		"script_body": "echo input",
	}, 201)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":                 "Remote fanout step",
		"execution_target":     "agent",
		"agent_execution_mode": "host",
		"agent_selectors":      []string{"tier=web"},
		"script_body":          "echo remote-fanout",
	}, 201)
	rel := verificationRelease(t, f, "retry-remote-1")

	// Finalize the source using persisted remote outcomes before any step log.
	created, err := f.h.repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID:     rel.ID,
		EnvironmentID: f.environment.ID,
		Status:        "pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	sourceID := created.Deployment.ID
	if _, err := f.h.repo.StartLocalDeployment(ctx, sourceID); err != nil {
		t.Fatal(err)
	}
	stagingKey := db.GetStagingSnapshotParams{
		DeploymentID: sourceID,
		StepIndex:    1,
	}
	saveStepRetryFixtureInput(t, f, stagingKey)
	if _, err := f.h.repo.QueueRemoteStepRuns(ctx, sourceID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.DB.ExecContext(
		ctx,
		"UPDATE remote_step_runs SET state = 'failed' WHERE deployment_id = ? AND agent_id = 'agent-bad'",
		sourceID,
	); err != nil {
		t.Fatal(err)
	}
	// A different target's unconfirmed cleanup still blocks retry admission.
	if _, err := f.h.repo.DB.ExecContext(
		ctx,
		"UPDATE remote_step_runs SET state = 'cleanup_unconfirmed' WHERE deployment_id = ? AND agent_id = 'agent-ok'",
		sourceID,
	); err != nil {
		t.Fatal(err)
	}
	if err := f.h.repo.WithDeploymentTx(ctx, sourceID, func(ctx context.Context, q *db.Queries) error {
		return q.UpdateDeploymentStatus(ctx, db.UpdateDeploymentStatusParams{
			ID: sourceID, Status: "failed",
			FinishedAt: sql.NullInt64{Int64: time.Now().Unix(), Valid: true},
		})
	}); err != nil {
		t.Fatal(err)
	}

	retryPath := fmt.Sprintf("/api/v1/deployments/%d/steps/1/retry", sourceID)
	f.api(t, "POST", retryPath, map[string]any{"agent_id": "agent-bad"}, 409)

	// Resolve the cleanup barrier so the failed target can be retried.
	if _, err := f.h.repo.DB.ExecContext(
		ctx,
		"UPDATE remote_step_runs SET state = 'succeeded', cleanup_confirmed_at = 1 WHERE deployment_id = ? AND agent_id = 'agent-ok'",
		sourceID,
	); err != nil {
		t.Fatal(err)
	}
	// Missing agent_id -> 422.
	f.api(t, "POST", retryPath, nil, 422)
	// Succeeded agent -> 409.
	f.api(t, "POST", retryPath, map[string]any{"agent_id": "agent-ok"}, 409)

	// Retry pinned to agent-bad -> 201; runner queues ONLY agent-bad.
	var child stepRetryAPIResponse
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			retryPath,
			map[string]any{"agent_id": "agent-bad"},
			201,
		),
		&child,
	)
	if child.StepRetry == nil ||
		child.StepRetry.OriginalAgentID != "agent-bad" {
		t.Fatalf("unexpected remote step_retry: %+v", child.StepRetry)
	}

	// Wait until remote_step_runs appears for child and confirm ONLY agent-bad was queued.
	observedRun := false
	var lastRunErr error
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		runs, err := f.h.repo.Queries.ListRemoteStepRuns(
			ctx,
			db.ListRemoteStepRunsParams{
				DeploymentID: child.ID, StepIndex: 1,
			},
		)
		lastRunErr = err
		if err == nil && len(runs) > 0 {
			if len(runs) != 1 || runs[0].AgentID != "agent-bad" {
				t.Fatalf("child remote runs = %+v, want only agent-bad", runs)
			}
			observedRun = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !observedRun {
		t.Fatalf(
			"timed out waiting for pinned remote_step_run on child #%d (last err=%v)",
			child.ID,
			lastRunErr,
		)
	}
	retained, err := f.h.repo.Queries.GetStagingSnapshot(ctx, stagingKey)
	if err != nil {
		t.Fatal(err)
	}
	stagingKey.DeploymentID = child.ID
	restored, err := f.h.repo.Queries.GetStagingSnapshot(ctx, stagingKey)
	if err != nil || restored.Sha256 != retained.Sha256 {
		t.Fatalf("remote retry did not receive the retained input: %v", err)
	}
	root, err := f.h.repo.Queries.GetDeployment(ctx, sourceID)
	if err != nil {
		t.Fatal(err)
	}
	expired := db.UpdateDeploymentStatusParams{
		ID: sourceID, Status: root.Status, StartedAt: root.StartedAt,
		FinishedAt: sql.NullInt64{
			Int64: time.Now().Add(-25 * time.Hour).Unix(),
			Valid: true,
		},
	}
	if err := f.h.repo.Queries.UpdateDeploymentStatus(ctx, expired); err != nil {
		t.Fatal(err)
	}
	if err := f.h.repo.PurgeExpiredRetryStaging(ctx); err != nil {
		t.Fatal(err)
	}
	stagingKey.DeploymentID = sourceID
	if _, err := f.h.repo.Queries.GetStagingSnapshot(ctx, stagingKey); err != nil {
		t.Fatalf("expiry removed the active retry's source staging: %v", err)
	}
	expired.FinishedAt = root.FinishedAt
	if err := f.h.repo.Queries.UpdateDeploymentStatus(ctx, expired); err != nil {
		t.Fatal(err)
	}

	// Duplicate concurrent retry while child is active -> 409.
	f.api(t, "POST", retryPath, map[string]any{"agent_id": "agent-bad"}, 409)

	// Cancel the waiting remote retry child cleanly and wait for terminal cancelled state.
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/cancel", child.ID),
		nil,
		200,
	)
	waitDeploymentStatus(t, f, child.ID, "cancelled")

	// Confirm cancellation released the retry slot by starting a second retry (201).
	var child2 stepRetryAPIResponse
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			retryPath,
			map[string]any{"agent_id": "agent-bad"},
			201,
		),
		&child2,
	)
	if child2.StepRetry == nil || child2.StepRetry.RetrySequence != 2 {
		t.Fatalf(
			"second remote retry after cancel = %+v, want sequence 2",
			child2.StepRetry,
		)
	}
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/cancel", child2.ID),
		nil,
		200,
	)
	waitDeploymentStatus(t, f, child2.ID, "cancelled")

	// Remote step web form: verify creating & editing a remote step preserves
	// requires_previous_staging = false (inputs are outside disabled local fieldset).
	adminSess := retryTestSession{cookie: f.session, csrf: f.csrf}
	submitWebForm(
		t, f, adminSess, "POST",
		fmt.Sprintf("/projects/%d/steps", f.project.ID),
		url.Values{
			"name":                      {"Remote independent web"},
			"kind":                      {"script"},
			"interpreter":               {"bash"},
			"execution_target":          {"agent"},
			"agent_execution_mode":      {"host"},
			"agent_selectors":           {"web"},
			"script_body":               {"echo remote-web"},
			"requires_previous_staging": {"false"},
		},
		200,
	)
	stepsAfterCreate, err := f.h.repo.Queries.ListStepsByProject(
		ctx,
		f.project.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	var createdRemote db.Step
	for _, s := range stepsAfterCreate {
		if s.Name == "Remote independent web" {
			createdRemote = s
			break
		}
	}
	if createdRemote.ID == 0 || createdRemote.RequiresPreviousStaging != 0 {
		t.Fatalf(
			"remote web create step = %+v, want RequiresPreviousStaging=0",
			createdRemote,
		)
	}
	// Edit the remote step keeping requires_previous_staging unchecked -> remains 0.
	submitWebForm(
		t, f, adminSess, "PUT",
		fmt.Sprintf("/projects/%d/steps/%d", f.project.ID, createdRemote.ID),
		url.Values{
			"name": {
				"Remote independent web edited",
			},
			"kind":                      {"script"},
			"interpreter":               {"bash"},
			"execution_target":          {"agent"},
			"agent_execution_mode":      {"host"},
			"agent_selectors":           {"web"},
			"script_body":               {"echo remote-web-edited"},
			"requires_previous_staging": {"false"},
		},
		200,
	)
	updatedRemote, err := f.h.repo.Queries.GetStep(ctx, createdRemote.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updatedRemote.RequiresPreviousStaging != 0 {
		t.Fatalf(
			"remote web edit lost requires_previous_staging=false: %+v",
			updatedRemote,
		)
	}
}

func waitDeploymentStatus(
	t *testing.T,
	f *artifactE2E,
	depID int64,
	want string,
) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var statusResp struct {
			Status string `json:"status"`
		}
		decodeLifecycleTest(
			t,
			f.api(
				t,
				"GET",
				fmt.Sprintf("/api/v1/deployments/%d/status", depID),
				nil,
				200,
			),
			&statusResp,
		)
		if statusResp.Status == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("deployment #%d did not reach status %q", depID, want)
}

func fetchDeploymentLogsText(t *testing.T, f *artifactE2E, depID int64) string {
	t.Helper()
	return string(
		f.api(
			t,
			"GET",
			fmt.Sprintf("/api/v1/deployments/%d/logs.txt", depID),
			nil,
			200,
		),
	)
}

func apiRequestWithHeaders(
	t *testing.T,
	f *artifactE2E,
	method, path string,
	body any,
	headers map[string]string,
) *http.Request {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(
		t.Context(),
		method,
		f.baseURL+path,
		reader,
	)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

func doAPIRequest(
	t *testing.T,
	req *http.Request,
	wantStatus int,
) ([]byte, http.Header) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s status=%d want %d body=%s",
			req.Method, req.URL.Path, resp.StatusCode, wantStatus, string(b))
	}
	return b, resp.Header
}

func createProjectForRetryTest(
	t *testing.T,
	f *artifactE2E,
	name string,
) db.Project {
	t.Helper()
	var p struct {
		ID int64 `json:"id"`
	}
	decodeLifecycleTest(t, f.api(t, "POST", "/api/v1/projects", map[string]any{
		"name": name,
	}, 201), &p)
	return db.Project{ID: p.ID, Name: name}
}

func createReleaseForProject(
	t *testing.T,
	f *artifactE2E,
	projectID int64,
	version string,
) db.Release {
	t.Helper()
	var rel db.Release
	decodeLifecycleTest(t, f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/projects/%d/releases", projectID),
		map[string]any{"version": version},
		201,
	), &rel)
	return rel
}

func deployReleaseForProject(
	t *testing.T,
	f *artifactE2E,
	projectID, releaseID, envID int64,
) db.Deployment {
	t.Helper()
	var dep db.Deployment
	decodeLifecycleTest(t, f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/projects/%d/deployments", projectID),
		map[string]any{"release_id": releaseID, "environment_id": envID},
		201,
	), &dep)
	return dep
}

type retryTestSession struct {
	cookie string
	csrf   string
}

func createUserTokenSession(
	t *testing.T,
	f *artifactE2E,
	email, globalRole string,
	projectID int64,
	memberRole string,
) (db.User, string, retryTestSession) {
	t.Helper()
	ctx := t.Context()
	user, err := f.h.repo.Queries.CreateUser(ctx, db.CreateUserParams{
		Email:        email,
		PasswordHash: "unused",
		Name:         email,
		Role:         globalRole,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.h.repo.Queries.AddProjectMember(ctx, db.AddProjectMemberParams{
		ProjectID: projectID,
		UserID:    user.ID,
		Role:      memberRole,
	}); err != nil {
		t.Fatal(err)
	}
	_, token := seedAPIToken(t, f.h.repo, user.ID)
	csrf := "csrf-" + email
	sessID := "sess-" + email
	if _, err := f.h.repo.Queries.CreateSession(ctx, db.CreateSessionParams{
		ID:        sessID,
		UserID:    user.ID,
		CsrfToken: csrf,
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	return user, token, retryTestSession{cookie: sessID, csrf: csrf}
}

func doTokenRequest(
	t *testing.T,
	f *artifactE2E,
	token, method, path string,
	body any,
	wantStatus int,
) []byte {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(
		t.Context(),
		method,
		f.baseURL+path,
		reader,
	)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	b, _ := doAPIRequest(t, req, wantStatus)
	return b
}

func getWebPage(
	t *testing.T,
	f *artifactE2E,
	sess retryTestSession,
	path string,
	wantStatus int,
) string {
	t.Helper()
	req, err := http.NewRequestWithContext(
		t.Context(),
		"GET",
		f.baseURL+path,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "session", Value: sess.cookie})
	b, _ := doAPIRequest(t, req, wantStatus)
	return string(b)
}

func postWebForm(
	t *testing.T,
	f *artifactE2E,
	sess retryTestSession,
	path string,
	values url.Values,
	wantStatus int,
) string {
	t.Helper()
	return submitWebForm(t, f, sess, "POST", path, values, wantStatus)
}

func submitWebForm(
	t *testing.T,
	f *artifactE2E,
	sess retryTestSession,
	method, path string,
	values url.Values,
	wantStatus int,
) string {
	t.Helper()
	if values == nil {
		values = url.Values{}
	}
	req, err := http.NewRequestWithContext(
		t.Context(),
		method,
		f.baseURL+path,
		strings.NewReader(values.Encode()),
	)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "session", Value: sess.cookie})
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-CSRF-Token", sess.csrf)
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != wantStatus {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf(
			"%s %s status=%d want %d body=%s",
			method,
			path,
			resp.StatusCode,
			wantStatus,
			string(b),
		)
	}
	return resp.Header.Get("Location")
}

type swaggerSchemaProp struct {
	Type  string             `json:"type"`
	Ref   string             `json:"$ref"`
	Items *swaggerSchemaProp `json:"items"`
}

type swaggerSchemaDef struct {
	Type       string                       `json:"type"`
	Properties map[string]swaggerSchemaProp `json:"properties"`
}

func validateStepRetrySwaggerSchema(t *testing.T, payload []byte) {
	t.Helper()
	specRaw, err := os.ReadFile("../../swagger/spec.json")
	if err != nil {
		t.Fatalf("read swagger spec: %v", err)
	}
	var spec struct {
		Definitions map[string]swaggerSchemaDef `json:"definitions"`
	}
	if err := json.Unmarshal(specRaw, &spec); err != nil {
		t.Fatalf("parse swagger spec: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(payload, &obj); err != nil {
		t.Fatalf("decode response JSON: %v", err)
	}
	validateSwaggerObject(
		t,
		spec.Definitions,
		"DeploymentStepRetryResponse",
		"$",
		obj,
	)
}

func validateSwaggerObject(
	t *testing.T,
	defs map[string]swaggerSchemaDef,
	defName, path string,
	obj map[string]any,
) {
	t.Helper()
	schema, ok := defs[defName]
	if !ok || len(schema.Properties) == 0 {
		t.Fatalf("swagger spec missing %s properties", defName)
	}
	for key, val := range obj {
		prop, defined := schema.Properties[key]
		if !defined {
			t.Fatalf(
				"response field %s.%s not declared in %s schema",
				path,
				key,
				defName,
			)
		}
		validateSwaggerValue(t, defs, path+"."+key, prop, val)
	}
}

func validateSwaggerValue(
	t *testing.T,
	defs map[string]swaggerSchemaDef,
	path string,
	prop swaggerSchemaProp,
	val any,
) {
	t.Helper()
	switch {
	case prop.Ref == "#/definitions/swaggerSQLNullString":
		m, ok := val.(map[string]any)
		if !ok {
			t.Fatalf("field %s = %T, want SQLNullString object", path, val)
		}
		if _, hasStr := m["String"].(string); !hasStr {
			t.Fatalf("field %s missing String: %#v", path, m)
		}
		if _, hasValid := m["Valid"].(bool); !hasValid {
			t.Fatalf("field %s missing Valid: %#v", path, m)
		}
	case prop.Ref == "#/definitions/swaggerSQLNullInteger":
		m, ok := val.(map[string]any)
		if !ok {
			t.Fatalf("field %s = %T, want SQLNullInteger object", path, val)
		}
		if _, hasNum := m["Int64"].(float64); !hasNum {
			t.Fatalf("field %s missing Int64: %#v", path, m)
		}
		if _, hasValid := m["Valid"].(bool); !hasValid {
			t.Fatalf("field %s missing Valid: %#v", path, m)
		}
	case strings.HasPrefix(prop.Ref, "#/definitions/"):
		m, ok := val.(map[string]any)
		if !ok {
			t.Fatalf("field %s = %T, want object (%s)", path, val, prop.Ref)
		}
		refName := strings.TrimPrefix(prop.Ref, "#/definitions/")
		validateSwaggerObject(t, defs, refName, path, m)
	case prop.Type == "integer":
		if _, ok := val.(float64); !ok {
			t.Fatalf("field %s = %T, want integer", path, val)
		}
	case prop.Type == "string":
		if _, ok := val.(string); !ok {
			t.Fatalf("field %s = %T, want string", path, val)
		}
	case prop.Type == "boolean":
		if _, ok := val.(bool); !ok {
			t.Fatalf("field %s = %T, want boolean", path, val)
		}
	case prop.Type == "array":
		items, ok := val.([]any)
		if !ok {
			t.Fatalf("field %s = %T, want array", path, val)
		}
		if prop.Items != nil {
			for i, item := range items {
				validateSwaggerValue(
					t,
					defs,
					fmt.Sprintf("%s[%d]", path, i),
					*prop.Items,
					item,
				)
			}
		}
	}
}
