package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/repository"
)

const gitCheckInterval = time.Minute
const gitCheckCooldown = 5 * time.Second
const gitPollTick = 2 * time.Second
const gitCheckConcurrency = 4

type gitCheckKey struct {
	db        *sql.DB
	projectID int64
}

// ponytail: in-process in-flight check registry keyed by DB + project ID;
// move lease/recheck columns to project_git_steps if multi-replica polling
// requires cross-instance coalescing.
var activeGitChecks = struct {
	mu      sync.Mutex
	entries map[gitCheckKey]bool
}{
	entries: make(map[gitCheckKey]bool),
}

func beginGitCheck(database *sql.DB, projectID int64) {
	activeGitChecks.mu.Lock()
	activeGitChecks.entries[gitCheckKey{db: database, projectID: projectID}] = false
	activeGitChecks.mu.Unlock()
}

func markGitRecheckIfActive(database *sql.DB, projectID int64) bool {
	key := gitCheckKey{db: database, projectID: projectID}
	activeGitChecks.mu.Lock()
	defer activeGitChecks.mu.Unlock()
	if _, active := activeGitChecks.entries[key]; !active {
		return false
	}
	activeGitChecks.entries[key] = true
	return true
}

func endGitCheck(database *sql.DB, projectID int64) bool {
	key := gitCheckKey{db: database, projectID: projectID}
	activeGitChecks.mu.Lock()
	recheck := activeGitChecks.entries[key]
	delete(activeGitChecks.entries, key)
	activeGitChecks.mu.Unlock()
	return recheck
}

type gitSourceRequest struct {
	gitsteps.Source
	gitsteps.HTTPSCredential
	RemoveCredential bool `json:"remove_credential,omitempty"`
}

// swagger:model GitSourceStatus
type gitSourceStatus struct {
	Source        gitsteps.Source `json:"source"`
	HasCredential bool            `json:"has_credential"`
	CheckedAt     int64           `json:"checked_at"`
	PendingSHA    string          `json:"pending_sha,omitempty"`
	AppliedSHA    string          `json:"applied_sha,omitempty"`
	Drifted       bool            `json:"drifted,omitempty"`
	LastError     string          `json:"last_error,omitempty"`
}

// swagger:route GET /projects/{id}/steps/git-source steps getGitStepSource
//
// Read the selected branch and the most recent periodic check status.
//
// Responses:
//
//	200: body:GitSourceStatus
//	404: body:NotFoundError
func (h *StepHandler) GetGitStepSource(w http.ResponseWriter, r *http.Request) {
	projectID, ok := requireProjectFromContext(w, r)
	if !ok {
		return
	}
	var (
		row     db.ProjectGitStep
		drifted bool
	)
	err := h.repo.WithReadTx(r.Context(), func(q *db.Queries) error {
		var err error
		row, err = q.GetProjectGitSteps(r.Context(), projectID)
		if err != nil {
			return err
		}
		drifted, err = gitStepsDrifted(r.Context(), q, row)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		RespondError(w, http.StatusNotFound, "Git source not configured")
		return
	}
	var source repository.StoredGitStepSource
	if err != nil || json.Unmarshal([]byte(row.SourceJson), &source) != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot read Git source",
		)
		return
	}
	RespondJSON(w, http.StatusOK, gitSourceStatus{
		Source: source.Source, HasCredential: source.EncryptedCredential != "",
		CheckedAt:  row.CheckedAt,
		PendingSHA: row.PendingSha, AppliedSHA: row.AppliedSha,
		Drifted: drifted, LastError: row.LastError,
	})
}

// swagger:route PUT /projects/{id}/steps/git-source steps setGitStepSource
//
// Select a Git repository, branch, folder, and optional HTTPS credentials.
//
// Responses:
//
//	204: body:EmptyResponse
//	400: body:BadRequestError
//	403: body:ForbiddenError
func (h *StepHandler) SetGitStepSource(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.requireGitProjectAdmin(w, r)
	if !ok {
		return
	}
	var input gitSourceRequest
	if !readJSONBool(w, r, &input) {
		return
	}
	writeGitSourceChange(w, h.saveGitSource(r.Context(), projectID, input))
}

var errInvalidGitSource = errors.New("invalid Git source")

