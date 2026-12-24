//go:build e2e

package api_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/rollout"
	"durpdeploy/internal/swagger"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type rolloutE2EFixture struct {
	*artifactE2E
	lifecycleID int64
	staging     db.Environment
	prodEnvID   int64
}

func newRolloutE2EFixture(t *testing.T, name string) rolloutE2EFixture {
	t.Helper()
	f := newNamespacedArtifactE2E(t, name+"-"+uuid.NewString(), nil)
	return setupRolloutE2EFixture(t, f, true)
}

func setupRolloutE2EFixture(
	t *testing.T,
	f *artifactE2E,
	production bool,
) rolloutE2EFixture {
	t.Helper()
	coord := rollout.New(f.h.repo, f.h.runner)
	coord.SetPollInterval(50 * time.Millisecond)
	coord.Start(t.Context())
	t.Cleanup(coord.Stop)

	rf := rolloutE2EFixture{artifactE2E: f}
	create := func(path, name string, dest any) {
		t.Helper()
		body := map[string]string{"name": name}
		decodeLifecycleTest(
			t, f.api(t, "POST", "/api/v1/"+path, body, 201), dest,
		)
	}
	var lc struct{ ID int64 }
	create("lifecycles", "Release promotion", &lc)
	rf.lifecycleID = lc.ID
	create("environments", "Staging", &rf.staging)
	stages := fmt.Sprintf("/api/v1/lifecycles/%d/stages", lc.ID)
	addStage := func(id int64, approval bool) {
		t.Helper()
		f.api(t, "POST", stages, map[string]any{
			"environment_id": id, "requires_approval": approval,
		}, 201)
	}
	addStage(f.environment.ID, false)
	addStage(rf.staging.ID, false)
	if production {
		var prod struct{ ID int64 }
		create("environments", "Production", &prod)
		rf.prodEnvID = prod.ID
		addStage(prod.ID, true)
	}
	f.api(t, "PUT", f.base(), map[string]any{
		"name": f.project.Name, "lifecycle_id": lc.ID,
	}, 200)
	return rf
}

func (rf rolloutE2EFixture) apiWithToken(
	t *testing.T,
	token, method, path string,
	body any,
	headers map[string]string,
	wantStatus int,
) []byte {
	t.Helper()
	req := apiRequestWithHeaders(t, rf.artifactE2E, method, path, body, headers)
	req.Header.Set("Authorization", "Bearer "+token)
	data, _ := doAPIRequest(t, req, wantStatus)
	return data
}

func (rf rolloutE2EFixture) path(id int64) string {
	return fmt.Sprintf("%s/rollouts/%d", rf.base(), id)
}

func (rf rolloutE2EFixture) promote(
	t *testing.T,
	releaseID int64,
) repository.ReleaseRolloutDetail {
	t.Helper()
	var d repository.ReleaseRolloutDetail
	data := rf.api(t, "POST", rf.base()+"/rollouts", map[string]any{
		"release_id": releaseID,
	}, 201)
	decodeLifecycleTest(t, data, &d)
	return d
}

func (rf rolloutE2EFixture) redeployPath(
	d repository.ReleaseRolloutDetail,
	stage int,
) string {
	return fmt.Sprintf(
		"%s/redeploy?stage_id=%d&revision=%d",
		rf.path(d.Rollout.ID),
		d.Stages[stage].Stage.ID,
		d.Rollout.Revision,
	)
}

func (rf rolloutE2EFixture) promoteNext(t *testing.T, id, envID int64) {
	t.Helper()
	d := rf.waitState(t, id, "paused")
	require.Equal(t, envID, d.Promotion().EnvironmentID)
	path := fmt.Sprintf(
		"%s/resume?revision=%d", rf.path(id), d.Rollout.Revision,
	)
	rf.api(t, "POST", path, nil, 200)
	rf.api(t, "POST", path, nil, 409)
}

func (rf rolloutE2EFixture) promoteToApproval(
	t *testing.T, id int64,
) repository.ReleaseRolloutDetail {
	t.Helper()
	rf.promoteNext(t, id, rf.staging.ID)
	rf.promoteNext(t, id, rf.prodEnvID)
	return rf.waitState(t, id, "awaiting_approval")
}

func (rf rolloutE2EFixture) verification(
	t *testing.T,
	env db.Environment,
	kind, target string,
	timeout int,
) {
	t.Helper()
	body := map[string]any{"name": env.Name, "verification_type": kind}
	if kind != "" {
		body["verification_target"] = target
		body["verification_timeout_seconds"] = timeout
	}
	rf.api(t, "PUT", fmt.Sprintf("/api/v1/environments/%d", env.ID), body, 200)
}

func (rf rolloutE2EFixture) bindExisting(
	t *testing.T, envID int64, namespace string,
) *argocdtest.Fixture {
	t.Helper()
	up := argocdtest.New(t)
	up.Edit(func(app map[string]any) {
		meta := app["metadata"].(map[string]any)
		meta["uid"] = "uid-" + namespace
		spec := app["spec"].(map[string]any)
		dest := spec["destination"].(map[string]any)
		dest["namespace"] = namespace
		sources := []any{spec["source"]}
		delete(spec, "source")
		spec["sources"] = sources
		status := app["status"].(map[string]any)
		sync := status["sync"].(map[string]any)
		sync["revisions"] = []string{argocdtest.Revision}
		sync["comparedTo"] = map[string]any{
			"source":      map[string]any{"repoURL": ""},
			"sources":     sources,
			"destination": spec["destination"],
		}
	})
	input := struct {
		argocd.Config
		EnvironmentID int64 `json:"environment_id"`
	}{up.Config, envID}
	rf.api(t, "PUT", rf.base()+"/argocd/connection", input, 200)
	return up
}

func (rf rolloutE2EFixture) addVariable(
	t *testing.T,
	name, value string,
) int64 {
	t.Helper()
	path := fmt.Sprintf("/api/v1/lifecycles/%d/variables", rf.lifecycleID)
	body := map[string]string{"name": name, "value": value}
	var v struct{ ID int64 }
	decodeLifecycleTest(t, rf.api(t, "POST", path, body, 201), &v)
	require.Positive(t, v.ID)
	return v.ID
}

func (rf rolloutE2EFixture) resumePaused(
	t *testing.T, id int64, reason string,
) repository.ReleaseRolloutDetail {
	t.Helper()
	rf.api(t, "POST", rf.path(id)+"/resume", nil, 200)
	d := rf.waitState(t, id, "paused")
	require.True(t, d.Rollout.PauseReason.Valid)
	require.Contains(t, d.Rollout.PauseReason.String, reason)
	return d
}

