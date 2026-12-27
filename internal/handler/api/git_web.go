package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/repository"

	"github.com/a-h/templ"
)

type gitPanelState struct {
	row           db.ProjectGitStep
	source        gitsteps.Source
	hasCredential bool
	preview       gitStepsResult
	runbooks      gitRunbookPreview
	drifted       bool
	argoDrifted   bool
	queued        bool
	message       string
	pushResult    *gitsteps.PushResult
	pushError     string
}

func gitStepsPath(projectID int64) string {
	return fmt.Sprintf("/projects/%d/edit?section=git#git-steps", projectID)
}

func (h *StepHandler) GitStepsPage(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.ProjectIDFromContext(r.Context())
	if !ok {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, gitStepsPath(id), http.StatusSeeOther)
}

func keepReleaseGitSelection(
	state gitPanelState,
	submittedToken string,
	approveChecked, confirmChecked bool,
) (bool, bool) {
	if submittedToken == "" || state.preview.PreviewToken == "" ||
		submittedToken != state.preview.PreviewToken {
		return false, false
	}
	return approveChecked, confirmChecked
}

func (h *StepHandler) ReleaseGitReviewPanel(
	ctx context.Context,
	projectID int64,
	autoCheck bool,
	submittedToken string,
	approveChecked, confirmChecked bool,
) templ.Component {
	state := h.gitPanelState(ctx, projectID, false)
	if state.row.SourceJson == "" && state.message == "" {
		return nil
	}
	approve, confirm := keepReleaseGitSelection(
		state,
		submittedToken,
		approveChecked,
		confirmChecked,
	)
	return releaseGitReviewPanel(
		projectID,
		state,
		autoCheck,
		approve,
		confirm,
	)
}

func (h *StepHandler) GitStepsPanel(open bool) templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		id, _ := auth.ProjectIDFromContext(ctx)
		admin := auth.CanManageProject(ctx, h.repo, id)
		return gitStepPanel(
			id,
			admin,
			open,
			h.gitPanelState(ctx, id, true),
		).Render(ctx, w)
	})
}

