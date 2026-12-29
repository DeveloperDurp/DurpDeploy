package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/provenance"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/stepdefinition"

	"github.com/pmezard/go-difflib/difflib"
	"go.yaml.in/yaml/v3"
)

const (
	maxStepDiffInputBytes = 64 << 10
	maxStepDiffInputLines = 1000
	maxPreviewDiffBytes   = 256 << 10
	gitDiffOmittedMessage = "Diff omitted because step content exceeds preview diff limits."
	gitBundleRedactedMsg  = "Diff redacted because file contains private key material."
)

var gitBundlePrivateKeyPattern = regexp.MustCompile(
	`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`,
)

// swagger:model GitStepApproval
type gitStepsRequest struct {
	PreviewToken       string `json:"preview_token"`
	ConfirmReplacement bool   `json:"confirm_replacement,omitempty"`
}

// swagger:model GitAnsibleBundleFileChange
type gitAnsibleBundleFileChange struct {
	Path      string `json:"path"`
	Action    string `json:"action"`
	SizeBytes int    `json:"size_bytes,omitempty"`
	Diff      string `json:"diff,omitempty"`
}

// swagger:model GitAnsibleBundleSummary
type gitAnsibleBundleSummary struct {
	FileCount   int                          `json:"file_count"`
	TotalBytes  int                          `json:"total_bytes"`
	FileChanges []gitAnsibleBundleFileChange `json:"file_changes,omitempty"`
}

// swagger:model GitStepChange
type gitStepChange struct {
	Name          string                   `json:"name"`
	StepID        int64                    `json:"step_id,omitempty"`
	Action        string                   `json:"action"`
	FromPosition  int                      `json:"from_position,omitempty"`
	ToPosition    int                      `json:"to_position,omitempty"`
	Diff          string                   `json:"diff,omitempty"`
	AnsibleBundle *gitAnsibleBundleSummary `json:"ansible_bundle,omitempty"`
}

// swagger:model GitStepsResult
type gitStepsResult struct {
	Changes              []gitStepChange        `json:"changes"`
	ArgoCD               *gitArgoPreviewSummary `json:"argocd,omitempty"`
	RequiresConfirmation bool                   `json:"requires_confirmation"`
	PreviewToken         string                 `json:"preview_token,omitempty"`
	StepsRevision        string                 `json:"steps_revision,omitempty"`
	RepositoryURL        string                 `json:"repository_url"`
	Branch               string                 `json:"branch"`
	Folder               string                 `json:"folder,omitempty"`
	CommitSHA            string                 `json:"commit_sha"`
}

// swagger:route GET /projects/{id}/steps/git-preview steps previewGitSteps
//
// Preview the branch revision staged by the periodic Git check.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:GitStepsResult
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	409: body:ConflictError
func (h *StepHandler) PreviewGitSteps(w http.ResponseWriter, r *http.Request) {
	h.gitSteps(w, r, false)
}

// swagger:route POST /projects/{id}/steps/git-import steps importGitSteps
//
// Approve and apply a staged branch revision in one transaction.
//
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:GitStepsResult
//	400: body:BadRequestError
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	409: body:ConflictError
func (h *StepHandler) ImportGitSteps(w http.ResponseWriter, r *http.Request) {
	h.gitSteps(w, r, true)
}

// swagger:parameters importGitSteps
//
//nolint:unused // Used by Swagger specification generation.
type gitStepsParams struct {
	// in:body
	// required:true
	Body gitStepsRequest `json:"body"`
}

var (
	errStaleStepPreview = errors.New(
		"step preview changed; review the current preview",
	)
	errConfirmStepImport = errors.New(
		"confirm_replacement is required for this preview",
	)
	errAmbiguousStepName = errors.New(
		"resolve duplicate project step names before importing",
	)
	errNoGitPreview        = errors.New("no Git revision is awaiting approval")
	errGitCandidateInvalid = errors.New(
		"staged Git steps fail current validation",
	)
)

