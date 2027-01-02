package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"durpdeploy/internal/db"
	"durpdeploy/internal/httpstream"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/verification"
)

type deploymentLogPanel struct {
	Index       int                  `json:"index"`
	Name        string               `json:"name"`
	Kind        string               `json:"kind"`
	State       string               `json:"state"`
	Open        bool                 `json:"-"`
	OlderBefore string               `json:"olderBefore"`
	Live        []httpstream.StepLog `json:"live"`
	Logs        []db.DeploymentLog   `json:"-"`
}

type deploymentLogView struct {
	DeploymentID           int64                `json:"deploymentID,string"`
	LazySteps              bool                 `json:"lazySteps"`
	Panels                 []deploymentLogPanel `json:"panels"`
	LastID                 int64                `json:"lastID,string"`
	Historical             bool                 `json:"historical"`
	OlderBefore            int64                `json:"olderBefore,string"`
	Limit                  int64                `json:"limit"`
	ByteLimit              int                  `json:"byteLimit"`
	QueuedCancellationLine string               `json:"queuedCancellationLine"`
	VerificationLogName    string               `json:"verificationLogName"`
}

func excludedStepIndexSet(ctx context.Context) map[int]bool {
	selection, ok := deploymentStepSelection(ctx)
	if !ok || len(selection.ExcludedIndices) == 0 {
		return nil
	}
	out := make(map[int]bool, len(selection.ExcludedIndices))
	for _, idx := range selection.ExcludedIndices {
		out[idx] = true
	}
	return out
}

func deploymentLogPanels(
	hasVerification bool,
	release db.Release,
	deployment db.Deployment,
	logs []db.DeploymentLog,
) deploymentLogView {
	return deploymentLogPanelsWithSelection(
		hasVerification, release, deployment, logs, nil,
	)
}

func deploymentLogPanelsWithSelection(
	hasVerification bool,
	release db.Release,
	deployment db.Deployment,
	logs []db.DeploymentLog,
	excluded map[int]bool,
) deploymentLogView {
	steps := parseReleaseSteps(release.StepsJson)
	view := deploymentLogView{
		DeploymentID:           deployment.ID,
		Panels:                 make([]deploymentLogPanel, len(steps)+1),
		Limit:                  repository.LogPageLimit,
		ByteLimit:              repository.LogPageByteLimit,
		QueuedCancellationLine: repository.QueuedCancellationLogLine,
	}
	if hasVerification {
		view.VerificationLogName = verification.LogStepName
	}
	for index, step := range steps {
		state := "pending"
		if excluded[index] {
			state = "skipped"
		}
		view.Panels[index] = deploymentLogPanel{
			Index:       index,
			Name:        step.Name,
			Kind:        step.Kind,
			State:       state,
			OlderBefore: "0",
			Live:        []httpstream.StepLog{},
		}
	}
	view.Panels[len(steps)] = deploymentLogPanel{
		Index:       -1,
		Name:        "Deployment messages",
		State:       "unknown",
		Open:        true,
		OlderBefore: "0",
		Live:        []httpstream.StepLog{},
	}
	ordered := append([]db.DeploymentLog(nil), logs...)
	sort.Slice(
		ordered,
		func(i, j int) bool { return ordered[i].ID < ordered[j].ID },
	)
	for _, log := range ordered {
		position := deploymentLogPanelIndex(
			steps,
			log,
			view.VerificationLogName,
		)
		appendDeploymentLog(&view.Panels[position], log)
		if log.ID > view.LastID {
			view.LastID = log.ID
		}
	}
	if isTerminalStatus(deployment.Status) ||
		deployment.Status == "cleanup_unconfirmed" {
		for index := range steps {
			panel := &view.Panels[index]
			switch panel.State {
			case "running", "waiting", "pending":
				panel.State = "unknown"
			}
		}
	}
	return view
}