func (h *StepHandler) gitPanelState(
	ctx context.Context,
	id int64,
	includeRunbooks bool,
) gitPanelState {
	var (
		row         db.ProjectGitStep
		preview     gitStepsResult
		drifted     bool
		argoDrifted bool
	)
	err := h.repo.WithReadTx(ctx, func(q *db.Queries) error {
		var err error
		row, err = q.GetProjectGitSteps(ctx, id)
		if err != nil {
			return err
		}
		drifted, err = gitStepsDrifted(ctx, q, row)
		if err != nil {
			return err
		}
		argoDrifted, err = h.gitArgoDrifted(ctx, q, row)
		if err != nil {
			return err
		}
		if row.PendingSha == "" {
			return nil
		}
		plan, err := h.gitPlanFromSource(ctx, q, row, false)
		preview = plan.result
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return gitPanelState{}
	}
	now := time.Now().Unix()
	cooldownDue := row.CheckedAt + int64(gitCheckCooldown/time.Second)
	state := gitPanelState{
		row:         row,
		drifted:     drifted,
		argoDrifted: argoDrifted,
		queued: row.SourceJson != "" && (row.NextCheckAt <= now ||
			isGitCheckActive(h.repo.DB, id) ||
			(row.CheckedAt > 0 && row.NextCheckAt <= cooldownDue)),
	}
	if err != nil {
		state.message = "Cannot read Git status. Refresh to try again."
	}
	if row.SourceJson != "" {
		var source repository.StoredGitStepSource
		if err := json.Unmarshal([]byte(row.SourceJson), &source); err != nil {
			state.message = "Cannot read the Git source."
			return state
		}
		state.source = source.Source
		state.hasCredential = source.EncryptedCredential != ""
	}
	if err == nil {
		redactGitArgoPreviewForReader(ctx, preview.ArgoCD)
		redactGitStepPreviewForReader(ctx, &preview)
		state.preview = preview
	}
	if includeRunbooks && auth.CanAuthor(ctx) && row.SourceJson != "" {
		books, err := h.gitRunbookPreview(ctx, id)
		switch {
		case err == nil && books.Source == state.source:
			state.runbooks = books
		case errors.Is(err, errGitRunbookConflict):
			state.runbooks.AppliedSHA = books.AppliedSHA
			state.runbooks.PendingSHA = books.PendingSHA
			state.runbooks.LastError = err.Error()
		default:
			state.runbooks.LastError = "Cannot read the runbook preview. Refresh Git status."
		}
	}
	return state
}

func (h *StepHandler) SaveGitSourceWeb(w http.ResponseWriter, r *http.Request) {
	id, ok := h.requireGitProjectAdmin(w, r)
	if !ok {
		return
	}
	input := gitSourceRequest{
		Source: gitsteps.Source{
			RepositoryURL: r.PostFormValue("repository_url"),
			Branch:        r.PostFormValue("branch"),
			Folder:        r.PostFormValue("folder"),
		},
		HTTPSCredential: gitsteps.HTTPSCredential{
			Username: r.PostFormValue("username"),
			Password: r.PostFormValue("password"),
		},
		RemoveCredential: r.PostFormValue("remove_credential") == "true",
	}
	h.finishGitWeb(w, r, id, h.saveGitSource(r.Context(), id, input))
}

func (h *StepHandler) DisconnectGitSourceWeb(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, ok := h.requireGitProjectAdmin(w, r)
	if ok {
		h.finishGitWeb(w, r, id, h.disconnectGitSource(r.Context(), id))
	}
}

func (h *StepHandler) CheckGitStepsWeb(w http.ResponseWriter, r *http.Request) {
	id, ok := requireExistingProject(w, r, h.repo)
	if !ok {
		return
	}
	err := h.scheduleGitCheckNow(r.Context(), id)
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		releaseView := r.URL.Query().Get("view") == "release"
		admin := auth.CanManageProject(r.Context(), h.repo, id)
		state := h.gitPanelState(r.Context(), id, !releaseView)
		if err == nil {
			state.queued = true
			if releaseView {
				_ = releaseGitReviewPanel(id, state, false, false, false).
					Render(r.Context(), w)
				return
			}
			_ = gitStepPanel(id, admin, true, state).Render(r.Context(), w)
			return
		}
		retarget := "#git-steps"
		if releaseView {
			retarget = "#release-git-review"
		}
		w.Header().Set("HX-Retarget", retarget)
		if errors.Is(err, sql.ErrNoRows) {
			state.message = "Git source not configured."
			w.WriteHeader(http.StatusConflict)
		} else {
			slog.Error("Git steps check schedule failed", "error", err)
			state.message = "Cannot schedule Git check."
			w.WriteHeader(http.StatusInternalServerError)
		}
		if releaseView {
			_ = releaseGitReviewPanel(id, state, false, false, false).
				Render(r.Context(), w)
			return
		}
		_ = gitStepPanel(id, admin, true, state).Render(r.Context(), w)
		return
	}
	h.finishGitWeb(w, r, id, err)
}

func (h *StepHandler) ApproveGitStepsWeb(
	w http.ResponseWriter,
	r *http.Request,
) {
	id, ok := requireExistingProject(w, r, h.repo)
	if !ok {
		return
	}
	input := gitStepsRequest{
		PreviewToken:       r.PostFormValue("preview_token"),
		ConfirmReplacement: r.PostFormValue("confirm_replacement") == "true",
	}
	_, err := h.processGitSteps(r.Context(), id, input, true)
	h.finishGitWeb(w, r, id, err)
}

func (h *StepHandler) PushGitStepsWeb(w http.ResponseWriter, r *http.Request) {
	h.pushGitWeb(w, r, h.pushGitExport)
}

func (h *StepHandler) WebImportGitRunbooks(
	w http.ResponseWriter, r *http.Request,
) {
	id, ok := requireExistingProject(w, r, h.repo)
	if !ok {
		return
	}
	_, err := h.importGitRunbooks(r.Context(), id, gitRunbookApproval{
		PreviewToken:    r.PostFormValue("preview_token"),
		ConfirmAdoption: r.PostFormValue("confirm_adoption") == "true",
		ConfirmDeletion: r.PostFormValue("confirm_deletion") == "true",
	})
	h.finishGitWeb(w, r, id, err)
}

func (h *StepHandler) WebPushGitRunbooks(
	w http.ResponseWriter, r *http.Request,
) {
	h.pushGitWeb(w, r, h.pushGitRunbooks)
}

