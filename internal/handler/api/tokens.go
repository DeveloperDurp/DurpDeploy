package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

const tokenListErrorMessage = "could not list tokens"

// RespondJSON writes a JSON response with the given status and payload.
func RespondJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// RespondError writes a JSON error response with the given status and message.
func RespondError(w http.ResponseWriter, status int, msg string) {
	auth.RenderJSONError(w, status, msg)
}

// APITokenHandler manages API tokens under /api/v1/tokens.
type APITokenHandler struct {
	repo *repository.Repository
}

// NewAPITokenHandler creates a new APITokenHandler.
func NewAPITokenHandler(repo *repository.Repository) *APITokenHandler {
	return &APITokenHandler{repo: repo}
}

type createTokenRequest struct {
	Name       string          `json:"name"`
	Scope      json.RawMessage `json:"scope"`
	Role       json.RawMessage `json:"role"`
	ProjectIDs json.RawMessage `json:"project_ids"`
	ExpiresAt  json.RawMessage `json:"expires_at"`
	Execute    json.RawMessage `json:"execute"`
}

type createTokenResponse struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Prefix    string `json:"prefix"`
	CreatedAt int64  `json:"created_at"`
	TokenID   string `json:"token_id"`
	repository.TokenScope
}

type tokenResponse struct {
	ID         string                         `json:"id"`
	Name       string                         `json:"name"`
	Prefix     string                         `json:"prefix"`
	Scope      string                         `json:"scope"`
	Role       string                         `json:"role"`
	ProjectIDs []int64                        `json:"project_ids"`
	Execute    *repository.TokenExecutePolicy `json:"execute,omitempty"`
	UserID     int64                          `json:"user_id,omitempty"`
	Email      string                         `json:"email,omitempty"`
	UserName   string                         `json:"user_name,omitempty"`
	LastUsedAt *int64                         `json:"last_used_at,omitempty"`
	ExpiresAt  *int64                         `json:"expires_at,omitempty"`
	CreatedAt  int64                          `json:"created_at"`
	RevokedAt  *int64                         `json:"revoked_at,omitempty"`
}

func nullInt64Ptr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

func apiTokenFromPaginatedRow(
	row db.ListApiTokensByUserPaginatedRow,
) tokenResponse {
	return tokenResponse{
		ID:         row.ID,
		Name:       row.Name,
		Prefix:     row.TokenPrefix,
		Scope:      row.Scope,
		Role:       row.TokenRole,
		LastUsedAt: nullInt64Ptr(row.LastUsedAt),
		ExpiresAt:  nullInt64Ptr(row.ExpiresAt),
		CreatedAt:  row.CreatedAt,
		RevokedAt:  nullInt64Ptr(row.RevokedAt),
	}
}

func apiTokenFromAdminPaginatedRow(
	row db.ListAllApiTokensPaginatedRow,
) tokenResponse {
	return tokenResponse{
		ID:         row.ID,
		Name:       row.Name,
		Prefix:     row.TokenPrefix,
		Scope:      row.Scope,
		Role:       row.TokenRole,
		UserID:     row.UserID,
		Email:      row.Email,
		UserName:   row.UserName,
		LastUsedAt: nullInt64Ptr(row.LastUsedAt),
		ExpiresAt:  nullInt64Ptr(row.ExpiresAt),
		CreatedAt:  row.CreatedAt,
		RevokedAt:  nullInt64Ptr(row.RevokedAt),
	}
}

func apiTokenFromAdminUserPaginatedRow(
	row db.ListAllApiTokensByUserPaginatedRow,
) tokenResponse {
	return tokenResponse{
		ID:         row.ID,
		Name:       row.Name,
		Prefix:     row.TokenPrefix,
		Scope:      row.Scope,
		Role:       row.TokenRole,
		UserID:     row.UserID,
		Email:      row.Email,
		UserName:   row.UserName,
		LastUsedAt: nullInt64Ptr(row.LastUsedAt),
		ExpiresAt:  nullInt64Ptr(row.ExpiresAt),
		CreatedAt:  row.CreatedAt,
		RevokedAt:  nullInt64Ptr(row.RevokedAt),
	}
}

