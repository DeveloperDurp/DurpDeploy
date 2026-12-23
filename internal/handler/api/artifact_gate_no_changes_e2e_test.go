//go:build e2e

package api_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
)

const (
	tfNoChangePlanJSON  = `{"format_version":"1.2","terraform_version":"1.13.5","planned_values":{},"configuration":{},"complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"terraform_data.noop","change":{"actions":["no-op"]}}],"output_changes":{"out":{"actions":["no-op"]}}}`
	tfChangedPlanJSON   = `{"format_version":"1.2","terraform_version":"1.13.5","complete":true,"errored":false,"applyable":true,"resource_changes":[{"address":"terraform_data.demo","change":{"actions":["create"]}}]}`
	tfOutputOnlyJSON    = `{"format_version":"1.2","terraform_version":"1.13.5","complete":true,"errored":false,"applyable":true,"resource_changes":[],"output_changes":{"endpoint":{"actions":["update"],"before":"a","after":"b"}}}`
	tfIndeterminateJSON = `{"format_version":"1.2","resource_changes":[]}`
	tofuPlanJSON        = `{"format_version":"1.2","terraform_version":"1.13.13","planned_values":{"root_module":{}},"configuration":{"root_module":{}},"timestamp":"2026-12-23T00:00:00Z","errored":false}`
)

func TestArtifactGateNoChangesAPIWebE2E(t *testing.T) {
	t.Run("toggle persistence and validation", testNoChangeTogglePersistence)
	t.Run(
		"enabled no-change continues with exact artifact",
		func(t *testing.T) {
			testNoChangeAutoContinue(
				t,
				tfNoChangePlanJSON,
				artifact.ReasonTerraformPlanNoChanges,
			)
		},
	)
	t.Run(
		"OpenTofu detailed exit code confirms no changes",
		func(t *testing.T) {
			plan := `{"opentofu_plan_exit_code":0,` + tofuPlanJSON[1:]
			testNoChangeAutoContinue(
				t,
				plan,
				artifact.ReasonOpenTofuPlanNoChanges,
			)
		},
	)
	t.Run(
		"disabled no-change waits for manual approval",
		testNoChangeDisabledManual,
	)
	t.Run(
		"changed output-only indeterminate and failed plans",
		testNoChangeManualFallbacks,
	)
	t.Run(
		"cancellation during cleanup blocks auto-approve",
		testNoChangeCancelDuringCleanup,
	)
	t.Run(
		"restart recovery and single continuation winner",
		testNoChangeRestartRecovery,
	)
	t.Run(
		"git import export preserves no-change toggle",
		testNoChangeGitImportExport,
	)
}