func (h *StepHandler) saveGitSource(
	ctx context.Context, projectID int64, input gitSourceRequest,
) error {
	source := input.Source
	if source.Folder == "" {
		source.Folder = gitsteps.DefaultFolder
	}
	if err := source.Validate(); err != nil {
		return fmt.Errorf("%w: %w", errInvalidGitSource, err)
	}
	if err := input.HTTPSCredential.Validate(); err != nil {
		return fmt.Errorf("%w: %w", errInvalidGitSource, err)
	}
	replace := input.HTTPSCredential != (gitsteps.HTTPSCredential{})
	if input.RemoveCredential && replace {
		return fmt.Errorf("%w: remove or replace credentials in one request",
			errInvalidGitSource)
	}
	var encrypted string
	if replace {
		var err error
		encrypted, err = h.repo.EncryptGitCredential(input.HTTPSCredential)
		if err != nil {
			return err
		}
	}
	return h.repo.WithProjectStepsTx(ctx, projectID, func(q *db.Queries) error {
		old, err := q.GetProjectGitSteps(ctx, projectID)
		exists := err == nil
		if !exists && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		stored := repository.StoredGitStepSource{
			Source:              source,
			EncryptedCredential: encrypted,
		}
		var previous repository.StoredGitStepSource
		previousValid := exists &&
			json.Unmarshal([]byte(old.SourceJson), &previous) == nil
		if exists && !replace && !input.RemoveCredential {
			if !previousValid {
				return errors.New("saved Git source is invalid")
			}
			if previous.EncryptedCredential != "" &&
				previous.RepositoryURL != source.RepositoryURL {
				return fmt.Errorf(
					"%w: replace or remove credentials when changing the repository URL",
					errInvalidGitSource,
				)
			}
			stored.EncryptedCredential = previous.EncryptedCredential
		}
		data, err := json.Marshal(stored)
		if err != nil {
			return err
		}
		generation, due := rand.Text(), time.Now().Unix()
		if exists {
			if old.SourceJson == string(data) {
				return nil
			}
			if previousValid && previous.Source == source {
				return q.ReplaceProjectGitSourceCredential(
					ctx, db.ReplaceProjectGitSourceCredentialParams{
						ProjectID: projectID, Generation: generation,
						SourceJson: string(data), NextCheckAt: due,
					},
				)
			}
			if err := q.DeleteProjectGitSteps(ctx, projectID); err != nil {
				return err
			}
		}
		return q.CreateProjectGitSteps(ctx, db.CreateProjectGitStepsParams{
			ProjectID: projectID, Generation: generation,
			SourceJson: string(data), NextCheckAt: due,
		})
	})
}

// swagger:route DELETE /projects/{id}/steps/git-source steps removeGitStepSource
//
// Disconnect the Git branch and discard its pending preview.
//
// Responses:
//
//	204: body:EmptyResponse
//	403: body:ForbiddenError
func (h *StepHandler) RemoveGitStepSource(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, ok := h.requireGitProjectAdmin(w, r)
	if !ok {
		return
	}
	writeGitSourceChange(w, h.disconnectGitSource(r.Context(), projectID))
}

func (h *StepHandler) disconnectGitSource(
	ctx context.Context,
	projectID int64,
) error {
	return h.repo.WithProjectStepsTx(ctx, projectID, func(q *db.Queries) error {
		return q.DeleteProjectGitSteps(ctx, projectID)
	})
}

// swagger:route POST /projects/{id}/steps/git-check steps checkGitStepSource
//
// Schedule an immediate check of the configured Git branch.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	202: body:EmptyResponse
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
func (h *StepHandler) CheckGitStepSource(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, ok := requireExistingProject(w, r, h.repo)
	if !ok {
		return
	}
	err := h.scheduleGitCheckNow(r.Context(), projectID)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusAccepted)
	case errors.Is(err, sql.ErrNoRows):
		RespondError(w, http.StatusNotFound, "Git source not configured")
	default:
		slog.Error("git check schedule failed", "error", err)
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot schedule Git check",
		)
	}
}

func (h *StepHandler) scheduleGitCheckNow(
	ctx context.Context,
	projectID int64,
) error {
	return h.repo.WithProjectStepsTx(ctx, projectID, func(q *db.Queries) error {
		row, err := q.GetProjectGitSteps(ctx, projectID)
		if err != nil {
			return err
		}
		if markGitRecheckIfActive(h.repo.DB, projectID) {
			return nil
		}
		now := time.Now().Unix()
		desiredDue := max(
			now,
			row.CheckedAt+int64(gitCheckCooldown/time.Second),
		)
		if row.NextCheckAt <= desiredDue {
			return nil
		}
		_, err = q.ClaimProjectGitSteps(ctx, db.ClaimProjectGitStepsParams{
			NextDue:     desiredDue,
			ProjectID:   projectID,
			Generation:  row.Generation,
			PreviousDue: row.NextCheckAt,
		})
		return err
	})
}

func (h *StepHandler) requireGitProjectAdmin(
	w http.ResponseWriter, r *http.Request,
) (int64, bool) {
	projectID, ok := requireExistingProject(w, r, h.repo)
	if !ok {
		return 0, false
	}
	if !auth.CanManageProject(r.Context(), h.repo, projectID) {
		RespondError(w, http.StatusForbidden, "Project administrator required")
		return 0, false
	}
	return projectID, true
}

