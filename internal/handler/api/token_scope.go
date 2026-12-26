package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/roles"

	"github.com/go-chi/chi/v5"
)

func (req createTokenRequest) tokenScope() (repository.TokenScope, error) {
	grant := repository.TokenScope{Scope: repository.TokenScopeGlobal}
	if len(req.Scope)+len(req.Role)+len(req.ProjectIDs)+len(req.Execute) != 0 {
		if len(req.Execute) != 0 {
			grant.Scope = repository.TokenScopeExecute
		} else {
			grant.Scope = repository.TokenScopeScoped
		}
	}
	if len(req.Scope) != 0 {
		if json.Unmarshal(req.Scope, &grant.Scope) != nil ||
			!slices.Contains([]string{
				repository.TokenScopeGlobal,
				repository.TokenScopeScoped,
				repository.TokenScopeExecute,
			}, grant.Scope) ||
			string(bytes.TrimSpace(req.Scope)) == "null" {
			return grant, repository.ErrTokenScope
		}
	}
	if len(req.Role) != 0 {
		if string(bytes.TrimSpace(req.Role)) == "null" ||
			json.Unmarshal(req.Role, &grant.Role) != nil ||
			(grant.Role != "" && !roles.Valid(grant.Role)) ||
			(grant.Role == "" && grant.Scope != repository.TokenScopeExecute) {
			return grant, repository.ErrTokenScope
		}
	}
	if len(req.ProjectIDs) != 0 {
		if string(bytes.TrimSpace(req.ProjectIDs)) == "null" ||
			json.Unmarshal(req.ProjectIDs, &grant.ProjectIDs) != nil {
			return grant, repository.ErrTokenScope
		}
	}
	if len(req.ExpiresAt) != 0 &&
		string(bytes.TrimSpace(req.ExpiresAt)) != "null" {
		var exp int64
		if json.Unmarshal(req.ExpiresAt, &exp) != nil {
			return grant, repository.ErrTokenScope
		}
		grant.ExpiresAt = &exp
	}
	if len(req.Execute) != 0 &&
		string(bytes.TrimSpace(req.Execute)) != "null" {
		var policy repository.TokenExecutePolicy
		dec := json.NewDecoder(bytes.NewReader(req.Execute))
		dec.DisallowUnknownFields()
		if dec.Decode(&policy) != nil {
			return grant, repository.ErrTokenScope
		}
		grant.Execute = &policy
	}
	return grant, nil
}

func writeTokenScopeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, repository.ErrTokenRoleCeiling):
		RespondError(w, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, repository.ErrTokenProjectsRequired):
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			repository.ErrTokenProjectsRequired.Error(),
		)
	case errors.Is(err, repository.ErrTokenExpiryRequired):
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			repository.ErrTokenExpiryRequired.Error(),
		)
	case errors.Is(err, repository.ErrTokenExpiryPast):
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			repository.ErrTokenExpiryPast.Error(),
		)
	case errors.Is(err, repository.ErrTokenExecuteTargetRequired):
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			repository.ErrTokenExecuteTargetRequired.Error(),
		)
	case errors.Is(err, repository.ErrTokenRunbookGrantsRequired):
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			repository.ErrTokenRunbookGrantsRequired.Error(),
		)
	default:
		RespondError(
			w,
			http.StatusUnprocessableEntity,
			"select a valid token role, scope, expiration, and accessible targets",
		)
	}
}

func (h *APITokenHandler) tokenItems(
	ctx context.Context, tokens []tokenResponse,
) ([]any, error) {
	items := make([]any, len(tokens))
	for i, token := range tokens {
		ids, err := h.repo.Queries.ListApiTokenProjectIDs(ctx, token.ID)
		if err != nil {
			return nil, err
		}
		if ids == nil {
			ids = []int64{}
		}
		token.ProjectIDs = ids
		if token.Scope == repository.TokenScopeExecute {
			policy, err := repository.LoadTokenExecutePolicy(
				ctx, h.repo.Queries, token.ID,
			)
			if err != nil && !errors.Is(err, repository.ErrTokenScope) {
				return nil, err
			}
			token.Execute = policy
		}
		items[i] = token
	}
	return items, nil
}

// swagger:route PATCH /tokens/{id} tokens updateTokenScope
//
// Replace an owned token's explicit scope, role, and project selection.
// Scoped tokens and tokens with permission ceilings cannot manage tokens.
//
// Consumes:
// - application/json
// Produces:
// - application/json
// Security:
//
//	bearer:
//
// Responses:
//
//	200: body:TokenScopeResponse
//	401: body:UnauthorizedError
//	403: body:ForbiddenError
//	404: body:NotFoundError
//	422: body:ValidationError
//	500: body:ServerError
func (h *APITokenHandler) UpdateScope(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		RespondError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	h.updateScopeForUser(w, r, *user, chi.URLParam(r, "id"), false)
}

