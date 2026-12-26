package handler

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/roles"
	"durpdeploy/views/pages"
)

func parseTokenExpiresAt(raw string) (*int64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	if unix, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
		return &unix, nil
	}
	for _, layout := range []string{
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
	} {
		if parsed, err := time.Parse(layout, trimmed); err == nil {
			unix := parsed.UTC().Unix()
			return &unix, nil
		}
	}
	return nil, repository.ErrTokenScope
}

func parsePinnedRunbookGrants(
	values []string,
) ([]repository.TokenRunbookGrant, error) {
	grants := make([]repository.TokenRunbookGrant, 0, len(values))
	for _, raw := range values {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		parts := strings.Split(raw, ":")
		if len(parts) != 4 {
			return nil, repository.ErrTokenScope
		}
		var ids [4]int64
		for i, part := range parts {
			id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
			if err != nil || id <= 0 {
				return nil, repository.ErrTokenScope
			}
			ids[i] = id
		}
		grants = append(grants, repository.TokenRunbookGrant{
			ProjectID:     ids[0],
			EnvironmentID: ids[1],
			RunbookID:     ids[2],
			VersionID:     ids[3],
		})
	}
	return grants, nil
}

func tokenScopeForm(r *http.Request) (repository.TokenScope, error) {
	grant := repository.TokenScope{Scope: r.FormValue("scope")}
	grant.Role = r.FormValue("role")
	if expiresRaw := r.FormValue("expires_at"); strings.TrimSpace(
		expiresRaw,
	) != "" {
		exp, err := parseTokenExpiresAt(expiresRaw)
		if err != nil {
			return grant, err
		}
		grant.ExpiresAt = exp
	} else if _, hasField := r.PostForm["expires_at"]; hasField {
		grant.ClearExpiresAt = true
	}
	hasExecuteFields := r.FormValue("execute_coverage") != "" ||
		r.FormValue("execute_projects") != "" ||
		r.FormValue("execute_runbooks") != "" ||
		r.PostForm["runbook_grants"] != nil
	if grant.Scope == "" &&
		r.FormValue("role") == "" &&
		r.PostForm["project_ids"] == nil &&
		!hasExecuteFields {
		return grant, nil
	}
	if grant.Scope != repository.TokenScopeExecute && hasExecuteFields {
		return grant, repository.ErrTokenScope
	}
	if grant.Scope == repository.TokenScopeExecute {
		grant.Role = ""
		coverage := r.FormValue("execute_coverage")
		if coverage == "" {
			coverage = repository.ExecuteCoverageScoped
		}
		policy := &repository.TokenExecutePolicy{
			Coverage:      coverage,
			AllowProjects: r.FormValue("execute_projects") == "1",
			AllowRunbooks: r.FormValue("execute_runbooks") == "1",
		}
		if coverage == repository.ExecuteCoveragePinned ||
			r.PostForm["runbook_grants"] != nil {
			grants, err := parsePinnedRunbookGrants(
				r.PostForm["runbook_grants"],
			)
			if err != nil {
				return grant, err
			}
			if coverage == repository.ExecuteCoveragePinned {
				policy.AllowRunbooks = true
			}
			policy.RunbookGrants = grants
		}
		grant.Execute = policy
	}
	if r.PostForm["project_ids"] != nil ||
		grant.Scope == repository.TokenScopeScoped ||
		(grant.Scope == repository.TokenScopeExecute &&
			grant.Execute != nil &&
			grant.Execute.Coverage == repository.ExecuteCoverageScoped) {
		grant.ProjectIDs = []int64{}
		for _, value := range r.PostForm["project_ids"] {
			id, err := strconv.ParseInt(value, 10, 64)
			if err != nil || id <= 0 {
				return grant, repository.ErrTokenScope
			}
			grant.ProjectIDs = append(grant.ProjectIDs, id)
		}
	}
	return grant, nil
}