func (rf rolloutE2EFixture) assertArgoReplans(t *testing.T, releaseID int64) {
	t.Helper()
	d := rf.promote(t, releaseID)
	require.NotEqual(t, "skipped", d.Stages[0].Stage.State)
	rf.api(t, "POST", rf.path(d.Rollout.ID)+"/cancel", nil, 200)
	rf.driveArgoRollout(t, d.Rollout.ID, "cancelled")
}

func (rf rolloutE2EFixture) getRollout(
	t *testing.T, rolloutID int64,
) repository.ReleaseRolloutDetail {
	t.Helper()
	var detail repository.ReleaseRolloutDetail
	raw := rf.api(t, "GET", rf.path(rolloutID), nil, 200)
	require.NoError(t, json.Unmarshal(raw, &detail))
	return detail
}

func (rf rolloutE2EFixture) waitState(
	t *testing.T, rolloutID int64, want string,
) repository.ReleaseRolloutDetail {
	t.Helper()
	var detail repository.ReleaseRolloutDetail
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		detail = rf.getRollout(t, rolloutID)
		if detail.Rollout.State == want {
			return detail
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("rollout %d did not reach %s, last=%+v", rolloutID, want, detail)
	return detail
}

func (rf rolloutE2EFixture) claimAndStart(
	t *testing.T, rolloutID int64, agentID, tok string,
) repository.RemoteLifecycleClaim {
	t.Helper()
	ctx := t.Context()
	hash := []byte(fmt.Sprintf("%-32s", "hash-"+tok))
	var claim repository.RemoteLifecycleClaim
	var lastErr error
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		prepared, ok, err := rf.h.repo.ClaimRemoteStepPayload(
			ctx,
			agentID,
			func(snap repository.RemotePayloadSnapshot) (repository.RemotePreparedClaim, error) {
				return repository.RemotePreparedClaim{
					Token: tok, TokenHash: hash,
					Ciphertext: []byte("sealed-" + tok),
				}, nil
			},
		)
		if err != nil {
			lastErr = err
		} else if ok {
			claim = repository.RemoteLifecycleClaim{
				DeploymentID:   prepared.DeploymentID,
				AgentID:        agentID,
				ClaimTokenHash: hash,
			}
			_, handled, err := rf.h.repo.StartRemoteStep(ctx, claim, nil)
			require.NoError(t, err)
			require.True(t, handled)
			return claim
		}
		time.Sleep(50 * time.Millisecond)
	}

	cur := rf.getRollout(t, rolloutID)
	var runsCount, eligCount int
	_ = rf.h.repo.DB.QueryRowContext(
		ctx, `SELECT COUNT(*) FROM remote_step_runs`,
	).Scan(&runsCount)
	_ = rf.h.repo.DB.QueryRowContext(
		ctx, `SELECT COUNT(*) FROM eligible_remote_step_agents`,
	).Scan(&eligCount)
	var logsRaw string
	if dep := cur.Stages[0].Stage.DeploymentID; dep.Valid {
		path := fmt.Sprintf("/api/v1/deployments/%d/logs", dep.Int64)
		logsRaw = string(rf.api(t, "GET", path, nil, 200))
	}
	t.Fatalf(
		"agent=%s err=%v runs=%d elig=%d logs=%s rollout=%+v",
		agentID, lastErr, runsCount, eligCount, logsRaw, cur,
	)
	return claim
}

func (rf rolloutE2EFixture) approve(t *testing.T, id int64) {
	t.Helper()
	path := fmt.Sprintf("/api/v1/deployments/%d/approve", id)
	rf.api(t, "POST", path, nil, 200)
}

func (rf rolloutE2EFixture) pollArgoStages(
	t *testing.T, last repository.ReleaseRolloutDetail,
) {
	t.Helper()
	for _, st := range last.Stages {
		if !st.Stage.DeploymentID.Valid {
			continue
		}
		if st.Stage.State == "awaiting_approval" &&
			last.Rollout.CancelRequested == 0 {
			rf.approve(t, st.Stage.DeploymentID.Int64)
		} else if st.Stage.State == "active" &&
			st.DeploymentStatus == "running" {
			dep, err := rf.h.repo.Queries.GetDeployment(
				t.Context(), st.Stage.DeploymentID.Int64,
			)
			if err == nil {
				pollArgoNow(t, rf.artifactE2E, dep, rf.h.runner)
			}
		}
	}
}

