package auth

import (
	"context"
	"net/http"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

type contextKey string

const userKey contextKey = "user"
const sessionKey contextKey = "session"

// SetUser returns a new request with the user stored in context.
func SetUser(r *http.Request, user *db.User) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), userKey, user))
}

// UserFromContext retrieves the user from the request context.
// Returns nil if absent.
func UserFromContext(ctx context.Context) *db.User {
	u, _ := ctx.Value(userKey).(*db.User)
	return u
}

// SessionFromContext retrieves the session from the request context.
// Returns nil if absent.
func SessionFromContext(ctx context.Context) *db.Session {
	s, _ := ctx.Value(sessionKey).(*db.Session)
	return s
}

// SetSession returns a new request with the session stored in context.
func SetSession(r *http.Request, session *db.Session) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), sessionKey, session))
}

// AuthMiddleware reads the session cookie, validates it against the DB,
// extends expiry via TouchSession, and injects the user + session into
// request context. Any unauthenticated request is redirected to /login.
//
// Applied only to the protected route group in server.NewRouter; public
// routes (/login, /static/*, /healthz) are mounted on the root mux and
// never reach this middleware. Logout is authenticated and CSRF-protected.
func AuthMiddleware(
	repo *repository.Repository,
) func(http.Handler) http.Handler {
	return sessionMiddleware(repo, true)
}

// OptionalAuthMiddleware adds valid browser identity to a public page.
// Missing, invalid, or expired sessions leave the request anonymous.
func OptionalAuthMiddleware(
	repo *repository.Repository,
) func(http.Handler) http.Handler {
	return sessionMiddleware(repo, false)
}

func sessionMiddleware(
	repo *repository.Repository, required bool,
) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().
				Add("Vary", "HX-Request, HX-Boosted, HX-History-Restore-Request")
			if !required {
				w.Header().Add("Vary", "Cookie")
			}
			unauthenticated := func() {
				if required {
					redirectToLogin(w, r)
				} else {
					next.ServeHTTP(w, r)
				}
			}
			cookie, err := r.Cookie("session")
			if err != nil {
				unauthenticated()
				return
			}

			session, err := repo.Queries.GetSession(
				r.Context(),
				db.GetSessionParams{
					ID:        cookie.Value,
					ExpiresAt: time.Now().Unix(),
				},
			)
			if err != nil {
				unauthenticated()
				return
			}

			newExpiry := time.Now().Add(24 * time.Hour).Unix()
			// Skip redundant renewals within a minute of the 24-hour target.
			// Still shorten expiries that exceed that target.
			if session.ExpiresAt <= newExpiry-60 ||
				session.ExpiresAt > newExpiry {
				_ = repo.Queries.TouchSession(
					r.Context(),
					db.TouchSessionParams{
						ExpiresAt: newExpiry,
						ID:        session.ID,
					},
				)
			}

			user := &db.User{
				ID:        session.UserID,
				Email:     session.Email,
				Name:      session.Name,
				Role:      session.Role,
				Theme:     session.Theme,
				UiDensity: session.UiDensity,
			}
			r = SetUser(r, user)

			sess := &db.Session{
				ID:                session.ID,
				UserID:            session.UserID,
				CsrfToken:         session.CsrfToken,
				CreatedAt:         session.CreatedAt,
				ExpiresAt:         session.ExpiresAt,
				IpAddress:         session.IpAddress,
				UserAgent:         session.UserAgent,
				ReauthenticatedAt: session.ReauthenticatedAt,
			}
			next.ServeHTTP(w, SetSession(r, sess))
		})
	}
}

func redirectToLogin(w http.ResponseWriter, r *http.Request) {
	location := loginRedirectURL(r)
	if r.Header.Get("HX-History-Restore-Request") == "true" {
		w.Header().Set("HX-Redirect", location)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Header.Get("HX-Request") == "true" ||
		r.Header.Get("HX-Boosted") == "true" {
		w.Header().Set("HX-Redirect", location)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, location, http.StatusSeeOther)
}