// swagger:route POST /tokens tokens createToken
//
// Create a new API token.
//
// New ceilings must fit the owner's global or selected-project authority.
// Scoped admin delegation remains available to authorized project administrators.
// Excessive ceilings return 422 without creating a token.
//
//	Consumes:
//	- application/json
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  413: body:RequestEntityTooLargeError
//	  201: body:CreateTokenResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *APITokenHandler) CreateToken(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		RespondError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	h.createTokenForUser(w, r, *user, *user, false)
}

// swagger:route POST /admin/users/{id}/tokens admin-users adminCreateUserToken
//
// Create an API token for a non-admin user (admin only).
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
//	  413: body:RequestEntityTooLargeError
//	  201: body:CreateTokenResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  422: body:ValidationError
//	  500: body:ServerError
func (h *APITokenHandler) CreateAdminUserToken(
	w http.ResponseWriter, r *http.Request,
) {
	target, ok := loadAdminTargetUser(w, r, h.repo)
	if !ok {
		return
	}
	actor := auth.UserFromContext(r.Context())
	h.createTokenForUser(w, r, *actor, target, true)
}

func (h *APITokenHandler) createTokenForUser(
	w http.ResponseWriter,
	r *http.Request,
	actor, target db.User,
	adminTarget bool,
) {
	ctx := r.Context()

	var req createTokenRequest
	if !readJSONBool(w, r, &req) {
		return
	}

	name := req.Name
	if name == "" {
		RespondError(w, http.StatusUnprocessableEntity, "name is required")
		return
	}

	requested, err := req.tokenScope()
	if err != nil {
		RespondError(w, http.StatusUnprocessableEntity, "invalid token scope")
		return
	}
	var grant repository.TokenScope
	if !adminTarget {
		grant, err = h.repo.ValidateTokenMint(ctx, target, requested)
		if err != nil {
			writeTokenScopeError(w, err)
			return
		}
	}
	full, prefix, hash, err := auth.MintApiToken()
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"could not generate token",
		)
		return
	}

	id := uuid.NewString()
	var row db.ApiToken
	err = h.repo.WithTx(ctx, func(q *db.Queries) error {
		owner := target
		if adminTarget {
			var lockErr error
			owner, lockErr = repository.LockAdminTargetUser(
				ctx, q, actor, target.ID,
			)
			if lockErr != nil {
				return lockErr
			}
			txRepo := &repository.Repository{DB: h.repo.DB, Queries: q}
			grant, lockErr = txRepo.ValidateTokenMint(ctx, owner, requested)
			if lockErr != nil {
				return lockErr
			}
		}
		var err error
		row, err = repository.CreateTokenWithScope(
			ctx,
			q,
			db.CreateApiTokenParams{
				ID:          id,
				UserID:      owner.ID,
				Name:        name,
				TokenPrefix: prefix,
				TokenHash:   hash,
				ExpiresAt:   sql.NullInt64{Valid: false},
			},
			grant,
		)
		return err
	})
	if err != nil {
		if errors.Is(err, repository.ErrAdminTargetForbidden) ||
			errors.Is(err, sql.ErrNoRows) {
			writeAdminTargetAPIError(w, err, "could not create token")
			return
		}
		if isTokenScopeErr(err) {
			writeTokenScopeError(w, err)
			return
		}
		RespondError(
			w,
			http.StatusInternalServerError,
			"could not create token",
		)
		return
	}

	if adminTarget {
		audit.SetTargetUser(r, target.ID)
	}
	audit.SetTokenChange(r, id, grant, nil)
	RespondJSON(w, http.StatusCreated, createTokenResponse{
		ID:         full,
		Name:       row.Name,
		Prefix:     prefix,
		CreatedAt:  row.CreatedAt,
		TokenID:    id,
		TokenScope: grant,
	})
}

// swagger:route GET /tokens tokens listTokens
//
// List API tokens for the authenticated user.
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:TokenListResponse
//	  401: body:UnauthorizedError
//	  500: body:ServerError
func (h *APITokenHandler) ListTokens(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	user := auth.UserFromContext(ctx)
	if user == nil {
		RespondError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	limit, offset, ok := parsePagination(w, r)
	if !ok {
		return
	}

	rows, err := h.repo.Queries.ListApiTokensByUserPaginated(
		ctx,
		db.ListApiTokensByUserPaginatedParams{
			UserID: user.ID,
			Limit:  limit,
			Offset: offset,
		},
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, tokenListErrorMessage)
		return
	}

	total, err := h.repo.Queries.CountApiTokensByUser(ctx, user.ID)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, tokenListErrorMessage)
		return
	}

	resp := make([]tokenResponse, 0, len(rows))
	for _, row := range rows {
		resp = append(resp, apiTokenFromPaginatedRow(row))
	}
	items, err := h.tokenItems(ctx, resp)
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"could not load token scopes",
		)
		return
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	})
}