func (h *StepHandler) gitSteps(
	w http.ResponseWriter,
	r *http.Request,
	apply bool,
) {
	projectID, ok := requireExistingProject(w, r, h.repo)
	if !ok {
		return
	}
	var input gitStepsRequest
	if apply {
		if !readJSONBool(w, r, &input) {
			return
		}
		if input.PreviewToken == "" {
			RespondError(w, http.StatusBadRequest, "preview_token is required")
			return
		}

	}
	result, err := h.processGitSteps(r.Context(), projectID, input, apply)
	if err == nil && !apply {
		redactGitArgoPreviewForReader(r.Context(), result.ArgoCD)
		redactGitStepPreviewForReader(r.Context(), &result)
	}
	writeGitStepResult(w, result, err)
}

func redactGitStepPreviewForReader(
	ctx context.Context,
	result *gitStepsResult,
) {
	if result == nil || auth.CanAuthor(ctx) {
		return
	}
	for i := range result.Changes {
		if result.Changes[i].AnsibleBundle == nil {
			continue
		}
		result.Changes[i].Diff = ""
		for j := range result.Changes[i].AnsibleBundle.FileChanges {
			result.Changes[i].AnsibleBundle.FileChanges[j].Diff = ""
		}
	}
}

type releaseGitImportErr struct {
	sentinel error
	err      error
}

func (e releaseGitImportErr) Error() string { return e.err.Error() }

func (e releaseGitImportErr) Unwrap() []error {
	return []error{e.sentinel, e.err}
}

// ApplyGitImportInTx applies a staged Git preview inside an existing
// project-locked serializable transaction (used by atomic release creation).
func (h *StepHandler) ApplyGitImportInTx(
	ctx context.Context,
	q *db.Queries,
	projectID int64,
	previewToken string,
	confirmReplacement bool,
	checked handler.ReleaseGitRevision,
) (provenance.Source, bool, error) {
	var res gitStepsResult
	var err error
	imported := true
	if checked.SHA != "" {
		res, imported, err = h.applyReleaseGitSteps(ctx, q, projectID, checked)
	} else {
		res, err = h.applyGitStepsInTx(ctx, q, projectID, gitStepsRequest{
			PreviewToken:       previewToken,
			ConfirmReplacement: confirmReplacement,
		})
	}
	if err == nil {
		return provenance.Source{
			RepositoryURL: res.RepositoryURL,
			CommitSHA:     res.CommitSHA,
		}, imported, nil
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return provenance.Source{}, false, handler.ErrReleaseGitImportNotFound
	case errors.Is(err, errConfirmStepImport) && checked.SHA != "":
		return provenance.Source{}, false, releaseGitImportErr{
			sentinel: handler.ErrReleaseGitImportConflict,
			err: errors.New(
				"review the pending Git revision before replacing manual edits, reordering local steps, or removing steps",
			),
		}
	case errors.Is(err, errConfirmStepImport):
		return provenance.Source{}, false, releaseGitImportErr{
			sentinel: handler.ErrReleaseGitImportConflict,
			err: errors.New(
				"confirm_git_replacement is required for this preview",
			),
		}
	case errors.Is(err, errNoGitPreview),
		errors.Is(err, errStaleStepPreview),
		errors.Is(err, errAmbiguousStepName),
		errors.Is(err, errGitCandidateInvalid),
		errors.Is(err, errGitArgoCandidateInvalid),
		errors.Is(err, errGitArgoTargetBusy),
		errors.Is(err, errArgoGitExternalApp):
		return provenance.Source{}, false, releaseGitImportErr{
			sentinel: handler.ErrReleaseGitImportConflict,
			err:      err,
		}
	default:
		return provenance.Source{}, false, err
	}
}

func (h *StepHandler) processGitSteps(
	ctx context.Context, projectID int64, input gitStepsRequest, apply bool,
) (gitStepsResult, error) {
	if apply {
		var result gitStepsResult
		err := h.repo.WithProjectStepApprovalTx(
			ctx,
			projectID,
			func(q *db.Queries) error {
				var applyErr error
				result, applyErr = h.applyGitStepsInTx(ctx, q, projectID, input)
				return applyErr
			},
		)
		return result, err
	}
	var result gitStepsResult
	err := h.repo.WithReadTx(ctx, func(q *db.Queries) error {
		row, err := q.GetProjectGitSteps(ctx, projectID)
		if err != nil {
			return err
		}
		plan, err := h.gitPlanFromSource(ctx, q, row, false)
		if err != nil {
			return err
		}
		result = plan.result
		return nil
	})
	return result, err
}

