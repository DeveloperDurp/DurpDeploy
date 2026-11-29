//go:build e2e

package api_test

import (
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/robfig/cron/v3"

	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/mfa"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/server"
)

func newRecoveryRegenerationFixture(
	t *testing.T,
) (permissionFixture, *db.User, string) {
	t.Helper()
	h := newAPIHarness(t)
	user := seedAPIUser(t, h.repo, "recovery@example.test", "viewer")
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	service := mfa.NewService(mfa.Config{}, box)
	if _, err := service.Factors(h.repo).ActivateTOTP(
		t.Context(), user.ID, "JBSWY3DPEHPK3PXP", 1,
	); err != nil {
		t.Fatal(err)
	}
	authHandler := handler.NewAuthHandler(h.repo)
	authHandler.SetMFAService(service)
	parser := cron.NewParser(
		cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow,
	)
	srv := httptest.NewServer(
		server.NewRouter(h.repo, h.runner, parser, authHandler),
	)
	t.Cleanup(srv.Close)
	f := permissionFixture{h: h, server: srv}
	return f, user, passwordFreshSession(t, f, user.ID)
}

func TestSecurityRecoveryRegenerationAPIWebE2E(t *testing.T) {
	f, user, source := newRecoveryRegenerationFixture(t)
	_, bearer := seedAPIToken(t, f.h.repo, user.ID)
	status, headers, page := passwordHTTP(
		t,
		f,
		"/settings/security/recovery/regenerate",
		"",
		source,
		"member-role-csrf",
	)
	if status != http.StatusOK || headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("regeneration response status = %d, want no-store 200", status)
	}
	replacement := assertRecoveryReplacement(
		t,
		f,
		headers,
		page,
		source,
		user.ID,
	)
	assertRecoveryAudit(t, f, user.ID)
	security := f.request(t, http.MethodGet, "/settings/security", "",
		permissionCredentials{session: replacement}, false, http.StatusOK)
	if !strings.Contains(string(security), "Regenerate recovery codes") {
		t.Fatal("replacement session cannot open Security settings")
	}

	credentials := permissionCredentials{token: bearer}
	f.request(
		t,
		http.MethodPost,
		"/api/v1/users/me/password",
		passwordChangeJSON,
		credentials,
		false,
		http.StatusNoContent,
	)
	assertRecoverySessionRevoked(t, f, replacement)
	f.request(t, http.MethodGet, "/api/v1/users/me", "",
		credentials, false, http.StatusOK)
}

func assertRecoveryReplacement(
	t *testing.T, f permissionFixture, headers http.Header, page, source string,
	userID int64,
) string {
	t.Helper()
	response := http.Response{Header: headers}
	cookies := response.Cookies()
	if len(cookies) != 1 || cookies[0].Name != "session" ||
		cookies[0].Value == "" || cookies[0].Value == source || !cookies[0].HttpOnly {
		t.Fatal("expected one new HttpOnly session cookie")
	}
	replacement := cookies[0].Value
	current, err := f.h.repo.Queries.GetSession(
		t.Context(),
		db.GetSessionParams{
			ID: replacement, ExpiresAt: time.Now().Unix(),
		},
	)
	if err != nil || current.UserID != userID || current.CsrfToken == "" ||
		current.CsrfToken == "member-role-csrf" {
		t.Fatalf("replacement session did not commit with new CSRF: %v", err)
	}
	document := dashboardDocument(t, page)
	meta := dashboardElements(document, "name", "csrf-token")
	logout := dashboardElements(document, "action", "/logout")
	if len(meta) != 1 ||
		userFormAttribute(meta[0], "content") != current.CsrfToken ||
		len(logout) == 0 ||
		strings.Contains(page, "member-role-csrf") {
		t.Fatal("recovery page did not render the replacement CSRF token")
	}
	for _, form := range logout {
		inputs := dashboardElements(form, "name", "csrf_token")
		if len(inputs) != 1 ||
			userFormAttribute(inputs[0], "value") != current.CsrfToken {
			t.Fatal("recovery page logout form did not use replacement CSRF")
		}
	}
	assertRecoverySessionRevoked(t, f, source)
	return replacement
}

func assertRecoveryAudit(t *testing.T, f permissionFixture, userID int64) {
	t.Helper()
	rows, err := f.h.repo.Queries.ListAuditLogs(t.Context(), 2)
	if err != nil || len(rows) != 1 || rows[0].UserID.Int64 != userID ||
		rows[0].Action != "mfa_recovery_regenerate" {
		t.Fatalf("expected one recovery regeneration audit event: %v", err)
	}
}

func assertRecoverySessionRevoked(
	t *testing.T,
	f permissionFixture,
	session string,
) {
	t.Helper()
	_, err := f.h.repo.Queries.GetSession(
		t.Context(),
		db.GetSessionParams{ID: session},
	)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected browser session to be revoked: %v", err)
	}
}