func testNoChangeTogglePersistence(t *testing.T) {
	f := newArtifactE2E(t)

	// Seed a real agent label so the agent-step rejection hits artifact gate
	// validation rather than unknown-selector validation.
	if _, err := f.h.repo.Queries.CreateAgent(
		t.Context(),
		db.CreateAgentParams{
			ID:       "agent-no-change-test",
			Name:     "Agent No-Change Test",
			Endpoint: "https://127.0.0.1:9443",
		},
	); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.Queries.AddAgentLabel(
		t.Context(),
		db.AddAgentLabelParams{
			AgentID: "agent-no-change-test",
			Label:   "env=prod",
		},
	); err != nil {
		t.Fatal(err)
	}

	// Invalid combinations must be rejected via API and web with expected errors.
	for _, tc := range []struct {
		body    map[string]any
		wantErr string
	}{
		{
			body: map[string]any{
				"name":                          "No gate",
				"script_body":                   "true",
				"container_image":               e2eBashImage(),
				"skip_approval_when_no_changes": true,
			},
			wantErr: artifact.ErrGateConfig.Error(),
		},
		{
			body: map[string]any{
				"name":                          "Summary gate",
				"script_body":                   "true",
				"container_image":               e2eBashImage(),
				"approval_artifact_path":        "tfplan",
				"approval_review_path":          "review.json",
				"approval_review_format":        "summary",
				"skip_approval_when_no_changes": true,
			},
			wantErr: artifact.ErrGateConfig.Error(),
		},
		{
			body: map[string]any{
				"name":                          "Agent gate",
				"script_body":                   "true",
				"execution_target":              "agent",
				"agent_selectors":               []string{"env=prod"},
				"approval_artifact_path":        "tfplan",
				"approval_review_path":          "review.json",
				"approval_review_format":        "terraform",
				"skip_approval_when_no_changes": true,
			},
			wantErr: artifact.ErrGateConfig.Error(),
		},
		{
			body: map[string]any{
				"name":            "Ansible gate",
				"kind":            "ansible",
				"container_image": e2eBashImage(),
				"network_mode":    "none",
				"ansible": map[string]string{
					"connection": "local",
					"playbook":   "- hosts: all\n  tasks: []\n",
					"inventory":  "all:\n  hosts:\n    localhost:\n",
				},
				"approval_artifact_path":        "tfplan",
				"approval_review_path":          "review.json",
				"approval_review_format":        "terraform",
				"skip_approval_when_no_changes": true,
			},
			wantErr: "Ansible steps cannot skip artifact approval",
		},
	} {
		resp := string(f.api(t, "POST", f.base()+"/steps", tc.body, 400))
		if !strings.Contains(resp, tc.wantErr) {
			t.Fatalf(
				"expected error %q for %v, got %s",
				tc.wantErr,
				tc.body["name"],
				resp,
			)
		}
	}
	for _, step := range []map[string]any{
		{
			"name":                          "Runbook plan",
			"script_body":                   "true",
			"container_image":               e2eBashImage(),
			"approval_artifact_path":        "tfplan",
			"approval_review_path":          "review.json",
			"approval_review_format":        "terraform",
			"skip_approval_when_no_changes": true,
		},
		{
			"name":                          "Runbook toggle only",
			"script_body":                   "true",
			"container_image":               e2eBashImage(),
			"skip_approval_when_no_changes": true,
		},
	} {
		runbookResp := string(
			f.api(t, "POST", f.base()+"/runbooks", map[string]any{
				"name":  "Invalid runbook toggle",
				"steps": []map[string]any{step},
			}, 422),
		)
		if !strings.Contains(
			runbookResp,
			"Runbooks do not support artifact gates",
		) {
			t.Fatalf("unexpected runbook rejection: %s", runbookResp)
		}
	}
	for _, tc := range []struct {
		form    url.Values
		wantErr string
	}{
		{
			form: url.Values{
				"name":                          {"Invalid summary web"},
				"script_body":                   {"true"},
				"container_image":               {e2eBashImage()},
				"approval_artifact_path":        {"tfplan"},
				"approval_review_path":          {"review.json"},
				"approval_review_format":        {"summary"},
				"skip_approval_when_no_changes": {"true"},
			},
			wantErr: artifact.ErrGateConfig.Error(),
		},
		{
			form: url.Values{
				"name":                          {"Invalid ansible web"},
				"kind":                          {"ansible"},
				"container_image":               {e2eBashImage()},
				"network_mode":                  {"none"},
				"ansible_connection":            {"local"},
				"ansible_playbook":              {"- hosts: all\n  tasks: []\n"},
				"ansible_inventory":             {"all:\n  hosts:\n    localhost:\n"},
				"approval_artifact_path":        {"tfplan"},
				"approval_review_path":          {"review.json"},
				"approval_review_format":        {"terraform"},
				"skip_approval_when_no_changes": {"true"},
			},
			wantErr: "Ansible steps cannot skip artifact approval",
		},
	} {
		resp := f.web(
			t,
			"POST",
			fmt.Sprintf("/projects/%d/steps", f.project.ID),
			tc.form,
			422,
		)
		if !strings.Contains(resp, tc.wantErr) {
			t.Fatalf(
				"expected web error %q for %s, got %s",
				tc.wantErr,
				tc.form.Get("name"),
				resp,
			)
		}
	}

	// Deployment snapshot admission rejects Ansible steps with toggle enabled
	// even when a continuation step follows the gated step.
	ansibleSnap, err := f.h.repo.Queries.CreateRelease(
		t.Context(),
		db.CreateReleaseParams{
			ProjectID: f.project.ID,
			Version:   "bad-ansible-snap",
			StepsJson: fmt.Sprintf(
				`[{"name":"Ansible","kind":"ansible","container_image":%q,"network_mode":"none","ansible":{"connection":"local","playbook":"- hosts: all\n  tasks: []\n","inventory":"all:\n  hosts:\n    localhost:\n"},"approval_artifact_path":"tfplan","approval_review_path":"review.json","approval_review_format":"terraform","skip_approval_when_no_changes":true},{"name":"Apply","script_body":"true","container_image":%q}]`,
				e2eBashImage(),
				e2eBashImage(),
			),
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.CreateDeployment(
		t.Context(),
		db.CreateDeploymentParams{
			ReleaseID:     ansibleSnap.ID,
			EnvironmentID: f.environment.ID,
			Status:        "pending",
		},
	); err == nil ||
		!strings.Contains(
			err.Error(),
			"Ansible steps cannot skip artifact approval",
		) {
		t.Fatalf(
			"expected Ansible skip-approval rejection on deployment snapshot, got %v",
			err,
		)
	}

	// Default is false when omitted.
	var created struct {
		ID                        int64 `json:"id"`
		SkipApprovalWhenNoChanges bool  `json:"skip_approval_when_no_changes"`
	}
	if err := json.Unmarshal(f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":                   "Plan default",
		"script_body":            "true",
		"container_image":        e2eBashImage(),
		"approval_artifact_path": "tfplan",
		"approval_review_path":   "review.json",
		"approval_review_format": "terraform",
	}, 201), &created); err != nil || created.SkipApprovalWhenNoChanges {
		t.Fatalf("default toggle=%+v err=%v", created, err)
	}

	// Update via API enables it and persists into release snapshot.
	var updated struct {
		ID                        int64 `json:"id"`
		SkipApprovalWhenNoChanges bool  `json:"skip_approval_when_no_changes"`
	}
	if err := json.Unmarshal(f.api(
		t,
		"PUT",
		fmt.Sprintf("%s/steps/%d", f.base(), created.ID),
		map[string]any{
			"name":                          "Plan enabled",
			"script_body":                   "true",
			"container_image":               e2eBashImage(),
			"approval_artifact_path":        "tfplan",
			"approval_review_path":          "review.json",
			"approval_review_format":        "terraform",
			"skip_approval_when_no_changes": true,
		},
		200,
	), &updated); err != nil || !updated.SkipApprovalWhenNoChanges {
		t.Fatalf("updated toggle=%+v err=%v", updated, err)
	}
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "Apply",
		"script_body":     "true",
		"container_image": e2eBashImage(),
	}, 201)

	enabledRelease := verificationRelease(t, f, "snap-enabled")
	if !strings.Contains(
		enabledRelease.StepsJson,
		`"skip_approval_when_no_changes":true`,
	) {
		t.Fatalf(
			"release snapshot missing true flag: %s",
			enabledRelease.StepsJson,
		)
	}

	// Project template capture and copy preserve skip_approval_when_no_changes.
	var projectTpl struct {
		ID       int64 `json:"id"`
		Snapshot struct {
			Steps []struct {
				Name                      string `json:"name"`
				SkipApprovalWhenNoChanges bool   `json:"skip_approval_when_no_changes"`
			} `json:"steps"`
		} `json:"snapshot"`
	}
	if err := json.Unmarshal(
		f.api(t, "POST", f.base()+"/project-templates", map[string]any{
			"name": "TF No-Change Project Template",
		}, 201),
		&projectTpl,
	); err != nil || len(projectTpl.Snapshot.Steps) != 2 ||
		!projectTpl.Snapshot.Steps[0].SkipApprovalWhenNoChanges {
		t.Fatalf("project template capture=%+v err=%v", projectTpl, err)
	}
	var copiedProject struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(
		f.api(
			t,
			"POST",
			fmt.Sprintf(
				"%s/project-templates/%d/projects",
				f.base(),
				projectTpl.ID,
			),
			map[string]any{
				"name":     "Copied TF No-Change Project",
				"reviewed": true,
			},
			201,
		),
		&copiedProject,
	); err != nil || copiedProject.ID == 0 {
		t.Fatalf("copied project=%+v err=%v", copiedProject, err)
	}
	var copiedSteps struct {
		Items []struct {
			Name                      string `json:"name"`
			SkipApprovalWhenNoChanges bool   `json:"skip_approval_when_no_changes"`
		} `json:"items"`
	}
	if err := json.Unmarshal(
		f.api(
			t,
			"GET",
			fmt.Sprintf("/api/v1/projects/%d/steps", copiedProject.ID),
			nil,
			200,
		),
		&copiedSteps,
	); err != nil || len(copiedSteps.Items) != 2 ||
		!copiedSteps.Items[0].SkipApprovalWhenNoChanges {
		t.Fatalf("copied steps=%+v err=%v", copiedSteps, err)
	}

	// Disabling step later does not mutate the already-snapshotted release.
	f.api(
		t,
		"PUT",
		fmt.Sprintf("%s/steps/%d", f.base(), created.ID),
		map[string]any{
			"name":                          "Plan disabled",
			"script_body":                   "true",
			"container_image":               e2eBashImage(),
			"approval_artifact_path":        "tfplan",
			"approval_review_path":          "review.json",
			"approval_review_format":        "terraform",
			"skip_approval_when_no_changes": false,
		},
		200,
	)
	reloaded, err := f.h.repo.Queries.GetRelease(t.Context(), enabledRelease.ID)
	if err != nil ||
		!strings.Contains(
			reloaded.StepsJson,
			`"skip_approval_when_no_changes":true`,
		) {
		t.Fatalf(
			"immutable snapshot changed: %s err=%v",
			reloaded.StepsJson,
			err,
		)
	}

	// Step template API & history preserve the flag.
	var tpl struct {
		ID                        int64 `json:"id"`
		SkipApprovalWhenNoChanges bool  `json:"skip_approval_when_no_changes"`
	}
	if err := json.Unmarshal(f.api(t, "POST", "/api/v1/templates", map[string]any{
		"name":                          "TF Auto Skip Template",
		"script_body":                   "true",
		"container_image":               e2eBashImage(),
		"approval_artifact_path":        "tfplan",
		"approval_review_path":          "review.json",
		"approval_review_format":        "terraform",
		"skip_approval_when_no_changes": true,
	}, 201), &tpl); err != nil ||
		!tpl.SkipApprovalWhenNoChanges {
		t.Fatalf("template=%+v err=%v", tpl, err)
	}
	var history []struct {
		SkipApprovalWhenNoChanges bool `json:"skip_approval_when_no_changes"`
	}
	if err := json.Unmarshal(f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/templates/%d/history", tpl.ID),
		nil,
		200,
	), &history); err != nil || len(history) != 1 || !history[0].SkipApprovalWhenNoChanges {
		t.Fatalf("template history=%+v err=%v", history, err)
	}
}