func (h *StepHandler) applyGitStepsInTx(
	ctx context.Context,
	q *db.Queries,
	projectID int64,
	input gitStepsRequest,
) (gitStepsResult, error) {
	row, err := q.GetProjectGitSteps(ctx, projectID)
	if err != nil {
		return gitStepsResult{}, err
	}
	plan, err := h.gitPlanFromSource(ctx, q, row, true)
	if err != nil {
		return gitStepsResult{}, err
	}
	result := plan.result
	if input.PreviewToken != result.PreviewToken {
		return gitStepsResult{}, errStaleStepPreview
	}
	if result.RequiresConfirmation && !input.ConfirmReplacement {
		return gitStepsResult{}, errConfirmStepImport
	}
	return h.applyGitPlanInTx(ctx, q, row, plan)
}

func (h *StepHandler) applyGitPlanInTx(
	ctx context.Context, q *db.Queries, row db.ProjectGitStep, plan gitStepPlan,
) (gitStepsResult, error) {
	projectID, result := row.ProjectID, plan.result
	var err error
	if plan.hasSteps {
		if err := plan.apply(ctx, q, projectID); err != nil {
			return gitStepsResult{}, err
		}
	}
	appliedStepsRev := row.AppliedStepsRevision
	if plan.hasSteps {
		appliedStepsRev = result.StepsRevision
	}
	appliedArgoRev := row.AppliedArgocdRevision
	appliedArgoSource := row.AppliedArgocdSourceJson
	appliedArgoSnap := row.AppliedArgocdSnapshot
	if plan.argo != nil {
		appliedArgoRev, appliedArgoSource, appliedArgoSnap, err = plan.argo.apply(
			ctx,
			h.repo,
			q,
			projectID,
			plan.source,
			result.CommitSHA,
		)
		if err != nil {
			return gitStepsResult{}, err
		}
	}
	appliedSourceBytes, err := json.Marshal(
		normalizeGitSource(plan.source),
	)
	if err != nil {
		return gitStepsResult{}, err
	}
	result.PreviewToken = ""
	if err := q.SetAppliedProjectGitSHA(ctx, db.SetAppliedProjectGitSHAParams{
		ProjectID:               projectID,
		AppliedSha:              result.CommitSHA,
		AppliedSourceJson:       string(appliedSourceBytes),
		AppliedStepsRevision:    appliedStepsRev,
		AppliedArgocdRevision:   appliedArgoRev,
		AppliedArgocdSourceJson: appliedArgoSource,
		AppliedArgocdSnapshot:   appliedArgoSnap,
	}); err != nil {
		return gitStepsResult{}, err
	}
	return result, nil
}

func writeGitStepResult(
	w http.ResponseWriter,
	result gitStepsResult,
	err error,
) {
	switch {
	case err == nil:
		RespondJSON(w, http.StatusOK, result)
	case errors.Is(err, sql.ErrNoRows):
		RespondError(w, http.StatusNotFound, "Git source not configured")
	case errors.Is(err, errNoGitPreview), errors.Is(err, errStaleStepPreview),
		errors.Is(err, errConfirmStepImport), errors.Is(err, errAmbiguousStepName),
		errors.Is(err, errGitCandidateInvalid),
		errors.Is(err, errGitArgoCandidateInvalid),
		errors.Is(err, errArgoGitExternalApp),
		errors.Is(err, errGitArgoTargetBusy):
		RespondError(w, http.StatusConflict, err.Error())
	default:
		slog.Error("git step transaction failed", "error", err)
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot process Git revision",
		)
	}
}

