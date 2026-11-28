package pages

import (
	"database/sql"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/verification"
)

func TestDeploymentLogPanelsKeepVerificationSeparate(t *testing.T) {
	name := sql.NullString{String: verification.LogStepName, Valid: true}
	view := deploymentLogPanels(
		true,
		db.Release{StepsJson: `[{"name":"Post-deployment verification"}]`},
		db.Deployment{Status: "succeeded"},
		[]db.DeploymentLog{
			{
				ID:        1,
				StepName:  name,
				StepIndex: sql.NullInt64{Valid: true},
				Line:      "user step",
			},
			{ID: 2, StepName: name, Line: "Verification started"},
		},
	)
	step, messages := view.Panels[0].Logs, view.Panels[1].Logs
	if len(step) != 1 || step[0].ID != 1 ||
		len(messages) != 1 || messages[0].ID != 2 {
		t.Fatalf("verification output must stay separate: %+v", view.Panels)
	}
}

func TestDeploymentLogPanelsKeepAmbiguousLegacyOutputSeparate(t *testing.T) {
	view := deploymentLogPanels(
		false,
		db.Release{
			StepsJson: `[
				{"name":"duplicate","sort_order":"ignored"},
				{"name":"duplicate","sort_order":999999999999999999999999},
				{"name":"unique"}
			]`,
		},
		db.Deployment{Status: "failed"},
		[]db.DeploymentLog{
			{
				ID:       3,
				StepName: sql.NullString{String: "duplicate", Valid: true},
				Line:     "ambiguous",
			},
			{
				ID: 2,
				StepName: sql.NullString{
					String: "unique @ agent-1",
					Valid:  true,
				},
				Line: "legacy",
			},
			{
				ID:        1,
				StepIndex: sql.NullInt64{Int64: 1, Valid: true},
				Line:      "indexed",
				StepState: sql.NullString{String: "failed", Valid: true},
			},
		},
	)
	if len(view.Panels) != 4 || view.LastID != 3 ||
		view.Panels[0].State != "unknown" ||
		view.Panels[1].State != "failed" || view.Panels[1].Logs[0].Line != "indexed" ||
		view.Panels[2].State != "unknown" || view.Panels[2].Logs[0].Line != "legacy" ||
		view.Panels[3].Logs[0].Line != "ambiguous" {
		t.Fatalf("legacy/indexed grouping=%+v", view)
	}
}

func TestQueuedCancellationPanelsUseTrustedLifecycleReason(t *testing.T) {
	for _, scenario := range []struct {
		state, line, want string
	}{
		{"cancelled", repository.QueuedCancellationLogLine, "not_run_queued"},
		{"", repository.QueuedCancellationLogLine, "unknown"},
		{"cancelled", "Cancelled during execution.", "cancelled"},
		{"running", repository.QueuedCancellationLogLine, "unknown"},
	} {
		view := deploymentLogPanels(
			false,
			db.Release{StepsJson: `[{"name":"queued"}]`},
			db.Deployment{Status: "cancelled"},
			[]db.DeploymentLog{
				{
					ID:        1,
					StepIndex: sql.NullInt64{Valid: true},
					Line:      scenario.line,
					StepState: sql.NullString{
						String: scenario.state,
						Valid:  scenario.state != "",
					},
				},
			},
		)
		if view.Panels[0].State != scenario.want {
			t.Fatalf(
				"state=%q line=%q panel=%+v",
				scenario.state,
				scenario.line,
				view.Panels[0],
			)
		}
	}
}

func TestQueuedCancellationHistoricalPageKeepsReasonWithoutOutput(
	t *testing.T,
) {
	ctx := WithLogHistory(t.Context(), repository.LogPage{Before: 1},
		[]db.ListDeploymentLogStateMetadataRow{{
			ID: 3, StepIndex: sql.NullInt64{Valid: true},
			StepState: sql.NullString{String: "cancelled", Valid: true},
			Line:      repository.QueuedCancellationLogLine,
		}}, false)
	view := deploymentPageLogView(ctx,
		db.Release{StepsJson: `[{"name":"queued"}]`},
		db.Deployment{Status: "cancelled"}, nil)
	panel := view.Panels[0]
	empty := deploymentStepEmptyMessage(panel.State)
	if panel.State != "not_run_queued" || len(panel.Logs) != 0 ||
		!view.Historical ||
		empty != "No output exists because this step never started." {
		t.Fatalf("historical cancellation panel=%+v", panel)
	}
}

func TestDeploymentLogPanelsRetainQuietActiveStep(t *testing.T) {
	view := deploymentLogPanels(
		false,
		db.Release{StepsJson: `[{"name":"quiet"}]`},
		db.Deployment{Status: "running"},
		[]db.DeploymentLog{
			{
				ID:        1,
				StepIndex: sql.NullInt64{Valid: true},
				StepState: sql.NullString{String: "running", Valid: true},
			},
		},
	)
	if view.Panels[0].Open ||
		deploymentActiveStepLabel(
			view,
			"running",
		) != "Running: Step 1 — quiet" {
		t.Fatalf("quiet active panel=%+v", view)
	}
}

func TestDeploymentProgressLabels(t *testing.T) {
	for _, test := range []struct{ status, state, want string }{
		{"running", "pending", "Waiting for the first step update"},
		{"running", "succeeded", "Waiting for the next step update"},
		{"running", "unknown", "Deployment running — waiting for step status"},
		{"succeeded", "running", "Deployment succeeded"},
		{"failed", "waiting", "Deployment failed"},
	} {
		view := deploymentLogView{
			Panels: []deploymentLogPanel{
				{Index: 0, Name: "Step", State: test.state},
			},
		}
		if got := deploymentActiveStepLabel(
			view,
			test.status,
		); got != test.want {
			t.Errorf(
				"%s/%s: got %q, want %q",
				test.status,
				test.state,
				got,
				test.want,
			)
		}
	}
}

func TestDeploymentLogPanelsStartCollapsed(t *testing.T) {
	for _, state := range []string{
		"pending", "running", "waiting", "failed", "succeeded",
		"cancelled", "not_run", "unknown",
	} {
		t.Run(state, func(t *testing.T) {
			status := state
			if state == "waiting" {
				status = "running"
			}
			view := deploymentLogPanels(
				false,
				db.Release{StepsJson: `[{"name":"Step"}]`},
				db.Deployment{Status: status},
				[]db.DeploymentLog{{
					ID:        1,
					StepIndex: sql.NullInt64{Valid: true},
					StepState: sql.NullString{String: state, Valid: true},
					Line:      "retained output",
				}},
			)
			panel := view.Panels[0]
			if panel.Open || panel.State != state ||
				len(
					panel.Logs,
				) != 1 || panel.Logs[0].Line != "retained output" {
				t.Fatalf("initial step panel=%+v", panel)
			}
		})
	}
}

func TestDeploymentLogPanelsPreserveLegacyUserStepWithoutVerification(
	t *testing.T,
) {
	view := deploymentLogPanels(false,
		db.Release{StepsJson: `[{"name":"Post-deployment verification"}]`},
		db.Deployment{Status: "succeeded"},
		[]db.DeploymentLog{
			{
				ID: 1,
				StepName: sql.NullString{
					String: verification.LogStepName,
					Valid:  true,
				},
				Line: "legacy user step output",
			},
		},
	)
	if len(view.Panels[0].Logs) != 1 || len(view.Panels[1].Logs) != 0 ||
		view.VerificationLogName != "" {
		t.Fatalf("legacy output was moved away from its step: %+v", view)
	}
}