// swagger:route DELETE /tokens/{id} tokens revokeToken
//
// Revoke the authenticated user's API token.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  400: body:BadRequestError
//	  413: body:RequestEntityTooLargeError
//	  204: body:EmptyResponse
//	  401: body:UnauthorizedError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *APITokenHandler) RevokeToken(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		RespondError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	h.revokeTokenForUser(w, r, *user, chi.URLParam(r, "id"), false)
}

// swagger:route DELETE /admin/users/{id}/tokens/{tokenId} admin-users adminRevokeUserToken
//
// Revoke an API token owned by a non-admin user (admin only).
//
//	Security:
//	  bearer:
//
//	Responses:
//	  400: body:BadRequestError
//	  413: body:RequestEntityTooLargeError
//	  204: body:EmptyResponse
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *APITokenHandler) RevokeAdminUserToken(
	w http.ResponseWriter, r *http.Request,
) {
	target, ok := loadAdminTargetUser(w, r, h.repo)
	if !ok {
		return
	}
	h.revokeTokenForUser(w, r, target, chi.URLParam(r, "tokenId"), true)
}

func (h *APITokenHandler) revokeTokenForUser(
	w http.ResponseWriter,
	r *http.Request,
	target db.User,
	id string,
	adminTarget bool,
) {
	ctx := r.Context()
	if adminTarget {
		actor := auth.UserFromContext(ctx)
		if actor == nil {
			RespondError(w, http.StatusUnauthorized, "unauthenticated")
			return
		}
		var row db.GetApiTokenByIDRow
		err := h.repo.WithTx(ctx, func(q *db.Queries) error {
			locked, err := repository.LockAdminTargetUser(
				ctx, q, *actor, target.ID,
			)
			if err != nil {
				return err
			}
			row, err = q.GetApiTokenByID(ctx, id)
			if err != nil || row.UserID != locked.ID {
				return sql.ErrNoRows
			}
			return q.RevokeApiToken(ctx, id)
		})
		if err != nil {
			writeAdminTargetAPIError(w, err, "could not revoke token")
			return
		}
		audit.SetTargetUser(r, target.ID)
		audit.SetTokenChange(r, id, repository.TokenScope{
			Scope: row.Scope, Role: row.TokenRole,
		}, nil)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	row, err := h.repo.Queries.GetApiTokenByID(ctx, id)
	if err != nil || row.UserID != target.ID {
		RespondError(w, http.StatusNotFound, "not found")
		return
	}

	if err := h.repo.Queries.RevokeApiToken(ctx, id); err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"could not revoke token",
		)
		return
	}

	audit.SetTokenChange(r, id, repository.TokenScope{Scope: row.Scope,
		Role: row.TokenRole}, nil)
	w.WriteHeader(http.StatusNoContent)
}

// swagger:route GET /admin/users/{id}/tokens admin-users adminListUserTokens
//
// List API tokens for a non-admin user (admin only).
//
//	Produces:
//	- application/json
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:TokenPageResponse
//	  400: body:BadRequestError
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *APITokenHandler) ListAdminUserTokens(
	w http.ResponseWriter, r *http.Request,
) {
	target, ok := loadAdminTargetUser(w, r, h.repo)
	if !ok {
		return
	}
	limit, offset, ok := parsePagination(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	rows, err := h.repo.Queries.ListAllApiTokensByUserPaginated(
		ctx,
		db.ListAllApiTokensByUserPaginatedParams{
			UserID: target.ID,
			Limit:  limit,
			Offset: offset,
		},
	)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, tokenListErrorMessage)
		return
	}
	total, err := h.repo.Queries.CountAllApiTokensByUser(ctx, target.ID)
	if err != nil {
		RespondError(w, http.StatusInternalServerError, tokenListErrorMessage)
		return
	}
	resp := make([]tokenResponse, 0, len(rows))
	for _, row := range rows {
		resp = append(resp, apiTokenFromAdminUserPaginatedRow(row))
	}
	items, err := h.tokenItems(ctx, resp)
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"could not load token scopes",
		)
		return
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	})
}

