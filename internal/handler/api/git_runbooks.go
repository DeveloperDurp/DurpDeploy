package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/repository"
)

// swagger:model GitRunbookApproval
type gitRunbookApproval struct {
	PreviewToken    string `json:"preview_token"`
	ConfirmAdoption bool   `json:"confirm_adoption,omitempty"`
	ConfirmDeletion bool   `json:"confirm_deletion,omitempty"`
}

// swagger:model GitRunbookChange
type gitRunbookChange struct {
	Name   string `json:"name"`
	Action string `json:"action"`
	Diff   string `json:"diff"`
}

// swagger:model GitRunbookPreview
type gitRunbookPreview struct {
	Source           gitsteps.Source    `json:"source"`
	PendingSHA       string             `json:"pending_sha,omitempty"`
	AppliedSHA       string             `json:"applied_sha,omitempty"`
	LastError        string             `json:"last_error,omitempty"`
	PreviewToken     string             `json:"preview_token,omitempty"`
	Changes          []gitRunbookChange `json:"changes"`
	RequiresAdoption bool               `json:"requires_adoption"`
	RequiresDeletion bool               `json:"requires_deletion"`
}

var errGitRunbookConflict = errors.New("cannot apply Git runbooks")

func bookConflict(message string) error {
	return fmt.Errorf("%w: %s", errGitRunbookConflict, message)
}

// swagger:route GET /projects/{id}/runbooks/git-preview runbooks previewGitRunbooks
// Read the staged Git runbooks, schedules and approval token.
//
// Responses:
// 200: body:GitRunbookPreview
// 403: body:ForbiddenError
// 404: body:NotFoundError
// 409: body:ConflictError
func (h *StepHandler) PreviewGitRunbooks(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, ok := requireExistingProject(w, r, h.repo)
	if !ok {
		return
	}
	if !auth.CanAuthor(r.Context()) {
		RespondError(w, 403, "Project author required")
		return
	}
	result, err := h.gitRunbookPreview(r.Context(), id)
	writeGitRunbooks(w, result, err)
}

// swagger:route POST /projects/{id}/runbooks/git-import runbooks importGitRunbooks
// Approve the staged runbook revision independently of deployment steps.
//
// Responses:
// 200: body:GitRunbookPreview
// 400: body:BadRequestError
// 403: body:ForbiddenError
// 404: body:NotFoundError
// 409: body:ConflictError
func (h *StepHandler) ImportGitRunbooks(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, ok := requireExistingProject(w, r, h.repo)
	if !ok {
		return
	}
	var input gitRunbookApproval
	if !readJSONBool(w, r, &input) {
		return
	}
	result, err := h.importGitRunbooks(r.Context(), id, input)
	writeGitRunbooks(w, result, err)
}

func writeGitRunbooks(w http.ResponseWriter, p gitRunbookPreview, err error) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case err == nil:
		RespondJSON(w, 200, p)
	case errors.Is(err, errGitRunbookConflict),
		errors.Is(err, repository.ErrRunbookHasActiveExecution):
		RespondError(w, 409, err.Error())
	case errors.Is(err, sql.ErrNoRows):
		RespondError(w, 404, "Git source not configured")
	default:
		RespondError(w, 500, "Cannot process Git runbooks")
	}
}

func (h *StepHandler) gitRunbookPreview(
	ctx context.Context,
	id int64,
) (gitRunbookPreview, error) {
	var p gitRunbookPreview
	err := h.repo.WithReadTx(ctx, func(q *db.Queries) error {
		var err error
		p, _, err = h.planGitRunbooks(ctx, q, id, true)
		return err
	})
	return p, err
}

func (h *StepHandler) importGitRunbooks(
	ctx context.Context,
	id int64,
	input gitRunbookApproval,
) (gitRunbookPreview, error) {
	var p gitRunbookPreview
	err := h.repo.WithProjectStepApprovalTx(ctx, id, func(q *db.Queries) error {
		preview, changes, err := h.planGitRunbooks(ctx, q, id, false)
		if err != nil {
			return err
		}
		switch {
		case preview.PreviewToken == "" || input.PreviewToken != preview.PreviewToken:
			return bookConflict("refresh the preview before approving")
		case preview.RequiresAdoption && !input.ConfirmAdoption:
			return bookConflict("confirm adoption of local runbooks")
		case preview.RequiresDeletion && !input.ConfirmDeletion:
			return bookConflict("confirm runbook deletion")
		}
		tx := *h.repo
		tx.Queries = q
		if err := applyGitRunbooks(ctx, &tx, id, preview, changes); err != nil {
			return err
		}
		p = gitRunbookPreview{
			Source:     preview.Source,
			AppliedSHA: preview.PendingSHA,
			Changes:    []gitRunbookChange{},
		}
		return q.ApplyGitRunbooks(ctx, id)
	})
	return p, err
}

func (h *StepHandler) planGitRunbooks(
	ctx context.Context,
	q *db.Queries,
	id int64,
	diff bool,
) (gitRunbookPreview, []bookUpdate, error) {
	p := gitRunbookPreview{Changes: []gitRunbookChange{}}
	row, err := q.GetProjectGitSteps(ctx, id)
	if err != nil {
		return p, nil, err
	}
	if err = json.Unmarshal([]byte(row.SourceJson), &p.Source); err != nil {
		return p, nil, err
	}
	p.AppliedSHA = row.AppliedRunbooksSha
	p.LastError = row.RunbooksError
	if row.LastError != "" {
		p.LastError = "Git check failed. Review the project Git source."
	}
	if row.PendingRunbooks == "" {
		return p, nil, nil
	}
	p.PendingSHA = row.RunbooksCheckedSha
	var desired []gitsteps.Runbook
	if err = json.Unmarshal([]byte(row.PendingRunbooks), &desired); err != nil ||
		desired == nil ||
		p.PendingSHA == "" {
		return p, nil, bookConflict("invalid staged revision")
	}
	tx := *h.repo
	tx.Queries = q
	changes, err := planBookUpdates(ctx, &tx, id, desired, &p, diff)
	if err != nil {
		return p, nil, err
	}
	token, err := json.Marshal(
		[]any{id, row.Generation, p.PendingSHA, p.AppliedSHA, changes},
	)
	if err != nil {
		return p, nil, err
	}
	p.PreviewToken = gitsteps.Revision(token)
	return p, changes, nil
}