func (h *StepHandler) pushGitWeb(
	w http.ResponseWriter,
	r *http.Request,
	push func(context.Context, int64, gitExportPushRequest) (gitsteps.PushResult, error),
) {
	id, ok := h.requireGitProjectAdmin(w, r)
	if !ok {
		return
	}
	createMR := r.PostFormValue("create_merge_request") == "true"
	input := gitExportPushRequest{
		Branch:             r.PostFormValue("branch"),
		CommitMessage:      r.PostFormValue("commit_message"),
		CreateMergeRequest: &createMR,
		MergeRequestTitle:  r.PostFormValue("merge_request_title"),
		HTTPSCredential: gitsteps.HTTPSCredential{
			Username: r.PostFormValue("username"),
			Password: r.PostFormValue("password"),
		},
	}
	result, err := push(r.Context(), id, input)
	if r.Header.Get("HX-Request") == "true" {
		h.writeGitPushHTMX(w, r, id, result, err)
		return
	}
	if err == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = gitStepPushWebResult(
			gitStepsPath(id),
			result,
		).Render(r.Context(), w)
		return
	}
	h.finishGitWeb(w, r, id, err)
}

func (h *StepHandler) writeGitPushHTMX(
	w http.ResponseWriter,
	r *http.Request,
	id int64,
	result gitsteps.PushResult,
	err error,
) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	admin := auth.CanManageProject(r.Context(), h.repo, id)
	state := h.gitPanelState(r.Context(), id, true)
	if err == nil {
		state.pushResult = &result
		_ = gitStepPanel(id, admin, true, state).Render(r.Context(), w)
		return
	}
	w.Header().Set("HX-Retarget", "#git-steps")
	switch {
	case errors.Is(err, gitsteps.ErrPushInvalid):
		state.pushError = err.Error()
		w.WriteHeader(http.StatusUnprocessableEntity)
	case errors.Is(err, sql.ErrNoRows):
		state.pushError = "Git source not configured."
		w.WriteHeader(http.StatusConflict)
	case errors.Is(err, errGitExportInvalid),
		errors.Is(err, errArgoGitExternalApp),
		errors.Is(err, gitsteps.ErrBranchExists),
		errors.Is(err, gitsteps.ErrNoExportChanges),
		errors.Is(err, gitsteps.ErrBaseBranchMissing),
		errors.Is(err, gitsteps.ErrPushFailed):
		state.pushError = err.Error()
		w.WriteHeader(http.StatusConflict)
	default:
		slog.Error("Git push failed", "error", err)
		state.pushError = "Cannot push exported configuration to Git."
		w.WriteHeader(http.StatusInternalServerError)
	}
	_ = gitStepPanel(id, admin, true, state).Render(r.Context(), w)
}

func (h *StepHandler) finishGitWeb(
	w http.ResponseWriter,
	r *http.Request,
	id int64,
	err error,
) {
	path := gitStepsPath(id)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	message := ""
	switch {
	case err == nil:
		http.Redirect(w, r, path, http.StatusSeeOther)
		return
	case errors.Is(err, errInvalidGitSource),
		errors.Is(err, gitsteps.ErrPushInvalid):
		w.WriteHeader(http.StatusUnprocessableEntity)
		message = err.Error()
	case errors.Is(err, sql.ErrNoRows):
		w.WriteHeader(http.StatusConflict)
		message = "Git source not configured."
	case errors.Is(err, errNoGitPreview),
		errors.Is(err, errGitRunbookConflict),
		errors.Is(err, repository.ErrRunbookHasActiveExecution),
		errors.Is(err, errStaleStepPreview), errors.Is(err, errConfirmStepImport),
		errors.Is(err, errAmbiguousStepName), errors.Is(err, errGitCandidateInvalid),
		errors.Is(err, errGitArgoCandidateInvalid),
		errors.Is(err, errArgoGitExternalApp),
		errors.Is(err, errGitArgoTargetBusy),
		errors.Is(err, errGitExportInvalid), errors.Is(err, gitsteps.ErrBranchExists),
		errors.Is(err, gitsteps.ErrNoExportChanges),
		errors.Is(err, gitsteps.ErrBaseBranchMissing):
		w.WriteHeader(http.StatusConflict)
		message = err.Error()
	case errors.Is(err, gitsteps.ErrPushFailed):
		w.WriteHeader(http.StatusBadGateway)
		message = err.Error()
	default:
		slog.Error("Git steps web action failed", "error", err)
		http.Error(
			w,
			"Cannot process Git steps",
			http.StatusInternalServerError,
		)
		return
	}
	_ = gitStepWebError(path, message).Render(r.Context(), w)
}