// Drive ArgoCD package polling and approve first-time AppProject updates
// until rollout reaches the target state.
func (rf rolloutE2EFixture) driveArgoRollout(
	t *testing.T, rolloutID int64, want string,
) repository.ReleaseRolloutDetail {
	t.Helper()
	deadline := time.Now().Add(25 * time.Second)
	var last repository.ReleaseRolloutDetail
	for time.Now().Before(deadline) {
		last = rf.getRollout(t, rolloutID)
		if last.Rollout.State == want {
			return last
		}
		if last.Rollout.State == "paused" &&
			last.Rollout.PauseReason.String == "Ready for manual promotion." {
			rf.promoteNext(t, rolloutID, rf.staging.ID)
		} else {
			rf.pollArgoStages(t, last)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("rollout %d did not reach %s; last=%+v", rolloutID, want, last)
	return last
}

// Change the snapshot after preflight, inside the actual admission transaction.
func (rf rolloutE2EFixture) checkArgoAdmissionDrift(
	t *testing.T, row db.ReleaseRollout, trigger string,
) {
	t.Helper()
	ctx := t.Context()
	repo := rf.h.repo
	before, err := repo.Queries.ListDeploymentsByRelease(ctx, row.ReleaseID)
	require.NoError(t, err)
	_, err = repo.DB.ExecContext(ctx, trigger)
	require.NoError(t, err)
	paused := rf.resumePaused(t, row.ID, "deployment inputs changed")
	_, err = repo.DB.ExecContext(ctx, "DROP TRIGGER change_admission")
	require.NoError(t, err)
	require.Equal(t, "waiting", paused.Stages[1].Stage.State)
	require.False(t, paused.Stages[1].Stage.DeploymentID.Valid)
	after, err := repo.Queries.ListDeploymentsByRelease(ctx, row.ReleaseID)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestReleaseRolloutAPIWebE2E(t *testing.T) {
	t.Run("OnlyStageOneAutoDeployStartsAutomaticPromotion", func(t *testing.T) {
		rf := newRolloutE2EFixture(t, "auto-promotion")
		rf.api(t, "POST", rf.base()+"/steps", map[string]any{
			"name": "Deploy", "script_body": "echo promotion",
			"container_image": "harbor.durp.info/dockerhub/library/bash:5.2",
		}, 201)
		set := map[string]any{
			"name":         rf.project.Name,
			"lifecycle_id": rf.lifecycleID,
			"auto_promote": true,
		}
		rf.api(t, "PUT", rf.base(), set, 200)
		delete(set, "auto_promote")
		require.Contains(
			t,
			string(rf.api(t, "PUT", rf.base(), set, 200)),
			`"auto_promote":true`,
		)

		manual := verificationRelease(t, rf.artifactE2E, "manual")
		dep := verificationDeploy(t, rf.artifactE2E, manual)
		rf.completion(t, dep.ID, events.DeploymentSucceeded)
		list := func() []repository.ReleaseRolloutDetail {
			var page struct {
				Rollouts []repository.ReleaseRolloutDetail
			}
			decodeLifecycleTest(
				t, rf.api(t, "GET", rf.base()+"/rollouts", nil, 200), &page,
			)
			return page.Rollouts
		}
		require.Empty(t, list())
		web := fmt.Sprintf("/projects/%d/releases/%d", rf.project.ID, manual.ID)
		type deploymentTargets struct {
			Promotion repository.ReleasePromotion
			DefaultID int64 `json:"default_environment_id"`
		}
		targets := func() deploymentTargets {
			var data deploymentTargets
			decodeLifecycleTest(
				t,
				rf.api(t, "GET", "/api/v1"+web+"/deployment-targets", nil, 200),
				&data,
			)
			return data
		}
		require.Equal(t, rf.staging.ID, targets().Promotion.EnvironmentID)
		project := fmt.Sprintf(
			"/projects/%d?release_id=%d", rf.project.ID, manual.ID,
		)
		page := func(path string) string {
			t.Helper()
			return rf.web(t, "GET", path, nil, 200)
		}
		require.Contains(t, page(project), "Promote to Staging")
		require.Contains(t, page(web), "data-release-rollout")
		picker := fmt.Sprintf(
			"/projects/%d/rollouts?release_id=", rf.project.ID,
		)
		preview := func(id string) string {
			t.Helper()
			return rf.web(t, "GET", picker+id, nil, 200, func(r *http.Request) {
				r.Header.Set("HX-Target", "rollout-preview")
			})
		}
		require.Contains(
			t, page(picker+fmt.Sprint(manual.ID)), "Starts in Staging.",
		)
		require.Contains(t, preview(""), "Starts in Staging.")
		other := seedProject(t, rf.h.repo)
		foreign := seedRelease(t, rf.h.repo, other.ID)
		for _, id := range []string{fmt.Sprint(foreign.ID), "0", "9223372036854775808"} {
			require.Contains(t, preview(id), "Choose a release")
		}
		rf.api(t, "POST", rf.base()+"/rollouts", map[string]int64{
			"release_id": manual.ID, "expected_environment_id": rf.prodEnvID,
		}, 409)
		require.Empty(t, list())

		stages, err := rf.h.repo.Queries.ListLifecycleStages(
			t.Context(), rf.lifecycleID,
		)
		require.NoError(t, err)
		path := fmt.Sprintf(
			"/api/v1/lifecycles/%d/stages/%d", rf.lifecycleID, stages[0].ID,
		)
		rf.api(t, "PATCH", path, map[string]bool{"auto_deploy": true}, 200)
		require.Empty(t, list())
		for range 2 {
			rf.apiWithToken(
				t,
				rf.token,
				"POST",
				rf.base()+"/releases",
				map[string]string{
					"version": "automatic",
				},
				map[string]string{"Idempotency-Key": "auto-promotion"},
				201,
			)
		}
		rows := list()
		require.Len(t, rows, 1)
		id := rows[0].Rollout.ID
		d := rf.waitState(t, id, "awaiting_approval")
		require.Zero(t, d.Rollout.ManualPromotion)
		require.Equal(t, "succeeded", d.Stages[0].Stage.State)
		require.Equal(t, "succeeded", d.Stages[1].Stage.State)
		require.Equal(t, "pending_approval", d.Stages[2].DeploymentStatus)
		deps, err := rf.h.repo.Queries.ListDeploymentsByRelease(
			t.Context(), d.Rollout.ReleaseID,
		)
		require.NoError(t, err)
		require.Len(t, deps, 3)
		rf.approve(t, d.Stages[2].Stage.DeploymentID.Int64)
		rf.waitState(t, id, "succeeded")

		// Manual promotion stays manual even when automatic promotion is enabled.
		started := rf.promote(t, manual.ID)
		paused := rf.waitState(t, started.Rollout.ID, "paused")
		next := targets()
		require.Equal(t, paused.Promotion(), next.Promotion)
		require.Equal(t, rf.prodEnvID, next.Promotion.EnvironmentID)
		// A normal deployment does not resume or modify the paused rollout.
		require.Contains(t, page(project), "Promote to Production")
		require.Equal(t, rf.prodEnvID, next.DefaultID)
		single := deployReleaseForProject(
			t, rf.artifactE2E, rf.project.ID, manual.ID, next.DefaultID,
		)
		require.Equal(t, "pending_approval", single.Status)
		require.Len(t, list(), 2)
		require.Equal(t, paused, rf.getRollout(t, started.Rollout.ID))
		require.NotContains(t, page(project), "Promote to Production")

		// Removing the lifecycle leaves the frozen rollout available.
		set["lifecycle_id"] = 0
		rf.api(t, "PUT", rf.base(), set, 200)
		require.Contains(t, page(web), `href="`+project+`"`)
		require.NotContains(t, page(project), "Promote to Production")
		detail := fmt.Sprintf(
			"/projects/%d/rollouts/%d", rf.project.ID, started.Rollout.ID,
		)
		require.Contains(t, page(detail), "Continue to Production")
		history := fmt.Sprintf("/projects/%d/rollouts?offset=1", rf.project.ID)
		require.Contains(t, page(history), fmt.Sprintf("/rollouts/%d", id))
		require.NotContains(t, page(history), detail)
		require.Equal(t, paused.Promotion(), targets().Promotion)
		rf.api(t, "POST", rf.path(started.Rollout.ID)+"/cancel", nil, 200)
	})
	t.Run(
		"ScriptedThreeStageApprovalPauseResumeViewerExecuteRestart",
		func(t *testing.T) {
			rf := newRolloutE2EFixture(t, "rollout-script-e2e")
			rf.api(t, "POST", rf.base()+"/steps", map[string]any{
				"name":             "Promote step",
				"script_body":      "echo promoting-release",
				"execution_target": "local",
				"container_image":  "harbor.durp.info/dockerhub/library/bash:5.2",
			}, 201)

			rel := verificationRelease(t, rf.artifactE2E, "1.0.0")

			// Create rollout with Idempotency-Key and verify replay returns same rollout.
			idempHeaders := map[string]string{
				"Idempotency-Key": "rollout-create-1",
			}
			rollouts := rf.base() + "/rollouts"
			body := map[string]any{
				"release_id": rel.ID,
				"note":       "initial rollout",
			}
			create := func() repository.ReleaseRolloutDetail {
				t.Helper()
				raw := rf.apiWithToken(
					t, rf.token, "POST", rollouts, body, idempHeaders, 201,
				)
				var d repository.ReleaseRolloutDetail
				decodeLifecycleTest(t, raw, &d)
				return d
			}
			created := create()
			require.Len(t, created.Stages, 3)
			replayed := create()
			require.Equal(t, created.Rollout.ID, replayed.Rollout.ID)

			// Active rollout must block deleting the assigned lifecycle via API (409).
			rf.api(
				t,
				"DELETE",
				fmt.Sprintf("/api/v1/lifecycles/%d", rf.lifecycleID),
				nil,
				409,
			)

			// Advance the same frozen plan once per click. A second creation is a conflict.
			rf.api(
				t,
				"POST",
				rollouts,
				map[string]int64{"release_id": rel.ID},
				409,
			)
			awaiting := rf.promoteToApproval(t, created.Rollout.ID)
			require.Equal(t, "succeeded", awaiting.Stages[0].Stage.State)
			require.Equal(t, "succeeded", awaiting.Stages[1].Stage.State)
			require.Equal(
				t, "awaiting_approval", awaiting.Stages[2].Stage.State,
			)
			require.Equal(
				t, "pending_approval", awaiting.Stages[2].DeploymentStatus,
			)

			// Resume cannot bypass pending approval (409).
			rf.api(t, "POST", rf.path(created.Rollout.ID)+"/resume", nil, 409)

			// A viewer can read both surfaces but cannot start or cancel a rollout.
			_, viewer, session := createUserTokenSession(t, rf.artifactE2E,
				"viewer@e2e.test", "viewer", rf.project.ID, "viewer")
			detailPath := rf.path(created.Rollout.ID)
			viewerAPI := func(method, path string, body any, want int) {
				t.Helper()
				doTokenRequest(
					t, rf.artifactE2E, viewer, method, path, body, want,
				)
			}
			viewerAPI("GET", detailPath, nil, 200)
			viewerAPI(
				"POST", rollouts, map[string]any{"release_id": rel.ID}, 403,
			)
			viewerAPI("POST", detailPath+"/cancel", nil, 403)
			viewerAPI("POST", rf.redeployPath(awaiting, 1), nil, 403)
			webPath := strings.TrimPrefix(detailPath, "/api/v1")
			html := getWebPage(t, rf.artifactE2E, session, webPath, 200)
			require.NotContains(t, html, "data-rollout-cancel")
			require.NotContains(t, html, "data-rollout-pause")
			require.Contains(t, html, "data-rollout-readonly")
			require.NotContains(t, html, "data-rollout-redeploy")
			rf.api(t, "POST", rf.redeployPath(awaiting, 2), nil, 409)
			rf.api(t, "POST", detailPath+"/redeploy?stage_id=1", nil, 409)
			postWebForm(t, rf.artifactE2E, session, webPath+"/cancel", nil, 403)

			// A newer release ships while the first rollout waits for approval.
			hotfix := verificationRelease(t, rf.artifactE2E, "1.0.1")
			other := rf.promote(t, hotfix.ID)
			other = rf.promoteToApproval(t, other.Rollout.ID)
			hotfixID := other.Stages[2].Stage.DeploymentID.Int64
			rf.approve(t, hotfixID)
			rf.waitState(t, other.Rollout.ID, "succeeded")

			// Approve prod stage as global admin -> rollout finishes and reaches succeeded!
			prodDepID := awaiting.Stages[2].Stage.DeploymentID.Int64
			rf.approve(t, prodDepID)

			done := rf.waitState(t, created.Rollout.ID, "succeeded")
			require.Equal(t, "succeeded", done.Stages[2].Stage.State)

			// Rollback follows approval and execution order in production.
			var preview repository.RollbackPreview
			path := fmt.Sprintf("/deployments/%d/rollback", prodDepID)
			decodeLifecycleTest(
				t, rf.api(t, "GET", "/api/v1"+path, nil, 200), &preview,
			)
			require.Equal(t, prodDepID, preview.SourceDeploymentID)
			require.Equal(t, hotfixID, preview.TargetDeploymentID)
			require.Contains(
				t, rf.web(t, "GET", path, nil, 200), hotfix.Version,
			)
			rf.api(
				t,
				"GET",
				fmt.Sprintf("/api/v1/deployments/%d/rollback", hotfixID),
				nil,
				409,
			)

			// Execute-only API token creates a restarted rollout and can list/control only its own!
			deployer, _, _ := createUserTokenSession(
				t, rf.artifactE2E, "exec-deployer@e2e.test", "deployer",
				rf.project.ID, "deployer",
			)
			exp := time.Now().Add(time.Hour).Unix()
			execPlain, execPrefix, execHash, err := auth.MintApiToken()
			require.NoError(t, err)
			require.NoError(
				t,
				rf.h.repo.WithTx(t.Context(), func(q *db.Queries) error {
					_, err := repository.CreateTokenWithScope(
						t.Context(), q,
						db.CreateApiTokenParams{
							ID:          "e2e-exec-rollout-tok",
							UserID:      deployer.ID,
							Name:        "exec-rollout",
							TokenHash:   execHash,
							TokenPrefix: execPrefix,
						},
						repository.TokenScope{
							Scope:      repository.TokenScopeExecute,
							ProjectIDs: []int64{rf.project.ID},
							ExpiresAt:  &exp,
							Execute: &repository.TokenExecutePolicy{
								Coverage:      repository.ExecuteCoverageScoped,
								AllowProjects: true,
							},
						},
					)
					return err
				}),
			)

			asExecutor := func(method, path string, status int) []byte {
				t.Helper()
				return doTokenRequest(
					t, rf.artifactE2E, execPlain, method, path, nil, status,
				)
			}
			asExecutor("GET", detailPath, 404)

			// Execute token creates a restarted rollout with an Idempotency-Key,
			// pauses it, hands off resume to admin, and verifies ownership,
			// replay denial, audit entity IDs, hidden digest, and SQL pagination.
			execIdempHeaders := map[string]string{
				"Idempotency-Key": "handoff-1",
			}
			restart := map[string]any{
				"release_id":               rel.ID,
				"restart_from_first_stage": true,
			}
			execCreate := func(headers map[string]string, status int) []byte {
				t.Helper()
				return rf.apiWithToken(t, execPlain, "POST", rollouts,
					restart, headers, status)
			}
			execCreatedRaw := execCreate(execIdempHeaders, 201)
			require.NotContains(
				t, string(execCreatedRaw), "frozen_inputs_digest",
			)
			var execCreated repository.ReleaseRolloutDetail
			require.NoError(t, json.Unmarshal(execCreatedRaw, &execCreated))

			execID := execCreated.Rollout.ID
			execPath := rf.path(execID)
			asExecutor("POST", execPath+"/pause", 200)
			pausedExec := rf.waitState(t, execID, "paused")
			require.Equal(t, "succeeded", pausedExec.Stages[0].Stage.State)
			for _, invalid := range []string{"0", "-1", "abc", "9223372036854775808"} {
				asExecutor("POST", execPath+"/resume?revision="+invalid, 409)
			}

			// Admin resumes (operator handoff): stage 2 runs under admin, NOT execTok!
			rf.api(t, "POST", execPath+"/resume", nil, 200)
			rf.promoteNext(t, execID, rf.prodEnvID)
			handoffAwaiting := rf.waitState(t, execID, "awaiting_approval")
			stage2DepID := handoffAwaiting.Stages[1].Stage.DeploymentID.Int64
			stage2Dep, err := rf.h.repo.Queries.GetDeployment(
				t.Context(), stage2DepID,
			)
			require.NoError(t, err)
			require.NotEqual(
				t, "e2e-exec-rollout-tok", stage2Dep.InvokingTokenID.String,
			)
			// Handoff revokes replay and control for the original token.
			execCreate(execIdempHeaders, 403)
			asExecutor(
				"POST",
				fmt.Sprintf("/api/v1/deployments/%d/cancel", stage2DepID),
				404,
			)
			asExecutor("POST", execPath+"/cancel", 403)
			asExecutor("POST", rf.redeployPath(handoffAwaiting, 1), 403)
			rf.api(t, "POST", execPath+"/cancel", nil, 200)
			rf.waitState(t, execID, "cancelled")
			// The cancelled approval never held the production slot.
			cancelledID := handoffAwaiting.Stages[2].Stage.DeploymentID.Int64
			rf.api(t, "GET",
				fmt.Sprintf("/api/v1/deployments/%d/rollback", cancelledID),
				nil, http.StatusConflict)
			decodeLifecycleTest(
				t, rf.api(t, "GET", "/api/v1"+path, nil, 200), &preview,
			)
			require.Equal(t, prodDepID, preview.SourceDeploymentID)
			require.Equal(t, hotfixID, preview.TargetDeploymentID)

			// The execute token sees only its two retained rollouts in reverse order.
			var ids [2]int64
			for i := range ids {
				var d repository.ReleaseRolloutDetail
				decodeLifecycleTest(t, execCreate(nil, 201), &d)
				ids[i] = d.Rollout.ID
				asExecutor("POST", rf.path(ids[i])+"/cancel", 200)
				rf.waitState(t, ids[i], "cancelled")
			}
			require.NotEqual(t, ids[0], ids[1])
			for i := range ids {
				var page struct {
					Rollouts []repository.ReleaseRolloutDetail
					Total    int64
				}
				url := fmt.Sprintf(
					"%s/rollouts?limit=1&offset=%d", rf.base(), i,
				)
				raw := asExecutor("GET", url, 200)
				decodeLifecycleTest(t, raw, &page)
				require.Equal(t, int64(2), page.Total)
				require.Len(t, page.Rollouts, 1)
				require.Equal(t, ids[1-i], page.Rollouts[0].Rollout.ID)
			}

			// A token can skip an operator's successful stages without seeing
			// the linked deployments, even on an idempotent replay.
			partial := verificationRelease(t, rf.artifactE2E, "1.0.2")
			prior := rf.promote(t, partial.ID)
			rf.promoteToApproval(t, prior.Rollout.ID)
			rf.api(t, "POST", rf.path(prior.Rollout.ID)+"/cancel", nil, 200)
			rf.waitState(t, prior.Rollout.ID, "cancelled")
			resumePartial := func() []byte {
				t.Helper()
				return rf.apiWithToken(t, execPlain, "POST", rollouts,
					map[string]int64{"release_id": partial.ID},
					map[string]string{"Idempotency-Key": "skip-prior"}, 201)
			}
			checkSkipped := func(raw []byte) int64 {
				t.Helper()
				var d repository.ReleaseRolloutDetail
				decodeLifecycleTest(t, raw, &d)
				require.Equal(t, "skipped", d.Stages[0].Stage.State)
				require.Zero(t, d.Stages[0].Stage.SkippedPriorDeploymentID)
				require.Empty(t, d.Stages[0].DeploymentStatus)
				return d.Rollout.ID
			}
			id := checkSkipped(resumePartial())
			require.Equal(t, id, checkSkipped(resumePartial()))
			checkSkipped(asExecutor("GET", rf.path(id), 200))
			var list struct{ Rollouts []json.RawMessage }
			decodeLifecycleTest(t, asExecutor("GET", rollouts, 200), &list)
			require.Equal(t, id, checkSkipped(list.Rollouts[0]))
			full := rf.getRollout(t, id)
			require.Equal(t, "skipped", full.Stages[1].Stage.State)
			restartPath := fmt.Sprintf(
				"%s/redeploy?revision=%d", rf.path(id), full.Rollout.Revision,
			)
			asExecutor("POST", restartPath, 409)
			asExecutor("POST", restartPath+"&stage_id=0", 409)
			redeploy := rf.redeployPath(full, 1)
			checkSkipped(asExecutor("POST", redeploy, 200))
			asExecutor("POST", redeploy, 409)
			old := full.Stages[2].Stage.DeploymentID.Int64
			rf.api(
				t,
				"POST",
				fmt.Sprintf("/api/v1/deployments/%d/approve", old),
				nil,
				400,
			)
			full = rf.waitState(t, id, "paused")
			require.Equal(t, "succeeded", full.Stages[1].Stage.State)
			require.Equal(t, "waiting", full.Stages[2].Stage.State)
			require.NotEqual(t, old, full.Stages[2].Stage.DeploymentID.Int64)
			asExecutor("POST", rf.path(id)+"/resume", 200)
			fresh := rf.waitState(t, id, "awaiting_approval")
			require.Equal(
				t, "pending_approval", fresh.Stages[2].DeploymentStatus,
			)
			checkSkipped(asExecutor("POST", rf.path(id)+"/cancel", 200))
			require.Equal(
				t,
				prior.Stages[0].Stage.DeploymentID,
				full.Stages[0].Stage.SkippedPriorDeploymentID,
			)

			// Audit records target the rollout ID.
			var auditedActions []string
			rows, err := rf.h.repo.DB.QueryContext(
				t.Context(),
				`SELECT action FROM audit_log WHERE entity_type = 'release_rollout' AND entity_id = ?`,
				execID,
			)
			require.NoError(t, err)
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var action string
				require.NoError(t, rows.Scan(&action))
				auditedActions = append(auditedActions, action)
			}
			require.NoError(t, rows.Err())
			require.Contains(t, auditedActions, "create_release_rollout")
			require.Contains(t, auditedActions, "pause_release_rollout")
			require.Contains(t, auditedActions, "resume_release_rollout")
			require.Contains(t, auditedActions, "cancel_release_rollout")
		},
	)

	t.Run("RemoteAgentRolloutExecutionAndCleanup", func(t *testing.T) {
		rf := newRolloutE2EFixture(t, "rollout-remote-e2e")
		ctx := t.Context()

		exec := func(query string, args ...any) {
			t.Helper()
			_, err := rf.h.repo.DB.ExecContext(ctx, query, args...)
			require.NoError(t, err)
		}
		seedRemoteAgent := func(agentID string, envID int64) {
			t.Helper()
			_, err := rf.h.repo.Queries.CreateAgent(ctx, db.CreateAgentParams{
				ID: agentID, Name: agentID, Endpoint: "https://127.0.0.1:9443",
			})
			require.NoError(t, err)
			exec(
				`UPDATE agents SET status='active', agent_protocol='agent/3', certificate_pem='cert', certificate_fingerprint=?, encrypted_identity='enc' WHERE id=?`,
				repository.ReleaseStepsSnapshotSHA256(agentID),
				agentID,
			)
			exec(
				`INSERT INTO agent_execution_modes VALUES (?, 'host')`,
				agentID,
			)
			exec(
				`INSERT INTO agent_staging_capabilities (agent_id) VALUES (?)`,
				agentID,
			)
			exec(
				`INSERT INTO agent_pairings(agent_id,pairing_code_hash,agent_public_identity,agent_pin,state,expires_at,paired_at,server_public_identity,server_pin,encrypted_identity) VALUES(?,randomblob(32),'agent-pub',?,'paired',1,1,'server-pub',?,'enc')`,
				agentID,
				repository.ReleaseStepsSnapshotSHA256("agent-"+agentID),
				repository.ReleaseStepsSnapshotSHA256("server-"+agentID),
			)
			exec(
				`INSERT INTO agent_environment_labels (agent_id, environment_id) VALUES (?, ?)`,
				agentID,
				envID,
			)
			exec(
				`INSERT INTO agent_interpreters (agent_id, interpreter) VALUES (?, 'bash')`,
				agentID,
			)
			_, err = rf.h.repo.Queries.AddAgentLabel(
				ctx,
				db.AddAgentLabelParams{AgentID: agentID, Label: "role=app"},
			)
			require.NoError(t, err)
		}
		seedRemoteAgent("agent-rollout-dev", rf.environment.ID)
		seedRemoteAgent("agent-rollout-staging", rf.staging.ID)

		rf.api(t, "POST", rf.base()+"/steps", map[string]any{
			"name":                      "Remote rollout step",
			"script_body":               "echo remote-rollout-ok",
			"interpreter":               "bash",
			"execution_target":          "agent",
			"agent_execution_mode":      "host",
			"agent_selectors":           []string{"role=app"},
			"requires_previous_staging": false,
		}, 201)

		rel := verificationRelease(t, rf.artifactE2E, "remote-1.0.0")

		created := rf.promote(t, rel.ID)

		// Stage 1 remote agent uploads staging snapshot via SaveStaging and completes ->
		// Only the first stage may run before the next promotion.
		devClaim := rf.claimAndStart(
			t, created.Rollout.ID, "agent-rollout-dev", "tok-dev",
		)
		key := db.GetStagingSnapshotParams{DeploymentID: devClaim.DeploymentID}
		stageFile, err := rf.h.repo.LoadStaging(ctx, key)
		require.NoError(t, err)
		key.Producer = devClaim.AgentID
		require.NoError(t, rf.h.repo.SaveStaging(ctx, repository.StagingWrite{
			Key:    key,
			Source: stageFile,
			Claim:  &devClaim,
		}))
		_ = stageFile.Close()
		handled, err := rf.h.repo.FinishRemoteStep(ctx, devClaim, "succeeded")
		require.NoError(t, err)
		require.True(t, handled)

		rf.promoteNext(t, created.Rollout.ID, rf.staging.ID)
		// Stage 2 remote agent claims and starts, then operator cancels via API.
		stageClaim := rf.claimAndStart(
			t, created.Rollout.ID, "agent-rollout-staging", "tok-staging",
		)
		rf.api(t, "POST", rf.path(created.Rollout.ID)+"/cancel", nil, 200)

		// Remote agent reports cleanup_unconfirmed -> rollout MUST stay running
		// with cleanup_pending=true!
		handled, err = rf.h.repo.FinishRemoteStep(
			ctx, stageClaim, "cleanup_unconfirmed",
		)
		require.NoError(t, err)
		require.True(t, handled)

		require.Eventually(t, func() bool {
			d := rf.getRollout(t, created.Rollout.ID)
			return d.Rollout.State == "running" &&
				d.Stages[1].CleanupUnconfirmed
		}, 15*time.Second, 50*time.Millisecond)

		// Timestamp-only cleanup confirmation (without changing status) MUST
		// finalize the cancelled rollout cleanly!
		require.NoError(t, rf.h.repo.Queries.ConfirmRemoteStepCleanup(
			ctx,
			db.ConfirmRemoteStepCleanupParams{
				Now: sql.NullInt64{
					Int64: time.Now().Unix(),
					Valid: true,
				},
				AgentID: "agent-rollout-staging",
			},
		))
		rf.h.repo.NotifyRollout()
		finalized := rf.waitState(t, created.Rollout.ID, "cancelled")
		require.False(t, finalized.Stages[1].CleanupUnconfirmed)
		require.Equal(t, "succeeded", finalized.Stages[0].Stage.State)
		require.Equal(t, "cancelled", finalized.Stages[1].Stage.State)
	})

	t.Run("ArgoCDPackagePromotionAndInputGuard", func(t *testing.T) {
		t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
		rf := setupRolloutE2EFixture(t, newArtifactE2E(t), false)
		rf.changePackage("file:" + argoWorkloadZIP(t, "rollout-pkg-v1"))
		rf.api(t, "PUT", rf.base()+"/package-repository", map[string]string{
			"url_template": rf.upstream + "/{version}.zip",
			"auth_type":    "bearer",
			"credential":   "artifact-secret",
		}, 200)

		// Reject a lifecycle that mixes existing and managed sources.
		rf.bindExisting(t, rf.environment.ID, "mixed-dev")
		bindPackage := func(id int64, namespace string) *argocdtest.Fixture {
			t.Helper()
			up := argocdtest.NewManaged(t)
			input := repository.ArgoPackageInput{
				Config: up.Config, EnvironmentID: id, ManifestPath: "manifests",
				Destination: argocd.Destination{
					Server: "https://kubernetes.default.svc", Namespace: namespace,
				},
			}
			rf.api(t, "PUT", rf.base()+"/argocd/application", input, 200)
			return up
		}
		stagingManaged := bindPackage(rf.staging.ID, "pkg-rollout-staging")
		rf.api(t, "POST", rf.base()+"/variables", map[string]any{
			"name":  "IMAGE_TAG",
			"value": "v1",
		}, 201)
		relMixed := verificationRelease(t, rf.artifactE2E, "pkg-1.0.0")
		rf.api(t, "POST", rf.base()+"/rollouts", map[string]any{
			"release_id": relMixed.ID,
		}, 422)

		path := fmt.Sprintf("%s/argocd/connection?environment_id=%d&revision=1",
			rf.base(), rf.environment.ID)
		rf.api(t, "DELETE", path, nil, 204)
		bindPackage(rf.environment.ID, "pkg-rollout-dev")

		var pkgCreated repository.ReleaseRolloutDetail
		decodeLifecycleTest(
			t,
			rf.api(t, "POST", rf.base()+"/rollouts", map[string]any{
				"release_id": relMixed.ID,
				"note":       "package promotion note",
			}, 201),
			&pkgCreated,
		)
		require.Equal(
			t, repository.ArgoSyncOperation, pkgCreated.Rollout.Operation,
		)
		require.Equal(t, "package", pkgCreated.Stages[0].Stage.ArgoSourceMode)
		require.Equal(t, "package", pkgCreated.Stages[1].Stage.ArgoSourceMode)

		pkgDone := rf.driveArgoRollout(t, pkgCreated.Rollout.ID, "succeeded")
		require.Equal(t, "succeeded", pkgDone.Stages[0].Stage.State)
		require.Equal(t, "succeeded", pkgDone.Stages[1].Stage.State)
		// Verify note was preserved on ArgoCD stage deployment.
		stage1Dep, err := rf.h.repo.Queries.GetDeployment(
			t.Context(), pkgDone.Stages[0].Stage.DeploymentID.Int64,
		)
		require.NoError(t, err)
		require.True(t, stage1Dep.Note.Valid)
		require.Equal(t, "package promotion note", stage1Dep.Note.String)

		// Keep the frozen digest private.
		rawPkgDetail := rf.api(
			t, "GET", rf.path(pkgCreated.Rollout.ID), nil, 200,
		)
		require.NotContains(t, string(rawPkgDetail), "frozen_inputs_digest")

		// Unchanged package rollout skips both stages -> 422 (no remaining stages).
		rf.api(t, "POST", rf.base()+"/rollouts", map[string]any{
			"release_id": relMixed.ID,
		}, 422)

		// Check each skip input independently.
		rf.verification(
			t,
			rf.environment,
			"http",
			"https://example.invalid/health",
			5,
		)
		rf.assertArgoReplans(t, relMixed.ID)
		// Clear verification target back so we can isolate bundle settings/digest checks.
		rf.verification(t, rf.environment, "", "", 0)

		const bundle = ` WHERE id = (
			SELECT bundle_id FROM argocd_package_operations WHERE deployment_id = ?
		)`
		var digest, settings string
		require.NoError(t, rf.h.repo.DB.QueryRowContext(
			t.Context(),
			"SELECT render_inputs_digest, settings_key FROM argocd_package_bundles"+bundle,
			stage1Dep.ID,
		).Scan(&digest, &settings))
		require.NotEmpty(t, digest)
		require.NotEmpty(t, settings)
		setBundle := func(renderDigest, key string) {
			t.Helper()
			_, err := rf.h.repo.DB.ExecContext(
				t.Context(),
				"UPDATE argocd_package_bundles SET render_inputs_digest = ?, settings_key = ?"+bundle,
				renderDigest,
				key,
				stage1Dep.ID,
			)
			require.NoError(t, err)
		}
		setBundle("stale-helm-render", settings)
		rf.assertArgoReplans(t, relMixed.ID)
		setBundle(digest, "changed-target-settings")
		rf.assertArgoReplans(t, relMixed.ID)
		setBundle(digest, settings)

		// A matching bundle cannot mask different Bash verification inputs.
		rf.verification(t, rf.environment, "bash", "true", 10)
		relBash := verificationRelease(t, rf.artifactE2E, "pkg-1.5.0")
		// Preview a deferred package without resolving it until the POST.
		web := fmt.Sprintf(
			"/projects/%d/releases/%d", rf.project.ID, relBash.ID,
		)
		var targets struct{ Promotion repository.ReleasePromotion }
		decodeLifecycleTest(
			t,
			rf.api(t, "GET", "/api/v1"+web+"/deployment-targets", nil, 200),
			&targets,
		)
		require.Equal(t, rf.environment.ID, targets.Promotion.EnvironmentID)
		require.Contains(
			t,
			getWebPage(
				t,
				rf.artifactE2E,
				retryTestSession{cookie: rf.session},
				fmt.Sprintf(
					"/projects/%d?release_id=%d", rf.project.ID, relBash.ID,
				),
				200,
			),
			"Promote to "+rf.environment.Name,
		)
		pin, err := rf.h.repo.Queries.GetReleaseArtifact(
			t.Context(), relBash.ID,
		)
		require.NoError(t, err)
		require.Empty(t, pin.Sha256)
		bashCreated := rf.promote(t, relBash.ID)
		bashDone := rf.driveArgoRollout(t, bashCreated.Rollout.ID, "succeeded")
		// Corrupt ONLY deployment_variable_snapshots on stage 1 (leaving
		// argocd_package_bundles.render_inputs_digest intact) to simulate
		// a deployment whose Bash verification ran with different variables.
		diffVarsJSON, err := json.Marshal([]db.ReleaseVariable{{
			Name:  "DRIFTED_VERIFY_VAR",
			Value: sql.NullString{String: "other", Valid: true},
		}})
		require.NoError(t, err)
		encDiffVars, err := rf.h.repo.EncryptValue(
			sql.NullString{
				String: string(diffVarsJSON),
				Valid:  true,
			},
		)
		require.NoError(t, err)
		_, err = rf.h.repo.DB.ExecContext(
			t.Context(),
			`UPDATE deployment_variable_snapshots SET value = ? WHERE deployment_id = ?`,
			encDiffVars.String,
			bashDone.Stages[0].Stage.DeploymentID.Int64,
		)
		require.NoError(t, err)
		rf.assertArgoReplans(t, relBash.ID)
		rf.verification(t, rf.environment, "", "", 0)

		// Pause between stages to change the frozen verification inputs.
		rf.verification(t, rf.staging, "bash", "true", 10)
		relMut := verificationRelease(t, rf.artifactE2E, "pkg-2.0.0")
		stagingManaged.SetMode("unavailable")
		mutCreated := rf.promote(t, relMut.ID)
		// Promote once while Staging is unavailable.
		rf.driveArgoRollout(t, mutCreated.Rollout.ID, "paused")
		rf.promoteNext(t, mutCreated.Rollout.ID, rf.staging.ID)
		rf.waitState(t, mutCreated.Rollout.ID, "paused")
		stagingManaged.SetMode("")
		rf.checkArgoAdmissionDrift(
			t,
			mutCreated.Rollout,
			`CREATE TRIGGER change_admission AFTER INSERT ON deployment_verifications
			 BEGIN UPDATE deployment_verifications SET timeout_seconds = timeout_seconds + 1
			 WHERE deployment_id = NEW.deployment_id; END`,
		)
		// A change before preflight must also prevent promotion.
		rf.verification(t, rf.staging, "", "", 0)
		rf.resumePaused(t, mutCreated.Rollout.ID, "verification settings")
		rf.verification(t, rf.staging, "bash", "true", 10)
		rf.addVariable(t, "INHERITED_IMAGE_TAG", "v2-mutated")
		rf.resumePaused(t, mutCreated.Rollout.ID, "deployment variables")
		rf.verification(t, rf.staging, "", "", 0)
	})

	t.Run("ArgoCDMultiStagePreflightPauseResumeAndSwagger", func(t *testing.T) {
		rf := newRolloutE2EFixture(t, "rollout-argo-e2e")
		rf.bindExisting(t, rf.environment.ID, "rollout-dev")
		stagingArgo := rf.bindExisting(t, rf.staging.ID, "rollout-staging")
		rf.bindExisting(t, rf.prodEnvID, "rollout-prod")
		rel := argoRelease(t, rf.artifactE2E)

		// Make staging ArgoCD unavailable transiently so stage 2 pauses safely!
		stagingArgo.SetMode("unavailable")

		created := rf.promote(t, rel.ID)
		require.Equal(
			t, repository.ArgoSyncOperation, created.Rollout.Operation,
		)

		// Stage 1 succeeds, then the requested stage 2 pauses on preflight.
		rf.promoteNext(t, created.Rollout.ID, rf.staging.ID)
		paused := rf.waitState(t, created.Rollout.ID, "paused")
		require.Equal(t, "succeeded", paused.Stages[0].Stage.State)
		require.Equal(t, "waiting", paused.Stages[1].Stage.State)
		require.True(t, paused.Rollout.PauseReason.Valid)
		require.Contains(t, paused.Rollout.PauseReason.String, "Staging")

		// Check drift at admission and on resume.
		stagingArgo.SetMode("")
		rf.checkArgoAdmissionDrift(
			t,
			created.Rollout,
			`CREATE TRIGGER change_admission AFTER INSERT ON deployment_variable_snapshots
			 BEGIN DELETE FROM deployment_variable_snapshots
			 WHERE deployment_id = NEW.deployment_id; END`,
		)
		id := rf.addVariable(t, "HEALTH_URL", "https://drifted.example/health")
		rf.resumePaused(t, created.Rollout.ID, "deployment variables")

		path := fmt.Sprintf(
			"/api/v1/lifecycles/%d/variables/%d", rf.lifecycleID, id,
		)
		rf.api(t, "DELETE", path, nil, 204)
		rf.verification(t, rf.staging, "bash", "true", 10)
		rf.resumePaused(t, created.Rollout.ID, "verification settings")

		// Restore original Staging verification settings and resume ->
		// staging succeeds, then promote to prod and wait for approval!
		rf.verification(t, rf.staging, "", "", 0)
		rf.api(t, "POST", rf.path(created.Rollout.ID)+"/resume", nil, 200)
		rf.promoteNext(t, created.Rollout.ID, rf.prodEnvID)

		awaiting := rf.waitState(t, created.Rollout.ID, "awaiting_approval")
		require.Equal(t, "succeeded", awaiting.Stages[1].Stage.State)
		require.Equal(t, "awaiting_approval", awaiting.Stages[2].Stage.State)

		oldApproval := awaiting.Stages[2].Stage.DeploymentID
		rf.api(t, "POST", rf.redeployPath(awaiting, 1), nil, 200)
		rf.promoteNext(t, created.Rollout.ID, rf.prodEnvID)
		awaiting = rf.waitState(t, created.Rollout.ID, "awaiting_approval")
		require.NotEqual(t, oldApproval, awaiting.Stages[2].Stage.DeploymentID)

		// Approve prod stage -> ArgoCD rollout completes!
		prodDepID := awaiting.Stages[2].Stage.DeploymentID.Int64
		rf.approve(t, prodDepID)
		done := rf.waitState(t, created.Rollout.ID, "succeeded")
		require.Equal(t, "succeeded", done.Stages[2].Stage.State)

		// Unchanged existing-source release skips all 3 stages -> 422.
		rf.api(t, "POST", rf.base()+"/rollouts", map[string]any{
			"release_id": rel.ID,
		}, 422)

		rf.addVariable(t, "HEALTH_URL", "https://changed-check.example/health")
		rf.assertArgoReplans(t, rel.ID)

		// Verify OpenAPI spec documents all rollout paths.
		rawSpec, err := swagger.ReadSpec()
		require.NoError(t, err)
		var spec struct {
			Paths map[string]map[string]any `json:"paths"`
		}
		require.NoError(t, json.Unmarshal(rawSpec, &spec))
		const root = "/projects/{id}/rollouts"
		require.Contains(t, spec.Paths, root)
		for _, action := range []string{"", "/pause", "/resume", "/redeploy", "/cancel"} {
			require.Contains(t, spec.Paths, root+"/{rolloutId}"+action)
		}
	})
}
