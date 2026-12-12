package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"unicode/utf16"

	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/handler"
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
)

// swagger:model GitStepApproval
type gitStepsRequest struct {
	PreviewToken       string `json:"preview_token"`
	ConfirmReplacement bool   `json:"confirm_replacement,omitempty"`
}

// swagger:model GitStepChange
type gitStepChange struct {
	Name         string `json:"name"`
	StepID       int64  `json:"step_id,omitempty"`
	Action       string `json:"action"`
	FromPosition int    `json:"from_position,omitempty"`
	ToPosition   int    `json:"to_position,omitempty"`
	Diff         string `json:"diff,omitempty"`
}

// swagger:model GitStepsResult
type gitStepsResult struct {
	Changes              []gitStepChange `json:"changes"`
	RequiresConfirmation bool            `json:"requires_confirmation"`
	PreviewToken         string          `json:"preview_token,omitempty"`
	StepsRevision        string          `json:"steps_revision,omitempty"`
	RepositoryURL        string          `json:"repository_url"`
	Branch               string          `json:"branch"`
	CommitSHA            string          `json:"commit_sha"`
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
	writeGitStepResult(w, result, err)
}

func (h *StepHandler) processGitSteps(
	ctx context.Context, projectID int64, input gitStepsRequest, apply bool,
) (gitStepsResult, error) {
	runTx := h.repo.WithReadTx
	if apply {
		runTx = func(ctx context.Context, fn func(*db.Queries) error) error {
			return h.repo.WithProjectStepApprovalTx(ctx, projectID, fn)
		}
	}
	var result gitStepsResult
	err := runTx(ctx, func(q *db.Queries) error {
		plan, err := h.pendingGitPlan(ctx, q, projectID, apply)
		if err != nil {
			return err
		}
		result = plan.result
		if !apply {
			return nil
		}
		if input.PreviewToken != result.PreviewToken {
			return errStaleStepPreview
		}
		if result.RequiresConfirmation && !input.ConfirmReplacement {
			return errConfirmStepImport
		}
		if err := plan.apply(ctx, q, projectID); err != nil {
			return err
		}
		result.PreviewToken = ""
		return q.SetAppliedProjectGitSHA(ctx, db.SetAppliedProjectGitSHAParams{
			ProjectID:            projectID,
			AppliedSha:           result.CommitSHA,
			AppliedStepsRevision: result.StepsRevision,
		})
	})
	return result, err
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
		errors.Is(err, errGitCandidateInvalid):
		RespondError(w, http.StatusConflict, err.Error())
	default:
		slog.Error("git step transaction failed", "error", err)
		RespondError(
			w,
			http.StatusInternalServerError,
			"Cannot process Git steps",
		)
	}
}

func (h *StepHandler) pendingGitPlan(
	ctx context.Context, q *db.Queries, projectID int64,
	apply bool,
) (gitStepPlan, error) {
	row, err := q.GetProjectGitSteps(ctx, projectID)
	if err != nil {
		return gitStepPlan{}, err
	}
	return h.gitPlanFromSource(ctx, q, row, apply)
}

func (h *StepHandler) gitPlanFromSource(
	ctx context.Context, q *db.Queries, row db.ProjectGitStep, apply bool,
) (gitStepPlan, error) {
	projectID := row.ProjectID
	if row.PendingSha == "" {
		return gitStepPlan{}, errNoGitPreview
	}
	var desired []stepdefinition.Definition
	if err := json.Unmarshal([]byte(row.PendingSteps), &desired); err != nil {
		return gitStepPlan{}, err
	}
	if apply {
		txRepo := *h.repo
		txRepo.Queries = q
		if err := validateGitApproval(ctx, &txRepo, projectID, desired); err != nil {
			return gitStepPlan{}, err
		}
	}
	var source gitsteps.Source
	if err := json.Unmarshal([]byte(row.SourceJson), &source); err != nil {
		return gitStepPlan{}, err
	}
	plan, err := planGitSteps(ctx, q, projectID, desired, !apply)
	if err != nil {
		return gitStepPlan{}, err
	}
	result := &plan.result
	result.RepositoryURL, result.Branch = source.RepositoryURL, source.Branch
	result.CommitSHA = row.PendingSha
	result.PreviewToken = gitsteps.Revision([]byte(
		row.Generation + row.PendingSha + result.PreviewToken,
	))
	result.StepsRevision, err = gitsteps.StepsRevision(desired)
	return plan, err
}