func writeGitSourceChange(w http.ResponseWriter, err error) {
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, errInvalidGitSource):
		RespondError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, sql.ErrNoRows):
		RespondError(w, http.StatusNotFound, "Project not found")
	default:
		slog.Error("git source change failed", "error", err)
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot save Git source",
		)
	}
}

// RunGitStepChecks periodically stages revisions without writing project steps.
func (h *StepHandler) RunGitStepChecks(ctx context.Context) {
	ticker := time.NewTicker(gitPollTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			due, err := h.repo.Queries.ListDueProjectGitSteps(
				ctx,
				time.Now().Unix(),
			)
			if err != nil {
				slog.Error("cannot list due Git sources", "error", err)
				continue
			}
			// ponytail: bounded batch concurrency (4); dedicated worker pool
			// if multi-project poll volume grows beyond periodic batches.
			sem := make(chan struct{}, gitCheckConcurrency)
			var wg sync.WaitGroup
			for _, row := range due {
				select {
				case <-ctx.Done():
					wg.Wait()
					return
				case sem <- struct{}{}:
				}
				wg.Go(func() {
					defer func() { <-sem }()
					if err := h.checkGitSource(ctx, row); err != nil &&
						ctx.Err() == nil {
						slog.Error(
							"cannot save Git check",
							"project_id",
							row.ProjectID,
							"error",
							err,
						)
					}
				})
			}
			wg.Wait()
		}
	}
}

func (h *StepHandler) checkGitSource(
	ctx context.Context,
	row db.ProjectGitStep,
) error {
	next := time.Now().Add(gitCheckInterval).Unix()
	claimed, err := h.repo.Queries.ClaimProjectGitSteps(
		ctx,
		db.ClaimProjectGitStepsParams{
			NextDue: next, ProjectID: row.ProjectID, Generation: row.Generation,
			PreviousDue: row.NextCheckAt,
		},
	)
	if err != nil || claimed == 0 {
		return err
	}
	beginGitCheck(h.repo.DB, row.ProjectID)
	var saveErr error
	defer func() {
		if endGitCheck(h.repo.DB, row.ProjectID) &&
			saveErr == nil && ctx.Err() == nil {
			if err := h.scheduleGitCheckNow(ctx, row.ProjectID); err != nil &&
				!errors.Is(err, sql.ErrNoRows) {
				slog.Error(
					"cannot schedule coalesced Git recheck",
					"project_id",
					row.ProjectID,
					"error",
					err,
				)
			}
		}
	}()
	result := db.SaveProjectGitCheckParams{
		ProjectID: row.ProjectID, Generation: row.Generation, NextCheckAt: next,
	}
	if err := h.fetchGitCandidate(ctx, row, &result); err != nil {
		result.LastError = err.Error()
	}
	result.CheckedAt = time.Now().Unix()
	saveErr = h.repo.WithProjectStepsTx(
		ctx,
		row.ProjectID,
		func(q *db.Queries) error {
			current, err := q.GetProjectGitSteps(ctx, row.ProjectID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil || current.Generation != row.Generation {
				return err
			}
			if result.PendingSha == current.AppliedSha {
				result.PendingSha, result.PendingSteps = "", ""
			}
			return q.SaveProjectGitCheck(ctx, result)
		},
	)
	return saveErr
}

func (h *StepHandler) fetchGitCandidate(
	ctx context.Context,
	row db.ProjectGitStep,
	result *db.SaveProjectGitCheckParams,
) error {
	var source repository.StoredGitStepSource
	if err := json.Unmarshal([]byte(row.SourceJson), &source); err != nil {
		return errors.New("saved Git source is invalid")
	}
	known := row.PendingSha
	if known == "" {
		known = row.AppliedSha
	}
	credential, err := h.repo.DecryptGitCredential(source.EncryptedCredential)
	if err != nil {
		result.PendingSha, result.PendingSteps = row.PendingSha, row.PendingSteps
		return err
	}
	revision, err := gitsteps.Fetch(
		ctx,
		h.repo.ArtifactClient.HTTP.Transport,
		source.Source,
		known,
		credential,
	)
	if err != nil {
		if revision.CommitSHA == "" || ctx.Err() != nil ||
			errors.Is(err, context.DeadlineExceeded) ||
			errors.Is(err, context.Canceled) {
			// Preserve an already staged preview across transient fetch errors.
			result.PendingSha = row.PendingSha
			result.PendingSteps = row.PendingSteps
		}
		return err
	}
	if revision.Steps == nil {
		result.PendingSha, result.PendingSteps = row.PendingSha, row.PendingSteps
		return nil
	}
	if err := prepareGitSteps(ctx, h.repo, row.ProjectID, revision.Steps); err != nil {
		return err
	}
	data, err := json.Marshal(revision.Steps)
	if err == nil {
		result.PendingSha, result.PendingSteps = revision.CommitSHA, string(
			data,
		)
	}
	return err
}
