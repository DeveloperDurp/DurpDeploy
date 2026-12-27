package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"path"
	"time"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gitargocd"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/stepdefinition"
)

var errGitExportInvalid = errors.New("project configuration cannot be exported")

// swagger:route GET /projects/{id}/steps/git-export steps exportGitSteps
//
// Download the project's current steps and any managed ArgoCD configuration
// and applied workload files as an initial Git checkout archive.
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
	includeArgoFlag := r.URL.Query().Get("include_argocd") == "true"
	payload, err := h.loadGitExport(
		r.Context(), projectID, false, includeArgoFlag,
	)
	var data []byte
	if err == nil {
		data, err = payload.zip()
	}
	writeGitZIP(w, r, "durpdeploy-steps.zip", data, err)
}

func (payload gitExportPayload) zip() ([]byte, error) {
	files, _, _, err := payload.buildFiles()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errGitExportInvalid, err)
	}
	return gitargocd.ZipFiles(files)
}

func writeGitZIP(
	w http.ResponseWriter,
	r *http.Request,
	filename string,
	data []byte,
	err error,
) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		RespondError(w, http.StatusNotFound, "Project not found")
		return
	case errors.Is(err, errGitExportInvalid),
		errors.Is(err, errArgoGitExternalApp):
		RespondError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		slog.Error("cannot load project for Git export", "error", err)
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot export Git configuration",
		)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().
		Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, filename, time.Time{}, bytes.NewReader(data))
}

// swagger:model GitExportPushRequest
type gitExportPushRequest struct {
	Branch             string `json:"branch,omitempty"`
	CommitMessage      string `json:"commit_message,omitempty"`
	CreateMergeRequest *bool  `json:"create_merge_request,omitempty"`
	MergeRequestTitle  string `json:"merge_request_title,omitempty"`
	IncludeArgoCD      bool   `json:"include_argocd,omitempty"`
	gitsteps.HTTPSCredential
}

// swagger:route POST /projects/{id}/steps/git-export/push steps pushGitStepsExport
//
// Commit and push the project's current steps and any managed ArgoCD
// configuration and applied workload files to a new branch in the configured
// Git repository, optionally requesting a merge request.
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
	h.pushGitAPI(w, r, h.pushGitExport)
}

func (h *StepHandler) pushGitAPI(
	w http.ResponseWriter,
	r *http.Request,
	push func(context.Context, int64, gitExportPushRequest) (gitsteps.PushResult, error),
) {
	projectID, ok := h.requireGitProjectAdmin(w, r)
	if !ok {
		return
	}
	var input gitExportPushRequest
	if !readJSONBool(w, r, &input) {
		return
	}
	result, err := push(r.Context(), projectID, input)
	switch {
	case err == nil:
		RespondJSON(w, http.StatusCreated, result)
	case errors.Is(err, sql.ErrNoRows):
		RespondError(w, http.StatusNotFound, "Git source not configured")
	case errors.Is(err, gitsteps.ErrPushInvalid):
		RespondError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errGitExportInvalid),
		errors.Is(err, errArgoGitExternalApp),
		errors.Is(err, gitsteps.ErrBranchExists),
		errors.Is(err, gitsteps.ErrNoExportChanges),
		errors.Is(err, gitsteps.ErrBaseBranchMissing):
		RespondError(w, http.StatusConflict, err.Error())
	case errors.Is(err, gitsteps.ErrPushFailed):
		RespondError(w, http.StatusBadGateway, err.Error())
	default:
		slog.Error("cannot push Git export", "error", err)
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot push Git export",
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
	payload, err := h.loadGitExport(
		ctx, projectID, true, input.IncludeArgoCD,
	)
	if err != nil {
		return gitsteps.PushResult{}, err
	}
	return h.pushGitPayload(ctx, input, payload)
}