func (h *StepHandler) gitPlanFromSource(
	ctx context.Context, q *db.Queries, row db.ProjectGitStep, apply bool,
) (gitStepPlan, error) {
	projectID := row.ProjectID
	if row.PendingSha == "" ||
		(row.PendingSteps == "" && row.PendingArgocdSnapshot == "") {
		return gitStepPlan{}, errNoGitPreview
	}
	if row.AppliedArgocdSnapshot != "" {
		if _, err := h.repo.DecryptGitArgoSnapshot(
			row.AppliedArgocdSnapshot,
		); err != nil {
			return gitStepPlan{}, err
		}
	}
	var source gitsteps.Source
	if err := json.Unmarshal([]byte(row.SourceJson), &source); err != nil {
		return gitStepPlan{}, err
	}
	source = normalizeGitSource(source)
	plan := gitStepPlan{
		result: gitStepsResult{Changes: []gitStepChange{}},
		source: source,
	}
	var tokenParts []string
	if row.PendingSteps != "" {
		var desired []stepdefinition.Definition
		if err := json.Unmarshal([]byte(row.PendingSteps), &desired); err != nil {
			return gitStepPlan{}, err
		}
		if apply {
			txRepo := *h.repo
			txRepo.Queries = q
			if err := validateGitApproval(
				ctx, &txRepo, projectID, desired,
			); err != nil {
				return gitStepPlan{}, err
			}
		}
		stepPlan, err := planGitSteps(ctx, q, projectID, desired, !apply)
		if err != nil {
			return gitStepPlan{}, err
		}
		stepPlan.hasSteps = true
		stepPlan.source = source
		plan = stepPlan
		plan.result.StepsRevision, err = gitsteps.StepsRevision(desired)
		if err != nil {
			return gitStepPlan{}, err
		}
		tokenParts = append(tokenParts, "steps:"+plan.result.PreviewToken)
	}
	if row.PendingArgocdSnapshot != "" {
		argoPlan, err := h.buildGitArgoPlan(ctx, q, row, source, apply)
		if err != nil {
			return gitStepPlan{}, err
		}
		plan.argo = argoPlan
		summary := argoPlan.summary
		plan.result.ArgoCD = &summary
		if argoPlan.requiresConfirmation {
			plan.result.RequiresConfirmation = true
		}
		tokenParts = append(tokenParts, "argocd:"+argoPlan.tokenPart)
	}
	result := &plan.result
	result.RepositoryURL = source.RepositoryURL
	result.Branch = source.Branch
	result.Folder = source.Folder
	result.CommitSHA = row.PendingSha
	result.PreviewToken = gitsteps.Revision([]byte(
		row.Generation + row.PendingSha + strings.Join(tokenParts, "|"),
	))
	return plan, nil
}

func validateGitApproval(
	ctx context.Context, repo *repository.Repository, projectID int64,
	desired []stepdefinition.Definition,
) error {
	prepared := slices.Clone(desired)
	for i := range prepared {
		prepared[i] = prepared[i].Clone()
		prepared[i].SortOrder = 0
	}
	if err := prepareGitSteps(ctx, repo, projectID, prepared); err != nil {
		return fmt.Errorf("%w: %w", errGitCandidateInvalid, err)
	}
	if !reflect.DeepEqual(prepared, desired) {
		return errGitCandidateInvalid
	}
	return nil
}

func validateGitStepPayload(steps []stepdefinition.Definition) error {
	if steps == nil || len(steps) > gitsteps.MaxSteps {
		return fmt.Errorf(
			"steps must be an array with at most %d entries",
			gitsteps.MaxSteps,
		)
	}
	total := 0
	bundleTotal := 0
	for i, step := range steps {
		if step.SortOrder != 0 {
			return fmt.Errorf("steps[%d].sort_order: use array order", i)
		}
		if step.StepKind() == stepdefinition.Script && step.ScriptBody == "" {
			return fmt.Errorf("steps[%d].script_body is required", i)
		}
		size, bundleSize, err := gitStepContentBytes(i, step)
		if err != nil {
			return err
		}
		total += size
		bundleTotal += bundleSize
	}
	if total > gitsteps.MaxTotalBytes {
		return fmt.Errorf(
			"combined step content exceeds %d bytes",
			gitsteps.MaxTotalBytes,
		)
	}
	if bundleTotal > stepdefinition.MaxAnsibleBundleCombinedBytes {
		return fmt.Errorf(
			"combined Ansible bundle content exceeds %d bytes",
			stepdefinition.MaxAnsibleBundleCombinedBytes,
		)
	}
	return nil
}

