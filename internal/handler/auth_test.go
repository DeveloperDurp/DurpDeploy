package handler_test

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/mfa"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/server"
	"durpdeploy/internal/testutil/sqlitefixture"

	"github.com/robfig/cron/v3"
)

type authHarness struct {
	t           *testing.T
	repo        *repository.Repository
	server      string
	authHandler *handler.AuthHandler
}

func newAuthHarness(t *testing.T) *authHarness {
	t.Helper()
	conn := sqlitefixture.Open(t, filepath.Join(t.TempDir(), "test.db"),
		"_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&"+
			"_pragma=busy_timeout(5000)",
	)

	repo := repository.New(conn)
	broker := runner.NewLogBroker()
	rnr := runner.New(repo, broker)
	parser := cron.NewParser(
		cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow,
	)
	authHandler := handler.NewAuthHandler(repo)
	srv := httptest.NewServer(server.NewRouter(repo, rnr, parser, authHandler))
	t.Cleanup(srv.Close)
	return &authHarness{
		t:           t,
		repo:        repo,
		server:      srv.URL,
		authHandler: authHandler,
	}
}

func (h *authHarness) seedUser(t *testing.T, email, password string) db.User {
	t.Helper()
	var hash string
	var err error
	switch password {
	case "hunter2":
		hash, err = loginFixturePasswordHash()
	case "testpass":
		hash, err = fixturePasswordHash()
	default:
		hash, err = auth.HashPassword(password)
	}
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	u, err := h.repo.Queries.CreateUser(
		context.Background(),
		db.CreateUserParams{
			Email:        email,
			PasswordHash: hash,
			Name:         "Test User",
			Role:         "admin",
		},
	)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return u
}

func newJar(t *testing.T) http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	return http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// authedSession holds the credentials and cookie-jarred client for a test
// user. Every protected route in P0-4 requires a session, so the project
// and deployment test harnesses embed one of these.
//
// ponytail: single shared session helper covers all three harnesses
// (auth, project, deployment). If a test needs a different role, call
// seedSession again with a different role and swap the client.
type authedSession struct {
	user         *db.User
	sessionToken string
	csrfToken    string
	client       *http.Client // cookie jar holds the session cookie
}

