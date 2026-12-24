package handler

import (
	"errors"
	"net/http"
	"strings"

	"durpdeploy/internal/agentexecution"
	"durpdeploy/internal/artifact"
	"durpdeploy/internal/config"
	"durpdeploy/internal/interpreter"
	"durpdeploy/internal/stepdefinition"
)

// PrepareStepFields preserves the API's validation order before label reads.
func PrepareStepFields(
	step stepdefinition.Definition,
	limits config.ExecutionLimits,
) (stepdefinition.Definition, error) {
	step.Name = strings.TrimSpace(step.Name)
	if step.Name == "" {
		//nolint:staticcheck // Preserve the public validation message.
		return step, errors.New("Name is required")
	}
	if err := agentexecution.ValidateLimitsWithPolicy(step.TimeoutSeconds, step.MaxRetries, limits); err != nil {
		return step, err
	}
	if step.Ansible != nil {
		step.Ansible.Normalize()
	}
	if err := step.ValidateWrite(); err != nil {
		return step, err
	}
	if step.StepKind() == stepdefinition.AnsibleKind {
		return step, nil
	}
	selected, err := interpreter.Validate(step.Interpreter)
	step.Interpreter = selected
	return step, err
}

func ValidateStepExecutionFields(step stepdefinition.Definition) error {
	if err := step.ValidateWrite(); err != nil {
		return err
	}
	if err := artifact.ValidateGateConfig(step.ExecutionTarget,
		step.NetworkMode, step.ApprovalArtifactPath,
		step.ApprovalReviewPath, step.ApprovalReviewFormat,
		step.SkipApprovalWhenNoChanges,
	); err != nil {
		return err
	}
	if message := ValidateStepExecutionConfig(agentexecution.Config{
		Target: step.ExecutionTarget, Mode: step.AgentExecutionMode,
		Image: step.ContainerImage, VariableNames: step.VariableNames,
	}); message != "" {
		return errors.New(message)
	}
	return nil
}

// Form parsing remains separate because forms and JSON requests have different
// numeric validation, defaults, empty variable columns, and rendering behavior.
func formStepFields(r *http.Request) stepdefinition.Definition {
	a, _ := formAnsible(r)
	return stepdefinition.Definition{
		Kind: r.FormValue("kind"), Ansible: a,
		Name:                 strings.TrimSpace(r.FormValue("name")),
		ScriptBody:           r.FormValue("script_body"),
		Interpreter:          r.FormValue("interpreter"),
		ExecutionTarget:      r.FormValue("execution_target"),
		AgentExecutionMode:   r.FormValue("agent_execution_mode"),
		ContainerImage:       r.FormValue("container_image"),
		NetworkMode:          r.FormValue("network_mode"),
		ApprovalArtifactPath: r.FormValue("approval_artifact_path"),
		ApprovalReviewPath:   r.FormValue("approval_review_path"),
		ApprovalReviewFormat: r.FormValue("approval_review_format"),
		SkipApprovalWhenNoChanges: parseFormBool(
			r.FormValue("skip_approval_when_no_changes"),
		),
		RequiresPreviousStaging: stepdefinition.RequiresPreviousStagingPtr(
			parseFormBoolDefaultTrue(r, "requires_previous_staging"),
		),
		VariableNames: parseStepVariableNames(
			r.FormValue("variable_names"),
		),
	}
}

func parseFormBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "on":
		return true
	default:
		return false
	}
}

func formBoolInt(raw string) int64 {
	if parseFormBool(raw) {
		return 1
	}
	return 0
}

const invalidRequiresPreviousStagingMessage = "Requires previous staging must be true or false"

func parseStrictFormBoolDefaultTrue(r *http.Request, name string) (bool, bool) {
	if r.Form == nil {
		_ = r.ParseForm()
	}
	values, ok := r.Form[name]
	if !ok || len(values) == 0 {
		return true, true
	}
	result := false
	for _, raw := range values {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "1", "true", "on":
			result = true
		case "0", "false", "off":
		default:
			return true, false
		}
	}
	return result, true
}

func parseFormBoolDefaultTrue(r *http.Request, name string) bool {
	val, _ := parseStrictFormBoolDefaultTrue(r, name)
	return val
}

func formBoolDefaultTrueInt(r *http.Request, name string) int64 {
	if parseFormBoolDefaultTrue(r, name) {
		return 1
	}
	return 0
}
