//go:build e2e

package api_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/stepdefinition"

	"github.com/stretchr/testify/require"
)

const stepSelectionBashImage = "harbor.durp.info/dockerhub/library/bash:5.2"

type deploymentSelectionAPIResponse struct {
	ID            int64                           `json:"id"`
	Status        string                          `json:"status"`
	StepSelection *repository.FrozenStepSelection `json:"step_selection"`
	Steps         []struct {
		StepIndex               int64  `json:"step_index"`
		Name                    string `json:"name"`
		Included                bool   `json:"included"`
		SkipReason              string `json:"skip_reason"`
		RequiresPreviousStaging bool   `json:"requires_previous_staging"`
	} `json:"steps"`
}

func TestDeploymentStepSelectionAPIWebE2E(t *testing.T) {
	t.Run("default partial validation idempotency rerun audit auth",
		testStepSelectionEndToEnd)
	t.Run("protected artifact approval segment",
		testStepSelectionProtectedArtifactGate)
	t.Run("web form partial and error paths",
		testStepSelectionWebForm)
	t.Run("remote step exclusion and fanout admission",
		testStepSelectionRemoteAdmission)
	t.Run("step authoring and git round trip",
		testStepSelectionAuthoringRoundTrip)
}

func testStepSelectionEndToEnd(t *testing.T) {
	f := newArtifactE2E(t)

	// Add a secret variable to prove audit details never leak secret values.
	f.api(t, "POST", f.base()+"/variables", map[string]any{
		"name":   "SUPER_SECRET_TOKEN",
		"value":  "top-secret-never-audit-9876",
		"secret": true,
	}, 201)

	// Step 0: writes a staging file and marker.
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "Build",
		"script_body":     "echo STEP0_RAN; echo from-build > \"$DURPDEPLOY_STAGE_DIR/build.txt\"",
		"container_image": stepSelectionBashImage,
	}, 201)
	// Step 1: default requires_previous_staging=true; writes forbidden marker.
	step1Raw := f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "OptionalMigrate",
		"script_body":     "echo STEP1_SHOULD_NOT_RUN; echo migrated > \"$DURPDEPLOY_STAGE_DIR/migrated.txt\"",
		"container_image": stepSelectionBashImage,
	}, 201)
	var step1Resp struct {
		ID                      int64 `json:"id"`
		RequiresPreviousStaging bool  `json:"requires_previous_staging"`
	}
	require.NoError(t, json.Unmarshal(step1Raw, &step1Resp))
	require.True(t, step1Resp.RequiresPreviousStaging)
	// Step 2: explicitly independent of previous staging; verifies Step 1 side
	// effect is absent when Step 1 is excluded.
	step2Raw := f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":                      "HealthCheck",
		"script_body":               "echo STEP2_RAN; if [ -f \"$DURPDEPLOY_STAGE_DIR/migrated.txt\" ]; then echo STEP1_SIDE_EFFECT_FOUND; exit 1; fi; echo NO_MIGRATE_SIDE_EFFECT",
		"container_image":           stepSelectionBashImage,
		"requires_previous_staging": false,
	}, 201)
	var step2Resp struct {
		RequiresPreviousStaging bool `json:"requires_previous_staging"`
	}
	require.NoError(t, json.Unmarshal(step2Raw, &step2Resp))
	require.False(t, step2Resp.RequiresPreviousStaging)

	// Create release and fetch its snapshot digest.
	relRaw := f.api(t, "POST", f.base()+"/releases", map[string]any{
		"version": "1.0.0-sel",
	}, 201)
	var rel struct {
		ID int64 `json:"id"`
	}
	require.NoError(t, json.Unmarshal(relRaw, &rel))
	relDetailRaw := f.api(
		t, "GET", fmt.Sprintf("%s/releases/%d", f.base(), rel.ID), nil, 200,
	)
	var relDetail struct {
		StepsSnapshotSHA256 string `json:"steps_snapshot_sha256"`
	}
	require.NoError(t, json.Unmarshal(relDetailRaw, &relDetail))
	require.Len(t, relDetail.StepsSnapshotSHA256, 64)
	digest := relDetail.StepsSnapshotSHA256

	// 1. Default deployment (selection omitted) executes all 3 steps.
	fullRaw := f.api(t, "POST", f.base()+"/deployments", map[string]any{
		"release_id":     rel.ID,
		"environment_id": f.environment.ID,
	}, 201)
	var fullDep deploymentSelectionAPIResponse
	require.NoError(t, json.Unmarshal(fullRaw, &fullDep))
	require.NotNil(t, fullDep.StepSelection)
	require.False(t, fullDep.StepSelection.Partial)
	require.Equal(t, []int{0, 1, 2}, fullDep.StepSelection.IncludedIndices)
	// Full deployment will hit Step 2's check for migrated.txt and fail Step 2
	// proving Step 1 ran during full deployment!
	f.completion(t, fullDep.ID, events.DeploymentFailed)
	fullLogs := deploymentLogText(t, f, fullDep.ID)
	require.Contains(t, fullLogs, "STEP0_RAN")
	require.Contains(t, fullLogs, "STEP1_SHOULD_NOT_RUN")
	require.Contains(t, fullLogs, "STEP1_SIDE_EFFECT_FOUND")

	// 2. Partial selection [2, 0] normalizes to [0, 2], executes in order,
	// skips Step 1 with zero side effects, and supports idempotency replay.
	partialReq := map[string]any{
		"release_id":     rel.ID,
		"environment_id": f.environment.ID,
		"selection": map[string]any{
			"snapshot_sha256": digest,
			"step_indices":    []int{2, 0},
		},
	}
	partialRaw, hdr := apiWithHeaders(
		t, f, "POST", f.base()+"/deployments", partialReq,
		map[string]string{"Idempotency-Key": "step-sel-key-1"}, 201,
	)
	_ = hdr
	var partialDep deploymentSelectionAPIResponse
	require.NoError(t, json.Unmarshal(partialRaw, &partialDep))
	require.NotNil(t, partialDep.StepSelection)
	require.True(t, partialDep.StepSelection.Partial)
	require.Equal(t, []int{0, 2}, partialDep.StepSelection.IncludedIndices)
	require.Equal(t, []int{1}, partialDep.StepSelection.ExcludedIndices)
	require.Len(t, partialDep.Steps, 3)
	require.True(t, partialDep.Steps[0].Included)
	require.False(t, partialDep.Steps[1].Included)
	require.Equal(
		t,
		repository.StepSkipReasonOperatorExcluded,
		partialDep.Steps[1].SkipReason,
	)
	require.True(t, partialDep.Steps[2].Included)

	// Normalized equivalent selection [0, 2] with same Idempotency-Key replays.
	replayReq := map[string]any{
		"release_id":     rel.ID,
		"environment_id": f.environment.ID,
		"selection": map[string]any{
			"snapshot_sha256": digest,
			"step_indices":    []int{0, 2},
		},
	}
	replayRaw, replayHdr := apiWithHeaders(
		t, f, "POST", f.base()+"/deployments", replayReq,
		map[string]string{"Idempotency-Key": "step-sel-key-1"}, 201,
	)
	require.Equal(t, "true", replayHdr.Get("Idempotency-Replayed"))
	require.Equal(t, string(partialRaw), string(replayRaw))
	var replayed deploymentSelectionAPIResponse
	require.NoError(t, json.Unmarshal(replayRaw, &replayed))
	require.Equal(t, partialDep.ID, replayed.ID)
	require.NotNil(t, replayed.StepSelection)
	require.True(t, replayed.StepSelection.Partial)
	require.Len(t, replayed.Steps, 3)

	// Different selection with same Idempotency-Key returns 409 Conflict.
	conflictReq := map[string]any{
		"release_id":     rel.ID,
		"environment_id": f.environment.ID,
		"selection": map[string]any{
			"snapshot_sha256": digest,
			"step_indices":    []int{0},
		},
	}
	apiWithHeaders(
		t, f, "POST", f.base()+"/deployments", conflictReq,
		map[string]string{"Idempotency-Key": "step-sel-key-1"}, 409,
	)

	f.completion(t, partialDep.ID, events.DeploymentSucceeded)
	partialLogs := deploymentLogText(t, f, partialDep.ID)
	require.Contains(t, partialLogs, "STEP0_RAN")
	require.Contains(t, partialLogs, "STEP2_RAN")
	require.Contains(t, partialLogs, "NO_MIGRATE_SIDE_EFFECT")
	require.NotContains(t, partialLogs, "STEP1_SHOULD_NOT_RUN")
	require.Less(
		t,
		strings.Index(partialLogs, "STEP0_RAN"),
		strings.Index(partialLogs, "STEP2_RAN"),
	)

	// GET /api/v1/deployments/{id} exposes step_selection and skipped step.
	detailRaw := f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/deployments/%d", partialDep.ID),
		nil,
		200,
	)
	var detail deploymentSelectionAPIResponse
	require.NoError(t, json.Unmarshal(detailRaw, &detail))
	require.NotNil(t, detail.StepSelection)
	require.True(t, detail.StepSelection.Partial)
	require.Equal(t, []int{1}, detail.StepSelection.ExcludedIndices)
	require.Len(t, detail.Steps, 3)
	require.Equal(
		t,
		repository.StepSkipReasonOperatorExcluded,
		detail.Steps[1].SkipReason,
	)

	// Audit log for create_deployment records step_selection without secrets/scripts.
	audits, err := f.h.repo.Queries.ListAuditLogsFiltered(
		t.Context(),
		db.ListAuditLogsFilteredParams{
			FAction:   sql.NullString{String: "create_deployment", Valid: true},
			PageLimit: 20,
		},
	)
	require.NoError(t, err)
	foundSelectionAudit := false
	for _, entry := range audits {
		if !entry.Details.Valid {
			continue
		}
		require.NotContains(
			t,
			entry.Details.String,
			"top-secret-never-audit-9876",
		)
		require.NotContains(t, entry.Details.String, "STEP1_SHOULD_NOT_RUN")
		if strings.Contains(entry.Details.String, `"step_selection"`) &&
			strings.Contains(entry.Details.String, `"excluded_indices":[1]`) {
			foundSelectionAudit = true
		}
	}
	require.True(
		t,
		foundSelectionAudit,
		"expected create_deployment selection audit",
	)

	// 3. Validation rejections via public API.
	beforeRejects, err := f.h.repo.Queries.ListDeployments(t.Context())
	require.NoError(t, err)
	for _, tc := range []struct {
		name string
		body map[string]any
		want int
	}{
		{
			name: "selection null",
			body: map[string]any{
				"release_id": rel.ID, "environment_id": f.environment.ID,
				"selection": nil,
			},
			want: 422,
		},
		{
			name: "step_indices only null",
			body: map[string]any{
				"release_id": rel.ID, "environment_id": f.environment.ID,
				"selection": map[string]any{
					"snapshot_sha256": digest,
					"step_indices":    []any{nil},
				},
			},
			want: 422,
		},
		{
			name: "step_indices mixed null",
			body: map[string]any{
				"release_id": rel.ID, "environment_id": f.environment.ID,
				"selection": map[string]any{
					"snapshot_sha256": digest,
					"step_indices":    []any{0, nil},
				},
			},
			want: 422,
		},
		{
			name: "empty step_indices",
			body: map[string]any{
				"release_id": rel.ID, "environment_id": f.environment.ID,
				"selection": map[string]any{
					"snapshot_sha256": digest, "step_indices": []int{},
				},
			},
			want: 422,
		},
		{
			name: "duplicate step_indices",
			body: map[string]any{
				"release_id": rel.ID, "environment_id": f.environment.ID,
				"selection": map[string]any{
					"snapshot_sha256": digest, "step_indices": []int{0, 0},
				},
			},
			want: 422,
		},
		{
			name: "negative index",
			body: map[string]any{
				"release_id": rel.ID, "environment_id": f.environment.ID,
				"selection": map[string]any{
					"snapshot_sha256": digest, "step_indices": []int{-1},
				},
			},
			want: 422,
		},
		{
			name: "out of range index",
			body: map[string]any{
				"release_id": rel.ID, "environment_id": f.environment.ID,
				"selection": map[string]any{
					"snapshot_sha256": digest, "step_indices": []int{5},
				},
			},
			want: 422,
		},
		{
			name: "staging dependency violation",
			body: map[string]any{
				"release_id": rel.ID, "environment_id": f.environment.ID,
				"selection": map[string]any{
					"snapshot_sha256": digest, "step_indices": []int{1},
				},
			},
			want: 422,
		},
		{
			name: "wrong snapshot digest",
			body: map[string]any{
				"release_id": rel.ID, "environment_id": f.environment.ID,
				"selection": map[string]any{
					"snapshot_sha256": strings.Repeat("a", 64),
					"step_indices":    []int{0},
				},
			},
			want: 409,
		},
	} {
		f.api(t, "POST", f.base()+"/deployments", tc.body, tc.want)
	}
	afterRejects, err := f.h.repo.Queries.ListDeployments(t.Context())
	require.NoError(t, err)
	require.Len(
		t,
		afterRejects,
		len(beforeRejects),
		"rejected requests created deployments",
	)

	// 4. Snapshot independence and re-run preservation after project edit +
	// release refresh.
	f.api(t, "PUT", fmt.Sprintf("%s/steps/%d", f.base(), step1Resp.ID),
		map[string]any{
			"name":            "OptionalMigrateEdited",
			"script_body":     "echo EDITED_STEP1",
			"container_image": stepSelectionBashImage,
			"sort_order":      2,
		}, 200)
	refreshedRaw := f.api(
		t, "POST", fmt.Sprintf("%s/releases/%d/refresh", f.base(), rel.ID),
		nil, 200,
	)
	var refreshed struct {
		StepsSnapshotSHA256 string `json:"steps_snapshot_sha256"`
	}
	require.NoError(t, json.Unmarshal(refreshedRaw, &refreshed))
	require.NotEqual(t, digest, refreshed.StepsSnapshotSHA256)
	// Old digest is now rejected with 409 on a new deployment.
	f.api(t, "POST", f.base()+"/deployments", map[string]any{
		"release_id": rel.ID, "environment_id": f.environment.ID,
		"selection": map[string]any{
			"snapshot_sha256": digest,
			"step_indices":    []int{0},
		},
	}, 409)
	// Re-running partialDep preserves its frozen selection [0, 2] and frozen steps.
	rerunRaw := f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/redeploy", partialDep.ID),
		nil,
		201,
	)
	var rerunDep deploymentSelectionAPIResponse
	require.NoError(t, json.Unmarshal(rerunRaw, &rerunDep))
	require.NotNil(t, rerunDep.StepSelection)
	require.True(t, rerunDep.StepSelection.Partial)
	require.Equal(t, []int{0, 2}, rerunDep.StepSelection.IncludedIndices)
	require.Equal(t, []int{1}, rerunDep.StepSelection.ExcludedIndices)
	f.completion(t, rerunDep.ID, events.DeploymentSucceeded)
	rerunLogs := deploymentLogText(t, f, rerunDep.ID)
	require.Contains(t, rerunLogs, "STEP0_RAN")
	require.Contains(t, rerunLogs, "STEP2_RAN")
	require.NotContains(t, rerunLogs, "EDITED_STEP1")
	require.NotContains(t, rerunLogs, "STEP1_SHOULD_NOT_RUN")

	// A new deployment against the refreshed release can choose a different
	// selection (standalone Step 0).
	freshRaw := f.api(t, "POST", f.base()+"/deployments", map[string]any{
		"release_id": rel.ID, "environment_id": f.environment.ID,
		"selection": map[string]any{
			"snapshot_sha256": refreshed.StepsSnapshotSHA256,
			"step_indices":    []int{0},
		},
	}, 201)
	var freshDep deploymentSelectionAPIResponse
	require.NoError(t, json.Unmarshal(freshRaw, &freshDep))
	f.completion(t, freshDep.ID, events.DeploymentSucceeded)
	freshLogs := deploymentLogText(t, f, freshDep.ID)
	require.Contains(t, freshLogs, "STEP0_RAN")
	require.NotContains(t, freshLogs, "STEP2_RAN")

	// 4b. Partial deployment satisfies lifecycle promotion gate to next stage.
	var prodEnv, lc struct {
		ID int64 `json:"id"`
	}
	require.NoError(t, json.Unmarshal(
		f.api(t, "POST", "/api/v1/environments", map[string]string{
			"name": "prod-promo-sel",
		}, 201),
		&prodEnv,
	))
	require.NoError(t, json.Unmarshal(
		f.api(t, "POST", "/api/v1/lifecycles", map[string]string{
			"name": "promo-lc",
		}, 201),
		&lc,
	))
	stagesPath := fmt.Sprintf("/api/v1/lifecycles/%d/stages", lc.ID)
	f.api(t, "POST", stagesPath, map[string]any{
		"environment_id": f.environment.ID, "sort_order": 1,
	}, 201)
	f.api(t, "POST", stagesPath, map[string]any{
		"environment_id": prodEnv.ID, "sort_order": 2,
	}, 201)
	f.api(t, "PUT", f.base(), map[string]any{
		"name": f.project.Name, "lifecycle_id": lc.ID,
	}, 200)
	promoRelRaw := f.api(t, "POST", f.base()+"/releases", map[string]any{
		"version": "2.0.0-promo",
	}, 201)
	var promoRel struct {
		ID int64 `json:"id"`
	}
	require.NoError(t, json.Unmarshal(promoRelRaw, &promoRel))
	promoRelDetailRaw := f.api(
		t,
		"GET",
		fmt.Sprintf("%s/releases/%d", f.base(), promoRel.ID),
		nil,
		200,
	)
	var promoRelDetail struct {
		StepsSnapshotSHA256 string `json:"steps_snapshot_sha256"`
	}
	require.NoError(t, json.Unmarshal(promoRelDetailRaw, &promoRelDetail))
	// Before dev succeeds, prod is blocked by promotion gate (422).
	f.api(t, "POST", f.base()+"/deployments", map[string]any{
		"release_id":     promoRel.ID,
		"environment_id": prodEnv.ID,
	}, 422)
	for _, check := range []struct{ digest, summary string }{
		{promoRelDetail.StepsSnapshotSHA256, "Included (2 of 3)"},
		{strings.Repeat("b", 64), "Included (0 of 3): None"},
	} {
		blockedForm := f.web(
			t,
			"POST",
			fmt.Sprintf("/projects/%d/deploy", f.project.ID),
			url.Values{
				"release_id":             {fmt.Sprint(promoRel.ID)},
				"environment_id":         {fmt.Sprint(prodEnv.ID)},
				"step_selection_present": {"1"},
				"steps_snapshot_sha256":  {check.digest},
				"step_indices":           {"0", "2"},
			},
			422,
		)
		require.Contains(t, blockedForm, check.summary)
	}
	// Succeed partial deployment [0, 2] on dev.
	devPartialRaw := f.api(t, "POST", f.base()+"/deployments", map[string]any{
		"release_id":     promoRel.ID,
		"environment_id": f.environment.ID,
		"selection": map[string]any{
			"snapshot_sha256": promoRelDetail.StepsSnapshotSHA256,
			"step_indices":    []int{0, 2},
		},
	}, 201)
	var devPartial deploymentSelectionAPIResponse
	require.NoError(t, json.Unmarshal(devPartialRaw, &devPartial))
	f.completion(t, devPartial.ID, events.DeploymentSucceeded)
	// Now prod promotion is allowed because dev succeeded with partial selection.
	prodDepRaw := f.api(t, "POST", f.base()+"/deployments", map[string]any{
		"release_id":     promoRel.ID,
		"environment_id": prodEnv.ID,
		"selection": map[string]any{
			"snapshot_sha256": promoRelDetail.StepsSnapshotSHA256,
			"step_indices":    []int{0},
		},
	}, 201)
	var prodDep deploymentSelectionAPIResponse
	require.NoError(t, json.Unmarshal(prodDepRaw, &prodDep))
	f.completion(t, prodDep.ID, events.DeploymentSucceeded)

	// 5. Authorization: viewer token cannot create a deployment with selection.
	viewer := seedAPIUser(t, f.h.repo, "sel-viewer@example.com", "viewer")
	_, viewerToken := seedAPIToken(t, f.h.repo, viewer.ID)
	require.NoError(t, f.h.repo.Queries.AddProjectMember(
		t.Context(),
		db.AddProjectMemberParams{
			ProjectID: f.project.ID, UserID: viewer.ID, Role: "viewer",
		},
	))
	apiWithHeaders(
		t, f, "POST", f.base()+"/deployments", map[string]any{
			"release_id": rel.ID, "environment_id": f.environment.ID,
			"selection": map[string]any{
				"snapshot_sha256": refreshed.StepsSnapshotSHA256,
				"step_indices":    []int{0},
			},
		},
		map[string]string{"Authorization": "Bearer " + viewerToken},
		403,
	)
}

