package handler

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
)

// TokensHandler manages the web UI for API tokens: the self-service
// /settings/tokens page (a user's own tokens) and the admin
// /admin/tokens page (all tokens across all users).
//
// ponytail: the create path reuses auth.MintApiToken + the sqlc
// CreateApiToken query — same path the JSON API handler uses. No new
// token-minting helper; the handler is a thin web adapter over the
// existing primitives. The one-time plaintext token is displayed via
// a single-use server-side flash record (never via the URL).
type TokensHandler struct {
	repo *repository.Repository
}

type tokenPageContext struct {
	target      db.User
	actor       db.User
	basePath    string
	tokenID     string
	adminTarget bool
}

// tokenFlashTTL bounds how long a minted plaintext token waits in the
// flash table for its single display. The redirect is followed
// immediately by the browser, so this only needs to tolerate a slow
// client or proxy round-trip.
const tokenFlashTTL = 5 * time.Minute

func NewTokensHandler(repo *repository.Repository) *TokensHandler {
	return &TokensHandler{repo: repo}
}

func (h *TokensHandler) selfTokenContext(
	w http.ResponseWriter, r *http.Request,
) (tokenPageContext, bool) {
	user := auth.UserFromContext(r.Context())
	if user == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return tokenPageContext{}, false
	}
	return tokenPageContext{
		target:   *user,
		actor:    *user,
		basePath: "/settings/tokens",
		tokenID:  chi.URLParam(r, "id"),
	}, true
}

func (h *TokensHandler) adminTokenContext(
	w http.ResponseWriter, r *http.Request,
) (tokenPageContext, bool) {
	target, ok := loadAdminTargetUser(w, r, h.repo)
	if !ok {
		return tokenPageContext{}, false
	}
	actor := auth.UserFromContext(r.Context())
	return tokenPageContext{
		target:      target,
		actor:       *actor,
		basePath:    fmt.Sprintf("/admin/users/%d/tokens", target.ID),
		tokenID:     chi.URLParam(r, "tokenId"),
		adminTarget: true,
	}, true
}

// MyTokens handles GET /settings/tokens. Renders the user's own
// tokens plus a one-time banner showing a freshly-created token's
// plaintext, consumed from the single-use flash record referenced by
// the ?flash= query param set by MyTokensPost. The plaintext never
// appears in any URL.
func (h *TokensHandler) MyTokens(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.selfTokenContext(w, r)
	if !ok {
		return
	}
	h.getTokens(w, r, tc)
}

// AdminUserTokens handles GET /admin/users/{id}/tokens.
func (h *TokensHandler) AdminUserTokens(
	w http.ResponseWriter, r *http.Request,
) {
	tc, ok := h.adminTokenContext(w, r)
	if !ok {
		return
	}
	h.getTokens(w, r, tc)
}

func (h *TokensHandler) getTokens(
	w http.ResponseWriter, r *http.Request, tc tokenPageContext,
) {
	// The page can render a plaintext bearer credential: never cache
	// it, and never leak it via Referrer on outbound navigation.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")

	var err error
	newToken, newName := "", ""
	if flashID := r.URL.Query().Get("flash"); flashID != "" {
		newToken, newName, err = h.consumeTokenFlash(r, flashID, tc.actor.ID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		// A miss (expired, replayed, or foreign session) silently
		// renders the plain list — the token was already shown once.
	}

	h.renderTokenSettings(
		w, r, tc, newToken, newName, "", http.StatusOK, false,
	)
}

// consumeTokenFlash atomically reads and deletes the flash record for
// the given opaque ID. Binding on user and creating session plus the
// expiry check inside the DELETE makes the display single-use: a
// replayed, expired, or foreign flash returns no rows (sql.ErrNoRows).
func (h *TokensHandler) consumeTokenFlash(
	r *http.Request,
	flashID string,
	userID int64,
) (string, string, error) {
	sess := auth.SessionFromContext(r.Context())
	if sess == nil {
		return "", "", sql.ErrNoRows
	}
	row, err := h.repo.Queries.ConsumeTokenFlashSecret(
		r.Context(),
		db.ConsumeTokenFlashSecretParams{
			ID:        flashID,
			UserID:    userID,
			SessionID: sess.ID,
			ExpiresAt: time.Now().Unix(),
		},
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", nil
		}
		return "", "", err
	}
	return row.TokenValue, row.TokenName, nil
}

