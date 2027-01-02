package pages

import (
	"context"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

type logHistoryKey struct{}
type stepSelectionKey struct{}
type lazyStepLogsKey struct{}

// WithLazyStepLogs enables per-step on-demand loading on deployment detail.
func WithLazyStepLogs(ctx context.Context) context.Context {
	return context.WithValue(ctx, lazyStepLogsKey{}, true)
}

func lazyStepLogs(ctx context.Context) bool {
	enabled, _ := ctx.Value(lazyStepLogsKey{}).(bool)
	return enabled
}

type logHistory struct {
	Page            repository.LogPage
	States          []db.ListDeploymentLogStateMetadataRow
	HasVerification bool
}

func WithStepSelection(
	ctx context.Context,
	selection repository.FrozenStepSelection,
) context.Context {
	return context.WithValue(ctx, stepSelectionKey{}, selection)
}

func deploymentStepSelection(
	ctx context.Context,
) (repository.FrozenStepSelection, bool) {
	selection, ok := ctx.Value(stepSelectionKey{}).(repository.FrozenStepSelection)
	return selection, ok
}

func WithLogHistory(
	ctx context.Context,
	page repository.LogPage,
	states []db.ListDeploymentLogStateMetadataRow,
	hasVerification bool,
) context.Context {
	return context.WithValue(ctx, logHistoryKey{}, logHistory{
		Page: page, States: states, HasVerification: hasVerification,
	})
}

func logHistoryPage(ctx context.Context) repository.LogPage {
	history, _ := ctx.Value(logHistoryKey{}).(logHistory)
	return history.Page
}

func deploymentPageLogView(
	ctx context.Context,
	release db.Release,
	deployment db.Deployment,
	logs []db.DeploymentLog,
) deploymentLogView {
	excluded := excludedStepIndexSet(ctx)
	history, ok := ctx.Value(logHistoryKey{}).(logHistory)
	if !ok {
		view := deploymentLogPanelsWithSelection(
			false, release, deployment, logs, excluded,
		)
		applyRetryStepStates(ctx, &view)
		return view
	}
	visible := make(map[int64]bool, len(logs))
	combined := append([]db.DeploymentLog(nil), logs...)
	for _, row := range logs {
		visible[row.ID] = true
	}
	for _, state := range history.States {
		if !visible[state.ID] {
			combined = append(combined, db.DeploymentLog{
				ID: state.ID, StepIndex: state.StepIndex,
				StepName: state.StepName, StepState: state.StepState,
				Line: state.Line,
			})
		}
	}
	view := deploymentLogPanelsWithSelection(
		history.HasVerification,
		release,
		deployment,
		combined,
		excluded,
	)
	for i := range view.Panels {
		panel := &view.Panels[i]
		rows := panel.Logs[:0]
		for _, row := range panel.Logs {
			if visible[row.ID] {
				rows = append(rows, row)
			}
		}
		panel.Logs = rows
	}
	view.DeploymentID = deployment.ID
	view.LazySteps = lazyStepLogs(ctx) && history.Page.Before == 0
	view.LastID = history.Page.LastID
	view.Historical = history.Page.Before != 0
	view.OlderBefore = history.Page.NextBefore
	view.Limit = history.Page.Limit
	view.ByteLimit = history.Page.ByteLimit
	applyRetryStepStates(ctx, &view)
	return view
}

func applyRetryStepStates(ctx context.Context, view *deploymentLogView) {
	retryView := deploymentStepRetryFromContext(ctx)
	for i := range view.Panels {
		panel := &view.Panels[i]
		if panel.Index < 0 {
			continue
		}
		step, ok := retryView.stepRow(panel.Index)
		if ok && step.SkipReason == repository.StepSkipOutsideRetry {
			panel.State = repository.StepSkipOutsideRetry
		}
	}
}
