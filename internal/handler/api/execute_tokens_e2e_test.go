//go:build e2e

package api_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/repository"
)

func apiReqWithToken(
	t *testing.T,
	baseURL, token, method, path string,
	payload any,
	headers map[string]string,
) (int, []byte) {
	t.Helper()
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(
		t.Context(), method, baseURL+path, body,
	)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, out
}

func TestExecuteTokenAPIE2E(t *testing.T) {
	f := newArtifactE2E(t)
	ctx := t.Context()

	// Seed a second project, second environment, project step + release, and two runbooks.
	otherProject := seedProject(t, f.h.repo)
	otherEnv, err := f.h.repo.Queries.CreateEnvironment(
		ctx, db.CreateEnvironmentParams{Name: "Other Env"},
	)
	if err != nil {
		t.Fatal(err)
	}
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":             "Deploy Step",
		"script_body":      "echo deploy-secret-sentinel",
		"interpreter":      "bash",
		"execution_target": "local",
		"container_image":  "harbor.durp.info/dockerhub/library/bash:5.2",
	}, 201)
	f.api(t, "POST", f.base()+"/variables", map[string]any{
		"name":   "SECRET_TOKEN",
		"value":  "super-secret-value",
		"secret": true,
	}, 201)
	relBody := f.api(t, "POST", f.base()+"/releases", map[string]any{
		"version": "v1.0.0",
	}, 201)
	var release struct {
		ID int64 `json:"id"`
	}
	decodeStepLogTest(t, relBody, &release)

	rbSteps := []map[string]string{{
		"name":            "Diag",
		"script_body":     "echo diag-v1-output",
		"container_image": "harbor.durp.info/dockerhub/library/bash:5.2",
	}}
	var diagRB deletionRunbook
	decodeStepLogTest(t, f.api(t, "POST", f.base()+"/runbooks", map[string]any{
		"name": "Readiness Diag", "steps": rbSteps,
	}, 201), &diagRB)
	var destroyRB deletionRunbook
	decodeStepLogTest(t, f.api(t, "POST", f.base()+"/runbooks", map[string]any{
		"name": "Destroy All", "steps": rbSteps,
	}, 201), &destroyRB)
	slowSteps := []map[string]string{{
		"name":            "Slow",
		"script_body":     "echo slow-start; sleep 30",
		"container_image": "harbor.durp.info/dockerhub/library/bash:5.2",
	}}
	var slowRB deletionRunbook
	decodeStepLogTest(t, f.api(t, "POST", f.base()+"/runbooks", map[string]any{
		"name": "Slow Diag", "steps": slowSteps,
	}, 201), &slowRB)

	// Operator creates an ordinary runbook execution & project deployment to test isolation.
	var opExec db.RunbookExecution
	decodeStepLogTest(t, f.api(
		t,
		"POST",
		fmt.Sprintf("%s/runbooks/%d/executions", f.base(), diagRB.Runbook.ID),
		map[string]int64{
			"environment_id": f.environment.ID,
			"version_id":     diagRB.Version.ID,
		},
		201,
	), &opExec)
	f.completion(t, opExec.DeploymentID, events.RunbookSucceeded)

	var opDep struct {
		ID int64 `json:"id"`
	}
	decodeStepLogTest(
		t,
		f.api(t, "POST", f.base()+"/deployments", map[string]any{
			"release_id": release.ID, "environment_id": f.environment.ID,
		}, 201),
		&opDep,
	)
	f.completion(t, opDep.ID, events.DeploymentSucceeded)

	// 1. Pinned runbook execute token (owned by global admin — verifies admin does NOT bypass restrictions).
	futureExp := time.Now().Add(2 * time.Hour).Unix()
	var pinnedCreated struct {
		ID      string `json:"id"`
		TokenID string `json:"token_id"`
		Scope   string `json:"scope"`
	}
	decodeStepLogTest(t, f.api(t, "POST", "/api/v1/tokens", map[string]any{
		"name":       "admin-pinned-diag",
		"scope":      "execute",
		"expires_at": futureExp,
		"execute": map[string]any{
			"coverage":       "pinned",
			"allow_runbooks": true,
			"runbook_grants": []map[string]any{
				{
					"project_id":     f.project.ID,
					"environment_id": f.environment.ID,
					"runbook_id":     diagRB.Runbook.ID,
					"version_id":     diagRB.Version.ID,
				},
				{
					"project_id":     f.project.ID,
					"environment_id": f.environment.ID,
					"runbook_id":     slowRB.Runbook.ID,
					"version_id":     slowRB.Version.ID,
				},
			},
		},
	}, 201), &pinnedCreated)
	pinnedTok := pinnedCreated.ID

	// Safe grant discovery exposes only approved metadata (no scripts/variables).
	code, grantsBody := apiReqWithToken(
		t,
		f.baseURL,
		pinnedTok,
		"GET",
		"/api/v1/execute-grants",
		nil,
		nil,
	)
	if code != 200 {
		t.Fatalf("GET /execute-grants = %d: %s", code, grantsBody)
	}
	if strings.Contains(string(grantsBody), "diag-v1-output") ||
		strings.Contains(string(grantsBody), "super-secret-value") ||
		!strings.Contains(string(grantsBody), "Readiness Diag") {
		t.Fatalf("unexpected execute-grants payload: %s", grantsBody)
	}

	// Omitted/zero version_id, ansible_check_mode override, unknown fields rejected.
	execPath := fmt.Sprintf(
		"%s/runbooks/%d/executions",
		f.base(),
		diagRB.Runbook.ID,
	)
	if code, _ := apiReqWithToken(t, f.baseURL, pinnedTok, "POST", execPath,
		map[string]any{"environment_id": f.environment.ID}, nil); code != 422 {
		t.Fatalf("omitted version_id = %d, want 422", code)
	}
	if code, _ := apiReqWithToken(t, f.baseURL, pinnedTok, "POST", execPath,
		map[string]any{"environment_id": f.environment.ID, "version_id": diagRB.Version.ID, "ansible_check_mode": true}, nil); code != 422 {
		t.Fatalf("ansible_check_mode override = %d, want 422", code)
	}
	if code, _ := apiReqWithToken(t, f.baseURL, pinnedTok, "POST", execPath,
		map[string]any{"environment_id": f.environment.ID, "version_id": diagRB.Version.ID, "extra": "x"}, nil); code != 400 {
		t.Fatalf("unknown field = %d, want 400", code)
	}

	// Wrong environment, wrong runbook, and new runbook version denied.
	if code, _ := apiReqWithToken(t, f.baseURL, pinnedTok, "POST", execPath,
		map[string]any{"environment_id": otherEnv.ID, "version_id": diagRB.Version.ID}, nil); code != 403 {
		t.Fatalf("other env = %d, want 403", code)
	}
	if code, _ := apiReqWithToken(t, f.baseURL, pinnedTok, "POST",
		fmt.Sprintf("%s/runbooks/%d/executions", f.base(), destroyRB.Runbook.ID),
		map[string]any{"environment_id": f.environment.ID, "version_id": destroyRB.Version.ID}, nil); code != 403 {
		t.Fatalf("other runbook = %d, want 403", code)
	}
	rbStepsV2 := []map[string]string{{
		"name":            "Diag",
		"script_body":     "echo diag-v2-unapproved",
		"container_image": "harbor.durp.info/dockerhub/library/bash:5.2",
	}}
	var diagV2 deletionRunbook
	decodeStepLogTest(t, f.api(t, "PUT",
		fmt.Sprintf("%s/runbooks/%d", f.base(), diagRB.Runbook.ID),
		map[string]any{"steps": rbStepsV2}, 201), &diagV2)
	if code, _ := apiReqWithToken(t, f.baseURL, pinnedTok, "POST", execPath,
		map[string]any{"environment_id": f.environment.ID, "version_id": diagV2.Version.ID}, nil); code != 403 {
		t.Fatalf("unapproved v2 = %d, want 403", code)
	}

	// Execute approved v1: returns safe DTO without backing deployment_id.
	code, execBody := apiReqWithToken(
		t,
		f.baseURL,
		pinnedTok,
		"POST",
		execPath,
		map[string]any{
			"environment_id": f.environment.ID,
			"version_id":     diagRB.Version.ID,
		},
		nil,
	)
	if code != 201 {
		t.Fatalf("approved v1 execute = %d: %s", code, execBody)
	}
	if strings.Contains(string(execBody), "deployment_id") {
		t.Fatalf(
			"execute token response leaked backing deployment_id: %s",
			execBody,
		)
	}
	var tokExec struct {
		ID int64 `json:"id"`
	}
	decodeStepLogTest(t, execBody, &tokExec)
	dbExec, err := f.h.repo.Queries.GetRunbookExecution(
		ctx,
		db.GetRunbookExecutionParams{
			ID: tokExec.ID, ProjectID: f.project.ID,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	f.completion(t, dbExec.DeploymentID, events.RunbookSucceeded)

	// Poll list, detail, logs, log page, export logs; verify backing deployment ID and operator execution are denied.
	if code, body := apiReqWithToken(t, f.baseURL, pinnedTok, "GET",
		fmt.Sprintf("%s/runbook-executions", f.base()), nil, nil); code != 200 ||
		strings.Contains(string(body), fmt.Sprintf(`"id":%d`, opExec.ID)) ||
		strings.Contains(string(body), "deployment_id") {
		t.Fatalf(
			"runbook-executions list leaked operator execution or deployment_id: %d %s",
			code,
			body,
		)
	}
	if code, body := apiReqWithToken(t, f.baseURL, pinnedTok, "GET",
		fmt.Sprintf("%s/runbook-executions/%d", f.base(), tokExec.ID), nil, nil); code != 200 ||
		strings.Contains(string(body), "deployment_id") ||
		strings.Contains(string(body), "active_deployment_id") {
		t.Fatalf("runbook execution detail unsafe: %d %s", code, body)
	}
	if code, body := apiReqWithToken(t, f.baseURL, pinnedTok, "GET",
		fmt.Sprintf("%s/runbook-executions/%d/logs", f.base(), tokExec.ID), nil, nil); code != 200 ||
		!strings.Contains(string(body), "diag-v1-output") ||
		strings.Contains(string(body), "deployment_id") {
		t.Fatalf("runbook logs unsafe or missing output = %d: %s", code, body)
	}
	if code, body := apiReqWithToken(t, f.baseURL, pinnedTok, "GET",
		fmt.Sprintf("%s/runbook-executions/%d/logs/page", f.base(), tokExec.ID), nil, nil); code != 200 ||
		strings.Contains(string(body), "deployment_id") {
		t.Fatalf("runbook log page unsafe = %d: %s", code, body)
	}
	exportReq, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		fmt.Sprintf(
			"%s%s/runbook-executions/%d/logs.txt",
			f.baseURL, f.base(), tokExec.ID,
		),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	exportReq.Header.Set("Authorization", "Bearer "+pinnedTok)
	exportResp, err := http.DefaultClient.Do(exportReq)
	if err != nil {
		t.Fatal(err)
	}
	exportBody, err := io.ReadAll(exportResp.Body)
	exportResp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	disp := exportResp.Header.Get("Content-Disposition")
	wantFilename := fmt.Sprintf("runbook-execution-%d.log", tokExec.ID)
	backingMarker := fmt.Sprintf("deployment-%d", dbExec.DeploymentID)
	backingHeader := fmt.Sprintf("deployment #%d", dbExec.DeploymentID)
	if exportResp.StatusCode != 200 ||
		!strings.Contains(disp, wantFilename) ||
		strings.Contains(disp, backingMarker) ||
		strings.Contains(string(exportBody), backingHeader) ||
		strings.Contains(string(exportBody), backingMarker) ||
		!strings.Contains(string(exportBody), "diag-v1-output") {
		t.Fatalf(
			"runbook log export unsafe: status=%d disp=%q body=%s",
			exportResp.StatusCode, disp, exportBody,
		)
	}
	if code, _ := apiReqWithToken(t, f.baseURL, pinnedTok, "GET",
		fmt.Sprintf("%s/runbook-executions/%d", f.base(), opExec.ID), nil, nil); code != 404 {
		t.Fatalf("operator runbook execution access = %d, want 404", code)
	}

	// Retry own completed runbook execution succeeds with same pinned v1!
	code, retryBody := apiReqWithToken(
		t,
		f.baseURL,
		pinnedTok,
		"POST",
		fmt.Sprintf(
			"%s/runbook-executions/%d/retry",
			f.base(),
			tokExec.ID,
		),
		nil,
		nil,
	)
	if code != 201 || strings.Contains(string(retryBody), "deployment_id") {
		t.Fatalf("pinned runbook retry = %d: %s", code, retryBody)
	}
	var retriedExec struct {
		ID        int64 `json:"id"`
		VersionID int64 `json:"runbook_version_id"`
	}
	decodeStepLogTest(t, retryBody, &retriedExec)
	if retriedExec.VersionID != diagRB.Version.ID {
		t.Fatalf(
			"retry changed version to %d, want %d",
			retriedExec.VersionID,
			diagRB.Version.ID,
		)
	}
	dbRetry, err := f.h.repo.Queries.GetRunbookExecution(
		ctx,
		db.GetRunbookExecutionParams{
			ID: retriedExec.ID, ProjectID: f.project.ID,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	f.completion(t, dbRetry.DeploymentID, events.RunbookSucceeded)

	// Deny every disallowed route family for admin-owned pinned execute token!
	deniedRoutes := [][2]string{
		{"GET", fmt.Sprintf("/api/v1/deployments/%d", dbExec.DeploymentID)},
		{
			"GET",
			fmt.Sprintf("/api/v1/deployments/%d/logs", dbExec.DeploymentID),
		},
		{"GET", fmt.Sprintf("/api/v1/deployments/%d", opDep.ID)},
		{"GET", f.base() + "/steps"},
		{"GET", f.base() + "/variables"},
		{"GET", f.base() + "/releases"},
		{"GET", f.base() + "/runbooks"},
		{"GET", fmt.Sprintf("%s/runbooks/%d", f.base(), diagRB.Runbook.ID)},
		{"GET", "/api/v1/templates"},
		{"GET", "/api/v1/admin/users"},
		{"GET", "/api/v1/tokens"},
		{"POST", "/api/v1/tokens"},
		{"PATCH", "/api/v1/tokens/" + pinnedCreated.TokenID},
		{"DELETE", "/api/v1/tokens/" + pinnedCreated.TokenID},
		{"POST", "/api/v1/lint"},
		{"POST", f.base() + "/deployments"},
		{
			"POST",
			fmt.Sprintf(
				"%s/runbook-executions/%d/approve",
				f.base(),
				tokExec.ID,
			),
		},
		{
			"POST",
			fmt.Sprintf(
				"/api/v1/projects/%d/runbooks/%d/executions",
				otherProject.ID,
				diagRB.Runbook.ID,
			),
		},
	}
	for _, tc := range deniedRoutes {
		if code, body := apiReqWithToken(t, f.baseURL, pinnedTok, tc[0], tc[1], nil, nil); code != 403 {
			t.Fatalf(
				"denied route %s %s = %d, want 403: %s",
				tc[0],
				tc[1],
				code,
				body,
			)
		}
	}

	// Cancel own slow runbook execution via execute token!
	code, slowBody := apiReqWithToken(
		t,
		f.baseURL,
		pinnedTok,
		"POST",
		fmt.Sprintf("%s/runbooks/%d/executions", f.base(), slowRB.Runbook.ID),
		map[string]any{
			"environment_id": f.environment.ID,
			"version_id":     slowRB.Version.ID,
		},
		nil,
	)
	if code != 201 {
		t.Fatalf("start slow runbook = %d: %s", code, slowBody)
	}
	var slowExec struct {
		ID int64 `json:"id"`
	}
	decodeStepLogTest(t, slowBody, &slowExec)
	dbSlow, err := f.h.repo.Queries.GetRunbookExecution(
		ctx,
		db.GetRunbookExecutionParams{
			ID: slowExec.ID, ProjectID: f.project.ID,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	slowPath := fmt.Sprintf("%s/runbook-executions/%d", f.base(), slowExec.ID)
	waitDeploymentRunning(t, f, dbSlow.DeploymentID, slowPath, "slow-start")
	if code, body := apiReqWithToken(t, f.baseURL, pinnedTok, "POST",
		slowPath+"/cancel", nil, nil); code != 200 {
		t.Fatalf("cancel own slow runbook = %d: %s", code, body)
	}
	waitExecuteDeploymentStatus(t, f.h.repo, dbSlow.DeploymentID, "cancelled")

	// Live stream revocation + queued/running execution continues and remains cancellable by operator!
	code, streamExecBody := apiReqWithToken(
		t,
		f.baseURL,
		pinnedTok,
		"POST",
		fmt.Sprintf("%s/runbooks/%d/executions", f.base(), slowRB.Runbook.ID),
		map[string]any{
			"environment_id": f.environment.ID,
			"version_id":     slowRB.Version.ID,
		},
		nil,
	)
	if code != 201 {
		t.Fatalf("start stream slow runbook = %d: %s", code, streamExecBody)
	}
	var streamExec struct {
		ID int64 `json:"id"`
	}
	decodeStepLogTest(t, streamExecBody, &streamExec)
	dbStreamExec, err := f.h.repo.Queries.GetRunbookExecution(
		ctx,
		db.GetRunbookExecutionParams{
			ID: streamExec.ID, ProjectID: f.project.ID,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	streamPath := fmt.Sprintf(
		"%s/runbook-executions/%d",
		f.base(),
		streamExec.ID,
	)
	waitDeploymentRunning(
		t,
		f,
		dbStreamExec.DeploymentID,
		streamPath,
		"slow-start",
	)

	streamCtx, streamCancel := context.WithTimeout(ctx, 15*time.Second)
	defer streamCancel()
	sreq, err := http.NewRequestWithContext(
		streamCtx,
		"GET",
		f.baseURL+streamPath+"/logs/stream",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	sreq.Header.Set("Authorization", "Bearer "+pinnedTok)
	sresp, err := http.DefaultClient.Do(sreq)
	if err != nil {
		t.Fatal(err)
	}
	if sresp.StatusCode != 200 {
		sresp.Body.Close()
		t.Fatalf("stream status = %d", sresp.StatusCode)
	}
	// Revoke token while stream is open; verify stream terminates and execution stays running for operator cancel.
	f.api(t, "DELETE", "/api/v1/tokens/"+pinnedCreated.TokenID, nil, 204)
	streamDone := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(sresp.Body)
		for scanner.Scan() {
		}
		streamDone <- scanner.Err()
	}()
	select {
	case <-streamDone:
	case <-time.After(10 * time.Second):
		sresp.Body.Close()
		t.Fatal("live stream did not terminate after token revocation")
	}
	sresp.Body.Close()
	if code, _ := apiReqWithToken(t, f.baseURL, pinnedTok, "GET", "/api/v1/execute-grants", nil, nil); code != 401 {
		t.Fatalf("revoked token = %d, want 401", code)
	}
	// Already accepted running execution is still cancellable by the ordinary operator.
	f.api(t, "POST", streamPath+"/cancel", nil, 200)
	waitExecuteDeploymentStatus(
		t,
		f.h.repo,
		dbStreamExec.DeploymentID,
		"cancelled",
	)

	// 2. Scoped & Global execute tokens for Project Deployments + Runbooks + Owner Demotion.
	memberUser := seedAPIUser(
		t,
		f.h.repo,
		"exec-member@example.test",
		"maintainer",
	)
	if err := f.h.repo.Queries.AddProjectMember(ctx, db.AddProjectMemberParams{
		ProjectID: f.project.ID, UserID: memberUser.ID, Role: "maintainer",
	}); err != nil {
		t.Fatal(err)
	}
	_, memberLegacyTok := seedAPIToken(t, f.h.repo, memberUser.ID)

	code, scopedCreatedBody := apiReqWithToken(
		t,
		f.baseURL,
		memberLegacyTok,
		"POST",
		"/api/v1/tokens",
		map[string]any{
			"name":        "scoped-exec-both",
			"scope":       "execute",
			"project_ids": []int64{f.project.ID},
			"expires_at":  futureExp,
			"execute": map[string]any{
				"coverage":       "scoped",
				"allow_projects": true,
				"allow_runbooks": true,
			},
		},
		nil,
	)
	if code != 201 {
		t.Fatalf(
			"create scoped execute token = %d: %s",
			code,
			scopedCreatedBody,
		)
	}
	var scopedCreated struct {
		ID      string `json:"id"`
		TokenID string `json:"token_id"`
	}
	decodeStepLogTest(t, scopedCreatedBody, &scopedCreated)
	scopedTok := scopedCreated.ID

	// Discover safe grants, safe releases, and safe runbooks without leaking scripts/variables.
	if code, body := apiReqWithToken(t, f.baseURL, scopedTok, "GET", "/api/v1/execute-grants", nil, nil); code != 200 ||
		!strings.Contains(string(body), `"can_deploy":true`) ||
		!strings.Contains(string(body), `"can_run_runbooks":true`) {
		t.Fatalf("scoped execute-grants = %d: %s", code, body)
	}
	if code, body := apiReqWithToken(t, f.baseURL, scopedTok, "GET",
		fmt.Sprintf("/api/v1/execute-grants/projects/%d/releases", f.project.ID), nil, nil); code != 200 ||
		strings.Contains(string(body), "deploy-secret-sentinel") ||
		strings.Contains(string(body), "steps_json") ||
		!strings.Contains(string(body), "v1.0.0") {
		t.Fatalf("safe releases = %d: %s", code, body)
	}
	if code, body := apiReqWithToken(t, f.baseURL, scopedTok, "GET",
		fmt.Sprintf("/api/v1/execute-grants/projects/%d/runbooks", f.project.ID), nil, nil); code != 200 ||
		strings.Contains(string(body), "diag-v1-output") ||
		!strings.Contains(string(body), "Readiness Diag") {
		t.Fatalf("safe runbooks = %d: %s", code, body)
	}
	// Unselected project denied.
	if code, _ := apiReqWithToken(t, f.baseURL, scopedTok, "GET",
		fmt.Sprintf("/api/v1/execute-grants/projects/%d/releases", otherProject.ID), nil, nil); code != 403 {
		t.Fatalf("unselected project safe releases = %d, want 403", code)
	}

	// Project deployment overrides rejected; clean deploy + Idempotency-Key replay returns safe DTO!
	if code, _ := apiReqWithToken(t, f.baseURL, scopedTok, "POST", f.base()+"/deployments", map[string]any{
		"release_id": release.ID, "environment_id": f.environment.ID, "ansible_check_mode": true,
	}, nil); code != 422 {
		t.Fatalf("deploy check mode override = %d, want 422", code)
	}
	idemHeaders := map[string]string{"Idempotency-Key": "exec-deploy-key-1"}
	code, depBody := apiReqWithToken(
		t,
		f.baseURL,
		scopedTok,
		"POST",
		f.base()+"/deployments",
		map[string]any{
			"release_id": release.ID, "environment_id": f.environment.ID,
		},
		idemHeaders,
	)
	if code != 201 || strings.Contains(string(depBody), "steps") {
		t.Fatalf("scoped project deploy = %d: %s", code, depBody)
	}
	var tokDep struct {
		ID int64 `json:"id"`
	}
	decodeStepLogTest(t, depBody, &tokDep)
	// Replay idempotency key returns safe response without steps.
	if code, replayBody := apiReqWithToken(t, f.baseURL, scopedTok, "POST", f.base()+"/deployments", map[string]any{
		"release_id": release.ID, "environment_id": f.environment.ID,
	}, idemHeaders); code != 201 ||
		strings.Contains(string(replayBody), "steps") {
		t.Fatalf(
			"idempotency replay leaked steps or failed: %d %s",
			code,
			replayBody,
		)
	}
	f.completion(t, tokDep.ID, events.DeploymentSucceeded)

	// Poll deployment detail, status, list, logs; deny operator's deployment ID & redeploy/approve/rollback.
	if code, body := apiReqWithToken(t, f.baseURL, scopedTok, "GET",
		fmt.Sprintf("/api/v1/deployments/%d", tokDep.ID), nil, nil); code != 200 ||
		strings.Contains(string(body), "steps") ||
		strings.Contains(string(body), "provenance") {
		t.Fatalf("deployment detail unsafe: %d %s", code, body)
	}
	if code, body := apiReqWithToken(t, f.baseURL, scopedTok, "GET",
		fmt.Sprintf("/api/v1/deployments/%d/status", tokDep.ID), nil, nil); code != 200 ||
		strings.Contains(string(body), "active_deployment_id") {
		t.Fatalf("deployment status unsafe: %d %s", code, body)
	}
	if code, body := apiReqWithToken(t, f.baseURL, scopedTok, "GET", "/api/v1/deployments", nil, nil); code != 200 ||
		strings.Contains(string(body), fmt.Sprintf(`"id":%d`, opDep.ID)) {
		t.Fatalf(
			"deployment list leaked operator deployment: %d %s",
			code,
			body,
		)
	}
	// Search query filtering works on visible fields and filters both list and count.
	type executeDepListResp struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
		Total int64 `json:"total"`
	}
	code, body := apiReqWithToken(
		t, f.baseURL, scopedTok, "GET",
		"/api/v1/deployments?q=no-match-execute-search", nil, nil,
	)
	var missPage executeDepListResp
	decodeStepLogTest(t, body, &missPage)
	if code != 200 || missPage.Total != 0 || len(missPage.Items) != 0 {
		t.Fatalf("execute deployment list q non-match = %d: %s", code, body)
	}
	code, body = apiReqWithToken(
		t, f.baseURL, scopedTok, "GET",
		"/api/v1/deployments?q=v1.0.0", nil, nil,
	)
	var hitPage executeDepListResp
	decodeStepLogTest(t, body, &hitPage)
	if code != 200 || hitPage.Total != 1 ||
		len(hitPage.Items) != 1 || hitPage.Items[0].ID != tokDep.ID {
		t.Fatalf("execute deployment list q match = %d: %s", code, body)
	}
	if code, _ := apiReqWithToken(t, f.baseURL, scopedTok, "GET",
		fmt.Sprintf("/api/v1/deployments/%d", opDep.ID), nil, nil); code != 404 {
		t.Fatalf("operator deployment access = %d, want 404", code)
	}
	for _, denied := range []string{"redeploy", "approve", "rollback"} {
		if code, _ := apiReqWithToken(t, f.baseURL, scopedTok, "POST",
			fmt.Sprintf("/api/v1/deployments/%d/%s", tokDep.ID, denied), nil, nil); code != 403 {
			t.Fatalf("deployment %s = %d, want 403", denied, code)
		}
	}

	// Retry failed/cancelled deployment (simulate failed status to exercise retry).
	if _, err := f.h.repo.DB.ExecContext(ctx,
		"UPDATE deployments SET status = 'failed' WHERE id = ?", tokDep.ID,
	); err != nil {
		t.Fatal(err)
	}
	code, retryDepBody := apiReqWithToken(t, f.baseURL, scopedTok, "POST",
		fmt.Sprintf("/api/v1/deployments/%d/retry", tokDep.ID), nil, nil)
	if code != 201 || strings.Contains(string(retryDepBody), "steps") {
		t.Fatalf("deployment retry = %d: %s", code, retryDepBody)
	}
	var retriedDep struct {
		ID int64 `json:"id"`
	}
	decodeStepLogTest(t, retryDepBody, &retriedDep)
	f.completion(t, retriedDep.ID, events.DeploymentSucceeded)

	// Owner demotion: maintainer -> deployer loses runbooks, keeps project deploys; -> viewer loses both!
	if err := f.h.repo.Queries.AddProjectMember(ctx, db.AddProjectMemberParams{
		ProjectID: f.project.ID, UserID: memberUser.ID, Role: "deployer",
	}); err != nil {
		t.Fatal(err)
	}
	if code, _ := apiReqWithToken(t, f.baseURL, scopedTok, "POST", execPath,
		map[string]any{"environment_id": f.environment.ID, "version_id": diagRB.Version.ID}, nil); code != 403 {
		t.Fatalf("demoted deployer ran runbook = %d, want 403", code)
	}
	if code, _ := apiReqWithToken(t, f.baseURL, scopedTok, "GET",
		fmt.Sprintf("/api/v1/execute-grants/projects/%d/releases", f.project.ID), nil, nil); code != 200 {
		t.Fatalf("demoted deployer lost project releases = %d, want 200", code)
	}
	if err := f.h.repo.Queries.AddProjectMember(ctx, db.AddProjectMemberParams{
		ProjectID: f.project.ID, UserID: memberUser.ID, Role: "viewer",
	}); err != nil {
		t.Fatal(err)
	}
	if code, _ := apiReqWithToken(t, f.baseURL, scopedTok, "POST", f.base()+"/deployments", map[string]any{
		"release_id": release.ID, "environment_id": f.environment.ID,
	}, nil); code != 403 {
		t.Fatalf("demoted viewer started deployment = %d, want 403", code)
	}

	// Restore maintainer on both projects to exercise live grant narrowing, global execute mode,
	// project deployment cancel + SSE stream termination, and live expiry!
	if err := f.h.repo.Queries.AddProjectMember(ctx, db.AddProjectMemberParams{
		ProjectID: f.project.ID, UserID: memberUser.ID, Role: "maintainer",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.h.repo.Queries.AddProjectMember(ctx, db.AddProjectMemberParams{
		ProjectID: otherProject.ID, UserID: memberUser.ID, Role: "maintainer",
	}); err != nil {
		t.Fatal(err)
	}

	// Explicit expires_at: null on execute token PATCH must be rejected (422).
	if code, body := apiReqWithToken(
		t, f.baseURL, memberLegacyTok, "PATCH",
		"/api/v1/tokens/"+scopedCreated.TokenID,
		map[string]any{
			"scope":       "execute",
			"project_ids": []int64{otherProject.ID},
			"expires_at":  nil,
			"execute": map[string]any{
				"coverage":       "scoped",
				"allow_projects": true,
				"allow_runbooks": false,
			},
		}, nil,
	); code != 422 {
		t.Fatalf(
			"null expires_at on execute PATCH = %d, want 422: %s",
			code,
			body,
		)
	}

	// Live grant narrowing omitting expires_at preserves the existing deadline cleanly.
	if code, body := apiReqWithToken(
		t, f.baseURL, memberLegacyTok, "PATCH",
		"/api/v1/tokens/"+scopedCreated.TokenID,
		map[string]any{
			"scope":       "execute",
			"project_ids": []int64{otherProject.ID},
			"execute": map[string]any{
				"coverage":       "scoped",
				"allow_projects": true,
				"allow_runbooks": false,
			},
		}, nil,
	); code != 200 ||
		!strings.Contains(
			string(body),
			fmt.Sprintf(`"expires_at":%d`, futureExp),
		) {
		t.Fatalf("narrow scoped token (grant-only) = %d: %s", code, body)
	}
	if code, _ := apiReqWithToken(
		t, f.baseURL, scopedTok, "GET",
		fmt.Sprintf("/api/v1/deployments/%d", tokDep.ID), nil, nil,
	); code != 403 {
		t.Fatalf(
			"narrowed scoped token read removed project deployment = %d, want 403",
			code,
		)
	}

	// 3. Global execute token (projects + runbooks): execute runbook, cancel + stream project deploy, and expire live.
	code, globalCreatedBody := apiReqWithToken(
		t, f.baseURL, memberLegacyTok, "POST", "/api/v1/tokens",
		map[string]any{
			"name":       "global-exec-both",
			"scope":      "execute",
			"expires_at": futureExp,
			"execute": map[string]any{
				"coverage":       "global",
				"allow_projects": true,
				"allow_runbooks": true,
			},
		}, nil,
	)
	if code != 201 {
		t.Fatalf(
			"create global execute token = %d: %s",
			code,
			globalCreatedBody,
		)
	}
	var globalCreated struct {
		ID      string `json:"id"`
		TokenID string `json:"token_id"`
	}
	decodeStepLogTest(t, globalCreatedBody, &globalCreated)
	globalTok := globalCreated.ID

	// Global token discovers both projects and can run a runbook without explicit version_id (latest version).
	if code, body := apiReqWithToken(
		t, f.baseURL, globalTok, "GET", "/api/v1/execute-grants", nil, nil,
	); code != 200 || !strings.Contains(string(body), `"coverage":"global"`) {
		t.Fatalf("global execute-grants = %d: %s", code, body)
	}
	code, globalRBBody := apiReqWithToken(
		t, f.baseURL, globalTok, "POST", execPath,
		map[string]any{"environment_id": f.environment.ID}, nil,
	)
	if code != 201 || strings.Contains(string(globalRBBody), "deployment_id") {
		t.Fatalf("global runbook execute = %d: %s", code, globalRBBody)
	}
	var globalRBExec struct {
		ID int64 `json:"id"`
	}
	decodeStepLogTest(t, globalRBBody, &globalRBExec)
	dbGlobalRB, err := f.h.repo.Queries.GetRunbookExecution(
		ctx,
		db.GetRunbookExecutionParams{
			ID:        globalRBExec.ID,
			ProjectID: f.project.ID,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	f.completion(t, dbGlobalRB.DeploymentID, events.RunbookSucceeded)

	// Global token starts a slow project deployment, streams logs, cancels it, and then expires live!
	slowDeployRel, err := f.h.repo.Queries.CreateRelease(
		ctx,
		db.CreateReleaseParams{
			ProjectID: f.project.ID,
			Version:   "v2.0.0-slow",
			StepsJson: `[{"name":"slow-deploy","script_body":"echo deploy-live-line; sleep 20","interpreter":"bash","execution_target":"local","container_image":"harbor.durp.info/dockerhub/library/bash:5.2"}]`,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	code, slowDepBody := apiReqWithToken(
		t,
		f.baseURL,
		globalTok,
		"POST",
		f.base()+"/deployments",
		map[string]any{
			"release_id":     slowDeployRel.ID,
			"environment_id": f.environment.ID,
		},
		nil,
	)
	if code != 201 {
		t.Fatalf("global slow project deploy = %d: %s", code, slowDepBody)
	}
	var slowDep struct {
		ID int64 `json:"id"`
	}
	decodeStepLogTest(t, slowDepBody, &slowDep)
	slowDepPath := fmt.Sprintf("/api/v1/deployments/%d", slowDep.ID)
	waitDeploymentRunning(t, f, slowDep.ID, slowDepPath, "deploy-live-line")

	depStreamCtx, depStreamCancel := context.WithTimeout(ctx, 15*time.Second)
	defer depStreamCancel()
	dreq, err := http.NewRequestWithContext(
		depStreamCtx,
		http.MethodGet,
		f.baseURL+slowDepPath+"/logs/stream",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	dreq.Header.Set("Authorization", "Bearer "+globalTok)
	dresp, err := http.DefaultClient.Do(dreq)
	if err != nil {
		t.Fatal(err)
	}
	if dresp.StatusCode != 200 {
		dresp.Body.Close()
		t.Fatalf("project deployment stream status = %d", dresp.StatusCode)
	}
	// Cancel project deployment via the execute token itself, then verify live expiry rejects further calls.
	if code, body := apiReqWithToken(
		t, f.baseURL, globalTok, "POST",
		slowDepPath+"/cancel", nil, nil,
	); code != 200 {
		dresp.Body.Close()
		t.Fatalf(
			"global execute token cancel project deploy = %d: %s",
			code,
			body,
		)
	}
	waitExecuteDeploymentStatus(t, f.h.repo, slowDep.ID, "cancelled")
	dresp.Body.Close()

	// Expire globalTok in DB and verify immediate 401 on subsequent API call!
	if _, err := f.h.repo.DB.ExecContext(
		ctx, "UPDATE api_tokens SET expires_at = ? WHERE id = ?",
		time.Now().Add(-time.Minute).Unix(), globalCreated.TokenID,
	); err != nil {
		t.Fatal(err)
	}
	if code, _ := apiReqWithToken(
		t, f.baseURL, globalTok, "GET", "/api/v1/execute-grants", nil, nil,
	); code != 401 {
		t.Fatalf("expired execute token = %d, want 401", code)
	}

	// Verify audit log contains non-secret token/execution metadata and never bearer values or secrets.
	auditRows, err := f.h.repo.Queries.ListAuditLogs(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	foundRunbookExecAudit := false
	foundDeployAudit := false
	for _, row := range auditRows {
		details := row.Details.String
		if strings.Contains(details, pinnedTok) ||
			strings.Contains(details, scopedTok) ||
			strings.Contains(details, "super-secret-value") ||
			strings.Contains(details, "diag-v1-output") {
			t.Fatalf(
				"audit log leaked bearer token, secret, or script: %s",
				details,
			)
		}
		if row.Action == "execute_runbook" &&
			strings.Contains(details, pinnedCreated.TokenID) &&
			strings.Contains(details, `"version_id"`) &&
			strings.Contains(details, `"execution_id"`) {
			foundRunbookExecAudit = true
		}
		if row.Action == "create_deployment" &&
			strings.Contains(details, scopedCreated.TokenID) &&
			strings.Contains(details, `"deployment_id"`) {
			foundDeployAudit = true
		}
	}
	if !foundRunbookExecAudit || !foundDeployAudit {
		t.Fatalf("missing audit records: runbook=%v deploy=%v",
			foundRunbookExecAudit, foundDeployAudit)
	}
}

func waitDeploymentRunning(
	t *testing.T, f *artifactE2E, deploymentID int64, path, marker string,
) {
	t.Helper()
	// The runner claims the deployment before the container starts. Wait
	// for script output so cancellation exercises a live workload.
	waitVerificationLog(t, f, path, marker)
	waitExecuteDeploymentStatus(t, f.h.repo, deploymentID, "running")
}

func waitExecuteDeploymentStatus(
	t *testing.T, repo *repository.Repository, deploymentID int64, want string,
) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		d, err := repo.Queries.GetDeployment(t.Context(), deploymentID)
		if err == nil && d.Status == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	d, _ := repo.Queries.GetDeployment(t.Context(), deploymentID)
	t.Fatalf("deployment %d status = %q, want %q", deploymentID, d.Status, want)
}
