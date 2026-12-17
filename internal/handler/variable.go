package handler

import (
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
)

const (
	variableNameRequired  = "Name is required"
	variableScopeConflict = "A variable with this name and scope already exists"
)

// Variable resolution rule (documented for future use):
// At deploy time, query release_variables WHERE release_id = deployment's release.
// For each variable: if environment_id matches deployment environment, use that value;
// else if unscoped (NULL), use that value; else use empty string.

// normalizeFormNewlines converts HTML textarea CRLF form serialization
// back to LF without altering leading/trailing whitespace or content.
func normalizeFormNewlines(value string) string {
	return strings.ReplaceAll(value, "\r\n", "\n")
}

type VariableHandler struct {
	repo *repository.Repository
}

func (h *VariableHandler) getProjectVariable(
	r *http.Request,
	projectID, variableID int64,
) (db.Variable, error) {
	row, err := h.repo.GetProjectVariable(r.Context(), projectID, variableID)
	if err == nil && row.IsCredential != 0 {
		return db.Variable{}, sql.ErrNoRows
	}
	return row, err
}

func NewVariableHandler(repo *repository.Repository) *VariableHandler {
	return &VariableHandler{repo: repo}
}

func (h *VariableHandler) ListVariables(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, invalidProjectIDMessage, http.StatusBadRequest)
		return
	}

	project, err := h.repo.Queries.GetProject(r.Context(), projectID)
	if err != nil {
		if err == sql.ErrNoRows {
			http.Error(w, "Project not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	variables, err := h.repo.ListVariablesByProject(
		r.Context(),
		projectID,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	environments, err := h.variableEnvironments(r.Context(), project)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if isFragmentRequest(r) {
		if err := pages.VariablesFragment(project, variables, environments, "").
			Render(r.Context(), w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	} else {
		if err := pages.VariablesPage(project, variables, environments, "", r.URL.Path).
			Render(r.Context(), w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}
}

func (h *VariableHandler) CreateVariable(
	w http.ResponseWriter,
	r *http.Request,
) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, invalidProjectIDMessage, http.StatusBadRequest)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	value := normalizeFormNewlines(r.FormValue("value"))
	envIDStr := r.FormValue("environment_id")
	var secret int64
	if r.FormValue("secret") == "on" {
		secret = 1
	}

	if name == "" {
		project, _ := h.repo.Queries.GetProject(r.Context(), projectID)
		environments, _ := h.variableEnvironments(r.Context(), project)
		variables, _ := h.repo.ListVariablesByProject(
			r.Context(),
			projectID,
		)
		WriteFormError(
			w,
			r,
			pages.VariableForm(projectID, environments, variableNameRequired),
			pages.VariablesPage(
				project,
				variables,
				environments,
				variableNameRequired,
				r.URL.Path,
			),
		)
		return
	}

	envID, ok := h.variableEnvironmentScope(w, r, projectID, envIDStr)
	if !ok {
		return
	}

	params := db.CreateVariableParams{
		ProjectID:     projectID,
		Name:          name,
		Value:         sql.NullString{String: value, Valid: value != ""},
		EnvironmentID: envID,
		Secret:        secret,
	}

	_, err = h.repo.CreateVariable(r.Context(), params)
	if err != nil {
		if writeArtifactError(w, err) {
			return
		}
		if IsUniqueViolation(err) {
			project, _ := h.repo.Queries.GetProject(r.Context(), projectID)
			environments, _ := h.variableEnvironments(r.Context(), project)
			variables, _ := h.repo.ListVariablesByProject(
				r.Context(),
				projectID,
			)
			WriteFormError(
				w,
				r,
				pages.VariableForm(
					projectID,
					environments,
					variableScopeConflict,
				),
				pages.VariablesPage(
					project,
					variables,
					environments,
					variableScopeConflict,
					r.URL.Path,
				),
			)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if r.Header.Get("HX-Request") == "true" {
		h.renderVariablesFragment(w, r, projectID)
	} else {
		http.Redirect(
			w,
			r,
			fmt.Sprintf("/projects/%d/variables", projectID),
			http.StatusSeeOther,
		)
	}
}

func (h *VariableHandler) EditVariable(w http.ResponseWriter, r *http.Request) {
	if !pages.CanWrite(r.Context()) {
		http.Error(w, "You cannot edit variables", http.StatusForbidden)
		return
	}
	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, invalidProjectIDMessage, http.StatusBadRequest)
		return
	}

	varIDStr := chi.URLParam(r, "varId")
	varID, err := strconv.ParseInt(varIDStr, 10, 64)
	if err != nil {
		http.Error(w, "Invalid variable ID", http.StatusBadRequest)
		return
	}

	variable, err := h.getProjectVariable(r, projectID, varID)
	if err != nil {
		if err == sql.ErrNoRows {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	project, err := h.repo.Queries.GetProject(r.Context(), projectID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	environments, err := h.variableEnvironments(r.Context(), project)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if err := pages.VariableEditRow(projectID, variable, environments, "").
		Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *VariableHandler) UpdateVariable(
	w http.ResponseWriter,
	r *http.Request,
) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	projectID, err := parseProjectID(r)
	if err != nil {
		http.Error(w, invalidProjectIDMessage, http.StatusBadRequest)
		return
	}

	varIDStr := chi.URLParam(r, "varId")
	varID, err := strconv.ParseInt(varIDStr, 10, 64)
	if err != nil {
		http.Error(w, "Invalid variable ID", http.StatusBadRequest)
		return
	}
	variable, err := h.getProjectVariable(r, projectID, varID)
	if err != nil {
		if err == sql.ErrNoRows {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	value := normalizeFormNewlines(r.FormValue("value"))
	envIDStr := r.FormValue("environment_id")
	var secret int64
	if r.FormValue("secret") == "on" {
		secret = 1
	}

	if name == "" {
		variable := db.Variable{
			ID:        varID,
			ProjectID: projectID,
			Name:      name,
			Value:     sql.NullString{String: value, Valid: value != ""},
			Secret:    secret,
		}
		project, _ := h.repo.Queries.GetProject(r.Context(), projectID)
		environments, _ := h.variableEnvironments(r.Context(), project)
		if envIDStr != "" {
			id, _ := strconv.ParseInt(envIDStr, 10, 64)
			variable.EnvironmentID = sql.NullInt64{Int64: id, Valid: true}
		}
		variables, _ := h.repo.ListVariablesByProject(
			r.Context(),
			projectID,
		)
		WriteFormError(
			w,
			r,
			pages.VariableEditRow(
				projectID,
				variable,
				environments,
				variableNameRequired,
			),
			pages.VariablesPage(
				project,
				variables,
				environments,
				variableNameRequired,
				r.URL.Path,
			),
		)
		return
	}

	envID, ok := h.variableEnvironmentScope(w, r, projectID, envIDStr)
	if !ok {
		return
	}

	// Blank value on a still-secret variable preserves the
	// stored secret atomically (no read-modify-write race).
	var err2 error
	if secret != 0 && value == "" && variable.Secret != 0 {
		_, err2 = h.repo.UpdateVariableKeepValue(
			r.Context(),
			db.UpdateVariableKeepValueParams{
				ID:            varID,
				Name:          name,
				EnvironmentID: envID,
				Secret:        secret,
			})
	} else {
		_, err2 = h.repo.UpdateVariable(r.Context(), db.UpdateVariableParams{
			ID:            varID,
			Name:          name,
			Value:         sql.NullString{String: value, Valid: value != ""},
			EnvironmentID: envID,
			Secret:        secret,
		})
	}
	if err2 != nil {
		if writeArtifactError(w, err2) {
			return
		}
		if IsUniqueViolation(err2) {
			variable := db.Variable{
				ID:        varID,
				ProjectID: projectID,
				Name:      name,
				Value: sql.NullString{
					String: value,
					Valid:  value != "",
				},
				EnvironmentID: envID,
				Secret:        secret,
			}
			project, _ := h.repo.Queries.GetProject(r.Context(), projectID)
			environments, _ := h.variableEnvironments(r.Context(), project)
			variables, _ := h.repo.ListVariablesByProject(
				r.Context(),
				projectID,
			)
			WriteFormError(
				w,
				r,
				pages.VariableEditRow(
					projectID,
					variable,
					environments,
					variableScopeConflict,
				),
				pages.VariablesPage(
					project,
					variables,
					environments,
					variableScopeConflict,
					r.URL.Path,
				),
			)
			return
		}
		http.Error(w, err2.Error(), http.StatusInternalServerError)
		return
	}

	if r.Header.Get("HX-Request") == "true" {
		h.renderVariablesFragment(w, r, projectID)
	} else {
		http.Redirect(
			w,
			r,
			fmt.Sprintf("/projects/%d/variables", projectID),
			http.StatusSeeOther,
		)
	}
}

func (h *VariableHandler) renderVariablesFragment(
	w http.ResponseWriter,
	r *http.Request,
	projectID int64,
) {
	project, err := h.repo.Queries.GetProject(r.Context(), projectID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	variables, err := h.repo.ListVariablesByProject(
		r.Context(),
		projectID,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	environments, err := h.variableEnvironments(r.Context(), project)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if err := pages.VariablesFragment(project, variables, environments, "").
		Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
