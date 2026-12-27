package api

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"strings"

	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
)

// swagger:route GET /projects/{id}/runbooks/git-export runbooks exportGitRunbooks
//
// Download current runbooks, schedules and referenced files as a Git-ready ZIP.
//
//	Produces:
//	- application/zip
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: file
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  409: body:ConflictError
//	  500: body:ServerError
func (h *StepHandler) ExportGitRunbooks(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, ok := h.requireGitProjectAdmin(w, r)
	if !ok {
		return
	}
	data, err := h.gitRunbookZIP(r.Context(), id)
	writeGitZIP(w, r, "durpdeploy-runbooks.zip", data, err)
}

func (h *StepHandler) gitRunbookZIP(
	ctx context.Context, projectID int64,
) ([]byte, error) {
	payload, err := h.loadGitRunbookExport(ctx, projectID, false)
	if err != nil {
		return nil, err
	}
	return payload.zip()
}

// swagger:route POST /projects/{id}/runbooks/git-export/push runbooks pushGitRunbooksExport
//
// Push runbooks and schedules to a new branch with an optional merge request.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	201: body:GitExportPushResult
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	409: body:ConflictError
//	502: body:ServerError
func (h *StepHandler) PushGitRunbooks(w http.ResponseWriter, r *http.Request) {
	h.pushGitAPI(w, r, h.pushGitRunbooks)
}

func (h *StepHandler) pushGitRunbooks(
	ctx context.Context, projectID int64, input gitExportPushRequest,
) (gitsteps.PushResult, error) {
	if err := input.Validate(); err != nil {
		return gitsteps.PushResult{}, fmt.Errorf(
			"%w: %w",
			gitsteps.ErrPushInvalid,
			err,
		)
	}
	if input.IncludeArgoCD {
		return gitsteps.PushResult{}, fmt.Errorf(
			"%w: runbook export cannot include ArgoCD",
			gitsteps.ErrPushInvalid,
		)
	}
	if strings.TrimSpace(input.CommitMessage) == "" {
		input.CommitMessage = "Export DurpDeploy runbooks"
	}
	payload, err := h.loadGitRunbookExport(ctx, projectID, true)
	if err != nil {
		return gitsteps.PushResult{}, err
	}
	return h.pushGitPayload(ctx, input, payload)
}

func (h *StepHandler) loadGitRunbookExport(
	ctx context.Context, projectID int64, requireSource bool,
) (gitExportPayload, error) {
	payload := gitExportPayload{
		folder:          gitsteps.DefaultFolder,
		includeRunbooks: true,
	}
	err := h.repo.WithProjectStepApprovalTx(
		ctx,
		projectID,
		func(q *db.Queries) error {
			row, _, err := loadGitExportSourceRow(
				ctx,
				q,
				projectID,
				requireSource,
				&payload,
			)
			if err != nil {
				return err
			}
			reserved := path.Join(payload.folder, "runbooks")
			for _, snapshot := range []string{
				row.PendingArgocdSnapshot, row.AppliedArgocdSnapshot,
			} {
				if snapshot == "" {
					continue
				}
				if err := h.validateExportArgoLayout(
					snapshot, payload.folder, reserved,
				); err != nil {
					return err
				}
			}
			books, err := loadGitRunbooks(ctx, q, projectID)
			if err != nil {
				return err
			}
			txRepo := *h.repo
			txRepo.Queries = q
			for i := range books {
				if err := prepareGitRunbook(
					ctx, &txRepo, projectID, &books[i],
				); err != nil {
					return fmt.Errorf("%w: %w", errGitExportInvalid, err)
				}
			}
			payload.runbooks = books
			return nil
		},
	)
	return payload, err
}
