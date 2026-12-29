package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/handler"
)

// CheckReleaseGit fetches outside the release transaction. Only the preview
// can survive a failed release. The locked import rechecks the source and SHA.
func (h *StepHandler) CheckReleaseGit(
	ctx context.Context, projectID int64,
) (handler.ReleaseGitRevision, error) {
	var revision handler.ReleaseGitRevision
	row, err := h.repo.Queries.GetProjectGitSteps(ctx, projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return revision, nil
	}
	if err != nil {
		return revision, err
	}
	revision.Generation = row.Generation
	// Workload approvals belong to the combined ArgoCD review.
	if row.AppliedArgocdSnapshot != "" || row.PendingArgocdSnapshot != "" {
		return revision, nil
	}
	// An established runbook-only source does not own deployment steps.
	if row.AppliedStepsRevision == "" && row.PendingSteps == "" &&
		row.RunbooksCheckedSha != "" &&
		(row.PendingRunbooks != "" || row.AppliedRunbooksSha != "") {
		return revision, nil
	}
	select {
	case gitFetchSlots <- struct{}{}:
		defer func() { <-gitFetchSlots }()
	case <-ctx.Done():
		return revision, ctx.Err()
	}
	// Reload the applied commit if the local edits need a reviewable diff.
	restore := false
	if row.PendingSha == "" && row.AppliedSha != "" {
		restore, err = gitStepsDrifted(ctx, h.repo.Queries, row)
		if err != nil {
			return revision, err
		}
	}
	result, err := h.fetchAndSaveGitCheck(ctx, row, row.NextCheckAt, restore)
	if errors.Is(err, errStaleStepPreview) {
		return revision, releaseGitImportErr{
			sentinel: handler.ErrReleaseGitImportConflict, err: err,
		}
	}
	if err != nil {
		return revision, err
	}
	if result.LastError != "" {
		return revision, releaseGitImportErr{
			sentinel: handler.ErrReleaseGitImportConflict,
			err: errors.New(
				"cannot load the latest Git steps. Check Git status and retry",
			),
		}
	}
	if result.PendingArgocdSnapshot != "" ||
		(result.PendingSteps == "" && row.AppliedStepsRevision == "") {
		return revision, nil
	}
	// The poller records the branch tip even if there is no runbook manifest.
	revision.SHA = result.RunbooksCheckedSha
	return revision, nil
}

func needsReleaseGitApproval(
	row db.ProjectGitStep, preview gitStepsResult, drifted bool,
) bool {
	if drifted || preview.ArgoCD != nil || row.AppliedArgocdSnapshot != "" {
		return true
	}
	local := row.AppliedStepsRevision == "" || !appliedSourceMatches(row)
	if local && preview.RequiresConfirmation {
		return true
	}
	for _, change := range preview.Changes {
		if change.Action == "remove" || (local && change.Action == "reorder") {
			return true
		}
	}
	return false
}

func (h *StepHandler) applyReleaseGitSteps(
	ctx context.Context, q *db.Queries, projectID int64,
	checked handler.ReleaseGitRevision,
) (gitStepsResult, bool, error) {
	row, err := q.GetProjectGitSteps(ctx, projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return gitStepsResult{}, false, errStaleStepPreview
	}
	if err != nil {
		return gitStepsResult{}, false, err
	}
	if row.Generation != checked.Generation ||
		row.RunbooksCheckedSha != checked.SHA || row.LastError != "" ||
		row.PendingArgocdSnapshot != "" || row.AppliedArgocdSnapshot != "" {
		return gitStepsResult{}, false, errStaleStepPreview
	}
	drifted, err := gitStepsDrifted(ctx, q, row)
	if err != nil {
		return gitStepsResult{}, false, err
	}
	if row.PendingSha == "" && row.AppliedSha == checked.SHA &&
		appliedSourceMatches(row) {
		if drifted {
			// A concurrent edit may have landed after the check.
			return gitStepsResult{}, false, errStaleStepPreview
		}
		var source gitsteps.Source
		if err := json.Unmarshal([]byte(row.AppliedSourceJson), &source); err != nil {
			return gitStepsResult{}, false, err
		}
		return gitStepsResult{
			RepositoryURL: source.RepositoryURL, CommitSHA: row.AppliedSha,
		}, false, nil
	}
	if row.PendingSha != checked.SHA || row.PendingSteps == "" {
		return gitStepsResult{}, false, errStaleStepPreview
	}
	plan, err := h.gitPlanFromSource(ctx, q, row, true)
	if err != nil {
		return gitStepsResult{}, false, err
	}
	if needsReleaseGitApproval(row, plan.result, drifted) {
		return gitStepsResult{}, false, errConfirmStepImport
	}
	result, err := h.applyGitPlanInTx(ctx, q, row, plan)
	return result, err == nil, err
}
