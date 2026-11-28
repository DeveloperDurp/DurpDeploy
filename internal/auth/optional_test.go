package auth_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
)

func TestOptionalAuthMiddleware(t *testing.T) {
	for _, kind := range []string{"missing", "invalid", "expired", "revoked", "admin", "viewer"} {
		t.Run(kind, func(t *testing.T) {
			repo := newSessionRepository(t)
			user := seedSessionUser(t, repo)
			if kind == "viewer" {
				if _, err := repo.DB.Exec(
					"UPDATE users SET role=? WHERE id=?",
					kind,
					user.ID,
				); err != nil {
					t.Fatal(err)
				}
			}
			session, err := auth.IssueBrowserSession(
				t.Context(),
				repo,
				auth.BrowserSessionIssue{
					UserID: user.ID, Audit: func(db.Session) {},
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "expired":
				_, err = repo.DB.Exec(
					"UPDATE sessions SET expires_at=0 WHERE id=?",
					session.ID,
				)
			case "revoked":
				_, err = repo.DB.Exec(
					"DELETE FROM sessions WHERE id=?",
					session.ID,
				)
			}
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodGet, "/api/swagger/", nil)
			if kind != "missing" {
				value := session.ID
				if kind == "invalid" {
					value = "not-a-session"
				}
				r.AddCookie(&http.Cookie{Name: "session", Value: value})
			}
			rr := httptest.NewRecorder()
			called := false
			handler := auth.OptionalAuthMiddleware(
				repo,
			)(
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					called = true
					gotUser, gotSession := auth.UserFromContext(
						r.Context(),
					), auth.SessionFromContext(
						r.Context(),
					)
					if kind == "admin" || kind == "viewer" {
						if gotUser == nil || gotUser.ID != user.ID ||
							gotUser.Role != kind ||
							gotSession == nil ||
							gotSession.CsrfToken != session.CsrfToken {
							t.Error(
								"valid browser identity or CSRF context missing",
							)
						}
					} else if gotUser != nil || gotSession != nil {
						t.Error(
							"anonymous request acquired authenticated context",
						)
					}
					w.WriteHeader(http.StatusOK)
				}),
			)
			handler.ServeHTTP(rr, r)
			if !called || rr.Code != http.StatusOK ||
				rr.Header().Get("Location") != "" {
				t.Fatal("public documentation redirected or blocked")
			}
			if rr.Header().Get("Cache-Control") != "no-store" ||
				!strings.Contains(
					strings.Join(rr.Header().Values("Vary"), ","),
					"Cookie",
				) {
				t.Fatal(
					"personalized documentation can be cached across sessions",
				)
			}
		})
	}
}