func gitStepContentBytes(
	index int,
	step stepdefinition.Definition,
) (int, int, error) {
	fields := map[string]string{"script_body": step.ScriptBody}
	if step.Ansible != nil {
		if !step.Ansible.HasProjectBundle() {
			fields["ansible.playbook"] = step.Ansible.Playbook
		}
		fields["ansible.inventory"] = step.Ansible.Inventory
		fields["ansible.known_hosts"] = step.Ansible.KnownHosts
	}
	total := 0
	for field, value := range fields {
		if len(value) > gitsteps.MaxFileBytes ||
			strings.ContainsRune(value, 0) {
			return 0, 0, fmt.Errorf(
				"steps[%d].%s: require text up to %d bytes",
				index, field, gitsteps.MaxFileBytes,
			)
		}
		total += len(value)
	}
	bundleTotal := 0
	if step.Ansible != nil && step.Ansible.HasProjectBundle() {
		if len(step.Ansible.Playbook) > gitsteps.MaxFileBytes ||
			!utf8.ValidString(step.Ansible.Playbook) ||
			strings.ContainsRune(step.Ansible.Playbook, 0) {
			return 0, 0, fmt.Errorf(
				"steps[%d].ansible.playbook: require text up to %d bytes",
				index, gitsteps.MaxFileBytes,
			)
		}
		bundleTotal += len(step.Ansible.Playbook)
		for relPath, content := range step.Ansible.Files {
			if len(content) > stepdefinition.MaxAnsibleBundleFileBytes ||
				!utf8.ValidString(content) ||
				strings.ContainsRune(content, 0) {
				return 0, 0, fmt.Errorf(
					"steps[%d].ansible.files[%q]: require UTF-8 text up to %d bytes",
					index,
					relPath,
					stepdefinition.MaxAnsibleBundleFileBytes,
				)
			}
			bundleTotal += len(content)
		}
	}
	return total, bundleTotal, nil
}

func prepareGitSteps(
	ctx context.Context, repo *repository.Repository, projectID int64,
	steps []stepdefinition.Definition,
) error {
	return prepareGitDefinitions(ctx, repo, projectID, steps, true)
}

// Deployment steps use names as keys. Runbook steps use their array order.
func prepareGitDefinitions(
	ctx context.Context, repo *repository.Repository, projectID int64,
	steps []stepdefinition.Definition, uniqueNames bool,
) error {
	if err := validateGitStepPayload(steps); err != nil {
		return err
	}
	labels, err := repo.Queries.ListAvailableAgentLabels(ctx)
	if err != nil {
		return fmt.Errorf("cannot read agent labels: %w", err)
	}
	seen := make(map[string]bool, len(steps))
	for i, step := range steps {
		prepared, err := prepareGitStep(ctx, repo, projectID, step, labels)
		if err == nil && uniqueNames && seen[prepared.Name] {
			err = errors.New("name must be unique")
		}
		if err == nil && (len(utf16.Encode([]rune(prepared.Name))) > 255 ||
			strings.ContainsRune(prepared.Name, 0)) {
			err = errors.New("name exceeds 255 UTF-16 units or contains NUL")
		}
		if err != nil {
			return fmt.Errorf("steps[%d]: %w", i, err)
		}
		seen[prepared.Name] = true
		prepared.SortOrder = int64(i + 1)
		steps[i] = prepared
	}
	return nil
}

func prepareGitStep(
	ctx context.Context, repo *repository.Repository, projectID int64,
	step stepdefinition.Definition, labels []string,
) (stepdefinition.Definition, error) {
	step, err := handler.PrepareStepFields(
		step,
		repo.ResourceLimits().Execution,
	)
	if err != nil {
		return step, err
	}
	target, selectors, err := handler.ValidateStepPlacement(
		step.ExecutionTarget, step.AgentSelectors, labels,
	)
	if err != nil {
		return step, err
	}
	step.ExecutionTarget = target
	step.AgentSelectors = nil
	for _, selector := range selectors {
		step.AgentSelectors = append(
			step.AgentSelectors,
			strings.ToLower(selector),
		)
	}
	slices.Sort(step.AgentSelectors)
	step.Kind = step.StepKind()
	if step.AgentExecutionMode == "" {
		step.AgentExecutionMode = "host"
	}
	if len(step.VariableNames) == 0 {
		step.VariableNames = []string{}
	}
	if err := handler.ValidateStepExecutionFields(step); err != nil {
		return step, err
	}
	if step.Ansible != nil {
		if len(step.Ansible.Files) == 0 {
			step.Ansible.Files = nil
		}
		return step, repo.ValidateAnsibleReferences(
			ctx,
			projectID,
			step.Ansible,
		)
	}
	return step, nil
}