// seedSession creates a user with the given role + a session row, and
// returns an authedSession with a cookie-jarred HTTP client ready to hit
// protected routes. The client does NOT follow redirects (tests assert
// on the immediate response).
func seedSession(
	t *testing.T,
	repo *repository.Repository,
	serverURL, role string,
) *authedSession {
	t.Helper()
	ctx := context.Background()

	hash, err := fixturePasswordHash()
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	email := role + "@test.local"
	u, err := repo.Queries.CreateUser(ctx, db.CreateUserParams{
		Email:        email,
		PasswordHash: hash,
		Name:         "Test " + role,
		Role:         role,
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	token, csrf, err := auth.NewSessionToken()
	if err != nil {
		t.Fatalf("new session token: %v", err)
	}
	expiresAt := time.Now().Add(24 * time.Hour).Unix()
	if _, err := repo.Queries.CreateSession(ctx, db.CreateSessionParams{
		ID:        token,
		UserID:    u.ID,
		CsrfToken: csrf,
		ExpiresAt: expiresAt,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	u2, _ := url.Parse(serverURL)
	jar.SetCookies(u2, []*http.Cookie{
		{Name: "session", Value: token},
	})

	client := &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	return &authedSession{
		user:         &u,
		sessionToken: token,
		csrfToken:    csrf,
		client:       client,
	}
}

// Fixture users share only this immutable hash, with production parameters.
var fixturePasswordHash = sync.OnceValues(func() (string, error) {
	return auth.HashPassword("testpass")
})

var loginFixturePasswordHash = sync.OnceValues(func() (string, error) {
	return auth.HashPassword("hunter2")
})

func TestLogin_Get(t *testing.T) {
	h := newAuthHarness(t)
	resp, err := http.Get(h.server + "/login")
	if err != nil {
		t.Fatalf("get /login: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "<form") {
		t.Fatal("body missing <form")
	}
}

func TestLogin_Post_ValidCredentials(t *testing.T) {
	h := newAuthHarness(t)
	h.seedUser(t, "alice@example.com", "hunter2")

	client := newJar(t)
	form := url.Values{
		"email":    {"alice@example.com"},
		"password": {"hunter2"},
	}
	resp, err := client.PostForm(h.server+"/login", form)
	if err != nil {
		t.Fatalf("post /login: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/" {
		t.Fatalf("location = %q, want %q", loc, "/")
	}

	cookies := resp.Cookies()
	if len(cookies) != 1 || cookies[0].Name != "session" {
		t.Fatalf("expected one session cookie, got %v", cookies)
	}
	c := cookies[0]
	if !c.HttpOnly {
		t.Fatal("cookie not HttpOnly")
	}
	if c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("SameSite = %v, want Lax", c.SameSite)
	}
	if c.Path != "/" {
		t.Fatalf("Path = %q, want %q", c.Path, "/")
	}
	if c.Secure {
		t.Fatal("cookie Secure = true, want false by default")
	}

	_, err = h.repo.Queries.GetSession(
		context.Background(),
		db.GetSessionParams{
			ID:        c.Value,
			ExpiresAt: 0,
		},
	)
	if err != nil {
		t.Fatalf("session row missing after login: %v", err)
	}
}

func TestLogin_Post_PreservesStoredEmailCase(t *testing.T) {
	h := newAuthHarness(t)
	h.seedUser(t, "Admin@Example.com", "hunter2")

	client := newJar(t)
	resp, err := client.PostForm(h.server+"/login", url.Values{
		"email":    {"Admin@Example.com"},
		"password": {"hunter2"},
	})
	if err != nil {
		t.Fatalf("post /login: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
}

func TestLogin_Post_SetsSecureCookieWhenConfigured(t *testing.T) {
	// Given: a handler configured for an HTTPS public origin.
	h := newAuthHarness(t)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatalf("secret.NewBox(): %v", err)
	}
	h.authHandler.SetMFAService(mfa.NewService(mfa.Config{
		CookieSecure: true,
	}, box))
	h.seedUser(t, "secure@example.com", "hunter2")

	// When: valid credentials create a browser session.
	client := newJar(t)
	resp, err := client.PostForm(h.server+"/login", url.Values{
		"email":    {"secure@example.com"},
		"password": {"hunter2"},
	})
	if err != nil {
		t.Fatalf("post /login: %v", err)
	}
	defer resp.Body.Close()

	// Then: the session cookie is marked Secure.
	cookies := resp.Cookies()
	if len(cookies) != 1 || !cookies[0].Secure {
		t.Fatalf("session cookie Secure = false, want true")
	}
}

func TestLogin_Post_WrongPassword(t *testing.T) {
	h := newAuthHarness(t)
	h.seedUser(t, "alice@example.com", "hunter2")

	client := newJar(t)
	form := url.Values{
		"email":    {"alice@example.com"},
		"password": {"hunter3"},
	}
	resp, err := client.PostForm(h.server+"/login", form)
	if err != nil {
		t.Fatalf("post /login: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "Invalid") {
		t.Fatalf("body missing 'Invalid': %s", body)
	}
}

func TestLogin_Post_UnknownEmail(t *testing.T) {
	h := newAuthHarness(t)

	client := newJar(t)
	form := url.Values{
		"email":    {"nope@x.com"},
		"password": {"anything"},
	}
	resp, err := client.PostForm(h.server+"/login", form)
	if err != nil {
		t.Fatalf("post /login: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "Invalid") {
		t.Fatalf("body missing 'Invalid': %s", body)
	}
}

func TestLogin_Post_PasswordlessAccountRejectsDummyPassword(t *testing.T) {
	h := newAuthHarness(t)
	_, err := h.repo.Queries.CreateUser(
		context.Background(),
		db.CreateUserParams{
			Email:        "oidc@example.com",
			PasswordHash: "",
			Name:         "OIDC User",
			Role:         "deployer",
		},
	)
	if err != nil {
		t.Fatalf("create passwordless user: %v", err)
	}

	client := newJar(t)
	resp, err := client.PostForm(h.server+"/login", url.Values{
		"email":    {"oidc@example.com"},
		"password": {"durpdeploy unknown account timing placeholder"},
	})
	if err != nil {
		t.Fatalf("post /login: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", resp.StatusCode)
	}
}

func TestAuthMiddleware_NoCookie_RedirectsFromHome(t *testing.T) {
	h := newAuthHarness(t)
	client := newJar(t)
	resp, err := client.Get(h.server + "/")
	if err != nil {
		t.Fatalf("get /: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/login" {
		t.Fatalf("location = %q, want %q", loc, "/login")
	}
}

func TestAuthMiddleware_ValidCookie_AllowsHome(t *testing.T) {
	h := newAuthHarness(t)
	h.seedUser(t, "alice@example.com", "hunter2")

	client := newJar(t)
	form := url.Values{
		"email":    {"alice@example.com"},
		"password": {"hunter2"},
	}
	resp, err := client.PostForm(h.server+"/login", form)
	if err != nil {
		t.Fatalf("post /login: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	homeResp, err := client.Get(h.server + "/")
	if err != nil {
		t.Fatalf("get /: %v", err)
	}
	defer homeResp.Body.Close()

	if homeResp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", homeResp.StatusCode)
	}
}

func TestLogout(t *testing.T) {
	h := newAuthHarness(t)
	h.seedUser(t, "alice@example.com", "hunter2")

	client := newJar(t)
	form := url.Values{
		"email":    {"alice@example.com"},
		"password": {"hunter2"},
	}
	resp, err := client.PostForm(h.server+"/login", form)
	if err != nil {
		t.Fatalf("post /login: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	var sessionToken string
	u, _ := url.Parse(h.server)
	for _, c := range client.Jar.Cookies(u) {
		if c.Name == "session" {
			sessionToken = c.Value
		}
	}
	if sessionToken == "" {
		t.Fatal("no session cookie after login")
	}
	session, err := h.repo.Queries.GetSession(
		context.Background(),
		db.GetSessionParams{ID: sessionToken, ExpiresAt: 0},
	)
	if err != nil {
		t.Fatalf("get session after login: %v", err)
	}

	logoutResp, err := client.PostForm(h.server+"/logout", url.Values{
		"csrf_token": {session.CsrfToken},
	})
	if err != nil {
		t.Fatalf("post /logout: %v", err)
	}
	defer logoutResp.Body.Close()

	if logoutResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", logoutResp.StatusCode)
	}
	if loc := logoutResp.Header.Get("Location"); loc != "/login" {
		t.Fatalf("location = %q, want %q", loc, "/login")
	}

	for _, c := range logoutResp.Cookies() {
		if c.Name == "session" && c.MaxAge > 0 {
			t.Fatal("session cookie not cleared")
		}
	}

	_, err = h.repo.Queries.GetSession(
		context.Background(),
		db.GetSessionParams{
			ID:        sessionToken,
			ExpiresAt: 0,
		},
	)
	if err == nil {
		t.Fatal("session row still exists after logout")
	}
}

func TestLogout_RequiresCSRFToken(t *testing.T) {
	// Given
	h := newAuthHarness(t)
	session := seedSession(t, h.repo, h.server, "admin")

	// When
	response, err := session.client.PostForm(h.server+"/logout", nil)
	if err != nil {
		t.Fatalf("post /logout: %v", err)
	}
	defer response.Body.Close()

	// Then
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", response.StatusCode)
	}
	if _, err := h.repo.Queries.GetSession(
		context.Background(),
		db.GetSessionParams{ID: session.sessionToken, ExpiresAt: 0},
	); err != nil {
		t.Fatal("logout without CSRF token deleted the session")
	}
}

func TestLogout_AllRolesWithValidCSRF(t *testing.T) {
	for _, role := range []string{"admin", "deployer", "viewer"} {
		t.Run(role, func(t *testing.T) {
			testLogoutWithValidCSRF(t, role)
		})
	}
}

func testLogoutWithValidCSRF(t *testing.T, role string) {
	t.Helper()
	// Given
	h := newAuthHarness(t)
	session := seedSession(t, h.repo, h.server, role)
	serverURL, err := url.Parse(h.server)
	if err != nil {
		t.Fatalf("parse server URL: %v", err)
	}
	var originalCookie *http.Cookie
	for _, cookie := range session.client.Jar.Cookies(serverURL) {
		if cookie.Name == "session" {
			originalCookie = cookie
			break
		}
	}
	if originalCookie == nil {
		t.Fatal("session cookie missing before logout")
	}

	// When
	response, err := session.client.PostForm(
		h.server+"/logout",
		url.Values{
			"csrf_token": {session.csrfToken},
		},
	)
	if err != nil {
		t.Fatalf("post /logout: %v", err)
	}
	defer response.Body.Close()

	// Then
	if response.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", response.StatusCode)
	}
	if location := response.Header.Get("Location"); location != "/login" {
		t.Fatalf("location = %q, want /login", location)
	}
	assertLogoutDeletionCookie(t, response)
	if _, err := h.repo.Queries.GetSession(
		context.Background(),
		db.GetSessionParams{ID: session.sessionToken, ExpiresAt: 0},
	); err != sql.ErrNoRows {
		t.Fatalf("session lookup error = %v, want sql.ErrNoRows", err)
	}
	entries, err := h.repo.Queries.ListAuditLogsFiltered(
		context.Background(),
		db.ListAuditLogsFilteredParams{
			FUserID: sql.NullInt64{
				Int64: session.user.ID,
				Valid: true,
			},
			FAction: sql.NullString{
				String: "logout",
				Valid:  true,
			},
			PageLimit: 10,
		},
	)
	if err != nil {
		t.Fatalf("list logout audit entries: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("logout audit entries = %d, want 1", len(entries))
	}

	replayClient := newJar(t)
	replayClient.Jar.SetCookies(
		serverURL,
		[]*http.Cookie{originalCookie},
	)
	replayResponse, err := replayClient.Get(h.server + "/")
	if err != nil {
		t.Fatalf("replay old cookie on /: %v", err)
	}
	defer replayResponse.Body.Close()
	if replayResponse.StatusCode != http.StatusSeeOther {
		t.Fatalf(
			"replay status = %d, want 303",
			replayResponse.StatusCode,
		)
	}
	if location := replayResponse.Header.Get("Location"); location != "/login" {
		t.Fatalf("replay location = %q, want /login", location)
	}
}

func assertLogoutDeletionCookie(t *testing.T, response *http.Response) {
	t.Helper()
	var deletionCookie *http.Cookie
	for _, cookie := range response.Cookies() {
		if cookie.Name == "session" {
			deletionCookie = cookie
			break
		}
	}
	if deletionCookie == nil {
		t.Fatal("session deletion cookie missing")
		return
	}
	if deletionCookie.Value != "" {
		t.Fatalf(
			"session cookie value = %q, want empty",
			deletionCookie.Value,
		)
	}
	if deletionCookie.MaxAge >= 0 {
		t.Fatalf(
			"session cookie MaxAge = %d, want negative",
			deletionCookie.MaxAge,
		)
	}
	if deletionCookie.Path != "/" {
		t.Fatalf(
			"session cookie Path = %q, want /",
			deletionCookie.Path,
		)
	}
	if deletionCookie.Expires.IsZero() ||
		!deletionCookie.Expires.Before(time.Now()) {
		t.Fatalf("session cookie Expires = %v, want expired timestamp",
			deletionCookie.Expires)
	}
}

func TestLogout_ViewerRejectsInvalidCSRF(t *testing.T) {
	tests := []struct {
		name  string
		token string
	}{
		{name: "missing"},
		{name: "invalid", token: "invalid-csrf-token"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Given
			h := newAuthHarness(t)
			session := seedSession(t, h.repo, h.server, "viewer")
			form := url.Values{}
			if test.token != "" {
				form.Set("csrf_token", test.token)
			}

			// When
			response, err := session.client.PostForm(h.server+"/logout", form)
			if err != nil {
				t.Fatalf("post /logout: %v", err)
			}
			defer response.Body.Close()

			// Then
			if response.StatusCode != http.StatusForbidden {
				t.Fatalf("status = %d, want 403", response.StatusCode)
			}
			if _, err := h.repo.Queries.GetSession(
				context.Background(),
				db.GetSessionParams{ID: session.sessionToken, ExpiresAt: 0},
			); err != nil {
				t.Fatalf("session missing after rejected logout: %v", err)
			}
			homeResponse, err := session.client.Get(h.server + "/")
			if err != nil {
				t.Fatalf("get / after rejected logout: %v", err)
			}
			defer homeResponse.Body.Close()
			if homeResponse.StatusCode != http.StatusOK {
				t.Fatalf("home status = %d, want 200", homeResponse.StatusCode)
			}
		})
	}
}

// TestAuth_ProtectedRoute_RedirectsToLogin verifies every protected route
// redirects unauthenticated requests to /login. Uses a fresh client with
// no session cookie.
func TestAuth_ProtectedRoute_RedirectsToLogin(t *testing.T) {
	h := newAuthHarness(t)
	for _, path := range []string{
		"/",
		"/projects",
		"/environments",
		"/deployments",
		"/templates",
		"/lifecycles",
	} {
		t.Run(path, func(t *testing.T) {
			client := newJar(t)
			resp, err := client.Get(h.server + path)
			if err != nil {
				t.Fatalf("GET %s: %v", path, err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("GET %s: status = %d, want 303", path, resp.StatusCode)
			}
			want := "/login"
			if path != "/" {
				want += "?" + url.Values{"next": {path}}.Encode()
			}
			if loc := resp.Header.Get("Location"); loc != want {
				t.Fatalf("GET %s: location = %q, want %q", path, loc, want)
			}
		})
	}
}

// TestAuth_LoginThenAccessProtected verifies the full login flow: POST
// /login with valid creds sets a session cookie, and subsequent requests
// to protected routes succeed (200).
func TestAuth_LoginThenAccessProtected(t *testing.T) {
	h := newAuthHarness(t)
	h.seedUser(t, "alice@example.com", "hunter2")

	client := newJar(t)
	form := url.Values{
		"email":    {"alice@example.com"},
		"password": {"hunter2"},
	}
	resp, err := client.PostForm(h.server+"/login", form)
	if err != nil {
		t.Fatalf("post /login: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login status = %d, want 303", resp.StatusCode)
	}

	// client follows redirects by default? No — newJar sets
	// CheckRedirect to ErrUseLastResponse. So we manually follow.
	homeResp, err := client.Get(h.server + "/")
	if err != nil {
		t.Fatalf("get /: %v", err)
	}
	defer homeResp.Body.Close()
	if homeResp.StatusCode != http.StatusOK {
		t.Fatalf("get /: status = %d, want 200", homeResp.StatusCode)
	}

	depResp, err := client.Get(h.server + "/deployments")
	if err != nil {
		t.Fatalf("get /deployments: %v", err)
	}
	defer depResp.Body.Close()
	if depResp.StatusCode != http.StatusOK {
		t.Fatalf("get /deployments: status = %d, want 200", depResp.StatusCode)
	}
}

// TestAuth_ViewerCannotPost verifies the CSRF middleware's role gate:
// a viewer-role user gets 403 on any state-changing request.
func TestAuth_ViewerCannotPost(t *testing.T) {
	h := newProjectHarness(t)
	h.setRole("viewer")

	form := url.Values{
		"name":        {"viewer-proj"},
		"description": {""},
	}
	form.Set("csrf_token", h.csrfToken())
	resp, err := h.authedClient().PostForm(h.server.URL+"/projects", form)
	if err != nil {
		t.Fatalf("POST /projects: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "Viewers cannot") {
		t.Fatalf("body should contain viewer error message; got: %s", body)
	}
}

// TestAuth_ViewerHTMXReturnsToast: when a viewer makes a write via
// HTMX, the middleware responds with 200 + HX-Trigger carrying a
// makeToast event. The static/js/app.js makeToast handler turns the
// event into the same red toast the rest of the app uses; the page
// stays put (no full reload, no error overlay). This is the path
// the user actually hits in the UI (every form on the site uses
// HTMX), and it's the path that needs the polish.
func TestAuth_ViewerHTMXReturnsToast(t *testing.T) {
	h := newProjectHarness(t)
	h.setRole("viewer")

	form := url.Values{
		"name":        {"viewer-htmx"},
		"description": {""},
	}
	form.Set("csrf_token", h.csrfToken())
	req, _ := http.NewRequestWithContext(
		context.Background(),
		http.MethodPost,
		h.server.URL+"/projects",
		strings.NewReader(form.Encode()),
	)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", h.csrfToken())
	resp, err := h.authedClient().Do(req)
	if err != nil {
		t.Fatalf("POST /projects (HTMX): %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf(
			"status = %d, want 200 (HTMX path returns 200 + HX-Trigger)",
			resp.StatusCode,
		)
	}
	trigger := resp.Header.Get("HX-Trigger")
	if trigger == "" {
		t.Fatal("HX-Trigger header missing on HTMX viewer write")
	}
	if !strings.Contains(trigger, `"makeToast"`) {
		t.Fatalf("HX-Trigger missing makeToast: %s", trigger)
	}
	if !strings.Contains(trigger, "Viewers cannot") {
		t.Fatalf("HX-Trigger missing viewer error message: %s", trigger)
	}
}

// TestAuth_AdminCanPost verifies the admin role (default in
// newProjectHarness) can create a project via POST /projects.
func TestAuth_AdminCanPost(t *testing.T) {
	h := newProjectHarness(t)

	form := url.Values{
		"name":        {"admin-proj"},
		"description": {""},
	}
	form.Set("csrf_token", h.csrfToken())
	resp, err := h.authedClient().PostForm(h.server.URL+"/projects", form)
	if err != nil {
		t.Fatalf("POST /projects: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}

	// Verify the project row was created in the DB.
	projects, err := h.repo.Queries.ListProjects(context.Background())
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}
	found := false
	for _, p := range projects {
		if p.Name == "admin-proj" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("project 'admin-proj' not found in DB after POST")
	}
}

// TestCSRF_PostWithoutToken verifies a POST without a csrf_token field
// is rejected with 403.
func TestCSRF_PostWithoutToken(t *testing.T) {
	h := newProjectHarness(t)

	form := url.Values{
		"name":        {"no-csrf"},
		"description": {""},
	}
	resp, err := h.authedClient().PostForm(h.server.URL+"/projects", form)
	if err != nil {
		t.Fatalf("POST /projects: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "Invalid CSRF token") {
		t.Fatalf("body should contain CSRF error; got: %s", body)
	}
}

// TestCSRF_PostWithToken verifies a POST with the correct csrf_token
// succeeds (303 redirect).
func TestCSRF_PostWithToken(t *testing.T) {
	h := newProjectHarness(t)

	form := url.Values{
		"name":        {"with-csrf"},
		"description": {""},
	}
	form.Set("csrf_token", h.csrfToken())
	resp, err := h.authedClient().PostForm(h.server.URL+"/projects", form)
	if err != nil {
		t.Fatalf("POST /projects: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
}
