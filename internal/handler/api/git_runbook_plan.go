package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
	"go.yaml.in/yaml/v3"
)

// Include identities and resolved targets in the approval token. Scheduler
// timestamps are not configuration and must not invalidate a reviewed diff.
type bookUpdate struct {
	ID, VersionID int64
	Before, After *gitsteps.Runbook
	Action        string
	NewVersion    bool
	Targets       map[string]db.CreateRunbookScheduleParams
	schedules     map[string]db.RunbookSchedule
}

func loadGitRunbooks(
	ctx context.Context,
	q *db.Queries,
	id int64,
) ([]gitsteps.Runbook, error) {
	rows, err := q.ListRunbooks(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(rows) > gitsteps.MaxSteps {
		return nil, fmt.Errorf("%w: too many runbooks", errGitExportInvalid)
	}
	books := make([]gitsteps.Runbook, 0, len(rows))
	for _, row := range rows {
		current, err := readBook(ctx, q, row)
		if err != nil {
			return nil, err
		}
		books = append(books, *current.Before)
	}
	return books, nil
}

func readBook(
	ctx context.Context,
	q *db.Queries,
	row db.Runbook,
) (bookUpdate, error) {
	current := bookUpdate{
		ID:        row.ID,
		schedules: make(map[string]db.RunbookSchedule),
	}
	version, err := q.GetLatestRunbookVersion(ctx, row.ID)
	if err != nil {
		return current, err
	}
	current.VersionID = version.ID
	release, err := q.GetRelease(ctx, version.ReleaseID)
	if err != nil {
		return current, err
	}
	book := &gitsteps.Runbook{Name: row.Name, Description: row.Description}
	current.Before = book
	if err = json.Unmarshal([]byte(release.StepsJson), &book.Steps); err != nil {
		return current, err
	}
	normalizeBook(book)
	pin, err := q.GetReleaseArtifact(ctx, version.ReleaseID)
	if err == nil {
		if pin.SourceReleaseID.Valid {
			book.ArtifactReleaseID = pin.SourceReleaseID.Int64
		} else {
			book.KeepArtifactPin = true
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return current, err
	}
	schedules, err := q.ListRunbookSchedules(ctx, row.ID)
	if err != nil {
		return current, err
	}
	for _, s := range schedules {
		if s.GitName == "" {
			s.GitName = fmt.Sprintf("schedule-%d", s.ID)
			s.GitEnabled = s.Enabled
		}
		current.schedules[s.GitName] = s
		if s.GitRemoved != 0 {
			continue
		}
		env, err := q.GetEnvironment(ctx, s.EnvironmentID)
		if err != nil {
			return current, err
		}
		value := gitsteps.RunbookSchedule{
			Name:        s.GitName,
			Environment: env.Name,
			Cron:        s.Cron,
			Version:     "latest",
			Enabled:     s.GitEnabled != 0,
		}
		if s.VersionID.Valid {
			v, err := q.GetRunbookVersion(
				ctx,
				db.GetRunbookVersionParams{
					ID:        s.VersionID.Int64,
					RunbookID: row.ID,
				},
			)
			if err != nil {
				return current, err
			}
			value.Version = strconv.FormatInt(v.Version, 10)
		}
		book.Schedules = append(book.Schedules, value)
	}
	sortSchedules(book)
	return current, nil
}

func sortSchedules(book *gitsteps.Runbook) {
	slices.SortFunc(
		book.Schedules,
		func(a, b gitsteps.RunbookSchedule) int { return strings.Compare(a.Name, b.Name) },
	)
	if len(book.Schedules) == 0 {
		book.Schedules = nil
	}
}

func normalizeBook(book *gitsteps.Runbook) {
	for i := range book.Steps {
		step := &book.Steps[i]
		step.SortOrder = 0
		step.Kind = step.StepKind()
		step.Ansible.Normalize()
		if step.AgentExecutionMode == "" {
			step.AgentExecutionMode = "host"
		}
		if len(step.VariableNames) == 0 {
			step.VariableNames = nil
		}
		if len(step.AgentSelectors) == 0 {
			step.AgentSelectors = nil
		}
		for j, label := range step.AgentSelectors {
			step.AgentSelectors[j] = strings.ToLower(label)
		}
		slices.Sort(step.AgentSelectors)
		if step.RequiresStagingFromPrevious() {
			step.RequiresPreviousStaging = nil
		}
	}
}

func prepareGitRunbook(
	ctx context.Context,
	repo *repository.Repository,
	id int64,
	book *gitsteps.Runbook,
) error {
	if len(book.Steps) == 0 {
		return bookConflict("each runbook needs at least one step")
	}
	if err := prepareGitDefinitions(ctx, repo, id, book.Steps, false); err != nil {
		return bookConflict("check runbook steps and project references")
	}
	for _, step := range book.Steps {
		if step.ApprovalArtifactPath != "" || step.SkipApprovalWhenNoChanges {
			return bookConflict("runbooks do not support artifact gates")
		}
	}
	normalizeBook(book)
	sortSchedules(book)
	return nil
}

func planBookUpdates(
	ctx context.Context,
	repo *repository.Repository,
	id int64,
	desired []gitsteps.Runbook,
	p *gitRunbookPreview,
	diff bool,
) ([]bookUpdate, error) {
	q := repo.Queries
	rows, err := q.ListRunbooks(ctx, id)
	if err != nil {
		return nil, err
	}
	existing := make(map[string]db.Runbook, len(rows))
	for _, row := range rows {
		existing[row.Name] = row
	}
	environments, err := runbookEnvironments(ctx, repo, id)
	if err != nil {
		return nil, err
	}
	var updates []bookUpdate
	for i := range desired {
		book := &desired[i]
		if err := prepareGitRunbook(ctx, repo, id, book); err != nil {
			return nil, err
		}
		change, err := planBookOwnership(ctx, q, id, existing, book.Name)
		if err != nil {
			return nil, err
		}
		if change.Action == "adopt" {
			p.RequiresAdoption = true
		}
		change.After = book
		if err := change.prepare(ctx, repo, environments); err != nil {
			return nil, err
		}
		if diff && change.NewVersion {
			steps, err := json.Marshal(book.Steps)
			if err != nil {
				return nil, err
			}
			if err := repo.ValidateRunbookArtifact(ctx, q, repository.RunbookSave{
				ProjectID: id, RunbookID: change.ID, StepsJSON: string(steps),
				ArtifactReleaseID: book.ArtifactReleaseID, KeepArtifactPin: book.KeepArtifactPin,
			}); err != nil {
				return nil, bookConflict("check the runbook artifact pin")
			}
		}
		if change.Action == "modify" && reflect.DeepEqual(change.Before, book) {
			continue
		}
		updates = append(updates, change)
	}
	for _, row := range rows {
		if row.GitManaged == 0 || existing[row.Name].ID == 0 {
			continue
		}
		change, err := readBook(ctx, q, row)
		if err != nil {
			return nil, err
		}
		change.Action = "remove"
		p.RequiresDeletion = true
		updates = append(updates, change)
	}
	if diff {
		if err := p.renderChanges(updates); err != nil {
			return nil, err
		}
	}
	return updates, nil
}

func planBookOwnership(
	ctx context.Context,
	q *db.Queries,
	id int64,
	existing map[string]db.Runbook,
	name string,
) (bookUpdate, error) {
	row, found := existing[name]
	if !found {
		count, err := q.RunbookNameReserved(
			ctx,
			db.RunbookNameReservedParams{ProjectID: id, Name: name},
		)
		if err != nil {
			return bookUpdate{}, err
		}
		if count != 0 {
			return bookUpdate{}, bookConflict("a runbook name is reserved")
		}
		return bookUpdate{Action: "add"}, nil
	}
	change, err := readBook(ctx, q, row)
	if err != nil {
		return bookUpdate{}, err
	}
	delete(existing, name)
	change.Action = "modify"
	if row.GitManaged == 0 {
		change.Action = "adopt"
	}
	return change, nil
}

func (p *gitRunbookPreview) renderChanges(updates []bookUpdate) error {
	plan := gitStepPlan{diffBudget: maxPreviewDiffBytes}
	// Reserve space for all schedule changes before rendering large files.
	for _, change := range updates {
		view, err := change.schedulePreview(&plan)
		if err != nil {
			return err
		}
		p.Changes = append(p.Changes, view)
	}
	for i, change := range updates {
		if err := change.definitionPreview(&plan, &p.Changes[i]); err != nil {
			return err
		}
	}
	return nil
}

func (c bookUpdate) schedulePreview(
	plan *gitStepPlan,
) (gitRunbookChange, error) {
	view := gitRunbookChange{Action: c.Action}
	format := func(book *gitsteps.Runbook) (string, error) {
		if book == nil || len(book.Schedules) == 0 {
			return "", nil
		}
		// Keep the name on every changed line, including multiline cron values.
		var out strings.Builder
		encoder := json.NewEncoder(&out)
		for _, schedule := range book.Schedules {
			if err := encoder.Encode(schedule); err != nil {
				return "", err
			}
		}
		return out.String(), nil
	}
	before, err := format(c.Before)
	if err != nil {
		return view, err
	}
	after, err := format(c.After)
	if err != nil {
		return view, err
	}
	view.Diff, err = plan.boundedUnifiedDiff(
		"current schedules",
		"git schedules",
		before,
		after,
	)
	if view.Diff == gitDiffOmittedMessage {
		return view, bookConflict("schedule changes exceed preview limits")
	}
	return view, err
}

func (c bookUpdate) definitionPreview(
	plan *gitStepPlan,
	view *gitRunbookChange,
) error {
	format := func(book *gitsteps.Runbook) (string, error) {
		if book == nil {
			return "", nil
		}
		view.Name = book.Name
		definition := *book
		definition.Schedules = nil
		raw, err := json.Marshal(definition)
		if err != nil {
			return "", err
		}
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			return "", err
		}
		steps, _ := fields["steps"].([]any)
		for _, step := range steps {
			if f, ok := step.(map[string]any); ok {
				// Never strip empty supporting files from Ansible bundles.
				ansible := f["ansible"]
				delete(f, "ansible")
				pruneEmptyDiffFields(f)
				if ansible != nil {
					f["ansible"] = ansible
				}
			}
		}
		data, err := yaml.Marshal(fields)
		return string(data), err
	}
	before, err := format(c.Before)
	if err != nil {
		return err
	}
	after, err := format(c.After)
	if err != nil {
		return err
	}
	if gitBundlePrivateKeyPattern.MatchString(before) ||
		gitBundlePrivateKeyPattern.MatchString(after) {
		view.Diff += gitBundleRedactedMsg
	} else {
		var diff string
		diff, err = plan.boundedUnifiedDiff("current", "git", before, after)
		view.Diff += diff
	}
	return err
}

func runbookEnvironments(
	ctx context.Context,
	repo *repository.Repository,
	id int64,
) (map[string]int64, error) {
	project, err := repo.Queries.GetProject(ctx, id)
	if err != nil {
		return nil, err
	}
	_, envs, err := repo.VariableEnvironments(ctx, project)
	if err != nil {
		return nil, err
	}
	result := make(map[string]int64, len(envs))
	for _, env := range envs {
		result[env.Name] = env.ID
	}
	return result, nil
}

func (c *bookUpdate) prepare(
	ctx context.Context,
	repo *repository.Repository,
	envs map[string]int64,
) error {
	b := c.After
	if b.KeepArtifactPin {
		if c.Before == nil ||
			(!c.Before.KeepArtifactPin && c.Before.ArtifactReleaseID == 0) {
			return bookConflict("no existing artifact pin")
		}
		b.ArtifactReleaseID = c.Before.ArtifactReleaseID
		b.KeepArtifactPin = c.Before.KeepArtifactPin
	}
	c.NewVersion = c.Before == nil ||
		!reflect.DeepEqual(c.Before.Steps, b.Steps) ||
		c.Before.ArtifactReleaseID != b.ArtifactReleaseID ||
		c.Before.KeepArtifactPin != b.KeepArtifactPin
	c.Targets = make(map[string]db.CreateRunbookScheduleParams)
	for _, s := range b.Schedules {
		target := db.CreateRunbookScheduleParams{
			EnvironmentID: envs[s.Environment],
			Cron:          s.Cron,
		}
		if target.EnvironmentID == 0 {
			return bookConflict(
				"schedule environment is unavailable to this project",
			)
		}
		if _, err := handler.ParseAndValidateCron(s.Cron); err != nil {
			return bookConflict("invalid schedule cron")
		}
		if s.Version != "latest" {
			n, err := strconv.ParseInt(s.Version, 10, 64)
			if err != nil {
				return bookConflict("invalid pinned version")
			}
			version, err := repo.Queries.FindRunbookVersion(
				ctx,
				db.FindRunbookVersionParams{RunbookID: c.ID, Version: n},
			)
			if err != nil ||
				repo.ValidateExecutableRelease(ctx, version.ReleaseID) != nil {
				return bookConflict("pinned version is unavailable")
			}
			target.VersionID = sql.NullInt64{Int64: version.ID, Valid: true}
		}
		c.Targets[s.Name] = target
	}
	return nil
}