type gitStepRow struct {
	ID         int64
	Definition stepdefinition.Definition
}

type gitStepPlan struct {
	result      gitStepsResult
	source      gitsteps.Source
	hasSteps    bool
	argo        *gitArgoPlan
	writes      []gitStepRow
	removals    []int64
	includeDiff bool
	diffBudget  int
}

func planGitSteps(
	ctx context.Context, q *db.Queries, projectID int64,
	desired []stepdefinition.Definition, includeDiff bool,
) (gitStepPlan, error) {
	budget := 0
	if includeDiff {
		budget = maxPreviewDiffBytes
	}
	plan := gitStepPlan{
		result:      gitStepsResult{Changes: []gitStepChange{}},
		includeDiff: includeDiff,
		diffBudget:  budget,
	}
	current, err := q.ListStepsByProject(ctx, projectID)
	if err != nil {
		return plan, err
	}
	stored, err := loadGitSteps(ctx, q, current)
	if err != nil {
		return plan, err
	}
	tokenBody, err := json.Marshal(struct {
		ProjectID int64
		Before    []gitStepRow
		After     []stepdefinition.Definition
	}{projectID, stored, desired})
	if err != nil {
		return plan, err
	}
	plan.result.PreviewToken = gitsteps.Revision(tokenBody)
	byName := make(map[string]int, len(stored))
	for i, row := range stored {
		if _, exists := byName[row.Definition.Name]; exists {
			return plan, errAmbiguousStepName
		}
		byName[row.Definition.Name] = i
	}
	for i, step := range desired {
		index, exists := byName[step.Name]
		if !exists {
			diff, err := plan.diffStep(nil, &step)
			if err != nil {
				return plan, err
			}
			bundle := plan.diffAnsibleBundle(nil, &step)
			plan.addChange(step, 0, "add", 0, i+1, diff, bundle)
			continue
		}
		delete(byName, step.Name)
		if err := plan.matchStep(stored[index], step, index, i); err != nil {
			return plan, err
		}
	}
	for index, row := range stored {
		if _, remove := byName[row.Definition.Name]; remove {
			diff, err := plan.diffStep(&row.Definition, nil)
			if err != nil {
				return plan, err
			}
			bundle := plan.diffAnsibleBundle(&row.Definition, nil)
			plan.removals = append(plan.removals, row.ID)
			plan.result.Changes = append(plan.result.Changes, gitStepChange{
				Name: row.Definition.Name, StepID: row.ID, Action: "remove",
				FromPosition: index + 1, Diff: diff, AnsibleBundle: bundle,
			})
			plan.result.RequiresConfirmation = true
		}
	}
	return plan, nil
}

func gitStepsDrifted(
	ctx context.Context, q *db.Queries, row db.ProjectGitStep,
) (bool, error) {
	if row.AppliedSha == "" || row.AppliedStepsRevision == "" {
		return false, nil
	}
	current, err := q.ListStepsByProject(ctx, row.ProjectID)
	if err != nil {
		return false, err
	}
	stored, err := loadGitSteps(ctx, q, current)
	if err != nil {
		return false, err
	}
	defs := make([]stepdefinition.Definition, len(stored))
	for i, item := range stored {
		defs[i] = item.Definition
	}
	revision, err := gitsteps.StepsRevision(defs)
	if err != nil {
		return false, err
	}
	return revision != row.AppliedStepsRevision, nil
}

