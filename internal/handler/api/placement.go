package api

import (
	"context"
	"encoding/json"
	"net/http"

	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/stepdefinition"
)

type stepResponse struct {
	Ansible     *stepdefinition.Ansible `json:"ansible,omitempty"`
	AnsibleJSON string                  `json:"ansible_json,omitempty"`
	db.Step
	SkipApprovalWhenNoChanges bool     `json:"skip_approval_when_no_changes"`
	RequiresPreviousStaging   bool     `json:"requires_previous_staging"`
	AgentSelectors            []string `json:"agent_selectors"`
	// VariableNames shadows the raw JSON-array string column with the
	// decoded array the API contract exposes.
	VariableNames []string `json:"variable_names"`
}

func validatePlacement(
	w http.ResponseWriter,
	r *http.Request,
	repo *repository.Repository,
	target string,
	selectors []string,
) (string, []string, bool) {
	available, err := repo.Queries.ListAvailableAgentLabels(r.Context())
	if err != nil {
		RespondError(w, http.StatusInternalServerError, err.Error())
		return "", nil, false
	}
	target, selectors, err = handler.ValidateStepPlacement(
		target,
		selectors,
		available,
	)
	if err != nil {
		RespondError(w, http.StatusBadRequest, err.Error())
		return "", nil, false
	}
	return target, selectors, true
}

type stepTemplateResponse struct {
	Ansible     *stepdefinition.Ansible `json:"ansible,omitempty"`
	AnsibleJSON string                  `json:"ansible_json,omitempty"`
	db.StepTemplate
	SkipApprovalWhenNoChanges bool     `json:"skip_approval_when_no_changes"`
	RequiresPreviousStaging   bool     `json:"requires_previous_staging"`
	AgentSelectors            []string `json:"agent_selectors"`
	VariableNames             []string `json:"variable_names"`
}

type stepTemplateVersionResponse struct {
	Ansible     *stepdefinition.Ansible `json:"ansible,omitempty"`
	AnsibleJSON string                  `json:"ansible_json,omitempty"`
	db.StepTemplateVersion
	SkipApprovalWhenNoChanges bool     `json:"skip_approval_when_no_changes"`
	RequiresPreviousStaging   bool     `json:"requires_previous_staging"`
	AgentSelectors            []string `json:"agent_selectors"`
	VariableNames             []string `json:"variable_names"`
}

func selectorList(selectors []string) []string {
	if selectors == nil {
		return []string{}
	}
	return selectors
}

// variableNameList decodes the JSON-array string column into the
// array the API exposes. An empty column decodes to an empty list.
func variableNameList(raw string) []string {
	if raw == "" {
		return []string{}
	}
	var names []string
	if err := json.Unmarshal([]byte(raw), &names); err != nil {
		return nil
	}
	return names
}

func newStepResponse(
	ctx context.Context,
	repo *repository.Repository,
	step db.Step,
) (stepResponse, error) {
	selectors, err := repo.Queries.ListStepAgentSelectors(ctx, step.ID)
	if err != nil {
		return stepResponse{}, err
	}
	if step.Kind == stepdefinition.AnsibleKind {
		step.Interpreter = ""
	}
	return stepResponse{
		Step:                      step,
		SkipApprovalWhenNoChanges: step.SkipApprovalWhenNoChanges != 0,
		RequiresPreviousStaging:   step.RequiresPreviousStaging != 0,
		Ansible:                   responseAnsible(step.AnsibleJson),
		AgentSelectors:            selectorList(selectors),
		VariableNames:             variableNameList(step.VariableNames),
	}, nil
}

func newStepResponses(
	ctx context.Context,
	repo *repository.Repository,
	steps []db.Step,
) ([]stepResponse, error) {
	ids := make([]int64, len(steps))
	for index, step := range steps {
		ids[index] = step.ID
	}
	selectors, err := repository.StepSelectors(ctx, repo.Queries, ids)
	if err != nil {
		return nil, err
	}
	responses := make([]stepResponse, len(steps))
	for index, step := range steps {
		if step.Kind == stepdefinition.AnsibleKind {
			step.Interpreter = ""
		}
		responses[index] = stepResponse{
			Step:                      step,
			SkipApprovalWhenNoChanges: step.SkipApprovalWhenNoChanges != 0,
			RequiresPreviousStaging:   step.RequiresPreviousStaging != 0,
			Ansible:                   responseAnsible(step.AnsibleJson),
			AgentSelectors:            selectorList(selectors[step.ID]),
			VariableNames:             variableNameList(step.VariableNames),
		}
	}
	return responses, nil
}