// swagger:route GET /admin/tokens admin-tokens listAllTokens
//
// List all API tokens (admin only).
//
//	Produces:
//	- application/json
//
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: body:TokenListResponse
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  500: body:ServerError
func (h *APITokenHandler) ListAllTokens(
	w http.ResponseWriter,
	r *http.Request,
) {
	ctx := r.Context()
	limit, offset, ok := parsePagination(w, r)
	if !ok {
		return
	}

	userIDParam := r.URL.Query().Get("user_id")
	resp := make([]tokenResponse, 0)
	var total int64
	if userIDParam == "" {
		rows, err := h.repo.Queries.ListAllApiTokensPaginated(
			ctx,
			db.ListAllApiTokensPaginatedParams{
				Limit:  limit,
				Offset: offset,
			},
		)
		if err != nil {
			RespondError(
				w,
				http.StatusInternalServerError,
				tokenListErrorMessage,
			)
			return
		}
		total, err = h.repo.Queries.CountAllApiTokens(ctx)
		if err != nil {
			RespondError(
				w,
				http.StatusInternalServerError,
				tokenListErrorMessage,
			)
			return
		}
		for _, row := range rows {
			resp = append(resp, apiTokenFromAdminPaginatedRow(row))
		}
	} else {
		userID, err := strconv.ParseInt(userIDParam, 10, 64)
		if err != nil {
			RespondError(w, http.StatusBadRequest, "invalid user_id")
			return
		}
		if _, err := h.repo.Queries.GetUserByID(ctx, userID); err != nil {
			if err == sql.ErrNoRows {
				RespondError(w, http.StatusNotFound, "user not found")
				return
			}
			RespondError(
				w,
				http.StatusInternalServerError,
				tokenListErrorMessage,
			)
			return
		}
		rows, err := h.repo.Queries.ListAllApiTokensByUserPaginated(
			ctx,
			db.ListAllApiTokensByUserPaginatedParams{
				UserID: userID,
				Limit:  limit,
				Offset: offset,
			},
		)
		if err != nil {
			RespondError(
				w,
				http.StatusInternalServerError,
				tokenListErrorMessage,
			)
			return
		}
		total, err = h.repo.Queries.CountAllApiTokensByUser(ctx, userID)
		if err != nil {
			RespondError(
				w,
				http.StatusInternalServerError,
				tokenListErrorMessage,
			)
			return
		}
		for _, row := range rows {
			resp = append(resp, apiTokenFromAdminUserPaginatedRow(row))
		}
	}

	items, err := h.tokenItems(ctx, resp)
	if err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"could not load token scopes",
		)
		return
	}
	RespondJSON(w, http.StatusOK, PaginatedResponse{
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	})
}

// swagger:route DELETE /admin/tokens/{id} admin-tokens revokeAnyToken
//
// Revoke any API token by ID (admin only).
//
//	Security:
//	  bearer:
//
//	Responses:
//	  400: body:BadRequestError
//	  413: body:RequestEntityTooLargeError
//	  204: body:EmptyResponse
//	  401: body:UnauthorizedError
//	  403: body:ForbiddenError
//	  404: body:NotFoundError
//	  500: body:ServerError
func (h *APITokenHandler) RevokeAnyToken(
	w http.ResponseWriter,
	r *http.Request,
) {
	ctx := r.Context()

	id := chi.URLParam(r, "id")
	row, err := h.repo.Queries.GetApiTokenByID(ctx, id)
	if err != nil {
		RespondError(w, http.StatusNotFound, "not found")
		return
	}

	if err := h.repo.Queries.RevokeApiToken(ctx, id); err != nil {
		RespondError(
			w,
			http.StatusInternalServerError,
			"could not revoke token",
		)
		return
	}

	audit.SetTokenChange(r, id, repository.TokenScope{Scope: row.Scope,
		Role: row.TokenRole}, nil)
	w.WriteHeader(http.StatusNoContent)
}