func loadGitSteps(
	ctx context.Context, q *db.Queries, rows []db.Step,
) ([]gitStepRow, error) {
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	selectors, err := repository.StepSelectors(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	steps := make([]gitStepRow, 0, len(rows))
	for _, row := range rows {
		labels := selectors[row.ID]
		slices.Sort(labels)
		fields, err := stepdefinition.FromStep(row, labels)
		if err != nil {
			return nil, err
		}
		steps = append(steps, gitStepRow{ID: row.ID, Definition: fields})
	}
	return steps, nil
}

func (plan *gitStepPlan) matchStep(
	stored gitStepRow, next stepdefinition.Definition, from, to int,
) error {
	before := stored.Definition
	before.RequiresPreviousStaging = stepdefinition.RequiresPreviousStagingPtr(
		before.RequiresStagingFromPrevious(),
	)
	nextCanon := next
	nextCanon.RequiresPreviousStaging = stepdefinition.RequiresPreviousStagingPtr(
		nextCanon.RequiresStagingFromPrevious(),
	)
	sortOrderChanged := before.SortOrder != nextCanon.SortOrder
	before.SortOrder = nextCanon.SortOrder
	if !reflect.DeepEqual(before, nextCanon) {
		diff, err := plan.diffStep(&before, &nextCanon)
		if err != nil {
			return err
		}
		bundle := plan.diffAnsibleBundle(&before, &nextCanon)
		plan.result.RequiresConfirmation = true
		plan.addChange(
			nextCanon,
			stored.ID,
			"update",
			from+1,
			to+1,
			diff,
			bundle,
		)
	} else if from != to {
		bundle := plan.diffAnsibleBundle(&before, &nextCanon)
		plan.addChange(nextCanon, stored.ID, "reorder", from+1, to+1, "", bundle)
	} else if sortOrderChanged {
		// Store canonical sort values for the release revision without
		// reporting a reorder when the steps stay in the same positions.
		plan.writes = append(plan.writes, gitStepRow{ID: stored.ID, Definition: nextCanon})
	}
	return nil
}

func (plan *gitStepPlan) addChange(
	step stepdefinition.Definition,
	id int64,
	action string,
	from, to int,
	diff string,
	bundle *gitAnsibleBundleSummary,
) {
	plan.result.Changes = append(plan.result.Changes, gitStepChange{
		Name: step.Name, StepID: id, Action: action,
		FromPosition: from, ToPosition: to, Diff: diff,
		AnsibleBundle: bundle,
	})
	plan.writes = append(plan.writes, gitStepRow{ID: id, Definition: step})
}

func hasAnsibleBundle(before, after *stepdefinition.Definition) bool {
	return (before != nil && before.Ansible != nil &&
		before.Ansible.HasProjectBundle()) ||
		(after != nil && after.Ansible != nil &&
			after.Ansible.HasProjectBundle())
}

func (plan *gitStepPlan) diffAnsibleBundle(
	before, after *stepdefinition.Definition,
) *gitAnsibleBundleSummary {
	if !hasAnsibleBundle(before, after) {
		return nil
	}
	var beforeFiles, afterFiles map[string]string
	if before != nil && before.Ansible != nil {
		beforeFiles = before.Ansible.Files
	}
	if after != nil && after.Ansible != nil {
		afterFiles = after.Ansible.Files
	}
	totalBytes := 0
	for _, body := range afterFiles {
		totalBytes += len(body)
	}
	summary := &gitAnsibleBundleSummary{
		FileCount:  len(afterFiles),
		TotalBytes: totalBytes,
	}
	allPaths := make(map[string]struct{}, len(beforeFiles)+len(afterFiles))
	for relPath := range beforeFiles {
		allPaths[relPath] = struct{}{}
	}
	for relPath := range afterFiles {
		allPaths[relPath] = struct{}{}
	}
	for _, relPath := range slices.Sorted(maps.Keys(allPaths)) {
		beforeBody, hadBefore := beforeFiles[relPath]
		afterBody, hasAfter := afterFiles[relPath]
		if hadBefore && hasAfter && beforeBody == afterBody {
			continue
		}
		action, fromFile, toFile, size := "modified", "a/"+relPath, "b/"+relPath, len(
			afterBody,
		)
		if !hadBefore {
			action, fromFile = "added", "/dev/null"
		} else if !hasAfter {
			action, toFile, size = "removed", "/dev/null", 0
		}
		diff := ""
		if plan.includeDiff {
			if gitBundlePrivateKeyPattern.MatchString(beforeBody) ||
				gitBundlePrivateKeyPattern.MatchString(afterBody) {
				diff = gitBundleRedactedMsg
			} else {
				diff, _ = plan.boundedUnifiedDiff(
					fromFile, toFile, beforeBody, afterBody,
				)
			}
		}
		summary.FileChanges = append(
			summary.FileChanges,
			gitAnsibleBundleFileChange{
				Path: relPath, Action: action, SizeBytes: size, Diff: diff,
			},
		)
	}
	return summary
}

func (plan *gitStepPlan) boundedUnifiedDiff(
	fromFile, toFile, before, after string,
) (string, error) {
	if before == after {
		return "", nil
	}
	if plan.diffBudget <= 0 ||
		len(before)+len(after) > maxStepDiffInputBytes {
		return gitDiffOmittedMessage, nil
	}
	beforeLines := splitDiffLines(before)
	afterLines := splitDiffLines(after)
	if len(beforeLines) > maxStepDiffInputLines ||
		len(afterLines) > maxStepDiffInputLines {
		return gitDiffOmittedMessage, nil
	}
	diff, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A: beforeLines, B: afterLines,
		FromFile: fromFile, ToFile: toFile, Context: 3,
	})
	if err != nil {
		return "", err
	}
	if len(diff) > plan.diffBudget {
		plan.diffBudget = 0
		return gitDiffOmittedMessage, nil
	}
	plan.diffBudget -= len(diff)
	return diff, nil
}

