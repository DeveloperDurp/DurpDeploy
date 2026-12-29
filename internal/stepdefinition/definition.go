// Package stepdefinition shares stored execution fields without applying
// transport defaults or weakening validation at execution boundaries.
package stepdefinition

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"durpdeploy/internal/db"
)

type Definition struct {
	Kind                      string   `json:"kind"`
	Ansible                   *Ansible `json:"ansible,omitempty"`
	Name                      string   `json:"name"`
	ScriptBody                string   `json:"script_body"`
	Interpreter               string   `json:"interpreter"`
	SortOrder                 int64    `json:"sort_order"`
	TimeoutSeconds            int64    `json:"timeout_seconds"`
	MaxRetries                int64    `json:"max_retries"`
	ExecutionTarget           string   `json:"execution_target"`
	AgentExecutionMode        string   `json:"agent_execution_mode"`
	AgentSelectors            []string `json:"agent_selectors"`
	ContainerImage            string   `json:"container_image"`
	NetworkMode               string   `json:"network_mode"`
	ApprovalArtifactPath      string   `json:"approval_artifact_path"`
	ApprovalReviewPath        string   `json:"approval_review_path"`
	ApprovalReviewFormat      string   `json:"approval_review_format"`
	SkipApprovalWhenNoChanges bool     `json:"skip_approval_when_no_changes,omitempty"`
	RequiresPreviousStaging   *bool    `json:"requires_previous_staging,omitempty"`
	VariableNames             []string `json:"variable_names"`
}

// Clone returns a deep copy of the step definition and its nested references.
func (d Definition) Clone() Definition {
	d.Ansible = d.Ansible.Clone()
	d.AgentSelectors = slices.Clone(d.AgentSelectors)
	d.VariableNames = slices.Clone(d.VariableNames)
	if d.RequiresPreviousStaging != nil {
		v := *d.RequiresPreviousStaging
		d.RequiresPreviousStaging = &v
	}
	return d
}

// RequiresStagingFromPrevious reports whether the step depends on previous
// step staging files. Absence defaults to true for conservative compatibility.
func (d Definition) RequiresStagingFromPrevious() bool {
	if d.RequiresPreviousStaging == nil {
		return true
	}
	return *d.RequiresPreviousStaging
}

// RequiresPreviousStagingPtr returns nil for the default true value and a
// pointer to false when the step is declared independent of prior staging.
func RequiresPreviousStagingPtr(required bool) *bool {
	if required {
		return nil
	}
	v := false
	return &v
}

// RequiresPreviousStagingColumn encodes the effective dependency for storage.
func (d Definition) RequiresPreviousStagingColumn() sql.NullInt64 {
	return sql.NullInt64{
		Int64: boolInt(d.RequiresStagingFromPrevious()),
		Valid: true,
	}
}

func FromStep(step db.Step, selectors []string) (Definition, error) {
	names, err := decodeVariableNames(step.VariableNames)
	if err != nil {
		return Definition{}, err
	}
	if step.Kind == AnsibleKind {
		// ponytail: retain the legacy interpreter column constraint;
		// kind selects the adapter and the public Ansible contract omits it.
		step.Interpreter = ""
	}
	ansible, err := DecodeAnsible(step.AnsibleJson)
	if err != nil {
		return Definition{}, err
	}
	return Definition{
		Kind: step.Kind, Ansible: ansible,
		Name: step.Name, ScriptBody: step.ScriptBody,
		Interpreter: step.Interpreter, SortOrder: step.SortOrder,
		TimeoutSeconds: step.TimeoutSeconds, MaxRetries: step.MaxRetries,
		ExecutionTarget:    step.ExecutionTarget,
		AgentExecutionMode: step.AgentExecutionMode, AgentSelectors: selectors,
		ContainerImage: step.ContainerImage, NetworkMode: step.NetworkMode,
		ApprovalArtifactPath:      step.ApprovalArtifactPath,
		ApprovalReviewPath:        step.ApprovalReviewPath,
		ApprovalReviewFormat:      step.ApprovalReviewFormat,
		SkipApprovalWhenNoChanges: step.SkipApprovalWhenNoChanges != 0,
		RequiresPreviousStaging: RequiresPreviousStagingPtr(
			step.RequiresPreviousStaging != 0,
		),
		VariableNames: names,
	}, nil
}

func boolInt(v bool) int64 {
	if v {
		return 1
	}
	return 0
}