func deploymentLogPanelIndex(
	steps []ReleaseStep,
	log db.DeploymentLog,
	verificationLogName string,
) int {
	if log.StepIndex.Valid && log.StepIndex.Int64 < int64(len(steps)) &&
		log.StepIndex.Int64 >= 0 {
		return int(log.StepIndex.Int64)
	}
	messagesIndex := len(steps)
	if !log.StepName.Valid ||
		(verificationLogName != "" && log.StepName.String == verificationLogName) {
		return messagesIndex
	}
	// Legacy rows are grouped by name only when the match is unambiguous.
	match := messagesIndex
	for index, step := range steps {
		if log.StepName.String == step.Name ||
			strings.HasPrefix(log.StepName.String, step.Name+" @ ") {
			if match != messagesIndex {
				return messagesIndex
			}
			match = index
		}
	}
	return match
}

func appendDeploymentLog(panel *deploymentLogPanel, log db.DeploymentLog) {
	panel.Logs = append(panel.Logs, log)
	if log.StepState.Valid {
		panel.State = log.StepState.String
		if panel.State == "cancelled" &&
			log.Line == repository.QueuedCancellationLogLine {
			panel.State = "not_run_queued"
		}
	} else if panel.State == "pending" {
		panel.State = "unknown"
	}
}

func logStepKinds(steps []ReleaseStep) string {
	kinds := make([]string, len(steps))
	for i, step := range steps {
		kinds[i] = step.Kind
	}
	data, _ := json.Marshal(kinds)
	return string(data)
}

func logStepKind(steps []ReleaseStep, log db.DeploymentLog) string {
	if log.StepIndex.Valid && log.StepIndex.Int64 >= 0 &&
		log.StepIndex.Int64 < int64(len(steps)) {
		return steps[log.StepIndex.Int64].Kind
	}
	return ""
}

func deploymentActiveStepLabel(view deploymentLogView, status string) string {
	if isTerminalStatus(status) || status == "cleanup_unconfirmed" {
		return "Deployment " + strings.ReplaceAll(status, "_", " ")
	}
	switch status {
	case "queued", "publishing_artifact", "awaiting_artifact_approval":
		return strings.ReplaceAll(status, "_", " ")
	}
	for _, panel := range view.Panels {
		if panel.Index >= 0 &&
			(panel.State == "running" || panel.State == "waiting") {
			return fmt.Sprintf(
				"%s: Step %d — %s",
				deploymentStepStateLabel(panel.State),
				panel.Index+1,
				panel.Name,
			)
		}
	}
	if status == "running" {
		pending, succeeded, count := true, false, 0
		for _, panel := range view.Panels {
			if panel.Index < 0 || panel.State == "skipped" {
				continue
			}
			count++
			pending = pending && panel.State == "pending"
			succeeded = succeeded || panel.State == "succeeded"
		}
		if count > 0 && pending {
			return "Waiting for the first step update"
		}
		if succeeded {
			return "Waiting for the next step update"
		}
		return "Deployment running — waiting for step status"
	}
	return "Waiting to start"
}

func deploymentLogConfig(view deploymentLogView) string {
	data, err := json.Marshal(view)
	if err != nil {
		panic(err)
	} // Only concrete primitive fields are serialized.
	return string(data)
}

func deploymentStepStateLabel(state string) string {
	switch state {
	case "waiting":
		return "Waiting for agents"
	case "running":
		return "Running"
	case "succeeded":
		return "Succeeded"
	case "failed":
		return "Failed"
	case "cancelled":
		return "Cancelled"
	case "not_run":
		return "Not run"
	case "not_run_queued":
		return "Not run: cancelled while queued"
	case "outside_retry":
		return "Skipped (outside retry)"
	case "skipped":
		return "Skipped (excluded)"
	case "unknown":
		return "State unavailable"
	default:
		return "Pending"
	}
}

func deploymentStepEmptyMessage(state string) string {
	switch state {
	case "not_run_queued":
		return "No output exists because this step never started."
	case "outside_retry":
		return "Skipped because this deployment only retried a selected step."
	case "skipped":
		return "Skipped because this step was excluded from this deployment."
	default:
		return "No output yet."
	}
}