func (plan *gitStepPlan) diffStep(
	before, after *stepdefinition.Definition,
) (string, error) {
	if !plan.includeDiff {
		return "", nil
	}
	var beforeYAML, afterYAML string
	var err error
	if before != nil {
		if beforeYAML, err = formatStepForDiff(*before); err != nil {
			return "", err
		}
	}
	if after != nil {
		if afterYAML, err = formatStepForDiff(*after); err != nil {
			return "", err
		}
	}
	if hasAnsibleBundle(before, after) &&
		(gitBundlePrivateKeyPattern.MatchString(beforeYAML) ||
			gitBundlePrivateKeyPattern.MatchString(afterYAML)) {
		return gitBundleRedactedMsg, nil
	}
	return plan.boundedUnifiedDiff("current", "git", beforeYAML, afterYAML)
}

func formatStepForDiff(step stepdefinition.Definition) (string, error) {
	step.SortOrder = 0
	if step.Ansible != nil && len(step.Ansible.Files) > 0 {
		trimmed := *step.Ansible
		trimmed.Files = nil
		step.Ansible = &trimmed
	}
	raw, err := json.Marshal(step)
	if err != nil {
		return "", err
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "", err
	}
	pruneEmptyDiffFields(fields)
	out, err := yaml.Marshal(fields)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func pruneEmptyDiffFields(fields map[string]any) {
	for key, value := range fields {
		switch typed := value.(type) {
		case nil:
			delete(fields, key)
		case string:
			if typed == "" {
				delete(fields, key)
			}
		case float64:
			if typed == 0 {
				delete(fields, key)
			}
		case bool:
			if !typed && key != "requires_previous_staging" {
				delete(fields, key)
			}
		case []any:
			if len(typed) == 0 {
				delete(fields, key)
			}
		case map[string]any:
			pruneEmptyDiffFields(typed)
			if len(typed) == 0 {
				delete(fields, key)
			}
		}
	}
}

func splitDiffLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.SplitAfter(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > 0 && !strings.HasSuffix(lines[len(lines)-1], "\n") {
		lines[len(lines)-1] += "\n\\ No newline at end of file\n"
	}
	return lines
}

func (plan gitStepPlan) apply(
	ctx context.Context,
	q *db.Queries,
	projectID int64,
) error {
	for _, id := range plan.removals {
		if err := q.DeleteStep(ctx, id); err != nil {
			return err
		}
	}
	for _, write := range plan.writes {
		step := write.Definition
		names := marshalVariableNames(step.VariableNames)
		var err error
		if write.ID == 0 {
			_, err = repository.CreatePlacedStep(ctx, q,
				step.CreateStepParams(projectID, names),
				step.ExecutionTarget, step.AgentSelectors)
		} else {
			_, err = repository.UpdatePlacedStep(ctx, q,
				step.UpdateStepParams(write.ID, names),
				step.ExecutionTarget, step.AgentSelectors)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