// swagger:route PATCH /admin/users/{id}/tokens/{tokenId} admin-users adminUpdateUserTokenScope
//
// Replace scope, role, and targets for a non-admin user's token (admin only).
//
//	Consumes:
//	- application/json
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:TokenScopeResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *APITokenHandler) UpdateAdminUserTokenScope(
	w http.ResponseWriter, r *http.Request,
) {
	target, ok := loadAdminTargetUser(w, r, h.repo)
	if !ok {
		return
	}
	h.updateScopeForUser(w, r, target, chi.URLParam(r, "tokenId"), true)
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

func (h *APITokenHandler) updateScopeForUser(
	w http.ResponseWriter,
	r *http.Request,
	target db.User,
	id string,
	adminTarget bool,
) {
	if !adminTarget {
		row, err := h.repo.Queries.GetApiTokenByID(r.Context(), id)
		if err != nil || row.UserID != target.ID {
			RespondError(w, http.StatusNotFound, "not found")
			return
		}
	}
	var raw struct {
		Scope      string                         `json:"scope"`
		Role       string                         `json:"role"`
		ProjectIDs []int64                        `json:"project_ids"`
		ExpiresAt  json.RawMessage                `json:"expires_at"`
		Execute    *repository.TokenExecutePolicy `json:"execute"`
	}
	if !readJSONBool(w, r, &raw) {
		return
	}
	request := repository.TokenScope{
		Scope:      raw.Scope,
		Role:       raw.Role,
		ProjectIDs: raw.ProjectIDs,
		Execute:    raw.Execute,
	}
	if len(raw.ExpiresAt) != 0 {
		if string(bytes.TrimSpace(raw.ExpiresAt)) == "null" {
			request.ClearExpiresAt = true
		} else {
			var exp int64
			if json.Unmarshal(raw.ExpiresAt, &exp) != nil {
				RespondError(w, http.StatusUnprocessableEntity,
					"invalid expires_at")
				return
			}
			request.ExpiresAt = &exp
		}
	} else if request.Scope == repository.TokenScopeExecute {
		request.PreserveExpiresAt = true
	}
	if adminTarget {
		actor := auth.UserFromContext(r.Context())
		if actor == nil {
			RespondError(w, http.StatusUnauthorized, "unauthenticated")
			return
		}
		if request.Scope == "" {
			RespondError(
				w,
				http.StatusUnprocessableEntity,
				"provide an explicit valid scope, role, and accessible projects",
			)
			return
		}
		previous, grant, err := h.repo.ReplaceAdminTokenScope(
			r.Context(), *actor, target.ID, id, request,
		)
		if err != nil {
			if errors.Is(err, repository.ErrAdminTargetForbidden) ||
				errors.Is(err, sql.ErrNoRows) {
				writeAdminTargetAPIError(w, err, "could not update scope")
				return
			}
			if isTokenScopeErr(err) {
				writeTokenScopeError(w, err)
				return
			}
			RespondError(
				w,
				http.StatusInternalServerError,
				"could not update scope",
			)
			return
		}
		if grant.PreserveExpiresAt {
			grant.ExpiresAt = previous.ExpiresAt
		}
		audit.SetTargetUser(r, target.ID)
		audit.SetTokenChange(r, id, grant, &previous)
		RespondJSON(w, http.StatusOK, grant)
		return
	}
	grant, err := h.repo.ValidateTokenScope(r.Context(), target, request)
	if err != nil || request.Scope == "" {
		if request.Scope != "" {
			writeTokenScopeError(w, err)
			return
		}
		RespondError(w, http.StatusUnprocessableEntity,
			"provide an explicit valid scope, role, and accessible projects")
		return
	}
	previous, err := h.repo.ReplaceTokenScope(r.Context(), id, grant)
	if err != nil {
		if errors.Is(err, repository.ErrTokenScope) {
			writeTokenScopeError(w, err)
			return
		}
		RespondError(
			w,
			http.StatusInternalServerError,
			"could not update scope",
		)
		return
	}
	if grant.PreserveExpiresAt {
		grant.ExpiresAt = previous.ExpiresAt
	}
	audit.SetTokenChange(r, id, grant, &previous)
	RespondJSON(w, http.StatusOK, grant)
}

func tokenOwnerAdmin(r *http.Request) int64 {
	if user := auth.UserFromContext(r.Context()); user != nil &&
		user.Role == "admin" {
		return 1
	}
	return 0
}

func tokenPage[T any](rows []T, limit, offset int64) []T {
	start := min(offset, int64(len(rows)))
	return rows[start:min(start+limit, int64(len(rows)))]
}