// MyTokensPost handles POST /settings/tokens. Mints a new token for
// the current user, stores the plaintext in a short-lived single-use
// flash record, and 303-redirects to /settings/tokens?flash=<opaque
// id>. The redirect carries no credential; the flash is consumed on
// first display (see MyTokens) and expires if abandoned.
func (h *TokensHandler) MyTokensPost(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.selfTokenContext(w, r)
	if !ok {
		return
	}
	h.createToken(w, r, tc)
}

// AdminUserTokensPost handles POST /admin/users/{id}/tokens.
func (h *TokensHandler) AdminUserTokensPost(
	w http.ResponseWriter, r *http.Request,
) {
	tc, ok := h.adminTokenContext(w, r)
	if !ok {
		return
	}
	h.createToken(w, r, tc)
}

func (h *TokensHandler) createToken(
	w http.ResponseWriter, r *http.Request, tc tokenPageContext,
) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		h.renderCreateError(w, r, tc, "Name is required")
		return
	}

	request, err := tokenScopeForm(r)
	if err != nil {
		h.renderCreateError(w, r, tc, "Select valid projects")
		return
	}
	var grant repository.TokenScope
	if !tc.adminTarget {
		grant, err = h.repo.ValidateTokenMint(r.Context(), tc.target, request)
		if err != nil {
			h.renderScopeError(w, r, tc, err)
			return
		}
	}
	full, prefix, hash, err := auth.MintApiToken()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	// One transaction: the flash must never dangle without its token
	// row (an undisplayable active token), and vice versa.
	flashID, _, err := auth.NewSessionToken()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	sess := auth.SessionFromContext(r.Context())
	if sess == nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	id := uuid.NewString()
	err = h.repo.WithTx(r.Context(), func(q *db.Queries) error {
		owner := tc.target
		if tc.adminTarget {
			var lockErr error
			owner, lockErr = repository.LockAdminTargetUser(
				r.Context(), q, tc.actor, tc.target.ID,
			)
			if lockErr != nil {
				return lockErr
			}
			txRepo := &repository.Repository{DB: h.repo.DB, Queries: q}
			grant, lockErr = txRepo.ValidateTokenMint(
				r.Context(), owner, request,
			)
			if lockErr != nil {
				return lockErr
			}
		}
		if _, err := repository.CreateTokenWithScope(
			r.Context(),
			q,
			db.CreateApiTokenParams{
				ID:          id,
				UserID:      owner.ID,
				Name:        name,
				TokenPrefix: prefix,
				TokenHash:   hash,
				ExpiresAt:   sql.NullInt64{},
			},
			grant,
		); err != nil {
			return err
		}
		_, err := q.CreateTokenFlashSecret(
			r.Context(),
			db.CreateTokenFlashSecretParams{
				ID:         flashID,
				UserID:     tc.actor.ID,
				SessionID:  sess.ID,
				TokenValue: full,
				TokenName:  name,
				ExpiresAt:  time.Now().Add(tokenFlashTTL).Unix(),
			},
		)
		return err
	})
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
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if tc.adminTarget {
		audit.SetTargetUser(r, tc.target.ID)
	}
	audit.SetTokenChange(r, id, grant, nil)
	redirect := tc.basePath + "?flash=" + url.QueryEscape(flashID)
	if r.Header.Get(hxRequestHeader) == "true" {
		w.Header().Set(hxRedirectHeader, redirect)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, redirect, http.StatusSeeOther)
}

// renderCreateError re-renders the settings page with a validation
// error alert. The form is inline on the list page (not a separate
// route), so the simplest correct path is a 422 + full-page re-render
// with the error message in an alert at the top.
//
// ponytail: the users handler uses a fragment swap because its form
// is a separate page; here the form lives on the list page so there's
// no fragment to swap to.
func (h *TokensHandler) renderCreateError(
	w http.ResponseWriter,
	r *http.Request,
	tc tokenPageContext,
	msg string,
) {
	h.renderTokenSettings(w, r, tc, "", "", msg,
		http.StatusUnprocessableEntity, false)
}

// MyTokensRevoke handles POST /settings/tokens/{id}/revoke. Revokes
// one of the current user's own tokens. A token that does not belong
// to the user (or is already revoked) is a 404 — we don't leak
// existence to other users' token IDs.
func (h *TokensHandler) MyTokensRevoke(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.selfTokenContext(w, r)
	if !ok {
		return
	}
	h.revokeUserToken(w, r, tc)
}

