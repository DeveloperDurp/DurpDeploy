package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/oidc"
	"durpdeploy/views/pages"
)

const oidcFailurePath = "/login/oidc/failure"

func (h *AuthHandler) LoginOIDCCallbackGet(
	w http.ResponseWriter,
	r *http.Request,
) {
	setNoStore(w)
	if h.oidcProvider == nil || h.oidcTransactions == nil {
		slog.Info("oidc initial login callback failed", "stage", "transaction")
		h.redirectOIDCLoginFailure(w, r)
		return
	}

	query := r.URL.Query()
	transaction, err := h.oidcTransactions.Consume(
		r.Context(),
		oidc.CallbackRequest{
			Request:          r,
			Response:         w,
			State:            query.Get("state"),
			HasProviderError: query.Has("error"),
		},
	)
	if err != nil {
		slog.Info("oidc initial login callback failed", "stage", "transaction")
		h.redirectOIDCLoginFailure(w, r)
		return
	}

	switch transaction.Mode {
	case oidc.TransactionModeLogin:
		claims, err := h.oidcProvider.Exchange(
			r.Context(),
			query.Get("code"),
			transaction,
		)
		if err != nil {
			slog.Info("oidc initial login callback failed", "stage", "exchange")
			h.redirectOIDCLoginFailure(w, r)
			return
		}
		identity, err := h.oidcProvider.ParseClaims(claims)
		if err != nil {
			slog.Info("oidc initial login callback failed", "stage", "claims")
			h.redirectOIDCLoginFailure(w, r)
			return
		}
		var session db.Session
		var sessionIssue auth.BrowserSessionIssue
		user, syncResult, err := oidc.ResolveIdentityWithSession(
			r.Context(), h.repo, identity,
			func(ctx context.Context, q *db.Queries, resolved db.User) error {
				sessionIssue = h.finalBrowserSessionIssue(
					r,
					finalSessionIssue{
						UserID: resolved.ID,
						Factor: finalLoginOIDC,
					},
				)
				var issueErr error
				session, issueErr = auth.IssueBrowserSessionWith(
					ctx, q, sessionIssue,
				)
				return issueErr
			},
		)
		if err != nil {
			slog.Info("oidc initial login callback failed", "stage", "identity")
			h.redirectOIDCLoginFailure(w, r)
			return
		}
		sessionIssue.Audit(session)
		h.setFinalBrowserSessionCookie(w, session)
		if len(syncResult.AddedGroupIDs) > 0 ||
			len(syncResult.RemovedGroupIDs) > 0 {
			details, _ := json.Marshal(map[string]any{
				"issuer":            identity.Issuer,
				"added_group_ids":   syncResult.AddedGroupIDs,
				"removed_group_ids": syncResult.RemovedGroupIDs,
				"added_count":       len(syncResult.AddedGroupIDs),
				"removed_count":     len(syncResult.RemovedGroupIDs),
			})
			audit.Record(r.Context(), h.repo, audit.Entry{
				UserID:     sql.NullInt64{Int64: user.ID, Valid: true},
				Action:     "oidc_group_sync",
				EntityType: "user",
				EntityID:   sql.NullInt64{Int64: user.ID, Valid: true},
				Details:    string(details),
			})
		}
		http.Redirect(w, r, h.takeLoginDestination(w, r), http.StatusSeeOther)
	case oidc.TransactionModeReauth:
		// Initial login is public. Reauthentication must resolve its existing
		// browser session before checking the transaction's identity binding.
		auth.AuthMiddleware(h.repo)(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.completeOIDCReauthentication(
					w,
					r,
					query.Get("code"),
					transaction,
				)
			}),
		).ServeHTTP(w, r)
	default:
		slog.Info(
			"oidc initial login callback failed",
			"stage",
			"unsupported_mode",
		)
		h.redirectOIDCLoginFailure(w, r)
	}
}

func (h *AuthHandler) LoginOIDCFailureGet(
	w http.ResponseWriter,
	r *http.Request,
) {
	setNoStore(w)
	w.WriteHeader(http.StatusUnprocessableEntity)
	_ = pages.LoginPage(
		r.URL.Path,
		"Single sign-on could not be completed",
		h.oidcDisplayName,
		"",
	).Render(r.Context(), w)
}

func (h *AuthHandler) redirectOIDCLoginFailure(
	w http.ResponseWriter,
	r *http.Request,
) {
	http.Redirect(w, r, oidcFailurePath, http.StatusSeeOther)
}