func (h *TokensHandler) tokenSelections(
	ctx context.Context, ids []string,
) (map[string][]int64, map[string]*repository.TokenExecutePolicy, error) {
	selections := make(map[string][]int64, len(ids))
	executePolicies := make(map[string]*repository.TokenExecutePolicy)
	for _, id := range ids {
		projects, err := h.repo.Queries.ListApiTokenProjectIDs(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		selections[id] = projects
		policy, err := repository.LoadTokenExecutePolicy(
			ctx,
			h.repo.Queries,
			id,
		)
		if err == nil {
			executePolicies[id] = policy
		} else if !errors.Is(err, repository.ErrTokenScope) {
			return nil, nil, err
		}
	}
	return selections, executePolicies, nil
}

func (h *TokensHandler) renderTokenSettings(
	w http.ResponseWriter, r *http.Request, tc tokenPageContext,
	newToken, newName, message string, status int, missingProjects bool,
) {
	user := tc.target
	tokens, err := h.repo.Queries.ListApiTokensByUser(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "Could not load tokens", http.StatusInternalServerError)
		return
	}
	ids := make([]string, 0, len(tokens))
	for _, token := range tokens {
		ids = append(ids, token.ID)
	}
	selections, executePolicies, err := h.tokenSelections(r.Context(), ids)
	if err != nil {
		http.Error(
			w,
			"Could not load token scope",
			http.StatusInternalServerError,
		)
		return
	}
	var projects []db.Project
	if user.Role == "admin" {
		projects, err = h.repo.Queries.ListProjects(r.Context())
	} else {
		projects, err = h.repo.Queries.ListProjectsForUser(r.Context(), user.ID)
	}
	if err != nil {
		http.Error(w, "Could not load projects", http.StatusInternalServerError)
		return
	}
	environments, err := h.repo.Queries.ListEnvironments(r.Context())
	if err != nil {
		http.Error(
			w, "Could not load environments", http.StatusInternalServerError,
		)
		return
	}
	var runbookVersions []db.ListAllRunbookVersionsForTokenPickerRow
	if roles.AtLeast(user.Role, "maintainer") {
		isAdmin := int64(0)
		if user.Role == "admin" {
			isAdmin = 1
		}
		runbookVersions, err = h.repo.Queries.ListAllRunbookVersionsForTokenPicker(
			r.Context(),
			db.ListAllRunbookVersionsForTokenPickerParams{
				IsAdmin: isAdmin,
				UserID:  user.ID,
			},
		)
		if err != nil {
			http.Error(
				w, "Could not load runbooks", http.StatusInternalServerError,
			)
			return
		}
	}
	form, _ := tokenScopeForm(r)
	if r.Method == http.MethodGet {
		form = repository.TokenScope{Scope: "global", Role: "viewer"}
	}
	view := pages.TokenSettingsView{
		Projects:        projects,
		Environments:    environments,
		RunbookVersions: runbookVersions,
		Selections:      selections,
		ExecutePolicies: executePolicies,
		Form:            form,
		Name:            r.FormValue("name"),
		FormTokenID:     tc.tokenID,
		MissingProjects: missingProjects,
		BasePath:        tc.basePath,
	}
	if tc.adminTarget {
		view.TargetUser = &user
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	if err := pages.TokensSettings(tokens, newToken, newName, message,
		r.URL.Path, view).Render(r.Context(), w); err != nil {
		http.Error(w, "Could not render tokens", http.StatusInternalServerError)
	}
}

func (h *TokensHandler) renderScopeError(
	w http.ResponseWriter, r *http.Request, tc tokenPageContext, err error,
) {
	missing := errors.Is(err, repository.ErrTokenProjectsRequired)
	message := "Select a valid role, scope, expiration, and accessible targets"
	switch {
	case errors.Is(err, repository.ErrTokenRoleCeiling):
		message = "Token role exceeds owner permissions"
	case missing:
		message = "Select at least one project"
	case errors.Is(err, repository.ErrTokenExpiryRequired):
		message = "Execute tokens require a future expiration time"
	case errors.Is(err, repository.ErrTokenExpiryPast):
		message = "Expiration time must be in the future"
	case errors.Is(err, repository.ErrTokenExecuteTargetRequired):
		message = "Select at least one execution target"
	case errors.Is(err, repository.ErrTokenRunbookGrantsRequired):
		message = "Select at least one pinned runbook version grant"
	}
	h.renderTokenSettings(w, r, tc, "", "", message,
		http.StatusUnprocessableEntity, missing)
}

func (h *TokensHandler) MyTokensScope(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.selfTokenContext(w, r)
	if !ok {
		return
	}
	h.updateTokenScope(w, r, tc)
}

// AdminUserTokensScope handles POST /admin/users/{id}/tokens/{tokenId}/scope.
func (h *TokensHandler) AdminUserTokensScope(
	w http.ResponseWriter, r *http.Request,
) {
	tc, ok := h.adminTokenContext(w, r)
	if !ok {
		return
	}
	h.updateTokenScope(w, r, tc)
}

func isTokenScopeErr(err error) bool {
	return errors.Is(err, repository.ErrTokenScope) ||
		errors.Is(err, repository.ErrTokenRoleCeiling) ||
		errors.Is(err, repository.ErrTokenProjectsRequired) ||
		errors.Is(err, repository.ErrTokenExpiryRequired) ||
		errors.Is(err, repository.ErrTokenExpiryPast) ||
		errors.Is(err, repository.ErrTokenExecuteTargetRequired) ||
		errors.Is(err, repository.ErrTokenRunbookGrantsRequired)
}

func (h *TokensHandler) updateTokenScope(
	w http.ResponseWriter, r *http.Request, tc tokenPageContext,
) {
	if tc.adminTarget {
		request, err := tokenScopeForm(r)
		if err != nil || request.Scope == "" {
			h.renderCreateError(
				w, r, tc, "Select a valid scope, role, and targets",
			)
			return
		}
		previous, grant, err := h.repo.ReplaceAdminTokenScope(
			r.Context(), tc.actor, tc.target.ID, tc.tokenID, request,
		)
		if err != nil {
			if errors.Is(err, repository.ErrAdminTargetForbidden) ||
				errors.Is(err, sql.ErrNoRows) {
				writeAdminTargetError(w, err)
				return
			}
			if isTokenScopeErr(err) {
				h.renderScopeError(w, r, tc, err)
				return
			}
			http.Error(
				w,
				"Could not update token scope",
				http.StatusInternalServerError,
			)
			return
		}
		audit.SetTargetUser(r, tc.target.ID)
		audit.SetTokenChange(r, tc.tokenID, grant, &previous)
		if r.Header.Get("HX-Request") == "true" {
			w.Header().Set("HX-Redirect", tc.basePath)
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, tc.basePath, http.StatusSeeOther)
		return
	}
	row, err := h.repo.Queries.GetApiTokenByID(r.Context(), tc.tokenID)
	if err != nil || row.UserID != tc.target.ID {
		http.NotFound(w, r)
		return
	}
	request, err := tokenScopeForm(r)
	if err != nil || request.Scope == "" {
		h.renderCreateError(w, r, tc, "Select a valid scope, role, and targets")
		return
	}
	grant, err := h.repo.ValidateTokenScope(r.Context(), tc.target, request)
	if err != nil {
		h.renderScopeError(w, r, tc, err)
		return
	}
	previous, err := h.repo.ReplaceTokenScope(r.Context(), tc.tokenID, grant)
	if err != nil {
		http.Error(
			w,
			"Could not update token scope",
			http.StatusInternalServerError,
		)
		return
	}
	audit.SetTokenChange(r, tc.tokenID, grant, &previous)
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", tc.basePath)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, tc.basePath, http.StatusSeeOther)
}