func addPlanApplySteps(
	t *testing.T,
	f *artifactE2E,
	planScript, applyScript string,
	skipNoChanges bool,
) {
	t.Helper()
	// Match the gate fixture's budget for container startup and cleanup.
	f.completionTimeout = max(f.completionTimeout, time.Minute)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":                          "Terraform plan",
		"container_image":               e2eBashImage(),
		"approval_artifact_path":        "tfplan",
		"approval_review_path":          "review.json",
		"approval_review_format":        "terraform",
		"skip_approval_when_no_changes": skipNoChanges,
		"script_body":                   planScript,
	}, 201)
	f.api(t, "POST", f.base()+"/steps", map[string]any{
		"name":            "Terraform apply",
		"container_image": e2eBashImage(),
		"script_body":     applyScript,
	}, 201)
}

func testNoChangeAutoContinue(t *testing.T, plan, reason string) {
	t.Helper()
	f := newArtifactE2E(t)
	planScript := fmt.Sprintf(`set -eu
printf 'exact-no-change-plan-bytes' > "$DURPDEPLOY_STAGE_DIR/tfplan"
printf '%%s' '%s' > "$DURPDEPLOY_STAGE_DIR/review.json"
`, plan)
	applyScript := `set -eu
test "$(cat "$DURPDEPLOY_APPROVED_DIR/tfplan")" = exact-no-change-plan-bytes
echo continuation-consumed-exact-plan`
	addPlanApplySteps(t, f, planScript, applyScript, true)

	release := verificationRelease(t, f, "auto-continue")
	deployment := verificationDeploy(t, f, release)
	f.completion(t, deployment.ID, events.DeploymentSucceeded)

	var gates []pages.ArtifactGateInfo
	if err := json.Unmarshal(
		f.api(t, "GET", gateAPIPath(deployment.ID), nil, 200),
		&gates,
	); err != nil || len(gates) != 1 {
		t.Fatalf("gates=%+v err=%v", gates, err)
	}
	gate := gates[0]
	if gate.Status != "approved" ||
		!gate.SkipApprovalWhenNoChanges ||
		gate.NoChangeClassification != artifact.ClassificationNoChanges ||
		gate.ClassificationReason != reason ||
		gate.DecisionKind != repository.ArtifactDecisionAutomaticNoChanges ||
		gate.DecisionReason != reason ||
		gate.ApprovedBy != 0 ||
		gate.ApprovedAt == 0 ||
		gate.ReviewVerified ||
		gate.ReviewSource != "step_output" {
		t.Fatalf("unexpected auto-approved gate: %+v", gate)
	}

	panel := f.web(
		t,
		"GET",
		fmt.Sprintf("/deployments/%d/artifact-gates", deployment.ID),
		nil,
		200,
	)
	if !strings.Contains(panel, "Approval skipped: no changes") {
		t.Fatalf("web panel missing skipped banner: %s", panel)
	}
	if strings.Contains(panel, "Approved by user #") {
		t.Fatalf("web panel showed human approver on auto-skip: %s", panel)
	}

	logs := string(f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/deployments/%d/logs.txt", deployment.ID),
		nil,
		200,
	))
	if !strings.Contains(logs, "continuation-consumed-exact-plan") {
		t.Fatalf("continuation log missing: %s", logs)
	}

	assertNoChangeAudit(t, f, deployment.ID, reason)
}