// decodeVariableNames retains the empty-column legacy default.
func decodeVariableNames(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []string{}, nil
	}
	var names []string
	if err := json.Unmarshal([]byte(raw), &names); err != nil {
		return nil, fmt.Errorf("decode variable_names %q: %w", raw, err)
	}
	if names == nil {
		names = []string{}
	}
	return names, nil
}

// Callers supply the encoded variable column to retain their existing
// empty-list representation. Definition itself always uses an array.
func (d Definition) CreateStepParams(
	projectID int64, variableNames string,
) db.CreateStepParams {
	return db.CreateStepParams{
		Kind: d.StepKind(), AnsibleJson: d.Ansible.JSON(),
		ProjectID: projectID, Name: d.Name, ScriptBody: d.ScriptBody,
		SortOrder: d.SortOrder, TimeoutSeconds: d.TimeoutSeconds,
		MaxRetries: d.MaxRetries, Interpreter: d.Interpreter,
		ContainerImage: d.ContainerImage, AgentExecutionMode: d.AgentExecutionMode,
		NetworkMode: d.NetworkMode, ApprovalArtifactPath: d.ApprovalArtifactPath,
		ApprovalReviewPath:        d.ApprovalReviewPath,
		ApprovalReviewFormat:      d.ApprovalReviewFormat,
		SkipApprovalWhenNoChanges: boolInt(d.SkipApprovalWhenNoChanges),
		RequiresPreviousStaging:   d.RequiresPreviousStagingColumn(),
		VariableNames:             variableNames,
	}
}

func (d Definition) UpdateStepParams(
	id int64, variableNames string,
) db.UpdateStepParams {
	return db.UpdateStepParams{
		Kind: d.StepKind(), AnsibleJson: d.Ansible.JSON(),
		ID: id, Name: d.Name, ScriptBody: d.ScriptBody,
		SortOrder: d.SortOrder, TimeoutSeconds: d.TimeoutSeconds,
		MaxRetries: d.MaxRetries, Interpreter: d.Interpreter,
		ContainerImage: d.ContainerImage, AgentExecutionMode: d.AgentExecutionMode,
		NetworkMode: d.NetworkMode, ApprovalArtifactPath: d.ApprovalArtifactPath,
		ApprovalReviewPath:        d.ApprovalReviewPath,
		ApprovalReviewFormat:      d.ApprovalReviewFormat,
		SkipApprovalWhenNoChanges: boolInt(d.SkipApprovalWhenNoChanges),
		RequiresPreviousStaging:   d.RequiresPreviousStagingColumn(),
		VariableNames:             variableNames,
	}
}

func (d Definition) CreateTemplateParams(
	variableNames string,
) db.CreateStepTemplateParams {
	return db.CreateStepTemplateParams{
		Kind: d.StepKind(), AnsibleJson: d.Ansible.JSON(),
		Name: d.Name, ScriptBody: d.ScriptBody, Interpreter: d.Interpreter,
		ContainerImage: d.ContainerImage, AgentExecutionMode: d.AgentExecutionMode,
		NetworkMode: d.NetworkMode, ApprovalArtifactPath: d.ApprovalArtifactPath,
		ApprovalReviewPath:        d.ApprovalReviewPath,
		ApprovalReviewFormat:      d.ApprovalReviewFormat,
		SkipApprovalWhenNoChanges: boolInt(d.SkipApprovalWhenNoChanges),
		RequiresPreviousStaging:   d.RequiresPreviousStagingColumn(),
		VariableNames:             variableNames,
	}
}

func (d Definition) UpdateTemplateParams(
	id int64, variableNames string,
) db.UpdateStepTemplateParams {
	return db.UpdateStepTemplateParams{
		Kind: d.StepKind(), AnsibleJson: d.Ansible.JSON(),
		ID: id, Name: d.Name, ScriptBody: d.ScriptBody, Interpreter: d.Interpreter,
		ContainerImage: d.ContainerImage, AgentExecutionMode: d.AgentExecutionMode,
		NetworkMode: d.NetworkMode, ApprovalArtifactPath: d.ApprovalArtifactPath,
		ApprovalReviewPath:        d.ApprovalReviewPath,
		ApprovalReviewFormat:      d.ApprovalReviewFormat,
		SkipApprovalWhenNoChanges: boolInt(d.SkipApprovalWhenNoChanges),
		RequiresPreviousStaging:   d.RequiresPreviousStagingColumn(),
		VariableNames:             variableNames,
	}
}