// AdminUserTokensRevoke handles POST /admin/users/{id}/tokens/{tokenId}/revoke.
func (h *TokensHandler) AdminUserTokensRevoke(
	w http.ResponseWriter, r *http.Request,
) {
	tc, ok := h.adminTokenContext(w, r)
	if !ok {
		return
	}
	h.revokeUserToken(w, r, tc)
}

func (h *TokensHandler) revokeUserToken(
	w http.ResponseWriter, r *http.Request, tc tokenPageContext,
) {
	if tc.adminTarget {
		var row db.GetApiTokenByIDRow
		err := h.repo.WithTx(r.Context(), func(q *db.Queries) error {
			locked, err := repository.LockAdminTargetUser(
				r.Context(), q, tc.actor, tc.target.ID,
			)
			if err != nil {
				return err
			}
			row, err = q.GetApiTokenByID(r.Context(), tc.tokenID)
			if err != nil || row.UserID != locked.ID {
				return sql.ErrNoRows
			}
			return q.RevokeApiToken(r.Context(), tc.tokenID)
		})
		if err != nil {
			writeAdminTargetError(w, err)
			return
		}
		audit.SetTargetUser(r, tc.target.ID)
		audit.SetTokenChange(r, tc.tokenID, repository.TokenScope{
			Scope: row.Scope, Role: row.TokenRole,
		}, nil)
		if r.Header.Get(hxRequestHeader) == "true" {
			w.Header().Set(hxRedirectHeader, tc.basePath)
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, tc.basePath, http.StatusSeeOther)
		return
	}
	row, err := h.repo.Queries.GetApiTokenByID(r.Context(), tc.tokenID)
	if err != nil || row.UserID != tc.target.ID {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	h.revokeToken(w, r, tc.tokenID, tc.basePath, row)
}

// AdminTokens handles GET /admin/tokens. Lists every token across
// all users. The /admin/* sub-group is gated by RequireRole("admin")
// in server.go, so the handler does not re-check the role.
func (h *TokensHandler) AdminTokens(w http.ResponseWriter, r *http.Request) {
	tokens, err := h.repo.Queries.ListAllApiTokens(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	ids := make([]string, 0, len(tokens))
	for _, token := range tokens {
		ids = append(ids, token.ID)
	}
	selections, executePolicies, err := h.tokenSelections(r.Context(), ids)
	if err != nil {
		http.Error(w, "Could not load token scope", 500)
		return
	}
	projects, err := h.repo.Queries.ListProjects(r.Context())
	if err != nil {
		http.Error(w, "Could not load projects", 500)
		return
	}
	environments, err := h.repo.Queries.ListEnvironments(r.Context())
	if err != nil {
		http.Error(w, "Could not load environments", 500)
		return
	}
	runbookVersions, err := h.repo.Queries.ListAllRunbookVersionsForTokenPicker(
		r.Context(),
		db.ListAllRunbookVersionsForTokenPickerParams{IsAdmin: 1, UserID: 0},
	)
	if err != nil {
		http.Error(w, "Could not load runbooks", 500)
		return
	}
	view := pages.TokenSettingsView{
		Projects:        projects,
		Environments:    environments,
		RunbookVersions: runbookVersions,
		Selections:      selections,
		ExecutePolicies: executePolicies,
	}
	if err := pages.AdminTokensPage(tokens, r.URL.Path, view).
		Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// AdminTokensRevoke handles POST /admin/tokens/{id}/revoke. An admin
// can revoke any token regardless of owner.
func (h *TokensHandler) AdminTokensRevoke(
	w http.ResponseWriter,
	r *http.Request,
) {
	id := chi.URLParam(r, "id")
	row, err := h.repo.Queries.GetApiTokenByID(r.Context(), id)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	h.revokeToken(w, r, id, "/admin/tokens", row)
}

func (h *TokensHandler) revokeToken(
	w http.ResponseWriter,
	r *http.Request,
	id, redirect string,
	row db.GetApiTokenByIDRow,
) {
	if err := h.repo.Queries.RevokeApiToken(r.Context(), id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	audit.SetTokenChange(r, id, repository.TokenScope{Scope: row.Scope,
		Role: row.TokenRole}, nil)
	if r.Header.Get(hxRequestHeader) == "true" {
		w.Header().Set(hxRedirectHeader, redirect)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, redirect, http.StatusSeeOther)
}
