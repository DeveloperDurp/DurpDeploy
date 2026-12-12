package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/stepdefinition"
)

var errGitExportInvalid = errors.New("project steps cannot be exported")

// swagger:route GET /projects/{id}/steps/git-export steps exportGitSteps
//
// Download the project's current steps as an initial Git checkout archive.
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
func (h *StepHandler) ExportGitSteps(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.requireGitProjectAdmin(w, r)
	if !ok {
		return
	}
	steps, err := h.gitExportSteps(r.Context(), projectID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		RespondError(w, http.StatusNotFound, "Project not found")
		return
	case errors.Is(err, errGitExportInvalid):
		RespondError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		slog.Error("cannot load steps for Git export", "error", err)
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot export Git steps",
		)
		return
	}
	data, err := gitsteps.Export(steps)
	if err != nil {
		RespondError(w, http.StatusConflict, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().
		Set("Content-Disposition", `attachment; filename="durpdeploy-steps.zip"`)
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(
		w,
		r,
		"durpdeploy-steps.zip",
		time.Time{},
		bytes.NewReader(data),
	)
}

// swagger:model GitExportPushRequest
type gitExportPushRequest struct {
	Branch             string `json:"branch,omitempty"`
	CommitMessage      string `json:"commit_message,omitempty"`
	CreateMergeRequest *bool  `json:"create_merge_request,omitempty"`
	MergeRequestTitle  string `json:"merge_request_title,omitempty"`
	gitsteps.HTTPSCredential
}

// swagger:route POST /projects/{id}/steps/git-export/push steps pushGitStepsExport
//
// Commit and push the project's current steps to a new branch in the
// configured Git repository, optionally requesting a merge request.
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
func (h *StepHandler) PushGitSteps(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.requireGitProjectAdmin(w, r)
	if !ok {
		return
	}
	var input gitExportPushRequest
	if !readJSONBool(w, r, &input) {
		return
	}
	result, err := h.pushGitExport(r.Context(), projectID, input)
	switch {
	case err == nil:
		RespondJSON(w, http.StatusCreated, result)
	case errors.Is(err, sql.ErrNoRows):
		RespondError(w, http.StatusNotFound, "Git source not configured")
	case errors.Is(err, gitsteps.ErrPushInvalid):
		RespondError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errGitExportInvalid),
		errors.Is(err, gitsteps.ErrBranchExists),
		errors.Is(err, gitsteps.ErrNoExportChanges),
		errors.Is(err, gitsteps.ErrBaseBranchMissing):
		RespondError(w, http.StatusConflict, err.Error())
	case errors.Is(err, gitsteps.ErrPushFailed):
		RespondError(w, http.StatusBadGateway, err.Error())
	default:
		slog.Error("cannot push Git steps export", "error", err)
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot push Git steps export",
		)
	}
}

func (h *StepHandler) pushGitExport(
	ctx context.Context, projectID int64, input gitExportPushRequest,
) (gitsteps.PushResult, error) {
	if err := input.Validate(); err != nil {
		return gitsteps.PushResult{}, fmt.Errorf(
			"%w: %w",
			gitsteps.ErrPushInvalid,
			err,
		)
	}
	row, err := h.repo.Queries.GetProjectGitSteps(ctx, projectID)
	if err != nil {
		return gitsteps.PushResult{}, err
	}
	var stored repository.StoredGitStepSource
	if err := json.Unmarshal([]byte(row.SourceJson), &stored); err != nil {
		return gitsteps.PushResult{}, errors.New("saved Git source is invalid")
	}
	credential := input.HTTPSCredential
	if credential == (gitsteps.HTTPSCredential{}) &&
		stored.EncryptedCredential != "" {
		credential, err = h.repo.DecryptGitCredential(
			stored.EncryptedCredential,
		)
		if err != nil {
			return gitsteps.PushResult{}, err
		}
	}
	steps, err := h.gitExportSteps(ctx, projectID)
	if err != nil {
		return gitsteps.PushResult{}, err
	}
	createMR := true
	if input.CreateMergeRequest != nil {
		createMR = *input.CreateMergeRequest
	}
	var authorName, authorEmail string
	if user := auth.UserFromContext(ctx); user != nil {
		authorName = user.Email
		authorEmail = user.Email
	}
	return gitsteps.PushExport(
		ctx,
		h.repo.ArtifactClient.HTTP.Transport,
		steps,
		gitsteps.PushRequest{
			Source:             stored.Source,
			TargetBranch:       input.Branch,
			CommitMessage:      input.CommitMessage,
			AuthorName:         authorName,
			AuthorEmail:        authorEmail,
			CreateMergeRequest: createMR,
			MergeRequestTitle:  input.MergeRequestTitle,
			Credential:         credential,
		},
	)
}

func (h *StepHandler) gitExportSteps(
	ctx context.Context, projectID int64,
) ([]stepdefinition.Definition, error) {
	var steps []stepdefinition.Definition
	err := h.repo.WithProjectStepApprovalTx(
		ctx,
		projectID,
		func(q *db.Queries) error {
			rows, err := q.ListStepsByProjectPaginated(
				ctx,
				db.ListStepsByProjectPaginatedParams{
					ProjectID: projectID, Limit: gitsteps.MaxSteps + 1,
				},
			)
			if err != nil {
				return err
			}
			if len(rows) > gitsteps.MaxSteps {
				return fmt.Errorf(
					"%w: at most %d steps",
					errGitExportInvalid,
					gitsteps.MaxSteps,
				)
			}
			stored, err := loadGitSteps(ctx, q, rows)
			if err != nil {
				return err
			}
			steps = make([]stepdefinition.Definition, len(stored))
			for i, row := range stored {
				steps[i] = row.Definition
				steps[i].SortOrder = 0
			}
			txRepo := *h.repo
			txRepo.Queries = q
			if err := prepareGitSteps(ctx, &txRepo, projectID, steps); err != nil {
				return fmt.Errorf("%w: %w", errGitExportInvalid, err)
			}
			return nil
		},
	)
	return steps, err
}