func newStepTemplateResponse(
	ctx context.Context,
	repo *repository.Repository,
	template db.StepTemplate,
) (stepTemplateResponse, error) {
	selectors, err := repo.Queries.ListTemplateAgentSelectors(ctx, template.ID)
	if err != nil {
		return stepTemplateResponse{}, err
	}
	if template.Kind == stepdefinition.AnsibleKind {
		template.Interpreter = ""
	}
	return stepTemplateResponse{
		StepTemplate:              template,
		SkipApprovalWhenNoChanges: template.SkipApprovalWhenNoChanges != 0,
		RequiresPreviousStaging:   template.RequiresPreviousStaging != 0,
		Ansible:                   responseAnsible(template.AnsibleJson),
		AgentSelectors:            selectorList(selectors),
		VariableNames:             variableNameList(template.VariableNames),
	}, nil
}

func newStepTemplateResponses(
	ctx context.Context,
	repo *repository.Repository,
	templates []db.StepTemplate,
) ([]stepTemplateResponse, error) {
	ids := make([]int64, len(templates))
	for index, template := range templates {
		ids[index] = template.ID
	}
	rows, err := repo.Queries.ListTemplateAgentSelectorsByTemplateIDs(
		ctx,
		ids,
	)
	if err != nil {
		return nil, err
	}
	selectors := make(map[int64][]string, len(templates))
	for _, row := range rows {
		selectors[row.TemplateID] = append(
			selectors[row.TemplateID],
			row.Label,
		)
	}
	responses := make([]stepTemplateResponse, len(templates))
	for index, template := range templates {
		if template.Kind == stepdefinition.AnsibleKind {
			template.Interpreter = ""
		}
		responses[index] = stepTemplateResponse{
			StepTemplate:              template,
			SkipApprovalWhenNoChanges: template.SkipApprovalWhenNoChanges != 0,
			RequiresPreviousStaging:   template.RequiresPreviousStaging != 0,
			Ansible:                   responseAnsible(template.AnsibleJson),
			AgentSelectors:            selectorList(selectors[template.ID]),
			VariableNames:             variableNameList(template.VariableNames),
		}
	}
	return responses, nil
}

func newStepTemplateVersionResponses(
	ctx context.Context,
	repo *repository.Repository,
	versions []db.StepTemplateVersion,
) ([]stepTemplateVersionResponse, error) {
	ids := make([]int64, len(versions))
	for index, version := range versions {
		ids[index] = version.ID
	}
	rows, err := repo.Queries.ListTemplateVersionAgentSelectorsByVersionIDs(
		ctx,
		ids,
	)
	if err != nil {
		return nil, err
	}
	selectors := make(map[int64][]string, len(versions))
	for _, row := range rows {
		selectors[row.TemplateVersionID] = append(
			selectors[row.TemplateVersionID],
			row.Label,
		)
	}
	responses := make([]stepTemplateVersionResponse, len(versions))
	for index, version := range versions {
		ansible, _ := stepdefinition.DecodeAnsible(version.AnsibleJson)
		if version.Kind == stepdefinition.AnsibleKind {
			version.Interpreter = ""
		}
		responses[index] = stepTemplateVersionResponse{
			StepTemplateVersion:       version,
			SkipApprovalWhenNoChanges: version.SkipApprovalWhenNoChanges != 0,
			RequiresPreviousStaging:   version.RequiresPreviousStaging != 0,
			Ansible:                   ansible,
			AgentSelectors: selectorList(
				selectors[version.ID],
			),
			VariableNames: variableNameList(version.VariableNames),
		}
	}
	return responses, nil
}

func responseAnsible(raw string) *stepdefinition.Ansible {
	a, _ := stepdefinition.DecodeAnsible(raw)
	if a != nil {
		a.Check = nil
	}
	return a
}