func assertNoChangeAudit(
	t *testing.T, f *artifactE2E, deploymentID int64, reason string,
) {
	t.Helper()
	auditRows, err := f.h.repo.Queries.ListAuditLogs(t.Context(), 50)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range auditRows {
		if row.Action != repository.AuditActionArtifactApprovalSkipped ||
			row.EntityType != "deployment" ||
			!row.EntityID.Valid || row.EntityID.Int64 != deploymentID {
			continue
		}
		found = true
		if row.UserID.Valid {
			t.Fatalf("human user recorded in skip audit: %+v", row)
		}
		details := row.Details.String
		if !strings.Contains(details, `"decision_reason":"`+reason+`"`) {
			t.Fatal("skip audit recorded the wrong plan reason")
		}
		if strings.Contains(details, "exact-no-change-plan-bytes") ||
			strings.Contains(details, "terraform_data.noop") {
			t.Fatalf("audit details leaked review content: %s", details)
		}
	}
	if !found {
		t.Fatal("missing artifact_approval_skipped audit record")
	}
}

func testNoChangeDisabledManual(t *testing.T) {
	f := newArtifactE2E(t)
	planScript := fmt.Sprintf(`set -eu
printf 'no-change-disabled' > "$DURPDEPLOY_STAGE_DIR/tfplan"
printf '%%s' '%s' > "$DURPDEPLOY_STAGE_DIR/review.json"
`, tfNoChangePlanJSON)
	addPlanApplySteps(t, f, planScript, "echo applied", false)

	release := verificationRelease(t, f, "disabled-no-change")
	deployment := verificationDeploy(t, f, release)
	f.completion(t, deployment.ID, events.ArtifactAwaitingApproval)

	var gates []pages.ArtifactGateInfo
	if err := json.Unmarshal(
		f.api(t, "GET", gateAPIPath(deployment.ID), nil, 200),
		&gates,
	); err != nil || len(gates) != 1 {
		t.Fatalf("gates=%+v err=%v", gates, err)
	}
	if gates[0].Status != "awaiting" ||
		gates[0].SkipApprovalWhenNoChanges ||
		gates[0].NoChangeClassification != artifact.ClassificationNoChanges ||
		gates[0].DecisionKind != "" {
		t.Fatalf("disabled toggle should wait manually: %+v", gates[0])
	}
	gateHTML := f.web(
		t,
		"GET",
		fmt.Sprintf("/deployments/%d/artifact-gates", deployment.ID),
		nil,
		200,
	)
	if !strings.Contains(gateHTML, "Approve and continue") ||
		!strings.Contains(
			gateHTML,
			"requires approval for every Terraform plan",
		) ||
		!strings.Contains(gateHTML, "Reject") ||
		strings.Contains(gateHTML, "Approval skipped: no changes") {
		t.Fatalf(
			"disabled toggle web panel missing manual controls: %s",
			gateHTML,
		)
	}
	f.api(t, "POST", gateAPIPath(deployment.ID)+"/0/reject", map[string]any{
		"revision": gates[0].Revision,
		"sha256":   gates[0].SHA256,
	}, 200)
}

