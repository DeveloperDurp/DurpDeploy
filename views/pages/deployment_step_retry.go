package pages

import (
	"context"
	"encoding/json"
	"fmt"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

type deploymentStepRetryKey struct{}

type DeploymentStepRetryView struct {
	Lineage    repository.DeploymentStepRetryLineage
	Steps      []db.DeploymentStep
	RemoteRuns map[int64][]db.ListRemoteStepRunsByDeploymentRow
	StepStates map[int]string
}

func WithDeploymentStepRetry(
	ctx context.Context,
	view DeploymentStepRetryView,
) context.Context {
	return context.WithValue(ctx, deploymentStepRetryKey{}, view)
}

func deploymentStepRetryFromContext(
	ctx context.Context,
) DeploymentStepRetryView {
	if v, ok := ctx.Value(deploymentStepRetryKey{}).(DeploymentStepRetryView); ok {
		return v
	}
	return DeploymentStepRetryView{}
}

func (v DeploymentStepRetryView) stepRow(index int) (db.DeploymentStep, bool) {
	for _, s := range v.Steps {
		if int(s.StepIndex) == index {
			return s, true
		}
	}
	return db.DeploymentStep{}, false
}

func (v DeploymentStepRetryView) stepName(index int64) string {
	for _, s := range v.Steps {
		if s.StepIndex == index {
			return s.Name
		}
	}
	return fmt.Sprintf("Step %d", index+1)
}

func (v DeploymentStepRetryView) activeSlot(
	stepIndex int,
	agentID string,
) int64 {
	if v.Lineage.ActiveSlots == nil {
		return 0
	}
	return v.Lineage.ActiveSlots[repository.StepRetrySlotKey(
		int64(stepIndex), agentID,
	)]
}

func (v DeploymentStepRetryView) stepState(stepIndex int) string {
	if v.StepStates == nil {
		return ""
	}
	return v.StepStates[stepIndex]
}

func (v DeploymentStepRetryView) canRetryLocalStep(
	deployment db.Deployment,
	stepIndex int,
	stepState string,
) bool {
	if deployment.Status != "failed" ||
		deployment.Operation == repository.ArgoSyncOperation ||
		stepIndex < 0 || stepState != "failed" {
		return false
	}
	step, ok := v.stepRow(stepIndex)
	if !ok || step.Included == 0 || step.ExecutionTarget != "local" {
		return false
	}
	return true
}

func (v DeploymentStepRetryView) remoteRunsForStep(
	stepIndex int,
) []db.ListRemoteStepRunsByDeploymentRow {
	if v.RemoteRuns == nil {
		return nil
	}
	return v.RemoteRuns[int64(stepIndex)]
}

func (v DeploymentStepRetryView) isRemoteStep(stepIndex int) bool {
	step, ok := v.stepRow(stepIndex)
	return ok && step.Included != 0 && step.ExecutionTarget == "agent"
}

func (v DeploymentStepRetryView) bannerLabel() string {
	included := 0
	for _, s := range v.Steps {
		if s.Included != 0 {
			included++
		}
	}
	if included > 1 {
		return "Retry"
	}
	return "Single-step retry"
}

func stepRetryAgentVals(agentID string) string {
	raw, _ := json.Marshal(map[string]string{"agent_id": agentID})
	return string(raw)
}