func testStepSelectionProtectedArtifactGate(t *testing.T) {
	f := newArtifactE2E(t)

	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "Prep",
		"script_body":     "echo PREP_OK",
		"container_image": stepSelectionBashImage,
	}, 201)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":                      "Plan",
		"script_body":               "echo plan > \"$DURPDEPLOY_STAGE_DIR/plan.txt\"; echo '{\"create\":1}' > \"$DURPDEPLOY_STAGE_DIR/review.json\"",
		"container_image":           stepSelectionBashImage,
		"approval_artifact_path":    "plan.txt",
		"approval_review_path":      "review.json",
		"approval_review_format":    "summary",
		"requires_previous_staging": false,
	}, 201)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":                      "Apply",
		"script_body":               "cat \"$DURPDEPLOY_APPROVED_DIR/plan.txt\"",
		"container_image":           stepSelectionBashImage,
		"requires_previous_staging": false,
	}, 201)

	relRaw := f.api(t, "POST", f.base()+"/releases", map[string]any{
		"version": "1.0.0-gate",
	}, 201)
	var rel struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(relRaw, &rel); err != nil {
		t.Fatal(err)
	}
	detailRaw := f.api(
		t, "GET", fmt.Sprintf("%s/releases/%d", f.base(), rel.ID), nil, 200,
	)
	var detail struct {
		StepsSnapshotSHA256 string `json:"steps_snapshot_sha256"`
	}
	if err := json.Unmarshal(detailRaw, &detail); err != nil {
		t.Fatal(err)
	}

	// Attempting to bypass approval by selecting only Apply [2] or Prep+Apply [0,2]
	// or Prep+Plan [0,1] must be rejected with 422.
	for _, bad := range [][]int{{2}, {0, 2}, {0, 1}, {1}} {
		body := f.api(t, "POST", f.base()+"/deployments", map[string]any{
			"release_id": rel.ID, "environment_id": f.environment.ID,
			"selection": map[string]any{
				"snapshot_sha256": detail.StepsSnapshotSHA256,
				"step_indices":    bad,
			},
		}, 422)
		if !strings.Contains(
			string(body),
			"protected artifact approval segment",
		) {
			t.Fatalf(
				"bad=%v expected protected segment error, got %s",
				bad,
				body,
			)
		}
	}

	// Excluding the entire protected suffix [0] succeeds cleanly without gating.
	preRaw := f.api(t, "POST", f.base()+"/deployments", map[string]any{
		"release_id": rel.ID, "environment_id": f.environment.ID,
		"selection": map[string]any{
			"snapshot_sha256": detail.StepsSnapshotSHA256,
			"step_indices":    []int{0},
		},
	}, 201)
	var preDep deploymentSelectionAPIResponse
	if err := json.Unmarshal(preRaw, &preDep); err != nil {
		t.Fatal(err)
	}
	f.completion(t, preDep.ID, events.DeploymentSucceeded)
}