func testNoChangeManualFallbacks(t *testing.T) {
	scenarios := []struct {
		name               string
		planScript         string
		wantEvent          events.Type
		wantClassification string
		wantReason         string
	}{
		{
			name: "changed resource plan",
			planScript: fmt.Sprintf(
				`printf plan > "$DURPDEPLOY_STAGE_DIR/tfplan" && printf '%%s' '%s' > "$DURPDEPLOY_STAGE_DIR/review.json"`,
				tfChangedPlanJSON,
			),
			wantEvent:          events.ArtifactAwaitingApproval,
			wantClassification: artifact.ClassificationChanges,
			wantReason:         artifact.ReasonResourceChangesPresent,
		},
		{
			name: "output-only change plan",
			planScript: fmt.Sprintf(
				`printf plan > "$DURPDEPLOY_STAGE_DIR/tfplan" && printf '%%s' '%s' > "$DURPDEPLOY_STAGE_DIR/review.json"`,
				tfOutputOnlyJSON,
			),
			wantEvent:          events.ArtifactAwaitingApproval,
			wantClassification: artifact.ClassificationChanges,
			wantReason:         artifact.ReasonOutputChangesPresent,
		},
		{
			name: "indeterminate missing flags plan",
			planScript: fmt.Sprintf(
				`printf plan > "$DURPDEPLOY_STAGE_DIR/tfplan" && printf '%%s' '%s' > "$DURPDEPLOY_STAGE_DIR/review.json"`,
				tfIndeterminateJSON,
			),
			wantEvent:          events.ArtifactAwaitingApproval,
			wantClassification: artifact.ClassificationIndeterminate,
			wantReason:         artifact.ReasonMissingStatusFlags,
		},
		{
			name: "OpenTofu without detailed exit code",
			planScript: fmt.Sprintf(
				`printf plan > "$DURPDEPLOY_STAGE_DIR/tfplan" && printf '%%s' '%s' > "$DURPDEPLOY_STAGE_DIR/review.json"`,
				tofuPlanJSON,
			),
			wantEvent:          events.ArtifactAwaitingApproval,
			wantClassification: artifact.ClassificationIndeterminate,
			wantReason:         artifact.ReasonMissingStatusFlags,
		},
		{
			name: "OpenTofu changes with empty counts",
			planScript: fmt.Sprintf(
				`printf plan > "$DURPDEPLOY_STAGE_DIR/tfplan" && printf '%%s' '%s' > "$DURPDEPLOY_STAGE_DIR/review.json"`,
				`{"opentofu_plan_exit_code":2,`+tofuPlanJSON[1:],
			),
			wantEvent:          events.ArtifactAwaitingApproval,
			wantClassification: artifact.ClassificationChanges,
			wantReason:         artifact.ReasonPlanApplyable,
		},
		{
			name: "OpenTofu output-only change with exit code first",
			planScript: fmt.Sprintf(
				`printf plan > "$DURPDEPLOY_STAGE_DIR/tfplan" && printf '%%s' '%s' > "$DURPDEPLOY_STAGE_DIR/review.json"`,
				`{"opentofu_plan_exit_code":2,"output_changes":{"out":{"actions":["update"]}},`+tofuPlanJSON[1:],
			),
			wantEvent:          events.ArtifactAwaitingApproval,
			wantClassification: artifact.ClassificationChanges,
			wantReason:         artifact.ReasonOutputChangesPresent,
		},
		{
			name: "failed producer script",
			planScript: fmt.Sprintf(
				`set -eu
printf plan > "$DURPDEPLOY_STAGE_DIR/tfplan"
printf '%%s' '%s' > "$DURPDEPLOY_STAGE_DIR/review.json"
echo producer-wrote-plan
exit 1`,
				tfNoChangePlanJSON,
			),
			wantEvent: events.DeploymentFailed,
		},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			f := newArtifactE2E(t)
			addPlanApplySteps(t, f, sc.planScript, "echo applied", true)
			release := verificationRelease(t, f, "fallback")
			deployment := verificationDeploy(t, f, release)
			f.completion(t, deployment.ID, sc.wantEvent)

			var gates []pages.ArtifactGateInfo
			if err := json.Unmarshal(
				f.api(t, "GET", gateAPIPath(deployment.ID), nil, 200),
				&gates,
			); err != nil {
				t.Fatal(err)
			}
			if sc.wantEvent == events.DeploymentFailed {
				path := fmt.Sprintf(
					"/api/v1/deployments/%d/logs.txt",
					deployment.ID,
				)
				logs := string(f.api(t, "GET", path, nil, 200))
				if !strings.Contains(logs, "producer-wrote-plan") {
					t.Fatal("producer did not write its plan")
				}
				if len(gates) != 0 {
					t.Fatalf("failed producer created gate: %+v", gates)
				}
				gateHTML := f.web(
					t,
					"GET",
					fmt.Sprintf(
						"/deployments/%d/artifact-gates",
						deployment.ID,
					),
					nil,
					200,
				)
				if strings.Contains(gateHTML, "Approval skipped: no changes") ||
					strings.Contains(gateHTML, "Approve and continue") {
					t.Fatalf(
						"failed producer rendered approval controls: %s",
						gateHTML,
					)
				}
				detailHTML := f.web(
					t,
					"GET",
					fmt.Sprintf("/deployments/%d", deployment.ID),
					nil,
					200,
				)
				if !strings.Contains(
					detailHTML,
					`data-deployment-status="failed"`,
				) {
					t.Fatalf(
						"failed producer deployment page missing failed status: %s",
						detailHTML,
					)
				}
				return
			}
			if len(gates) != 1 || gates[0].Status != "awaiting" ||
				!gates[0].SkipApprovalWhenNoChanges ||
				gates[0].NoChangeClassification != sc.wantClassification ||
				gates[0].ClassificationReason != sc.wantReason ||
				gates[0].DecisionKind != "" {
				t.Fatalf("unexpected fallback gate: %+v", gates)
			}
			gateHTML := f.web(
				t,
				"GET",
				fmt.Sprintf("/deployments/%d/artifact-gates", deployment.ID),
				nil,
				200,
			)
			if sc.wantReason == artifact.ReasonMissingStatusFlags &&
				!strings.Contains(gateHTML, "status fields") {
				t.Fatal("missing explanation of incomplete plan status")
			}
			if !strings.Contains(gateHTML, "Approve and continue") ||
				!strings.Contains(gateHTML, sc.wantReason) ||
				!strings.Contains(gateHTML, "Reject") ||
				strings.Contains(gateHTML, "Approval skipped: no changes") {
				t.Fatalf(
					"manual fallback web panel missing approval controls: %s",
					gateHTML,
				)
			}
			f.api(
				t,
				"POST",
				gateAPIPath(deployment.ID)+"/0/reject",
				map[string]any{
					"revision": gates[0].Revision,
					"sha256":   gates[0].SHA256,
				},
				200,
			)
		})
	}
}

