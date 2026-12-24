//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/swagger"
	"github.com/stretchr/testify/require"
)

type autoDeployFixture struct {
	*artifactE2E
	lifecycleID int64
	stage1ID    int64
	stage2ID    int64
	stage2EnvID int64
}

func newAutoDeployFixture(t *testing.T) autoDeployFixture {
	t.Helper()
	return setupAutoDeployFixture(
		t,
		newNamespacedArtifactE2E(t, "auto-deploy-e2e", nil),
	)
}

func newAutoDeployBrowserFixture(t *testing.T) autoDeployFixture {
	t.Helper()
	f := newProjectGroupsE2E(t)
	f.project = seedProject(t, f.h.repo)
	f.environment = seedEnv(t, f.h.repo)
	return setupAutoDeployFixture(t, f)
}

func setupAutoDeployFixture(
	t *testing.T,
	f *artifactE2E,
) autoDeployFixture {
	t.Helper()

	// Default step uses a real container image so auto-deploy executes and
	// completes through the real runner.
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":             "Deploy app",
		"script_body":      "echo auto-deploy-ran",
		"execution_target": "local",
		"container_image":  "harbor.durp.info/dockerhub/library/bash:5.2",
	}, 201)

	var prodEnv, lifecycle struct{ ID int64 }
	decodeLifecycleTest(t, f.api(t, "POST", "/api/v1/environments",
		map[string]string{"name": "Production"}, 201), &prodEnv)
	decodeLifecycleTest(t, f.api(t, "POST", "/api/v1/lifecycles",
		map[string]string{"name": "Auto-deploy lifecycle"}, 201), &lifecycle)

	stagesPath := fmt.Sprintf("/api/v1/lifecycles/%d/stages", lifecycle.ID)
	var stage1, stage2 db.LifecycleStage
	decodeLifecycleTest(t, f.api(t, "POST", stagesPath, map[string]any{
		"environment_id": f.environment.ID,
	}, 201), &stage1)
	decodeLifecycleTest(t, f.api(t, "POST", stagesPath, map[string]any{
		"environment_id":    prodEnv.ID,
		"requires_approval": true,
	}, 201), &stage2)

	f.api(t, "PUT", f.base(), map[string]any{
		"name":         f.project.Name,
		"lifecycle_id": lifecycle.ID,
	}, 200)

	return autoDeployFixture{
		artifactE2E: f,
		lifecycleID: lifecycle.ID,
		stage1ID:    stage1.ID,
		stage2ID:    stage2.ID,
		stage2EnvID: prodEnv.ID,
	}
}

func (f autoDeployFixture) apiWithHeaders(
	t *testing.T,
	token, method, path string,
	body any,
	headers map[string]string,
	want int,
) []byte {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		require.NoError(t, json.NewEncoder(&buf).Encode(body))
	}
	req, err := http.NewRequestWithContext(
		t.Context(), method, f.baseURL+path, &buf,
	)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := f.client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	out := f.readResponse(t, resp)
	require.Equal(t, want, resp.StatusCode, "%s %s body=%s", method, path, out)
	return out
}

func (f autoDeployFixture) projectDeployments(
	t *testing.T,
	projectID int64,
) []db.Deployment {
	t.Helper()
	var list struct {
		Items []db.Deployment `json:"items"`
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"GET",
			fmt.Sprintf("/api/v1/projects/%d/deployments", projectID),
			nil,
			200,
		),
		&list,
	)
	return list.Items
}

func (f autoDeployFixture) latestAuditDetails(
	t *testing.T,
	action string,
) string {
	t.Helper()
	var details string
	err := f.h.repo.DB.QueryRowContext(
		t.Context(),
		`SELECT COALESCE(details, '') FROM audit_log
		 WHERE action = ? ORDER BY id DESC LIMIT 1`,
		action,
	).Scan(&details)
	require.NoError(t, err)
	return details
}