func testStepSelectionWebForm(t *testing.T) {
	f := newArtifactE2E(t)

	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "WebStep1",
		"script_body":     "echo WEB_STEP1",
		"container_image": stepSelectionBashImage,
	}, 201)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "WebStep2",
		"script_body":     "echo WEB_STEP2_EXCLUDED",
		"container_image": stepSelectionBashImage,
	}, 201)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":                      "WebStep3",
		"script_body":               "echo WEB_STEP3",
		"container_image":           stepSelectionBashImage,
		"requires_previous_staging": false,
	}, 201)

	relRaw := f.api(t, "POST", f.base()+"/releases", map[string]any{
		"version": "1.0.0-web",
	}, 201)
	var rel struct {
		ID int64 `json:"id"`
	}
	require.NoError(t, json.Unmarshal(relRaw, &rel))
	detailRaw := f.api(
		t, "GET", fmt.Sprintf("%s/releases/%d", f.base(), rel.ID), nil, 200,
	)
	var detail struct {
		StepsSnapshotSHA256 string `json:"steps_snapshot_sha256"`
	}
	require.NoError(t, json.Unmarshal(detailRaw, &detail))

	deployPath := fmt.Sprintf("/projects/%d/deploy", f.project.ID)

	// GET deploy form renders step checkboxes and snapshot digest.
	formHTML := f.web(
		t, "GET", fmt.Sprintf("%s?release_id=%d", deployPath, rel.ID), nil, 200,
	)
	for _, want := range []string{
		"data-step-selection",
		detail.StepsSnapshotSHA256,
		"WebStep1",
		"WebStep2",
		"WebStep3",
	} {
		require.Contains(t, formHTML, want)
	}

	// Empty selection returns 422 with clear explanation.
	emptyResp := f.web(t, "POST", deployPath, url.Values{
		"release_id":             {fmt.Sprint(rel.ID)},
		"environment_id":         {fmt.Sprint(f.environment.ID)},
		"step_selection_present": {"1"},
		"steps_snapshot_sha256":  {detail.StepsSnapshotSHA256},
	}, 422)
	if !strings.Contains(emptyResp, "select at least one release step") {
		t.Fatalf("expected empty selection error, got: %s", emptyResp)
	}

	// Stale snapshot digest returns 409.
	staleResp := f.web(t, "POST", deployPath, url.Values{
		"release_id":             {fmt.Sprint(rel.ID)},
		"environment_id":         {fmt.Sprint(f.environment.ID)},
		"step_selection_present": {"1"},
		"steps_snapshot_sha256":  {strings.Repeat("b", 64)},
		"step_indices":           {"0"},
	}, 409)
	if !strings.Contains(staleResp, "release snapshot changed") ||
		!strings.Contains(staleResp, "Included (0 of 3): None") ||
		!strings.Contains(staleResp, detail.StepsSnapshotSHA256) {
		t.Fatalf(
			"expected new digest and an empty selection, got: %s",
			staleResp,
		)
	}

	// Blank selection marker fields must still be rejected (422) and must
	// never fall back to running all steps.
	blankResp := f.web(t, "POST", deployPath, url.Values{
		"release_id":             {fmt.Sprint(rel.ID)},
		"environment_id":         {fmt.Sprint(f.environment.ID)},
		"step_selection_present": {""},
		"steps_snapshot_sha256":  {""},
	}, 422)
	if !strings.Contains(blankResp, "snapshot_sha256 is required") &&
		!strings.Contains(blankResp, "select at least one release step") {
		t.Fatalf("expected blank selection error, got: %s", blankResp)
	}
	beforeValidWebDeps, err := f.h.repo.Queries.ListDeployments(t.Context())
	require.NoError(t, err)
	if len(beforeValidWebDeps) != 0 {
		t.Fatalf("expected 0 deployments after rejected web forms, got %d",
			len(beforeValidWebDeps))
	}

	// ArgoCD web sync rejects raw or blank step selection fields even without
	// step_selection_present.
	argoSyncPath := fmt.Sprintf("/projects/%d/argocd/sync", f.project.ID)
	for _, form := range []url.Values{
		{"step_indices": {"0"}},
		{"step_selection_present": {""}, "steps_snapshot_sha256": {""}},
	} {
		argoResp := f.web(t, "POST", argoSyncPath, form, 422)
		require.Contains(t, argoResp, "ArgoCD sync")
	}

	// Valid partial web submission redirects (303) to deployment detail page
	// showing Skipped (excluded) for Step 2.
	f.web(t, "POST", deployPath, url.Values{
		"release_id":             {fmt.Sprint(rel.ID)},
		"environment_id":         {fmt.Sprint(f.environment.ID)},
		"step_selection_present": {"1"},
		"steps_snapshot_sha256":  {detail.StepsSnapshotSHA256},
		"step_indices":           {"0", "2"},
	}, 303)

	deps, err := f.h.repo.Queries.ListDeployments(t.Context())
	if err != nil || len(deps) == 0 {
		t.Fatalf("expected created web deployment: %v", err)
	}
	depID := deps[0].ID
	f.completion(t, depID, events.DeploymentSucceeded)
	detailHTML := f.web(
		t, "GET", fmt.Sprintf("/deployments/%d", depID), nil, 200,
	)
	if !strings.Contains(detailHTML, "Partial selection") ||
		!strings.Contains(detailHTML, "Skipped (excluded)") {
		t.Fatalf(
			"deployment detail page missing partial selection / skipped badge",
		)
	}
}

