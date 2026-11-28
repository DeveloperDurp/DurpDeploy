//go:build e2e

package api_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
)

func TestSwaggerNavigationAPIE2E(t *testing.T) {
	f := newPermissionFixture(t)
	for _, kind := range []string{"guest", "invalid", "expired", "admin", "viewer"} {
		t.Run(kind, func(t *testing.T) {
			cookie := ""
			csrf := ""
			if kind == "invalid" {
				cookie = "invalid-session"
			} else if kind != "guest" {
				role := kind
				if kind == "expired" {
					role = "admin"
				}
				user := seedAPIUser(t, f.h.repo, kind+"@swagger.test", role)
				session, err := auth.IssueBrowserSession(
					t.Context(),
					f.h.repo,
					auth.BrowserSessionIssue{
						UserID: user.ID, Audit: func(db.Session) {},
					},
				)
				if err != nil {
					t.Fatal(err)
				}
				cookie, csrf = session.ID, session.CsrfToken
				if kind == "expired" {
					if _, err := f.h.repo.DB.Exec(
						"UPDATE sessions SET expires_at=0 WHERE id=?",
						session.ID,
					); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, path := range []string{"/api/swagger/index.html", "/api/swagger/"} {
				req, err := http.NewRequestWithContext(
					t.Context(),
					"GET",
					f.server.URL+path,
					nil,
				)
				if err != nil {
					t.Fatal(err)
				}
				if cookie != "" {
					req.AddCookie(&http.Cookie{Name: "session", Value: cookie})
				}
				res, err := f.server.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil {
					t.Fatal(err)
				}
				if res.StatusCode != 200 || res.Request.URL.Path != path {
					t.Fatal("documentation redirected or became inaccessible")
				}
				s := string(body)
				if strings.Count(s, `id="app-navbar"`) != 1 ||
					!strings.Contains(s, `x-data="apiDocs"`) {
					t.Fatal("documentation does not use the shared navigation")
				}
				signedIn := kind == "admin" || kind == "viewer"
				if strings.Contains(s, "data-account-menu") != signedIn ||
					strings.Contains(s, `href="/login"`) == signedIn {
					t.Fatal("documentation navigation has the wrong identity")
				}
				if strings.Contains(
					s,
					`href="/admin/users"`,
				) != (kind == "admin") {
					t.Fatal("documentation navigation has the wrong admin menu")
				}
				if signedIn &&
					!strings.Contains(
						s,
						fmt.Sprintf(`name="csrf-token" content="%s"`, csrf),
					) {
					t.Fatal("documentation omitted browser CSRF context")
				}
				if res.Header.Get("Cache-Control") != "no-store" ||
					!strings.Contains(
						strings.Join(res.Header.Values("Vary"), ","),
						"Cookie",
					) {
					t.Fatal(
						"personalized navigation can be cached across sessions",
					)
				}
			}
		})
	}
}