func testNoChangeCancelDuringCleanup(t *testing.T) {
	kind := os.Getenv("DURPDEPLOY_CONTAINER_RUNTIME")
	if kind == "" {
		kind = "docker"
		if _, err := exec.LookPath("podman"); err == nil {
			kind = "podman"
		}
		t.Setenv("DURPDEPLOY_CONTAINER_RUNTIME", kind)
	}
	binary, err := exec.LookPath(kind)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{
		IP: net.IPv4(127, 0, 0, 1),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	dir := t.TempDir()
	armed := filepath.Join(dir, "armed")
	if err := os.WriteFile(armed, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_GATE_CLEANUP_BINARY", binary)
	t.Setenv("TEST_GATE_CLEANUP_ADDRESS", listener.Addr().String())
	t.Setenv("TEST_GATE_CLEANUP_ARMED", armed)
	wrapper := filepath.Join(dir, "runtime")
	if err := os.WriteFile(wrapper, []byte(`#!/bin/bash
set -eu
previous=''
for argument in "$@"; do
  if [[ "$previous" == volume && "$argument" == rm && -f "$TEST_GATE_CLEANUP_ARMED" ]]; then
    rm "$TEST_GATE_CLEANUP_ARMED"
    address="$TEST_GATE_CLEANUP_ADDRESS"
    exec 3<>"/dev/tcp/${address%:*}/${address##*:}"
    printf 'cleanup\n' >&3
    read -r release <&3
    exec 3>&-
  fi
  previous="$argument"
done
exec "$TEST_GATE_CLEANUP_BINARY" "$@"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	f := newArtifactE2E(t, wrapper)
	planScript := fmt.Sprintf(
		`printf plan > "$DURPDEPLOY_STAGE_DIR/tfplan" && printf '%%s' '%s' > "$DURPDEPLOY_STAGE_DIR/review.json"`,
		tfNoChangePlanJSON,
	)
	addPlanApplySteps(t, f, planScript, "echo should-never-apply", true)
	deployment := verificationDeploy(
		t,
		f,
		verificationRelease(t, f, "cancel-cleanup"),
	)

	if err := listener.SetDeadline(time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.AcceptTCP()
	if err != nil {
		t.Fatalf("wait for cleanup handshake: %v", err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			_, _ = io.WriteString(conn, "continue\n")
			_ = conn.Close()
		})
	}
	t.Cleanup(release)
	if err := conn.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if signal, err := bufio.NewReader(conn).ReadString('\n'); err != nil ||
		signal != "cleanup\n" {
		t.Fatalf("cleanup signal=%q err=%v", signal, err)
	}

	// Cancel while still in publishing_artifact cleanup.
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/cancel", deployment.ID),
		nil,
		200,
	)
	release()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var state struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(
			f.api(t, "GET", fmt.Sprintf("/api/v1/deployments/%d", deployment.ID), nil, 200),
			&state,
		); err != nil {
			t.Fatal(err)
		}
		if state.Status == "cancelled" {
			break
		}
		if state.Status == "succeeded" || state.Status == "failed" {
			t.Fatalf(
				"unexpected terminal status after cancel during cleanup: %s",
				state.Status,
			)
		}
		if time.Now().After(deadline) {
			t.Fatalf(
				"timed out waiting for cancelled status; last=%s",
				state.Status,
			)
		}
		time.Sleep(100 * time.Millisecond)
	}

	logs := string(f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/deployments/%d/logs.txt", deployment.ID),
		nil,
		200,
	))
	if strings.Contains(logs, "should-never-apply") {
		t.Fatalf("cancelled deployment ran continuation: %s", logs)
	}
}

func testNoChangeRestartRecovery(t *testing.T) {
	// Start with disabled toggle so the gate pauses cleanly in
	// awaiting_artifact_approval, then flip the snapshotted step row to
	// simulate a crash right after PauseArtifactGate before auto-approval ran.
	f := newArtifactE2E(t)
	planScript := fmt.Sprintf(
		`printf 'recovered-plan-bytes' > "$DURPDEPLOY_STAGE_DIR/tfplan" && printf '%%s' '%s' > "$DURPDEPLOY_STAGE_DIR/review.json"`,
		tfNoChangePlanJSON,
	)
	applyScript := `set -eu
test "$(cat "$DURPDEPLOY_APPROVED_DIR/tfplan")" = recovered-plan-bytes
echo recovered-continuation-ran`
	addPlanApplySteps(t, f, planScript, applyScript, false)
	deployment := verificationDeploy(t, f, verificationRelease(t, f, "recover"))
	f.completion(t, deployment.ID, events.ArtifactAwaitingApproval)

	if _, err := f.h.repo.DB.ExecContext(
		t.Context(),
		`UPDATE deployment_steps SET skip_approval_when_no_changes = 1 WHERE deployment_id = ? AND step_index = 0`,
		deployment.ID,
	); err != nil {
		t.Fatal(err)
	}

	// Trigger concurrent recovery calls; exactly one continuation must run.
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := f.h.runner.RecoverAutoApproveArtifactGates(t.Context()); err != nil {
				t.Errorf("recovery error: %v", err)
			}
		}()
	}
	wg.Wait()
	f.completion(t, deployment.ID, events.DeploymentSucceeded)

	logs := string(f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/deployments/%d/logs.txt", deployment.ID),
		nil,
		200,
	))
	if count := strings.Count(logs, "recovered-continuation-ran"); count != 1 {
		t.Fatalf("continuation ran %d times, want 1; logs=%s", count, logs)
	}
}

func testNoChangeGitImportExport(t *testing.T) {
	f, _, remote := gitStepsAPI(t)
	f.expect(t, "POST", "/steps", map[string]any{
		"name":                          "Plan",
		"interpreter":                   "bash",
		"script_body":                   "echo plan\n",
		"container_image":               gitStepsImage,
		"approval_artifact_path":        "tfplan",
		"approval_review_path":          "review.json",
		"approval_review_format":        "terraform",
		"skip_approval_when_no_changes": true,
	}, 201, nil)
	f.expect(t, "POST", "/steps", map[string]any{
		"name":            "Apply",
		"interpreter":     "bash",
		"script_body":     "echo apply\n",
		"container_image": gitStepsImage,
	}, 201, nil)

	exportResp := f.request(t, "GET", "/steps/git-export", nil)
	if exportResp.Code != 200 {
		t.Fatalf(
			"git export status=%d body=%s",
			exportResp.Code,
			exportResp.Body,
		)
	}
	archive := exportedGitFiles(t, exportResp.Body.Bytes())
	manifest := archive[".durpdeploy/steps.yaml"]
	if !strings.Contains(manifest, "skip_approval_when_no_changes: true") {
		t.Fatalf("git export manifest missing toggle:\n%s", manifest)
	}

	// Import into a second project via Git source and verify the toggle imports.
	target, _, _ := gitStepsAPI(t)
	exportedSHA := remote.Commit(t, archive)
	target.expect(t, "PUT", "/steps/git-source", gitsteps.Source{
		RepositoryURL: remote.URL,
		Branch:        "main",
	}, 204, nil)
	preview := target.awaitPreview(t, exportedSHA)
	if len(preview.Changes) != 2 {
		t.Fatalf("expected 2 changes in Git import preview, got %+v", preview)
	}
	target.expect(t, "POST", "/steps/git-import", gitStepsInput{
		Preview: preview.Preview,
		Confirm: preview.Confirm,
	}, 200, nil)

	var imported struct {
		Items []struct {
			Name                      string `json:"name"`
			SkipApprovalWhenNoChanges bool   `json:"skip_approval_when_no_changes"`
		} `json:"items"`
	}
	if err := json.Unmarshal(
		target.request(t, "GET", "/steps", nil).Body.Bytes(),
		&imported,
	); err != nil || len(imported.Items) != 2 ||
		!imported.Items[0].SkipApprovalWhenNoChanges ||
		imported.Items[1].SkipApprovalWhenNoChanges {
		t.Fatalf("imported steps=%+v err=%v", imported, err)
	}
}
