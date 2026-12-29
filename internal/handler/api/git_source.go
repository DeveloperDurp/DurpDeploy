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
	"path"
	"sync"
	"time"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gitargocd"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/stepdefinition"
)

const gitCheckInterval = time.Minute
const gitCheckCooldown = 5 * time.Second
const gitPollTick = 2 * time.Second

// Polling and release requests share the process limit for Git subprocesses.
var gitFetchSlots = make(chan struct{}, 4)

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
	wakeups map[*sql.DB]chan struct{}
}{
	entries: make(map[gitCheckKey]bool),
	wakeups: make(map[*sql.DB]chan struct{}),
}

func registerGitPollerWakeup(database *sql.DB) (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	activeGitChecks.mu.Lock()
	activeGitChecks.wakeups[database] = ch
	activeGitChecks.mu.Unlock()
	return ch, func() {
		activeGitChecks.mu.Lock()
		if activeGitChecks.wakeups[database] == ch {
			delete(activeGitChecks.wakeups, database)
		}
		activeGitChecks.mu.Unlock()
	}
}

func notifyGitPoller(database *sql.DB) {
	activeGitChecks.mu.Lock()
	ch := activeGitChecks.wakeups[database]
	activeGitChecks.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func isGitCheckActive(database *sql.DB, projectID int64) bool {
	activeGitChecks.mu.Lock()
	_, active := activeGitChecks.entries[gitCheckKey{
		db:        database,
		projectID: projectID,
	}]
	activeGitChecks.mu.Unlock()
	return active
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
	Source                gitsteps.Source `json:"source"`
	HasCredential         bool            `json:"has_credential"`
	CheckedAt             int64           `json:"checked_at"`
	PendingSHA            string          `json:"pending_sha,omitempty"`
	AppliedSHA            string          `json:"applied_sha,omitempty"`
	AppliedArgoCDRevision string          `json:"applied_argocd_revision,omitempty"`
	Drifted               bool            `json:"drifted,omitempty"`
	StepsDrifted          bool            `json:"steps_drifted,omitempty"`
	ArgoCDDrifted         bool            `json:"argocd_drifted,omitempty"`
	LastError             string          `json:"last_error,omitempty"`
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
		row          db.ProjectGitStep
		stepsDrifted bool
		argoDrifted  bool
	)
	err := h.repo.WithReadTx(r.Context(), func(q *db.Queries) error {
		var err error
		row, err = q.GetProjectGitSteps(r.Context(), projectID)
		if err != nil {
			return err
		}
		stepsDrifted, err = gitStepsDrifted(r.Context(), q, row)
		if err != nil {
			return err
		}
		argoDrifted, err = h.gitArgoDrifted(r.Context(), q, row)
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
		Source:                source.Source,
		HasCredential:         source.EncryptedCredential != "",
		CheckedAt:             row.CheckedAt,
		PendingSHA:            row.PendingSha,
		AppliedSHA:            row.AppliedSha,
		AppliedArgoCDRevision: row.AppliedArgocdRevision,
		Drifted:               stepsDrifted || argoDrifted,
		StepsDrifted:          stepsDrifted,
		ArgoCDDrifted:         argoDrifted,
		LastError:             row.LastError,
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
	err := h.repo.WithProjectStepsTx(ctx, projectID, func(q *db.Queries) error {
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
				return scheduleGitCheckInTx(ctx, q, h.repo.DB, projectID, old)
			}
			sameSource := previousValid && previous.Source == source
			if sameSource || old.AppliedArgocdSnapshot != "" {
				// A different folder can have different runbooks at the same SHA.
				var applied string
				if sameSource {
					applied = old.AppliedRunbooksSha
				}
				return q.ReplaceProjectGitSourceCredential(
					ctx, db.ReplaceProjectGitSourceCredentialParams{
						AppliedRunbooksSha: applied,
						ProjectID:          projectID, Generation: generation,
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
	if err == nil {
		notifyGitPoller(h.repo.DB)
	}
	return err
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
		if err := restoreArgoLegacyPathsOnDisconnect(
			ctx, q, projectID,
		); err != nil {
			return err
		}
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
	err := h.repo.WithProjectStepsTx(ctx, projectID, func(q *db.Queries) error {
		row, err := q.GetProjectGitSteps(ctx, projectID)
		if err != nil {
			return err
		}
		return scheduleGitCheckInTx(ctx, q, h.repo.DB, projectID, row)
	})
	if err == nil {
		notifyGitPoller(h.repo.DB)
	}
	return err
}

func scheduleGitCheckInTx(
	ctx context.Context,
	q *db.Queries,
	database *sql.DB,
	projectID int64,
	row db.ProjectGitStep,
) error {
	if markGitRecheckIfActive(database, projectID) {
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
	_, err := q.ClaimProjectGitSteps(ctx, db.ClaimProjectGitStepsParams{
		NextDue:     desiredDue,
		ProjectID:   projectID,
		Generation:  row.Generation,
		PreviousDue: row.NextCheckAt,
	})
	return err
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
	case errors.Is(err, errGitArgoTargetBusy),
		errors.Is(err, errArgoGitExternalApp):
		RespondError(w, http.StatusConflict, err.Error())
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
	wakeup, unregister := registerGitPollerWakeup(h.repo.DB)
	defer unregister()
	ticker := time.NewTicker(gitPollTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-wakeup:
		}
		h.pollDueGitSources(ctx)
	}
}

func (h *StepHandler) pollDueGitSources(ctx context.Context) {
	due, err := h.repo.Queries.ListDueProjectGitSteps(
		ctx,
		time.Now().Unix(),
	)
	if err != nil {
		slog.Error("cannot list due Git sources", "error", err)
		return
	}
	var wg sync.WaitGroup
	for _, row := range due {
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		case gitFetchSlots <- struct{}{}:
		}
		wg.Go(func() {
			defer func() { <-gitFetchSlots }()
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
	_, saveErr = h.fetchAndSaveGitCheck(ctx, row, next, false)
	if errors.Is(saveErr, errStaleStepPreview) {
		// A superseded poll can finish normally and run any queued recheck.
		saveErr = nil
	}
	return saveErr
}

func (h *StepHandler) fetchAndSaveGitCheck(
	ctx context.Context, row db.ProjectGitStep, next int64, restore bool,
) (db.SaveProjectGitCheckParams, error) {
	result := db.SaveProjectGitCheckParams{
		ProjectID: row.ProjectID, Generation: row.Generation, NextCheckAt: next,
	}
	if err := h.fetchGitCandidate(ctx, row, &result, restore); err != nil {
		result.LastError = sanitizeGitCheckError(err)
		if result.RunbooksCheckedSha == "" {
			result.PendingRunbooks = ""
		}
	}
	result.CheckedAt = time.Now().Unix()
	return result, h.saveGitCheck(ctx, row, result, restore)
}

func (h *StepHandler) saveGitCheck(
	ctx context.Context,
	row db.ProjectGitStep,
	result db.SaveProjectGitCheckParams,
	restore bool,
) error {
	return h.repo.WithProjectStepsTx(
		ctx,
		row.ProjectID,
		func(q *db.Queries) error {
			current, err := q.GetProjectGitSteps(ctx, row.ProjectID)
			if errors.Is(err, sql.ErrNoRows) {
				return errStaleStepPreview
			}
			if err != nil {
				return err
			}
			if current.Generation != row.Generation ||
				current.AppliedSha != row.AppliedSha ||
				current.AppliedArgocdSnapshot != row.AppliedArgocdSnapshot ||
				(current.PendingSha != row.PendingSha && current.PendingSha != result.PendingSha) {
				// A concurrent check or import won the race. Do not
				// restore an older preview or workload boundary.
				markGitRecheckIfActive(h.repo.DB, row.ProjectID)
				return errStaleStepPreview
			}
			// A release checks immediately without claiming a poll slot.
			// Preserve a concurrent change to the next scheduled check.
			if result.NextCheckAt == row.NextCheckAt {
				result.NextCheckAt = current.NextCheckAt
			}
			if result.PendingSha != "" &&
				result.PendingSha == current.AppliedSha &&
				!restore && current.PendingSha != current.AppliedSha {
				// Keep a same-commit preview staged for manual edit review.
				if err := clearAppliedGitPreview(ctx, q, current, &result); err != nil {
					return err
				}
			}
			if result.RunbooksCheckedSha == current.AppliedRunbooksSha {
				result.PendingRunbooks = ""
			}
			return q.SaveProjectGitCheck(ctx, result)
		},
	)
}

func clearAppliedGitPreview(
	ctx context.Context,
	q *db.Queries,
	current db.ProjectGitStep,
	result *db.SaveProjectGitCheckParams,
) error {
	if current.AppliedSourceJson == "" && result.PendingArgocdSnapshot == "" {
		// Backfill the applied source for a legacy steps-only project.
		var stored repository.StoredGitStepSource
		if err := json.Unmarshal([]byte(current.SourceJson), &stored); err != nil {
			return err
		}
		source, err := json.Marshal(normalizeGitSource(stored.Source))
		if err != nil {
			return err
		}
		if err := q.BackfillProjectGitAppliedSource(
			ctx, db.BackfillProjectGitAppliedSourceParams{
				AppliedSourceJson: string(source),
				ProjectID:         current.ProjectID,
			},
		); err != nil {
			return err
		}
	} else if !appliedSourceMatches(current) {
		return nil
	}
	result.PendingSha = ""
	result.PendingSteps = ""
	result.PendingArgocdSnapshot = ""
	return nil
}

func (h *StepHandler) fetchGitCandidate(
	ctx context.Context,
	row db.ProjectGitStep,
	result *db.SaveProjectGitCheckParams,
	restore bool,
) error {
	var source repository.StoredGitStepSource
	if err := json.Unmarshal([]byte(row.SourceJson), &source); err != nil {
		return errors.New("saved Git source is invalid")
	}
	// Only skip fetching after this source has been checked for runbooks.
	known := row.RunbooksCheckedSha
	if row.LastError != "" || restore {
		known = ""
	}
	credential, err := h.repo.DecryptGitCredential(source.EncryptedCredential)
	if err != nil {
		preservePendingGitCheck(row, result)
		return err
	}
	folder := normalizeGitSource(source.Source).Folder
	var baseDenyPaths []string
	if row.AppliedArgocdSnapshot != "" {
		appliedSnap, decErr := h.repo.DecryptGitArgoSnapshot(
			row.AppliedArgocdSnapshot,
		)
		if decErr != nil {
			result.PendingSha = ""
			result.PendingSteps = ""
			result.PendingArgocdSnapshot = ""
			return decErr
		}
		if appliedSnap.Manifest.WorkloadPath != "" {
			baseDenyPaths = append(
				baseDenyPaths, appliedSnap.Manifest.WorkloadPath,
			)
		}
	}
	var (
		fetched      bool
		hasStepsFile bool
		fetchedSteps []stepdefinition.Definition
		fetchedArgo  *gitargocd.Snapshot
	)
	fetchFn := h.fetchCommit
	if fetchFn == nil {
		fetchFn = gitsteps.FetchCommit
	}
	sha, err := fetchFn(
		ctx,
		h.repo.ArtifactClient.HTTP.Transport,
		source.Source,
		known,
		credential,
		func(_ string, reader *gitsteps.CommitReader) error {
			fetched = true
			var readErr error
			hasStepsFile, readErr = reader.HasFile(folder, "steps.yaml")
			if readErr != nil {
				return readErr
			}
			hasArgoFile, readErr := reader.HasFile(
				folder, gitargocd.ManifestFile,
			)
			if readErr != nil {
				return readErr
			}
			hasBooks, readErr := reader.HasFile(
				folder,
				gitsteps.RunbooksManifest,
			)
			if readErr != nil {
				return readErr
			}
			if !hasStepsFile && !hasArgoFile && !hasBooks {
				return fmt.Errorf(
					"cannot find steps.yaml or %s in %q or a runbook manifest",
					gitargocd.ManifestFile,
					folder,
				)
			}
			denyPaths := append([]string(nil), baseDenyPaths...)
			if hasArgoFile {
				snap, snapErr := gitargocd.ReadSnapshot(reader, folder)
				if snapErr != nil {
					return snapErr
				}
				fetchedArgo = &snap
				denyPaths = append(denyPaths, snap.Manifest.WorkloadPath)
			}
			if hasBooks {
				books, bookErr := gitsteps.ReadRunbooks(
					reader,
					folder,
					denyPaths...)
				if fetchedArgo != nil &&
					fetchedArgo.Manifest.ValidateWorkloadLayout(
						folder,
						path.Join(folder, "runbooks"),
					) != nil {
					return gitargocd.ErrWorkloadLayout
				}
				if bookErr != nil {
					result.RunbooksError = "Cannot read runbooks/runbooks.yaml. Check the manifest, file paths and limits."
				} else {
					data, encodeErr := json.Marshal(books)
					if encodeErr != nil {
						return encodeErr
					}
					result.PendingRunbooks = string(data)
				}
			} else if row.AppliedRunbooksSha != "" {
				result.RunbooksError = "The runbook manifest is missing. The approved runbooks are unchanged."
			}
			if hasStepsFile {
				fetchedSteps, readErr = gitsteps.ReadSteps(
					reader, folder, denyPaths...,
				)
				if readErr != nil {
					return readErr
				}
			}
			return nil
		},
	)
	if err != nil {
		result.PendingRunbooks = ""
		if sha == "" || ctx.Err() != nil ||
			errors.Is(err, context.DeadlineExceeded) ||
			errors.Is(err, context.Canceled) {
			// Preserve an already staged preview across transient fetch errors.
			preservePendingGitCheck(row, result)
		}
		return err
	}
	if !fetched {
		preservePendingGitCheck(row, result)
		return nil
	}
	// Publish the checked SHA only after the whole candidate validates.
	// Otherwise a rejected steps manifest looks like a runbook-only source.
	var pendingSteps string
	if hasStepsFile {
		if err := prepareGitSteps(
			ctx, h.repo, row.ProjectID, fetchedSteps,
		); err != nil {
			return err
		}
		data, err := json.Marshal(fetchedSteps)
		if err != nil {
			return err
		}
		pendingSteps = string(data)
	}
	var pendingArgo string
	if fetchedArgo != nil {
		if _, err := h.validateGitArgoSnapshot(
			ctx, h.repo.Queries, row.ProjectID, *fetchedArgo, false,
		); err != nil {
			return err
		}
		ciphertext, err := h.repo.EncryptGitArgoSnapshot(*fetchedArgo)
		if err != nil {
			return err
		}
		pendingArgo = ciphertext
	}
	result.RunbooksCheckedSha = sha
	if !hasStepsFile && fetchedArgo == nil {
		return nil
	}
	result.PendingSha = sha
	result.PendingSteps = pendingSteps
	result.PendingArgocdSnapshot = pendingArgo
	return nil
}

func preservePendingGitCheck(
	row db.ProjectGitStep,
	result *db.SaveProjectGitCheckParams,
) {
	result.PendingRunbooks = row.PendingRunbooks
	result.RunbooksCheckedSha = row.RunbooksCheckedSha
	result.RunbooksError = row.RunbooksError
	result.PendingSha = row.PendingSha
	result.PendingSteps = row.PendingSteps
	result.PendingArgocdSnapshot = row.PendingArgocdSnapshot
}
