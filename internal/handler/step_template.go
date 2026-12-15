package handler

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/views/components"
	"durpdeploy/views/pages"
)

const (
	templatesContentTarget   = "#templates-content"
	invalidTemplateIDMessage = "Invalid template ID"
	templateNameRequired     = "Name is required"
	templateNameConflict     = "A template with this name already exists"
)

type StepTemplateHandler struct {
	repo *repository.Repository
}

func NewStepTemplateHandler(repo *repository.Repository) *StepTemplateHandler {
	return &StepTemplateHandler{repo: repo}
}

func (h *StepTemplateHandler) ListTemplates(
	w http.ResponseWriter,
	r *http.Request,
) {
	if r.Method == http.MethodGet && r.URL.Query().Get("type") == "library" {
		(&TemplateLibraryHandler{repo: h.repo}).List(w, r)
		return
	}
	if r.Method == http.MethodGet && r.URL.Query().Get("type") == "projects" {
		(&ProjectTemplateHandler{repo: h.repo}).List(w, r)
		return
	}
	templates, err := h.repo.Queries.ListStepTemplates(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if isFragmentRequest(r) {
		if err := pages.TemplatesListContent(templates).
			Render(r.Context(), w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	} else {
		if err := pages.TemplatesList(templates, r.URL.Path).
			Render(r.Context(), w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}
}

func (h *StepTemplateHandler) NewTemplateForm(
	w http.ResponseWriter,
	r *http.Request,
) {
	tpl := &db.StepTemplate{RequiresPreviousStaging: 1}
	if err := pages.TemplateForm(tpl, true, "", r.URL.Path).
		Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *StepTemplateHandler) CreateTemplate(
	w http.ResponseWriter,
	r *http.Request,
) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	target, _, placementErr := ValidateStepPlacement(
		r.FormValue("execution_target"),
		nil,
		nil,
	)
	if placementErr != nil {
		http.Error(w, placementErr.Error(), http.StatusUnprocessableEntity)
		return
	}
	script := r.FormValue("script_body")
	selectedInterpreter, err := formInterpreter(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}

	containerImage, variableNames, containerErr := parseStepContainerConfig(
		r,
		target,
	)
	if containerErr == "" {
		if _, ok := parseStrictFormBoolDefaultTrue(
			r,
			"requires_previous_staging",
		); !ok {
			containerErr = invalidRequiresPreviousStagingMessage
		}
	}
	if containerErr != "" {
		tpl := &db.StepTemplate{
			Name: name,
			Kind: r.FormValue(
				"kind",
			), AnsibleJson: formStepFields(r).Ansible.JSON(),
			ScriptBody:           script,
			Interpreter:          selectedInterpreter,
			ContainerImage:       containerImage,
			AgentExecutionMode:   r.FormValue("agent_execution_mode"),
			ExecutionTarget:      target,
			NetworkMode:          r.FormValue("network_mode"),
			ApprovalArtifactPath: r.FormValue("approval_artifact_path"),
			ApprovalReviewPath:   r.FormValue("approval_review_path"),
			ApprovalReviewFormat: r.FormValue("approval_review_format"),
			SkipApprovalWhenNoChanges: formBoolInt(
				r.FormValue("skip_approval_when_no_changes"),
			),
			RequiresPreviousStaging: formBoolDefaultTrueInt(
				r,
				"requires_previous_staging",
			),
			VariableNames: marshalStepVariableNames(variableNames),
		}
		WriteFormError(
			w,
			r,
			pages.TemplateFormFragment(tpl, true, containerErr),
			pages.TemplateForm(tpl, true, containerErr, r.URL.Path),
		)
		return
	}

	if name == "" {
		tpl := &db.StepTemplate{
			Name: name,
			Kind: r.FormValue(
				"kind",
			), AnsibleJson: formStepFields(r).Ansible.JSON(),
			ScriptBody:           script,
			Interpreter:          selectedInterpreter,
			ContainerImage:       containerImage,
			AgentExecutionMode:   r.FormValue("agent_execution_mode"),
			ExecutionTarget:      target,
			NetworkMode:          r.FormValue("network_mode"),
			ApprovalArtifactPath: r.FormValue("approval_artifact_path"),
			ApprovalReviewPath:   r.FormValue("approval_review_path"),
			ApprovalReviewFormat: r.FormValue("approval_review_format"),
			SkipApprovalWhenNoChanges: formBoolInt(
				r.FormValue("skip_approval_when_no_changes"),
			),
			RequiresPreviousStaging: formBoolDefaultTrueInt(
				r,
				"requires_previous_staging",
			),
			VariableNames: marshalStepVariableNames(variableNames),
		}
		WriteFormError(
			w,
			r,
			pages.TemplateFormFragment(tpl, true, templateNameRequired),
			pages.TemplateForm(tpl, true, templateNameRequired, r.URL.Path),
		)
		return
	}

	fields := formStepFields(r)
	fields.Interpreter = selectedInterpreter
	params := fields.CreateTemplateParams(
		marshalStepVariableNames(variableNames),
	)

	_, err = h.repo.CreateStepTemplateWithPlacement(
		r.Context(),
		params,
		target,
		nil,
	)
	if err != nil {
		if IsUniqueViolation(err) {
			tplErr := &db.StepTemplate{
				Name: name,
				Kind: r.FormValue(
					"kind",
				), AnsibleJson: formStepFields(r).Ansible.JSON(),
				ScriptBody:           script,
				Interpreter:          selectedInterpreter,
				ContainerImage:       containerImage,
				AgentExecutionMode:   r.FormValue("agent_execution_mode"),
				ExecutionTarget:      target,
				NetworkMode:          r.FormValue("network_mode"),
				ApprovalArtifactPath: r.FormValue("approval_artifact_path"),
				ApprovalReviewPath:   r.FormValue("approval_review_path"),
				ApprovalReviewFormat: r.FormValue("approval_review_format"),
				SkipApprovalWhenNoChanges: formBoolInt(
					r.FormValue("skip_approval_when_no_changes"),
				),
				RequiresPreviousStaging: formBoolDefaultTrueInt(
					r,
					"requires_previous_staging",
				),
				VariableNames: marshalStepVariableNames(variableNames),
			}
			WriteFormError(
				w,
				r,
				pages.TemplateFormFragment(
					tplErr,
					true,
					templateNameConflict,
				),
				pages.TemplateForm(
					tplErr,
					true,
					templateNameConflict,
					r.URL.Path,
				),
			)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if retargetFormDialog(w, r, templatesContentTarget) {
		w.Header().Set("HX-Push-Url", "/templates")
		h.ListTemplates(w, r)
		return
	}

	if r.Header.Get(hxRequestHeader) == "true" {
		w.Header().Set("HX-Redirect", "/templates")
		return
	}
	http.Redirect(w, r, "/templates", http.StatusSeeOther)
}

func (h *StepTemplateHandler) EditTemplateForm(
	w http.ResponseWriter,
	r *http.Request,
) {
	idStr := chi.URLParam(r, "id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, invalidTemplateIDMessage, http.StatusBadRequest)
		return
	}

	tpl, err := h.repo.Queries.GetStepTemplate(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if err := pages.TemplateForm(&tpl, false, "", r.URL.Path).
		Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *StepTemplateHandler) UpdateTemplate(
	w http.ResponseWriter,
	r *http.Request,
) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	idStr := chi.URLParam(r, "id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, invalidTemplateIDMessage, http.StatusBadRequest)
		return
	}

	// Look up the existing template first so the container-config
	// rules match its actual execution target. Agent templates
	// dispatch to a remote agent and must not carry a container image.
	existing, err := h.repo.Queries.GetStepTemplate(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	target := r.FormValue("execution_target")
	if target == "" {
		target = existing.ExecutionTarget
	}
	if target == "" {
		target = "local"
	}
	target, _, placementErr := ValidateStepPlacement(target, nil, nil)
	if placementErr != nil {
		http.Error(w, placementErr.Error(), http.StatusUnprocessableEntity)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	script := r.FormValue("script_body")
	selectedInterpreter, err := formInterpreter(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}

	containerImage, variableNames, containerErr := parseStepContainerConfig(
		r,
		target,
	)
	if containerErr == "" {
		if _, ok := parseStrictFormBoolDefaultTrue(
			r,
			"requires_previous_staging",
		); !ok {
			containerErr = invalidRequiresPreviousStagingMessage
		}
	}
	if containerErr != "" {
		tpl := &db.StepTemplate{
			ID:   id,
			Name: name,
			Kind: r.FormValue(
				"kind",
			), AnsibleJson: formStepFields(r).Ansible.JSON(),
			ScriptBody:           script,
			Interpreter:          selectedInterpreter,
			ContainerImage:       containerImage,
			AgentExecutionMode:   r.FormValue("agent_execution_mode"),
			ExecutionTarget:      target,
			NetworkMode:          r.FormValue("network_mode"),
			ApprovalArtifactPath: r.FormValue("approval_artifact_path"),
			ApprovalReviewPath:   r.FormValue("approval_review_path"),
			ApprovalReviewFormat: r.FormValue("approval_review_format"),
			SkipApprovalWhenNoChanges: formBoolInt(
				r.FormValue("skip_approval_when_no_changes"),
			),
			RequiresPreviousStaging: formBoolDefaultTrueInt(
				r,
				"requires_previous_staging",
			),
			VariableNames: marshalStepVariableNames(variableNames),
		}
		WriteFormError(
			w,
			r,
			pages.TemplateFormFragment(tpl, false, containerErr),
			pages.TemplateForm(tpl, false, containerErr, r.URL.Path),
		)
		return
	}

	if name == "" {
		tpl := &db.StepTemplate{
			ID:   id,
			Name: name,
			Kind: r.FormValue(
				"kind",
			), AnsibleJson: formStepFields(r).Ansible.JSON(),
			ScriptBody:           script,
			Interpreter:          selectedInterpreter,
			ContainerImage:       containerImage,
			AgentExecutionMode:   r.FormValue("agent_execution_mode"),
			ExecutionTarget:      target,
			NetworkMode:          r.FormValue("network_mode"),
			ApprovalArtifactPath: r.FormValue("approval_artifact_path"),
			ApprovalReviewPath:   r.FormValue("approval_review_path"),
			ApprovalReviewFormat: r.FormValue("approval_review_format"),
			SkipApprovalWhenNoChanges: formBoolInt(
				r.FormValue("skip_approval_when_no_changes"),
			),
			RequiresPreviousStaging: formBoolDefaultTrueInt(
				r,
				"requires_previous_staging",
			),
			VariableNames: marshalStepVariableNames(variableNames),
		}
		WriteFormError(
			w,
			r,
			pages.TemplateFormFragment(tpl, false, templateNameRequired),
			pages.TemplateForm(tpl, false, templateNameRequired, r.URL.Path),
		)
		return
	}

	fields := formStepFields(r)
	fields.Interpreter = selectedInterpreter
	params := fields.UpdateTemplateParams(
		id,
		marshalStepVariableNames(variableNames),
	)

	selectors, err := h.repo.Queries.ListTemplateAgentSelectors(
		r.Context(),
		id,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	updated, err := h.repo.UpdateStepTemplateWithPlacement(
		r.Context(),
		params,
		target,
		selectors,
	)
	if err != nil {
		if IsUniqueViolation(err) {
			tpl := &db.StepTemplate{
				ID:   id,
				Name: name,
				Kind: r.FormValue(
					"kind",
				), AnsibleJson: formStepFields(r).Ansible.JSON(),
				ScriptBody:           script,
				Interpreter:          selectedInterpreter,
				ContainerImage:       containerImage,
				AgentExecutionMode:   r.FormValue("agent_execution_mode"),
				ExecutionTarget:      target,
				NetworkMode:          r.FormValue("network_mode"),
				ApprovalArtifactPath: r.FormValue("approval_artifact_path"),
				ApprovalReviewPath:   r.FormValue("approval_review_path"),
				ApprovalReviewFormat: r.FormValue("approval_review_format"),
				SkipApprovalWhenNoChanges: formBoolInt(
					r.FormValue("skip_approval_when_no_changes"),
				),
				RequiresPreviousStaging: formBoolDefaultTrueInt(
					r,
					"requires_previous_staging",
				),
				VariableNames: marshalStepVariableNames(variableNames),
			}
			WriteFormError(
				w,
				r,
				pages.TemplateFormFragment(
					tpl,
					false,
					templateNameConflict,
				),
				pages.TemplateForm(
					tpl,
					false,
					templateNameConflict,
					r.URL.Path,
				),
			)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if retargetFormDialog(w, r, templatesContentTarget) {
		h.ListTemplates(w, r)
		return
	}
	if r.Header.Get(hxRequestHeader) == "true" {
		if err := pages.TemplateFormFragment(&updated, false, "").
			Render(r.Context(), w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}
	http.Redirect(w, r, "/templates", http.StatusSeeOther)
}

func (h *StepTemplateHandler) DeleteTemplate(
	w http.ResponseWriter,
	r *http.Request,
) {
	idStr := chi.URLParam(r, "id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, invalidTemplateIDMessage, http.StatusBadRequest)
		return
	}

	if err := h.repo.DeleteStepTemplate(r.Context(), id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if retargetFormDialog(w, r, templatesContentTarget) {
		h.ListTemplates(w, r)
		return
	}
	http.Redirect(w, r, "/templates", http.StatusSeeOther)
}

func (h *StepTemplateHandler) ListTemplateHistory(
	w http.ResponseWriter,
	r *http.Request,
) {
	idStr := chi.URLParam(r, "id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		http.Error(w, invalidTemplateIDMessage, http.StatusBadRequest)
		return
	}

	tpl, err := h.repo.Queries.GetStepTemplate(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(
				w,
				"Template not found",
				http.StatusNotFound,
			)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	versions, err := h.repo.Queries.ListStepTemplateVersions(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if isFragmentRequest(r) {
		if err := pages.TemplateHistoryContent(tpl, versions).
			Render(r.Context(), w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}

	if err := pages.TemplateHistoryPage(tpl, versions, r.URL.Path).
		Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *StepTemplateHandler) InsertTemplate(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, invalidProjectIDMessage, http.StatusBadRequest)
		return
	}

	templateIDStr := chi.URLParam(r, "templateId")
	templateID, err := strconv.ParseInt(templateIDStr, 10, 64)
	if err != nil {
		http.Error(w, invalidTemplateIDMessage, http.StatusBadRequest)
		return
	}

	tpl, err := h.repo.Queries.GetStepTemplate(r.Context(), templateID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	target := tpl.ExecutionTarget
	if target == "" {
		target = "local"
	}
	if target == "local" && tpl.ContainerImage == "" {
		http.Error(
			w,
			"Legacy local template cannot be inserted. Add a container image first.",
			http.StatusUnprocessableEntity,
		)
		return
	}

	params := db.CreateStepParams{
		ProjectID: projectID,
		Name:      tpl.Name,
		Kind:      tpl.Kind, AnsibleJson: tpl.AnsibleJson,
		ScriptBody:                tpl.ScriptBody,
		Interpreter:               tpl.Interpreter,
		ContainerImage:            tpl.ContainerImage,
		AgentExecutionMode:        tpl.AgentExecutionMode,
		NetworkMode:               tpl.NetworkMode,
		ApprovalArtifactPath:      tpl.ApprovalArtifactPath,
		ApprovalReviewPath:        tpl.ApprovalReviewPath,
		ApprovalReviewFormat:      tpl.ApprovalReviewFormat,
		SkipApprovalWhenNoChanges: tpl.SkipApprovalWhenNoChanges,
		RequiresPreviousStaging: sql.NullInt64{
			Int64: tpl.RequiresPreviousStaging,
			Valid: true,
		},
		VariableNames: tpl.VariableNames,
		// ponytail: StepTemplate has no timeout or max_retries field yet;
		// new step inherits defaults (0/0).
	}

	selectors, err := h.repo.Queries.ListTemplateAgentSelectors(
		r.Context(),
		templateID,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if _, err := h.repo.CreateStepWithPlacement(
		r.Context(),
		params,
		tpl.ExecutionTarget,
		selectors,
	); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	steps, err := h.repo.Queries.ListStepsByProject(r.Context(), projectID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if err := components.StepList(steps, projectID).Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *StepTemplateHandler) SaveStepAsTemplate(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, invalidProjectIDMessage, http.StatusBadRequest)
		return
	}

	stepIDStr := chi.URLParam(r, "stepId")
	stepID, err := strconv.ParseInt(stepIDStr, 10, 64)
	if err != nil {
		http.Error(w, "Invalid step ID", http.StatusBadRequest)
		return
	}

	step, err := (&StepHandler{repo: h.repo}).getProjectStep(
		r,
		projectID,
		stepID,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if step.ProjectID != projectID {
		http.NotFound(w, r)
		return
	}

	params := db.CreateStepTemplateParams{
		Name: step.Name,
		Kind: step.Kind, AnsibleJson: step.AnsibleJson,
		ScriptBody:                step.ScriptBody,
		Interpreter:               step.Interpreter,
		ContainerImage:            step.ContainerImage,
		AgentExecutionMode:        step.AgentExecutionMode,
		NetworkMode:               step.NetworkMode,
		ApprovalArtifactPath:      step.ApprovalArtifactPath,
		ApprovalReviewPath:        step.ApprovalReviewPath,
		ApprovalReviewFormat:      step.ApprovalReviewFormat,
		SkipApprovalWhenNoChanges: step.SkipApprovalWhenNoChanges,
		RequiresPreviousStaging: sql.NullInt64{
			Int64: step.RequiresPreviousStaging,
			Valid: true,
		},
		VariableNames: step.VariableNames,
	}
	selectors, err := h.repo.Queries.ListStepAgentSelectors(
		r.Context(),
		step.ID,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if _, err := h.repo.CreateStepTemplateWithPlacement(
		r.Context(),
		params,
		step.ExecutionTarget,
		selectors,
	); err != nil {
		if IsUniqueViolation(err) {
			if r.Header.Get(hxRequestHeader) == "true" {
				SetToastError(w, templateNameConflict)
				w.WriteHeader(http.StatusConflict)
				steps, err := h.repo.Queries.ListStepsByProject(
					r.Context(),
					projectID,
				)
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				if err := components.StepList(steps, projectID).
					Render(r.Context(), w); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
				}
				return
			}
			http.Error(
				w,
				templateNameConflict,
				http.StatusConflict,
			)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if r.Header.Get(hxRequestHeader) == "true" {
		SetToastSuccess(w, "Step saved as template")
		steps, err := h.repo.Queries.ListStepsByProject(r.Context(), projectID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := components.StepList(steps, projectID).
			Render(r.Context(), w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}

	http.Redirect(w, r, "/templates", http.StatusSeeOther)
}

func (h *StepTemplateHandler) TemplatesPicker(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, invalidProjectIDMessage, http.StatusBadRequest)
		return
	}

	templates, err := h.repo.Queries.ListStepTemplates(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if err := components.TemplatePicker(templates, projectID).Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