func TestReleaseAutoDeployAPIWebE2E(t *testing.T) {
	f := newAutoDeployFixture(t)

	// Pre-existing release must NOT auto-deploy retroactively when enabled.
	var rel0 db.Release
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/releases", map[string]any{
			"version": "v0.9.0",
		}, 201),
		&rel0,
	)
	require.Empty(t, f.projectDeployments(t, f.project.ID))

	// Stage 2 cannot enable auto_deploy.
	stage2Path := fmt.Sprintf(
		"/api/v1/lifecycles/%d/stages/%d", f.lifecycleID, f.stage2ID,
	)
	f.api(t, "PATCH", stage2Path, map[string]any{"auto_deploy": true}, 422)

	// Stage 1 enables auto_deploy via API and records identifiable audit data.
	stage1Path := fmt.Sprintf(
		"/api/v1/lifecycles/%d/stages/%d", f.lifecycleID, f.stage1ID,
	)
	var updatedStage db.LifecycleStage
	decodeLifecycleTest(
		t,
		f.api(t, "PATCH", stage1Path, map[string]any{"auto_deploy": true}, 200),
		&updatedStage,
	)
	require.Equal(t, int64(1), updatedStage.AutoDeploy)
	stageAudit := f.latestAuditDetails(t, "update_lifecycle_stage")
	require.Contains(t, stageAudit, `"lifecycle_stage":{`)
	require.Contains(t, stageAudit, `"auto_deploy":true`)
	require.Contains(
		t, stageAudit, fmt.Sprintf(`"stage_id":%d`, f.stage1ID),
	)

	// Reordering stage 1 out of first position is rejected via API and Web.
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/lifecycles/%d/stages/reorder", f.lifecycleID),
		map[string]any{"stage_ids": []int64{f.stage2ID, f.stage1ID}},
		422,
	)
	webReorderForm := url.Values{
		"stage_id":  {fmt.Sprint(f.stage1ID)},
		"direction": {"down"},
	}
	f.web(
		t,
		"POST",
		fmt.Sprintf("/lifecycles/%d/stages/reorder", f.lifecycleID),
		webReorderForm,
		422,
		func(r *http.Request) { r.Header.Set("HX-Request", "true") },
	)

	// Still no retroactive deployment for v0.9.0.
	require.Empty(t, f.projectDeployments(t, f.project.ID))

	// Project API reports resolved auto_deploy state.
	var projResp struct {
		AutoDeployDisabled bool                                `json:"auto_deploy_disabled"`
		AutoDeploy         *repository.ProjectAutoDeployStatus `json:"auto_deploy"`
	}
	decodeLifecycleTest(t, f.api(t, "GET", f.base(), nil, 200), &projResp)
	require.False(t, projResp.AutoDeployDisabled)
	require.NotNil(t, projResp.AutoDeploy)
	require.True(t, projResp.AutoDeploy.Enabled)
	require.Equal(t, f.environment.ID, projResp.AutoDeploy.EnvironmentID)

	// Creating a release via API with Idempotency-Key triggers a REAL runnable
	// container deployment that succeeds end-to-end.
	idemKey := "auto-deploy-release-v1"
	var rel1 db.Release
	decodeLifecycleTest(
		t,
		f.apiWithHeaders(
			t,
			f.token,
			"POST",
			f.base()+"/releases",
			map[string]any{"version": "v1.0.0"},
			map[string]string{"Idempotency-Key": idemKey},
			201,
		),
		&rel1,
	)
	deps := f.projectDeployments(t, f.project.ID)
	require.Len(t, deps, 1)
	require.Equal(t, rel1.ID, deps[0].ReleaseID)
	require.Equal(t, f.environment.ID, deps[0].EnvironmentID)
	require.Equal(t, "Auto-deployed on release creation", deps[0].Note.String)
	f.completion(t, deps[0].ID, events.DeploymentSucceeded)

	// Verify auto_deploy_release audit entry exists.
	autoAudit := f.latestAuditDetails(t, "auto_deploy_release")
	require.Contains(t, autoAudit, `"trigger":"release_created"`)
	require.Contains(t, autoAudit, fmt.Sprintf(`"release_id":%d`, rel1.ID))

	// Idempotent replay returns cached 201 and does NOT duplicate deployment.
	var replayRel db.Release
	decodeLifecycleTest(
		t,
		f.apiWithHeaders(
			t,
			f.token,
			"POST",
			f.base()+"/releases",
			map[string]any{"version": "v1.0.0"},
			map[string]string{"Idempotency-Key": idemKey},
			201,
		),
		&replayRel,
	)
	require.Equal(t, rel1.ID, replayRel.ID)
	require.Len(t, f.projectDeployments(t, f.project.ID), 1)

	// Refreshing an idle release does NOT trigger an auto-deployment.
	f.api(
		t,
		"POST",
		fmt.Sprintf("%s/releases/%d/refresh", f.base(), rel0.ID),
		nil,
		200,
	)
	require.Len(t, f.projectDeployments(t, f.project.ID), 1)

	// Queue contention: two back-to-back releases on a slow stage-1 container
	// step serialize the second deployment as "queued" until the first finishes.
	queueProj := seedProject(t, f.h.repo)
	f.api(t, "POST", fmt.Sprintf("/api/v1/projects/%d/steps", queueProj.ID),
		map[string]any{
			"name":             "Slow container step",
			"script_body":      "sleep 3; echo queued",
			"execution_target": "local",
			"container_image":  "harbor.durp.info/dockerhub/library/bash:5.2",
		}, 201)
	f.api(t, "PUT", fmt.Sprintf("/api/v1/projects/%d", queueProj.ID),
		map[string]any{
			"name": queueProj.Name, "lifecycle_id": f.lifecycleID,
		}, 200)
	var qRel1, qRel2 db.Release
	decodeLifecycleTest(t, f.api(t, "POST",
		fmt.Sprintf("/api/v1/projects/%d/releases", queueProj.ID),
		map[string]any{"version": "q1"}, 201), &qRel1)
	decodeLifecycleTest(t, f.api(t, "POST",
		fmt.Sprintf("/api/v1/projects/%d/releases", queueProj.ID),
		map[string]any{"version": "q2"}, 201), &qRel2)
	qDeps := f.projectDeployments(t, queueProj.ID)
	require.Len(t, qDeps, 2)
	statuses := map[int64]string{}
	depIDs := map[int64]int64{}
	for _, d := range qDeps {
		statuses[d.ReleaseID] = d.Status
		depIDs[d.ReleaseID] = d.ID
	}
	require.Contains(t, []string{"pending", "running"}, statuses[qRel1.ID])
	require.Equal(t, "queued", statuses[qRel2.ID])
	queueCtx, cancelQueue := context.WithCancel(t.Context())
	defer cancelQueue()
	go f.h.runner.ServeQueue(queueCtx)
	f.completion(t, depIDs[qRel1.ID], events.DeploymentSucceeded)
	f.completion(t, depIDs[qRel2.ID], events.DeploymentSucceeded)
	cancelQueue()

	// Enabling requires_approval on stage 1 creates pending_approval deploys.
	f.api(
		t,
		"PATCH",
		stage1Path,
		map[string]any{"requires_approval": true},
		200,
	)
	var rel2 db.Release
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/releases", map[string]any{
			"version": "v1.1.0",
		}, 201),
		&rel2,
	)
	deps = f.projectDeployments(t, f.project.ID)
	require.Len(t, deps, 2)
	var rel2Dep *db.Deployment
	for i := range deps {
		if deps[i].ReleaseID == rel2.ID {
			rel2Dep = &deps[i]
		}
	}
	require.NotNil(t, rel2Dep)
	require.Equal(t, "pending_approval", rel2Dep.Status)

	// Web stage toggle audits lifecycle_stage policy fields too.
	f.web(
		t,
		"PATCH",
		fmt.Sprintf("/lifecycles/%d/stages/%d", f.lifecycleID, f.stage1ID),
		url.Values{"auto_deploy": {"true"}},
		303,
	)
	webStageAudit := f.latestAuditDetails(t, "update_lifecycle_stage")
	require.Contains(t, webStageAudit, `"lifecycle_stage":{`)
	require.Contains(t, webStageAudit, `"auto_deploy":true`)

	// RBAC: maintainer can opt out project but cannot edit lifecycle stages;
	// deployer and viewer cannot do either.
	maintainer := seedAPIUser(t, f.h.repo, "maint@example.test", "maintainer")
	deployer := seedAPIUser(t, f.h.repo, "dep@example.test", "deployer")
	viewer := seedAPIUser(t, f.h.repo, "view@example.test", "viewer")
	for _, member := range []struct {
		id   int64
		role string
	}{
		{maintainer.ID, "maintainer"},
		{deployer.ID, "deployer"},
		{viewer.ID, "viewer"},
	} {
		require.NoError(t, f.h.repo.Queries.AddProjectMember(
			t.Context(),
			db.AddProjectMemberParams{
				ProjectID: f.project.ID,
				UserID:    member.id,
				Role:      member.role,
			},
		))
	}
	_, maintTok := seedAPIToken(t, f.h.repo, maintainer.ID)
	_, depTok := seedAPIToken(t, f.h.repo, deployer.ID)
	_, viewTok := seedAPIToken(t, f.h.repo, viewer.ID)

	f.apiWithHeaders(t, maintTok, "PATCH", stage1Path,
		map[string]any{"auto_deploy": false}, nil, 403)
	f.apiWithHeaders(t, depTok, "PUT", f.base(),
		map[string]any{
			"name": f.project.Name, "lifecycle_id": f.lifecycleID,
			"auto_deploy_disabled": true,
		}, nil, 403)
	f.apiWithHeaders(t, viewTok, "PUT", f.base(),
		map[string]any{
			"name": f.project.Name, "lifecycle_id": f.lifecycleID,
			"auto_deploy_disabled": true,
		}, nil, 403)

	// Maintainer opts out the project via API and audit records the opt-out.
	decodeLifecycleTest(
		t,
		f.apiWithHeaders(t, maintTok, "PUT", f.base(), map[string]any{
			"name":                 f.project.Name,
			"lifecycle_id":         f.lifecycleID,
			"auto_deploy_disabled": true,
		}, nil, 200),
		&projResp,
	)
	require.True(t, projResp.AutoDeployDisabled)
	require.False(t, projResp.AutoDeploy.Enabled)
	require.True(t, projResp.AutoDeploy.ProjectDisabled)
	projAudit := f.latestAuditDetails(t, "update_project")
	require.Contains(t, projAudit, `"project_auto_deploy":{`)
	require.Contains(t, projAudit, `"auto_deploy_disabled":true`)

	// Omitting auto_deploy_disabled on PUT preserves the opt-out.
	decodeLifecycleTest(
		t,
		f.apiWithHeaders(t, maintTok, "PUT", f.base(), map[string]any{
			"name":         f.project.Name,
			"lifecycle_id": f.lifecycleID,
		}, nil, 200),
		&projResp,
	)
	require.True(t, projResp.AutoDeployDisabled)

	// New release on opted-out project does NOT auto-deploy.
	f.apiWithHeaders(t, maintTok, "POST", f.base()+"/releases",
		map[string]any{"version": "v1.2.0"}, nil, 201)
	require.Len(t, f.projectDeployments(t, f.project.ID), 2)

	// Re-enable via web form (clearing the checkbox with presence marker),
	// verify web audit details, and verify web release creation triggers.
	f.web(t, "PUT", fmt.Sprintf("/projects/%d", f.project.ID), url.Values{
		"name":                         {f.project.Name},
		"lifecycle_id":                 {fmt.Sprint(f.lifecycleID)},
		"auto_deploy_disabled_present": {"1"},
	}, 303)
	webProjAudit := f.latestAuditDetails(t, "update_project")
	require.Contains(t, webProjAudit, `"project_auto_deploy":{`)
	require.Contains(t, webProjAudit, `"auto_deploy_disabled":false`)
	require.Len(t, f.projectDeployments(t, f.project.ID), 2)

	f.web(t, "POST", fmt.Sprintf("/projects/%d/releases", f.project.ID),
		url.Values{"version": {"v1.3.0"}}, 303)
	require.Len(t, f.projectDeployments(t, f.project.ID), 3)

	// POST /api/v1/projects with auto_deploy_disabled=true and
	// POST /api/v1/lifecycles/{id}/stages with sort_order=5, auto_deploy=true,
	// requires_approval=true, followed by inserting into free sort_order=1 -> 422.
	var gapLC struct{ ID int64 }
	decodeLifecycleTest(t, f.api(t, "POST", "/api/v1/lifecycles",
		map[string]string{"name": "Gap auto-deploy"}, 201), &gapLC)
	var gapStage db.LifecycleStage
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			fmt.Sprintf("/api/v1/lifecycles/%d/stages", gapLC.ID),
			map[string]any{
				"environment_id":    f.environment.ID,
				"sort_order":        5,
				"requires_approval": true,
				"auto_deploy":       true,
			},
			201,
		),
		&gapStage,
	)
	require.Equal(t, int64(1), gapStage.AutoDeploy)
	require.Equal(t, int64(1), gapStage.RequiresApproval)
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/lifecycles/%d/stages", gapLC.ID),
		map[string]any{
			"environment_id": f.stage2EnvID,
			"sort_order":     1,
		},
		422,
	)
	var gapCheck struct {
		Stages []db.LifecycleStage `json:"stages"`
	}
	decodeLifecycleTest(
		t,
		f.api(t, "GET", fmt.Sprintf("/api/v1/lifecycles/%d", gapLC.ID),
			nil, 200),
		&gapCheck,
	)
	require.Len(t, gapCheck.Stages, 1)
	require.Equal(t, int64(1), gapCheck.Stages[0].AutoDeploy)
	require.Equal(t, int64(1), gapCheck.Stages[0].RequiresApproval)

	var optedOutCreated struct {
		ID                 int64                               `json:"id"`
		AutoDeployDisabled bool                                `json:"auto_deploy_disabled"`
		AutoDeploy         *repository.ProjectAutoDeployStatus `json:"auto_deploy"`
	}
	decodeLifecycleTest(
		t,
		f.api(t, "POST", "/api/v1/projects", map[string]any{
			"name":                 "created-opted-out",
			"lifecycle_id":         gapLC.ID,
			"auto_deploy_disabled": true,
		}, 201),
		&optedOutCreated,
	)
	require.True(t, optedOutCreated.AutoDeployDisabled)
	require.False(t, optedOutCreated.AutoDeploy.Enabled)
	createProjAudit := f.latestAuditDetails(t, "create_project")
	require.Contains(t, createProjAudit, `"project_auto_deploy":{`)
	require.Contains(t, createProjAudit, `"auto_deploy_disabled":true`)

	// Enqueue failure (legacy server step without container image) keeps the
	// created release snapshot (version + steps_json + variables) intact.
	legacyProj := seedProject(t, f.h.repo)
	_, err := f.h.repo.Queries.CreateStep(t.Context(), db.CreateStepParams{
		ProjectID:  legacyProj.ID,
		Name:       "Legacy host step",
		ScriptBody: "echo legacy",
		SortOrder:  1,
	})
	require.NoError(t, err)
	f.api(t, "PUT", fmt.Sprintf("/api/v1/projects/%d", legacyProj.ID),
		map[string]any{
			"name": legacyProj.Name, "lifecycle_id": f.lifecycleID,
		}, 200)
	var legacyRel db.Release
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			fmt.Sprintf("/api/v1/projects/%d/releases", legacyProj.ID),
			map[string]any{"version": "v1.0.0"},
			201,
		),
		&legacyRel,
	)
	var persistedRel struct {
		ID        int64  `json:"id"`
		Version   string `json:"version"`
		StepsJSON string `json:"steps_json"`
	}
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"GET",
			fmt.Sprintf(
				"/api/v1/projects/%d/releases/%d", legacyProj.ID, legacyRel.ID,
			),
			nil,
			200,
		),
		&persistedRel,
	)
	require.Equal(t, "v1.0.0", persistedRel.Version)
	require.Contains(t, persistedRel.StepsJSON, "Legacy host step")
	require.Empty(t, f.projectDeployments(t, legacyProj.ID))

	// Free-floating project (no lifecycle), empty lifecycle, and ArgoCD-linked
	// project all skip auto-deploy cleanly on release creation.
	freeProj := seedProject(t, f.h.repo)
	f.api(t, "POST", fmt.Sprintf("/api/v1/projects/%d/releases", freeProj.ID),
		map[string]any{"version": "v1.0.0"}, 201)
	require.Empty(t, f.projectDeployments(t, freeProj.ID))

	var emptyLC struct{ ID int64 }
	decodeLifecycleTest(t, f.api(t, "POST", "/api/v1/lifecycles",
		map[string]string{"name": "Empty lifecycle"}, 201), &emptyLC)
	emptyProj := seedProject(t, f.h.repo)
	f.api(t, "PUT", fmt.Sprintf("/api/v1/projects/%d", emptyProj.ID),
		map[string]any{
			"name": emptyProj.Name, "lifecycle_id": emptyLC.ID,
		}, 200)
	f.api(t, "POST", fmt.Sprintf("/api/v1/projects/%d/releases", emptyProj.ID),
		map[string]any{"version": "v1.0.0"}, 201)
	require.Empty(t, f.projectDeployments(t, emptyProj.ID))

	argoProj := seedProject(t, f.h.repo)
	f.api(t, "PUT", fmt.Sprintf("/api/v1/projects/%d", argoProj.ID),
		map[string]any{
			"name": argoProj.Name, "lifecycle_id": f.lifecycleID,
		}, 200)
	require.NoError(t, f.h.repo.Queries.CreateArgoConnection(
		t.Context(),
		db.CreateArgoConnectionParams{
			ProjectID:        argoProj.ID,
			EnvironmentID:    f.environment.ID,
			ConfigCiphertext: "encrypted",
			IdentityJson:     `{"server":"https://argo.example.test"}`,
			UpdatedAt:        1,
		},
	))
	var argoProjResp struct {
		AutoDeploy *repository.ProjectAutoDeployStatus `json:"auto_deploy"`
	}
	decodeLifecycleTest(
		t,
		f.api(t, "GET", fmt.Sprintf("/api/v1/projects/%d", argoProj.ID),
			nil, 200),
		&argoProjResp,
	)
	require.NotNil(t, argoProjResp.AutoDeploy)
	require.False(t, argoProjResp.AutoDeploy.Enabled)
	require.Contains(t, argoProjResp.AutoDeploy.Reason, "ArgoCD")
	f.api(t, "POST", fmt.Sprintf("/api/v1/projects/%d/releases", argoProj.ID),
		map[string]any{"version": "v1.0.0"}, 201)
	require.Empty(t, f.projectDeployments(t, argoProj.ID))

	// Deleting a stage via a mismatched lifecycle returns 404.
	f.api(
		t,
		"POST",
		fmt.Sprintf(
			"/api/v1/lifecycles/%d/stages/%d/delete", emptyLC.ID, f.stage1ID,
		),
		nil,
		404,
	)

	// Project detail HTML renders the Auto-deploy badge cleanly.
	detailHTML := f.web(
		t, "GET", fmt.Sprintf("/projects/%d", f.project.ID), nil, 200,
	)
	require.True(
		t,
		strings.Contains(detailHTML, `data-project-auto-deploy="enabled"`),
	)

	// OpenAPI spec documents 422 on all 3 lifecycle stage mutation endpoints
	// and nullable auto_deploy_disabled on project requests.
	assertAutoDeploySwaggerContract(t)
}