func (h *StepHandler) pushGitPayload(
	ctx context.Context, input gitExportPushRequest, payload gitExportPayload,
) (gitsteps.PushResult, error) {
	files, replaceFolders, preservePaths, err := payload.buildFiles()
	if err != nil {
		return gitsteps.PushResult{}, fmt.Errorf(
			"%w: %w",
			errGitExportInvalid,
			err,
		)
	}
	credential := input.HTTPSCredential
	if credential == (gitsteps.HTTPSCredential{}) &&
		payload.stored.EncryptedCredential != "" {
		credential, err = h.repo.DecryptGitCredential(
			payload.stored.EncryptedCredential,
		)
		if err != nil {
			return gitsteps.PushResult{}, err
		}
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
	var validateBase func(reader *gitsteps.CommitReader) error
	if !payload.includeArgo &&
		(payload.includeSteps || payload.includeRunbooks) {
		validateBase = payload.validateBase
	}
	return gitsteps.PushFiles(
		ctx,
		h.repo.ArtifactClient.HTTP.Transport,
		files,
		replaceFolders,
		preservePaths,
		gitsteps.PushRequest{
			Source:             payload.stored.Source,
			TargetBranch:       input.Branch,
			CommitMessage:      input.CommitMessage,
			AuthorName:         authorName,
			AuthorEmail:        authorEmail,
			CreateMergeRequest: createMR,
			MergeRequestTitle:  input.MergeRequestTitle,
			Credential:         credential,
			ValidateBase:       validateBase,
		},
	)
}

type gitExportPayload struct {
	stored          repository.StoredGitStepSource
	folder          string
	steps           []stepdefinition.Definition
	runbooks        []gitsteps.Runbook
	includeSteps    bool
	includeRunbooks bool
	includeArgo     bool
	argoManifest    gitargocd.Manifest
	argoFiles       map[string][]byte
}

func (p gitExportPayload) validateBase(reader *gitsteps.CommitReader) error {
	targetFolder := p.folder
	if targetFolder == "" {
		targetFolder = gitsteps.DefaultFolder
	}
	reserved := []string{targetFolder}
	if p.includeRunbooks {
		reserved = []string{path.Join(targetFolder, "runbooks")}
	} else if targetFolder == "." {
		reserved = []string{"steps", "steps.yaml"}
	}

	seen := make(map[string]bool, 3)
	for _, candidate := range []string{
		targetFolder, gitsteps.DefaultFolder, ".",
	} {
		if seen[candidate] {
			continue
		}
		seen[candidate] = true
		hasArgo, err := reader.HasFile(
			candidate, gitargocd.ManifestFile,
		)
		if err != nil {
			return err
		}
		if !hasArgo {
			continue
		}
		raw, err := reader.File(
			candidate,
			gitargocd.ManifestFile,
			gitargocd.MaxManifestBytes,
		)
		if err != nil {
			return fmt.Errorf("%w: %w", errGitExportInvalid, err)
		}
		manifest, err := gitargocd.DecodeManifest(raw)
		if err != nil {
			return fmt.Errorf("%w: %w", errGitExportInvalid, err)
		}
		if err := manifest.ValidateWorkloadLayout(
			candidate, reserved...,
		); err != nil {
			return fmt.Errorf("%w: %w", errGitExportInvalid, err)
		}
	}
	return nil
}

func (p gitExportPayload) buildFiles() (
	files map[string][]byte,
	replaceFolders []string,
	preservePaths []string,
	err error,
) {
	folder := p.folder
	if folder == "" {
		folder = gitsteps.DefaultFolder
	}
	if p.includeRunbooks {
		files, err = gitsteps.ExportRunbooks(folder, p.runbooks)
		return files, gitsteps.RunbookReplaceFolders(folder, files), nil, err
	}
	files = make(map[string][]byte)
	if p.includeSteps {
		stepFiles, err := gitsteps.ExportFilesForFolder(folder, p.steps)
		if err != nil {
			return nil, nil, nil, err
		}
		for relPath, content := range stepFiles {
			fullPath := relPath
			if folder != "." {
				fullPath = path.Join(folder, relPath)
			}
			files[fullPath] = []byte(content)
		}
		replaceFolders = append(
			replaceFolders,
			gitsteps.ExportReplaceFolders(folder, stepFiles)...,
		)
		if folder != "." {
			preservePaths = append(preservePaths, path.Join(folder, "runbooks"))
		}
		if folder != "." && !p.includeArgo {
			preservePaths = append(
				preservePaths,
				path.Join(folder, gitargocd.ManifestFile),
			)
		}
	}
	if p.includeArgo {
		argoFiles, argoReplace, err := gitargocd.ExportFiles(
			folder, p.argoManifest, p.argoFiles,
		)
		if err != nil {
			return nil, nil, nil, err
		}
		maps.Copy(files, argoFiles)
		replaceFolders = append(replaceFolders, argoReplace...)
	}
	return files, replaceFolders, preservePaths, nil
}

func (h *StepHandler) loadGitExport(
	ctx context.Context,
	projectID int64,
	requireSource, explicitIncludeArgo bool,
) (gitExportPayload, error) {
	result := gitExportPayload{folder: gitsteps.DefaultFolder}
	err := h.repo.WithProjectStepApprovalTx(
		ctx,
		projectID,
		func(q *db.Queries) error {
			steps, err := h.loadGitExportSteps(ctx, q, projectID)
			if err != nil {
				return err
			}
			result.steps = steps
			return h.loadGitExportArgo(
				ctx, q, projectID, requireSource, explicitIncludeArgo, &result,
			)
		},
	)
	return result, err
}

func (h *StepHandler) loadGitExportSteps(
	ctx context.Context,
	q *db.Queries,
	projectID int64,
) ([]stepdefinition.Definition, error) {
	rows, err := q.ListStepsByProjectPaginated(
		ctx,
		db.ListStepsByProjectPaginatedParams{
			ProjectID: projectID, Limit: gitsteps.MaxSteps + 1,
		},
	)
	if err != nil {
		return nil, err
	}
	if len(rows) > gitsteps.MaxSteps {
		return nil, fmt.Errorf(
			"%w: at most %d steps",
			errGitExportInvalid,
			gitsteps.MaxSteps,
		)
	}
	storedSteps, err := loadGitSteps(ctx, q, rows)
	if err != nil {
		return nil, err
	}
	steps := make([]stepdefinition.Definition, len(storedSteps))
	for i, row := range storedSteps {
		steps[i] = row.Definition
		steps[i].SortOrder = 0
	}
	txRepo := *h.repo
	txRepo.Queries = q
	if err := prepareGitSteps(ctx, &txRepo, projectID, steps); err != nil {
		return nil, fmt.Errorf("%w: %w", errGitExportInvalid, err)
	}
	return steps, nil
}

func (h *StepHandler) loadGitExportArgo(
	ctx context.Context,
	q *db.Queries,
	projectID int64,
	requireSource, explicitIncludeArgo bool,
	result *gitExportPayload,
) error {
	targets, err := q.ListArgoPackageConfigsByProject(ctx, projectID)
	if err != nil {
		return err
	}
	row, hasGitRow, err := loadGitExportSourceRow(
		ctx, q, projectID, requireSource, result,
	)
	if err != nil {
		return err
	}
	_, pkgErr := q.GetProjectArtifactRepository(ctx, projectID)
	if pkgErr != nil && !errors.Is(pkgErr, sql.ErrNoRows) {
		return pkgErr
	}
	hasAppliedArgo := hasGitRow && row.AppliedArgocdSnapshot != ""
	includeArgo := hasAppliedArgo ||
		(len(targets) > 0 && (explicitIncludeArgo || pkgErr != nil))
	result.includeArgo = includeArgo
	result.includeSteps = len(result.steps) > 0 || !includeArgo ||
		(hasGitRow && row.AppliedStepsRevision != "")
	if hasGitRow && row.PendingArgocdSnapshot != "" {
		if err := h.validateExportArgoLayout(
			row.PendingArgocdSnapshot, result.folder,
		); err != nil {
			return err
		}
	}
	if !includeArgo {
		return nil
	}
	if err := ensureArgoGitManagedMode(ctx, q, projectID); err != nil {
		return err
	}
	manifest := gitargocd.Manifest{
		Version:      1,
		WorkloadPath: gitargocd.DefaultWorkloadPath,
		ManifestPath: ".",
	}
	applied, hasApplied, err := h.loadAppliedArgoExport(
		row, hasGitRow, requireSource, result.stored.RepositoryURL,
	)
	if err != nil {
		return err
	}
	if hasApplied {
		manifest = applied.Manifest
		result.argoFiles = applied.Files
	}
	manifest.Targets = buildExportTargets(targets)
	if err := manifest.NormalizeAndValidate(); err != nil {
		return fmt.Errorf("%w: %w", errGitExportInvalid, err)
	}
	if err := manifest.ValidateWorkloadLayout(result.folder); err != nil {
		return fmt.Errorf("%w: %w", errGitExportInvalid, err)
	}
	if hasApplied {
		exportSnap := applied
		exportSnap.Manifest = manifest
		if _, err := h.validateGitArgoSnapshot(
			ctx, q, projectID, exportSnap, true,
		); err != nil {
			return fmt.Errorf("%w: %w", errGitExportInvalid, err)
		}
	}
	result.argoManifest = manifest
	return nil
}

func loadGitExportSourceRow(
	ctx context.Context,
	q *db.Queries,
	projectID int64,
	requireSource bool,
	result *gitExportPayload,
) (db.ProjectGitStep, bool, error) {
	row, gitErr := q.GetProjectGitSteps(ctx, projectID)
	if gitErr != nil {
		if requireSource || !errors.Is(gitErr, sql.ErrNoRows) {
			return db.ProjectGitStep{}, false, gitErr
		}
		return db.ProjectGitStep{}, false, nil
	}
	if err := json.Unmarshal([]byte(row.SourceJson), &result.stored); err != nil {
		if requireSource {
			return db.ProjectGitStep{}, false, errors.New(
				"saved Git source is invalid",
			)
		}
		return row, true, nil
	}
	if result.stored.Folder != "" {
		result.folder = result.stored.Folder
	}
	return row, true, nil
}

func (h *StepHandler) validateExportArgoLayout(
	ciphertext, folder string, reserved ...string,
) error {
	snapshot, decErr := h.repo.DecryptGitArgoSnapshot(ciphertext)
	if decErr != nil {
		return fmt.Errorf("%w: %w", errGitExportInvalid, decErr)
	}
	if err := snapshot.Manifest.ValidateWorkloadLayout(folder, reserved...); err != nil {
		return fmt.Errorf("%w: %w", errGitExportInvalid, err)
	}
	return nil
}

func (h *StepHandler) loadAppliedArgoExport(
	row db.ProjectGitStep,
	hasGitRow, requireSource bool,
	configuredRepo string,
) (gitargocd.Snapshot, bool, error) {
	if !hasGitRow || row.AppliedArgocdSnapshot == "" {
		return gitargocd.Snapshot{}, false, nil
	}
	if requireSource {
		if err := verifyAppliedArgoExportRepo(
			row.AppliedArgocdSourceJson, configuredRepo,
		); err != nil {
			return gitargocd.Snapshot{}, false, err
		}
	}
	applied, err := h.repo.DecryptGitArgoSnapshot(row.AppliedArgocdSnapshot)
	if err != nil {
		return gitargocd.Snapshot{}, false, fmt.Errorf(
			"%w: %w", errGitExportInvalid, err,
		)
	}
	return applied, true, nil
}

func verifyAppliedArgoExportRepo(
	appliedSourceJSON, configuredRepo string,
) error {
	if appliedSourceJSON == "" {
		return fmt.Errorf(
			"%w: applied workloads have no recorded source repository; approve a revision from the configured repository before pushing",
			errGitExportInvalid,
		)
	}
	var appliedSource gitsteps.Source
	if err := json.Unmarshal([]byte(appliedSourceJSON), &appliedSource); err != nil {
		return fmt.Errorf(
			"%w: saved applied Git ArgoCD source is invalid",
			errGitExportInvalid,
		)
	}
	if !sameGitEndpoint(appliedSource.RepositoryURL, configuredRepo) {
		return fmt.Errorf(
			"%w: applied workloads came from a different Git repository; approve a revision from the configured repository before pushing",
			errGitExportInvalid,
		)
	}
	return nil
}

func buildExportTargets(
	targets []db.ListArgoPackageConfigsByProjectRow,
) map[string]gitargocd.TargetConfig {
	if len(targets) == 0 {
		return nil
	}
	out := make(map[string]gitargocd.TargetConfig, len(targets))
	for _, target := range targets {
		out[target.EnvironmentName] = gitargocd.TargetConfig{
			ManifestPath: target.ManifestPath,
		}
	}
	return out
}