func validateGitApproval(
	ctx context.Context, repo *repository.Repository, projectID int64,
	desired []stepdefinition.Definition,
) error {
	prepared := slices.Clone(desired)
	for i := range prepared {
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
	for i, step := range steps {
		if step.SortOrder != 0 {
			return fmt.Errorf("steps[%d].sort_order: use array order", i)
		}
		if step.StepKind() == stepdefinition.Script && step.ScriptBody == "" {
			return fmt.Errorf("steps[%d].script_body is required", i)
		}
		size, err := gitStepContentBytes(i, step)
		if err != nil {
			return err
		}
		total += size
	}
	if total > gitsteps.MaxTotalBytes {
		return fmt.Errorf(
			"combined step content exceeds %d bytes",
			gitsteps.MaxTotalBytes,
		)
	}
	return nil
}

func gitStepContentBytes(
	index int,
	step stepdefinition.Definition,
) (int, error) {
	fields := map[string]string{"script_body": step.ScriptBody}
	if step.Ansible != nil {
		fields["ansible.playbook"] = step.Ansible.Playbook
		fields["ansible.inventory"] = step.Ansible.Inventory
		fields["ansible.known_hosts"] = step.Ansible.KnownHosts
	}
	total := 0
	for field, value := range fields {
		if len(value) > gitsteps.MaxFileBytes ||
			strings.ContainsRune(value, 0) {
			return 0, fmt.Errorf("steps[%d].%s: require text up to %d bytes",
				index, field, gitsteps.MaxFileBytes)
		}
		total += len(value)
	}
	return total, nil
}

func prepareGitSteps(
	ctx context.Context, repo *repository.Repository, projectID int64,
	steps []stepdefinition.Definition,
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
		if err == nil && seen[prepared.Name] {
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
			plan.addChange(step, 0, "add", 0, i+1, diff)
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
			plan.removals = append(plan.removals, row.ID)
			plan.result.Changes = append(plan.result.Changes, gitStepChange{
				Name: row.Definition.Name, StepID: row.ID, Action: "remove",
				FromPosition: index + 1, Diff: diff,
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
	sortOrderChanged := before.SortOrder != next.SortOrder
	before.SortOrder = next.SortOrder
	if !reflect.DeepEqual(before, next) {
		diff, err := plan.diffStep(&before, &next)
		if err != nil {
			return err
		}
		plan.result.RequiresConfirmation = true
		plan.addChange(next, stored.ID, "update", from+1, to+1, diff)
	} else if from != to {
		plan.addChange(next, stored.ID, "reorder", from+1, to+1, "")
	} else if sortOrderChanged {
		// Store canonical sort values for the release revision without
		// reporting a reorder when the steps stay in the same positions.
		plan.writes = append(plan.writes, gitStepRow{ID: stored.ID, Definition: next})
	}
	return nil
}

func (plan *gitStepPlan) addChange(
	step stepdefinition.Definition,
	id int64,
	action string,
	from, to int,
	diff string,
) {
	plan.result.Changes = append(plan.result.Changes, gitStepChange{
		Name: step.Name, StepID: id, Action: action,
		FromPosition: from, ToPosition: to, Diff: diff,
	})
	plan.writes = append(plan.writes, gitStepRow{ID: id, Definition: step})
}

func (plan *gitStepPlan) diffStep(
	before, after *stepdefinition.Definition,
) (string, error) {
	if !plan.includeDiff {
		return "", nil
	}
	if plan.diffBudget <= 0 {
		return gitDiffOmittedMessage, nil
	}
	diff, err := gitStepDiff(before, after)
	if err != nil || diff == "" || diff == gitDiffOmittedMessage {
		return diff, err
	}
	if len(diff) > plan.diffBudget {
		plan.diffBudget = 0
		return gitDiffOmittedMessage, nil
	}
	plan.diffBudget -= len(diff)
	return diff, nil
}

func gitStepDiff(
	before, after *stepdefinition.Definition,
) (string, error) {
	var (
		beforeYAML string
		afterYAML  string
		err        error
	)
	if before != nil {
		beforeYAML, err = formatStepForDiff(*before)
		if err != nil {
			return "", err
		}
	}
	if after != nil {
		afterYAML, err = formatStepForDiff(*after)
		if err != nil {
			return "", err
		}
	}
	if beforeYAML == afterYAML {
		return "", nil
	}
	if len(beforeYAML)+len(afterYAML) > maxStepDiffInputBytes {
		return gitDiffOmittedMessage, nil
	}
	beforeLines := splitDiffLines(beforeYAML)
	afterLines := splitDiffLines(afterYAML)
	if len(beforeLines) > maxStepDiffInputLines ||
		len(afterLines) > maxStepDiffInputLines {
		return gitDiffOmittedMessage, nil
	}
	return difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        beforeLines,
		B:        afterLines,
		FromFile: "current",
		ToFile:   "git",
		Context:  3,
	})
}

func formatStepForDiff(step stepdefinition.Definition) (string, error) {
	step.SortOrder = 0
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
			if !typed {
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