func assertAutoDeploySwaggerContract(t *testing.T) {
	t.Helper()
	raw, err := swagger.ReadSpec()
	require.NoError(t, err)
	var spec struct {
		Paths map[string]map[string]struct {
			Responses map[string]any `json:"responses"`
		} `json:"paths"`
		Definitions map[string]struct {
			Properties map[string]map[string]any `json:"properties"`
		} `json:"definitions"`
	}
	require.NoError(t, json.Unmarshal(raw, &spec))
	require.Contains(
		t, spec.Paths["/lifecycles/{id}/stages"]["post"].Responses, "422",
	)
	require.Contains(
		t,
		spec.Paths["/lifecycles/{id}/stages/reorder"]["post"].Responses,
		"422",
	)
	require.Contains(
		t,
		spec.Paths["/lifecycles/{id}/stages/{stageId}"]["patch"].Responses,
		"422",
	)
	require.Contains(
		t,
		spec.Paths["/lifecycles/{id}/stages/{stageId}/delete"]["post"].Responses,
		"404",
	)
	require.Contains(
		t, spec.Definitions["LifecycleStage"].Properties, "auto_deploy",
	)
	require.Contains(
		t, spec.Definitions["LifecycleStageRequest"].Properties, "auto_deploy",
	)
	for _, def := range []string{"ProjectRequest", "CreateProjectRequest"} {
		for _, key := range []string{"auto_deploy_disabled", "auto_promote"} {
			prop := spec.Definitions[def].Properties[key]
			require.NotNil(t, prop, "missing %s on %s", key, def)
			require.Equal(t, true, prop["x-nullable"])
		}
	}
	require.Contains(
		t,
		spec.Definitions["ProjectResponse"].Properties,
		"auto_promote",
	)
	require.Contains(
		t,
		spec.Definitions["ReleaseDeploymentTargetsResponse"].Properties,
		"promotion",
	)
	require.Contains(
		t,
		spec.Definitions["RolloutCreateRequest"].Properties,
		"expected_environment_id",
	)
	require.Contains(
		t, spec.Definitions["ProjectResponse"].Properties, "auto_deploy",
	)
}