func testStepSelectionRemoteAdmission(t *testing.T) {
	f := newArtifactE2E(t)
	ctx := t.Context()

	// Seed two paired active agents in the deployment environment for fan-out.
	for _, id := range []string{"agent-fanout-a", "agent-fanout-b"} {
		if _, err := f.h.repo.Queries.CreateAgent(ctx, db.CreateAgentParams{
			ID: id, Name: id, Endpoint: "https://127.0.0.1:9443",
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.repo.DB.ExecContext(
			ctx,
			`UPDATE agents SET status='active', certificate_pem='cert', certificate_fingerprint=?, encrypted_identity='enc' WHERE id=?`,
			repository.ReleaseStepsSnapshotSHA256(id), id,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.repo.DB.ExecContext(
			ctx,
			`INSERT INTO agent_pairings(agent_id,pairing_code_hash,agent_public_identity,agent_pin,state,expires_at,paired_at,server_public_identity,server_pin,encrypted_identity) VALUES(?,randomblob(32),'agent-pub',?,'paired',1,1,'server-pub',?,'enc')`,
			id,
			repository.ReleaseStepsSnapshotSHA256("agent-"+id),
			repository.ReleaseStepsSnapshotSHA256("server-"+id),
		); err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.repo.DB.ExecContext(
			ctx,
			`INSERT INTO agent_environment_labels (agent_id, environment_id) VALUES (?, ?)`,
			id, f.environment.ID,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.repo.DB.ExecContext(
			ctx,
			`INSERT INTO agent_interpreters (agent_id, interpreter) VALUES (?, 'bash')`,
			id,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := f.h.repo.Queries.AddAgentLabel(
			ctx,
			db.AddAgentLabelParams{AgentID: id, Label: "role=web"},
		); err != nil {
			t.Fatal(err)
		}
	}

	// Steps 0..1: excluded remote steps.
	// Step 2: included independent remote step for role=web (STEP2_VAR).
	// Step 3: included local approval-gate producer.
	// Step 4: included remote consumer for role=db (CONSUMER_SECRET).
	// Preparing the payload for step 2 must resolve immutable step_index=2,
	// never index into a compacted slice and accidentally dispatch step 4.
	falseVal := false
	stepsJSONBytes, err := json.Marshal([]stepdefinition.Definition{
		{
			Kind:               stepdefinition.Script,
			Name:               "RemoteExcluded0",
			ScriptBody:         "echo REMOTE_EXCLUDED_0",
			Interpreter:        "bash",
			ExecutionTarget:    "agent",
			AgentExecutionMode: "host",
			AgentSelectors:     []string{"role=web"},
			VariableNames:      []string{"EXCLUDED_VAR"},
		},
		{
			Kind:               stepdefinition.Script,
			Name:               "RemoteExcluded1",
			ScriptBody:         "echo REMOTE_EXCLUDED_1",
			Interpreter:        "bash",
			ExecutionTarget:    "agent",
			AgentExecutionMode: "host",
			AgentSelectors:     []string{"role=web"},
			VariableNames:      []string{"EXCLUDED_VAR"},
		},
		{
			Kind:                    stepdefinition.Script,
			Name:                    "RemoteIncluded2",
			ScriptBody:              "echo REMOTE_INCLUDED_2",
			Interpreter:             "bash",
			ExecutionTarget:         "agent",
			AgentExecutionMode:      "host",
			AgentSelectors:          []string{"role=web"},
			RequiresPreviousStaging: &falseVal,
			VariableNames:           []string{"STEP2_VAR"},
		},
		{
			Kind:                    stepdefinition.Script,
			Name:                    "LocalMiddle3",
			ScriptBody:              "echo MIDDLE_3",
			Interpreter:             "bash",
			ExecutionTarget:         "local",
			ContainerImage:          stepSelectionBashImage,
			RequiresPreviousStaging: &falseVal,
			VariableNames:           []string{},
		},
		{
			Kind:                    stepdefinition.Script,
			Name:                    "RemoteConsumer4",
			ScriptBody:              "echo REMOTE_CONSUMER_4",
			Interpreter:             "bash",
			ExecutionTarget:         "agent",
			AgentExecutionMode:      "host",
			AgentSelectors:          []string{"role=db"},
			RequiresPreviousStaging: &falseVal,
			VariableNames:           []string{"CONSUMER_SECRET"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	stepsJSON := string(stepsJSONBytes)
	rel, err := f.h.repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: f.project.ID,
		Version:   "1.0.0-remote",
		StepsJson: stepsJSON,
	})
	if err != nil {
		t.Fatal(err)
	}

	created, err := f.h.repo.CreateDeploymentWithSelection(
		ctx,
		db.CreateDeploymentParams{
			ReleaseID:     rel.ID,
			EnvironmentID: f.environment.ID,
			Status:        "pending",
		},
		&repository.StepSelectionRequest{
			SnapshotSHA256: repository.ReleaseStepsSnapshotSHA256(stepsJSON),
			StepIndices:    []int{2, 3, 4},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.StartLocalDeployment(ctx, created.Deployment.ID); err != nil {
		t.Fatal(err)
	}

	// Excluded steps 0 and 1 must never admit remote_step_runs.
	for _, excludedIdx := range []int64{0, 1} {
		excludedRuns, err := f.h.repo.Queries.CreateRemoteStepRuns(
			ctx,
			db.CreateRemoteStepRunsParams{
				DeploymentID: created.Deployment.ID,
				StepIndex:    excludedIdx,
			},
		)
		if err != nil || excludedRuns != 0 {
			t.Fatalf(
				"excluded remote step %d admitted %d runs (err=%v), want 0",
				excludedIdx,
				excludedRuns,
				err,
			)
		}
	}

	// Included step 2 admits fan-out runs for BOTH matching role=web agents.
	includedRuns, err := f.h.repo.Queries.CreateRemoteStepRuns(
		ctx,
		db.CreateRemoteStepRunsParams{
			DeploymentID: created.Deployment.ID,
			StepIndex:    2,
		},
	)
	if err != nil || includedRuns != 2 {
		t.Fatalf("included remote step admitted %d runs (err=%v), want 2",
			includedRuns, err)
	}

	// Claiming step 2 must prepare the payload for step_index=2 (RemoteIncluded2),
	// NOT shifted to step 4 (RemoteConsumer4).
	var gotSnapshot repository.RemotePayloadSnapshot
	_, claimed, err := f.h.repo.ClaimRemoteStepPayload(
		ctx,
		"agent-fanout-a",
		func(snapshot repository.RemotePayloadSnapshot) (repository.RemotePreparedClaim, error) {
			gotSnapshot = snapshot
			return repository.RemotePreparedClaim{
				Token:      "tok-step2",
				TokenHash:  []byte("hash-step2-32-bytes-padding-0000"),
				Ciphertext: []byte("sealed-step2"),
			}, nil
		},
	)
	if err != nil || !claimed {
		t.Fatalf("ClaimRemoteStepPayload claimed=%v err=%v", claimed, err)
	}
	if len(gotSnapshot.Steps) != 1 ||
		gotSnapshot.Steps[0].StepIndex != 2 ||
		gotSnapshot.Steps[0].Name != "RemoteIncluded2" ||
		gotSnapshot.Steps[0].ScriptBody != "echo REMOTE_INCLUDED_2" ||
		!strings.Contains(gotSnapshot.Steps[0].VariableNames, "STEP2_VAR") ||
		strings.Contains(
			gotSnapshot.Steps[0].VariableNames,
			"CONSUMER_SECRET",
		) {
		t.Fatalf("wrong remote step payload prepared: %+v", gotSnapshot.Steps)
	}
}

func testStepSelectionAuthoringRoundTrip(t *testing.T) {
	f := newArtifactE2E(t)

	// Step template preserves requires_previous_staging=false and list endpoints
	// accurately report both true and false values.
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "DependentStep",
		"script_body":     "echo dep",
		"container_image": stepSelectionBashImage,
	}, 201)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":                      "IndependentStep",
		"script_body":               "echo indep",
		"container_image":           stepSelectionBashImage,
		"requires_previous_staging": false,
	}, 201)
	stepsListRaw := f.api(t, "GET", f.base()+"/steps", nil, 200)
	var stepsList struct {
		Items []struct {
			Name                    string `json:"name"`
			RequiresPreviousStaging bool   `json:"requires_previous_staging"`
		} `json:"items"`
	}
	if err := json.Unmarshal(stepsListRaw, &stepsList); err != nil {
		t.Fatal(err)
	}
	if len(stepsList.Items) != 2 ||
		!stepsList.Items[0].RequiresPreviousStaging ||
		stepsList.Items[1].RequiresPreviousStaging {
		t.Fatalf("unexpected steps list requires_previous_staging: %+v",
			stepsList.Items)
	}

	f.api(t, "POST", "/api/v1/templates", map[string]any{
		"name":            "Dependent Template",
		"script_body":     "echo dep-tpl",
		"container_image": stepSelectionBashImage,
	}, 201)
	tplRaw := f.api(t, "POST", "/api/v1/templates", map[string]any{
		"name":                      "Independent Template",
		"script_body":               "echo tpl",
		"container_image":           stepSelectionBashImage,
		"requires_previous_staging": false,
	}, 201)
	var tpl struct {
		RequiresPreviousStaging bool `json:"requires_previous_staging"`
	}
	if err := json.Unmarshal(tplRaw, &tpl); err != nil {
		t.Fatal(err)
	}
	if tpl.RequiresPreviousStaging {
		t.Fatal("expected step template requires_previous_staging=false")
	}
	tplListRaw := f.api(t, "GET", "/api/v1/templates", nil, 200)
	var tplList struct {
		Items []struct {
			Name                    string `json:"name"`
			RequiresPreviousStaging bool   `json:"requires_previous_staging"`
		} `json:"items"`
	}
	if err := json.Unmarshal(tplListRaw, &tplList); err != nil {
		t.Fatal(err)
	}
	foundDepTpl, foundIndepTpl := false, false
	for _, item := range tplList.Items {
		if item.Name == "Dependent Template" && item.RequiresPreviousStaging {
			foundDepTpl = true
		}
		if item.Name == "Independent Template" &&
			!item.RequiresPreviousStaging {
			foundIndepTpl = true
		}
	}
	if !foundDepTpl || !foundIndepTpl {
		t.Fatalf("unexpected template list requires_previous_staging: %+v",
			tplList.Items)
	}

	// Malformed requires_previous_staging form values are rejected with 422.
	f.web(t, "POST", fmt.Sprintf("/projects/%d/steps", f.project.ID),
		url.Values{
			"name":                      {"BadBoolStep"},
			"script_body":               {"echo hi"},
			"interpreter":               {"bash"},
			"execution_target":          {"local"},
			"container_image":           {stepSelectionBashImage},
			"requires_previous_staging": {"banana"},
		}, 422)
	f.web(t, "POST", "/templates", url.Values{
		"name":                      {"BadBoolTemplate"},
		"script_body":               {"echo hi"},
		"interpreter":               {"bash"},
		"execution_target":          {"local"},
		"container_image":           {stepSelectionBashImage},
		"requires_previous_staging": {"banana"},
	}, 422)

	// Git steps export + revision detects requires_previous_staging=false.
	falseVal := false
	baseStep := stepdefinition.Definition{
		Kind:            stepdefinition.Script,
		Name:            "Independent",
		ScriptBody:      "echo ok",
		Interpreter:     "bash",
		ExecutionTarget: "local",
		ContainerImage:  stepSelectionBashImage,
		VariableNames:   []string{},
	}
	revDefault, err := gitsteps.StepsRevision(
		[]stepdefinition.Definition{baseStep},
	)
	if err != nil {
		t.Fatal(err)
	}
	indepStep := baseStep
	indepStep.RequiresPreviousStaging = &falseVal
	revIndep, err := gitsteps.StepsRevision(
		[]stepdefinition.Definition{indepStep},
	)
	if err != nil {
		t.Fatal(err)
	}
	if revDefault == revIndep {
		t.Fatal(
			"expected requires_previous_staging=false to change StepsRevision",
		)
	}
	if _, err := gitsteps.Export([]stepdefinition.Definition{indepStep}); err != nil {
		t.Fatalf(
			"gitsteps.Export failed with requires_previous_staging=false: %v",
			err,
		)
	}
}

func apiWithHeaders(
	t *testing.T,
	f *artifactE2E,
	method, path string,
	body any,
	headers map[string]string,
	want int,
) ([]byte, http.Header) {
	t.Helper()
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequestWithContext(
		t.Context(),
		method,
		f.baseURL+path,
		bytes.NewReader(data),
	)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := f.readResponse(t, resp)
	if resp.StatusCode != want {
		t.Fatalf("%s %s: status=%d want=%d body=%s",
			method, path, resp.StatusCode, want, string(out))
	}
	return out, resp.Header
}

func deploymentLogText(t *testing.T, f *artifactE2E, depID int64) string {
	t.Helper()
	raw := f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/deployments/%d/logs", depID),
		nil,
		200,
	)
	var rows []db.DeploymentLog
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(rows, func(a, b db.DeploymentLog) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	var b strings.Builder
	for _, row := range rows {
		b.WriteString(row.Line)
		b.WriteByte('\n')
	}
	return b.String()
}
