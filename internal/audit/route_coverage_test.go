package audit_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/agentserver"
	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/server"

	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
	"github.com/go-chi/chi/v5"
	"github.com/robfig/cron/v3"
	"github.com/stretchr/testify/require"
)

// These operational protocol updates use authenticated agent claims, not the
// user audit middleware. Staging publication has its own explicit audit action.
var agentProtocolOnly = map[string]string{
	"POST " + agentproto.PollPath:                      "poll pending work",
	"POST " + agentproto.StartPath:                     "acknowledge a claimed attempt",
	"POST " + agentproto.HeartbeatPath:                 "renew a claimed attempt",
	"POST " + agentproto.LogsPath:                      "stream execution logs",
	"POST " + agentproto.ResultPath:                    "report a claimed attempt result",
	"POST " + agentproto.CancelledPath:                 "acknowledge attempt cancellation",
	"POST /agent/v1/deployments/{id}/artifact":         "read the pinned package",
	"POST /agent/v1/deployments/{id}/staging/download": "read managed staging",
}

// Public authentication handlers record completed login through login_session.go.
// Pending challenge exchanges do not have an authenticated browser session yet.
var publicAuthentication = map[string]string{
	"POST /login":                     "password login records its own result",
	"POST /login/mfa/totp":            "complete a pending login factor",
	"POST /login/mfa/recovery":        "complete a pending recovery login",
	"POST /login/mfa/webauthn/begin":  "issue pending login options",
	"POST /login/mfa/webauthn/finish": "complete a pending passkey login",
	"POST /login/mfa/cancel":          "cancel a pending login",
}

// These public reads have discovery, health, documentation, or login contracts.
// Embedded static assets are excluded separately for every registered method.
var publicReads = map[string]string{
	"GET /favicon.ico":                                   "redirect to the public icon",
	"GET /healthz":                                       "runtime readiness probe",
	"GET /api/v1/healthz":                                "public API health probe",
	"GET /docs":                                          "public documentation index",
	"GET /docs/argocd/api-token":                         "public integration guide",
	"GET /.well-known/skills/index.json":                 "public skill discovery",
	"GET /.well-known/skills/durpdeploy/SKILL.md":        "public skill text",
	"GET /.well-known/agent-skills/index.json":           "public skill discovery",
	"GET /.well-known/agent-skills/durpdeploy/SKILL.md":  "public skill text",
	"HEAD /.well-known/skills/index.json":                "public skill discovery",
	"HEAD /.well-known/skills/durpdeploy/SKILL.md":       "public skill text",
	"HEAD /.well-known/agent-skills/index.json":          "public skill discovery",
	"HEAD /.well-known/agent-skills/durpdeploy/SKILL.md": "public skill text",
	"GET /login":                  "start browser authentication",
	"GET /login/mfa":              "show pending browser challenge",
	"GET /login/oidc":             "start OIDC browser authentication",
	"GET /login/oidc/callback":    "complete OIDC browser authentication",
	"GET /login/oidc/failure":     "show OIDC browser failure",
	"GET /api/swagger/spec":       "public API specification",
	"GET /api/swagger":            "redirect to API documentation",
	"GET /api/swagger/":           "public API documentation",
	"GET /api/swagger/index.html": "public API documentation",
}

var sourceAuthentication = map[string]string{
	"GET /argocd/sources/{sourceKey}/index.yaml":                   "chart source authentication",
	"GET /argocd/sources/{sourceKey}/charts/{chartName}/{version}": "chart source authentication",
}

var viewerWriteExceptions = map[string]string{
	"POST /logout":                                   "end the viewer's own session",
	"POST /api/lint":                                 "read-only web script validation",
	"POST /api/v1/lint":                              "read-only API script validation",
	"POST /api/v1/users/me/password":                 "change the token owner's own password",
	"POST /settings/security/disable":                "disable the viewer's own factor",
	"POST /settings/security/password":               "change the viewer's own password",
	"POST /settings/security/passkeys/begin":         "start passkey registration",
	"POST /settings/security/passkeys/delete":        "remove the viewer's own passkey",
	"POST /settings/security/passkeys/finish":        "stage a registered passkey",
	"POST /settings/security/passkeys/rename":        "rename the viewer's own passkey",
	"POST /settings/security/passkeys/test/begin":    "start staged passkey verification",
	"POST /settings/security/passkeys/test/cancel":   "cancel staged passkey verification",
	"POST /settings/security/passkeys/test/finish":   "finish staged passkey verification",
	"POST /settings/security/reauth":                 "reauthenticate with password",
	"POST /settings/security/reauth/recovery":        "reauthenticate with recovery code",
	"POST /settings/security/reauth/totp":            "reauthenticate with TOTP",
	"POST /settings/security/reauth/webauthn/begin":  "start passkey reauthentication",
	"POST /settings/security/reauth/webauthn/finish": "finish passkey reauthentication",
	"POST /settings/security/recovery/continue":      "finish recovery code display",
	"POST /settings/security/recovery/regenerate":    "regenerate the viewer's recovery codes",
	"POST /settings/security/totp/begin":             "start TOTP enrollment",
	"POST /settings/security/totp/confirm":           "confirm TOTP enrollment",
}

// Empty action declarations must have a reason, rather than silently disabling
// audit for a new route. Handler-level Suppress still handles rejected/no-op
// redirects, logout's direct event, and unchanged assignments on named routes.
var noAuditEvent = map[string]string{
	"POST /projects/{id}/ansible/preview":        "read-only static inventory validation",
	"POST /api/v1/projects/{id}/ansible/preview": "read-only static inventory validation",
	"POST /api/lint":                                "read-only script validation",
	"POST /api/v1/lint":                             "read-only caller text analysis",
	"POST /api/v1/admin/maintenance":                "operational maintenance command",
	"POST /login/mfa/webauthn/begin":                "pending authentication options",
	"POST /login/mfa/cancel":                        "pending authentication cancellation",
	"POST /settings/security/reauth/webauthn/begin": "reauthentication options",
	"POST /settings/security/totp/begin":            "stage a factor before confirmation",
	"POST /settings/security/passkeys/begin":        "registration options",
	"POST /settings/security/passkeys/finish":       "stage a credential before verification",
	"POST /settings/security/passkeys/test/begin":   "read staged verification options",
	"POST /settings/security/passkeys/test/cancel":  "discard staged verification",
	"POST /settings/security/recovery/continue":     "clear the recovery browser cookie",
}

func registeredRoutes(
	t *testing.T,
) (map[string]http.Handler, map[string]bool, *repository.Repository) {
	t.Helper()
	conn, err := migrate.Run(":memory:?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	repo := repository.New(conn)
	rnr := runner.New(repo, runner.NewLogBroker())
	web := server.NewRouter(repo, rnr,
		cron.NewParser(cron.Minute|cron.Hour|cron.Dom|cron.Month|cron.Dow),
		handler.NewAuthHandler(repo), true)
	agent := server.NewAgentRouter(&agentserver.Server{}).(*chi.Mux)
	routes, agentRoutes := map[string]http.Handler{}, map[string]bool{}
	for index, router := range []chi.Routes{web, agent} {
		if err := chi.Walk(router, func(method, pattern string, _ http.Handler,
			_ ...func(http.Handler) http.Handler,
		) error {
			key := method + " " + pattern
			if _, exists := routes[key]; exists {
				return fmt.Errorf("duplicate route %s", key)
			}
			if index == 0 {
				routes[key] = web
			} else {
				routes[key] = agent
				agentRoutes[key] = true
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return routes, agentRoutes, repo
}

func isWrite(method string) bool {
	return slices.Contains([]string{"POST", "PUT", "PATCH", "DELETE"}, method)
}

func auditCoverageErrors(
	routes map[string]http.Handler,
	actions map[string]string,
) []string {
	var problems []string
	for key := range routes {
		method, pattern, _ := strings.Cut(key, " ")
		if !isWrite(method) || pattern == "/static/*" {
			// The public embedded file handler does not change state.
			continue
		}
		if _, operational := agentProtocolOnly[key]; operational {
			continue
		}
		if _, declared := actions[key]; !declared {
			problems = append(problems, "missing audit declaration: "+key)
		}
	}
	for key, action := range actions {
		if _, exists := routes[key]; !exists {
			problems = append(problems, "unregistered audit declaration: "+key)
		}
		_, excluded := noAuditEvent[key]
		if (action == "") != excluded {
			problems = append(
				problems,
				"incorrect empty-action exclusion: "+key,
			)
		}
	}
	problems = append(problems, auditExclusionErrors(routes)...)
	slices.Sort(problems)
	return problems
}

func auditExclusionErrors(routes map[string]http.Handler) []string {
	var problems []string
	for _, exceptions := range []map[string]string{
		noAuditEvent, publicAuthentication, agentProtocolOnly, publicReads,
		sourceAuthentication, viewerWriteExceptions,
	} {
		for key, reason := range exceptions {
			if _, exists := routes[key]; !exists || reason == "" {
				problems = append(
					problems,
					"stale or unexplained exclusion: "+key,
				)
			}
		}
	}
	return problems
}

func TestRegisteredWritesHaveAuditAndAuthentication(t *testing.T) {
	routes, agentRoutes, _ := registeredRoutes(t)
	if problems := auditCoverageErrors(routes, audit.RouteActionsForTest()); len(
		problems,
	) != 0 {
		t.Fatal(strings.Join(problems, "\n"))
	}
	parameter := regexp.MustCompile(`\{[^}]+\}`)
	for key, router := range routes {
		method, pattern, _ := strings.Cut(key, " ")
		if !isWrite(method) || pattern == "/static/*" {
			continue
		}
		if _, public := publicAuthentication[key]; public {
			continue
		}
		t.Run(key, func(t *testing.T) {
			assertAnonymousRoute(t, router, parameter, key, agentRoutes[key])
		})
	}
}

func TestRegisteredReadsHaveAuthentication(t *testing.T) {
	routes, agentRoutes, _ := registeredRoutes(t)
	parameter := regexp.MustCompile(`\{[^}]+\}`)
	for key, router := range routes {
		method, pattern, _ := strings.Cut(key, " ")
		if pattern == "/static/*" || publicReads[key] != "" {
			continue
		}
		switch method {
		case http.MethodGet, http.MethodHead:
			t.Run(key, func(t *testing.T) {
				assertAnonymousRoute(
					t,
					router,
					parameter,
					key,
					agentRoutes[key],
				)
			})
		case http.MethodPost,
			http.MethodPut,
			http.MethodPatch,
			http.MethodDelete:
			// TestRegisteredWritesHaveAuditAndAuthentication covers these.
		default:
			t.Errorf("registered route needs an authentication check: %s", key)
		}
	}
}

func TestRegisteredWritesRejectViewers(t *testing.T) {
	routes, agentRoutes, repo := registeredRoutes(t)
	session, token := seedRouteViewer(t, repo)
	parameter := regexp.MustCompile(`\{[^}]+\}`)
	for key, router := range routes {
		method, pattern, _ := strings.Cut(key, " ")
		if !isWrite(method) || pattern == "/static/*" || agentRoutes[key] ||
			publicAuthentication[key] != "" || viewerWriteExceptions[key] != "" {
			continue
		}
		t.Run(key, func(t *testing.T) {
			path := parameter.ReplaceAllString(pattern, "1")
			assertViewerRoute(t, router, method, path, session, token)
		})
	}
	var writes int
	require.NoError(t, repo.DB.QueryRowContext(t.Context(),
		"SELECT COUNT(*) FROM audit_log").Scan(&writes))
	require.Zero(t, writes)
}

func seedRouteViewer(
	t *testing.T,
	repo *repository.Repository,
) (db.Session, string) {
	t.Helper()
	user, err := repo.Queries.CreateUser(t.Context(), db.CreateUserParams{
		Email: "viewer@route-inventory.test", Name: "Route inventory viewer",
		PasswordHash: "unused-fixture-password-hash", Role: "viewer",
	})
	require.NoError(t, err)
	session, err := repo.Queries.CreateSession(
		t.Context(),
		db.CreateSessionParams{
			ID: "route-inventory-session", UserID: user.ID, CsrfToken: "fixture-csrf",
			ExpiresAt: time.Now().Add(time.Hour).Unix(),
		},
	)
	require.NoError(t, err)
	token, prefix, hash, err := auth.MintApiToken()
	require.NoError(t, err)
	_, err = repo.Queries.CreateApiToken(t.Context(), db.CreateApiTokenParams{
		ID: "route-inventory-token", UserID: user.ID, Name: "Route inventory",
		TokenPrefix: prefix, TokenHash: hash, Scope: "global",
	})
	require.NoError(t, err)
	return session, token
}

func assertViewerRoute(
	t *testing.T, router http.Handler, method, path string,
	session db.Session, token string,
) {
	t.Helper()
	const denial = "Viewers cannot perform write operations"
	if strings.HasPrefix(path, "/api/v1/") {
		request := httptest.NewRequest(method, path, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		require.Equal(t, http.StatusForbidden, response.Code)
		require.True(
			t,
			strings.Contains(response.Body.String(), strings.ToLower(denial)),
		)
		return
	}
	for _, htmx := range []bool{false, true} {
		request := httptest.NewRequest(method, path, nil)
		request.AddCookie(&http.Cookie{Name: "session", Value: session.ID})
		request.Header.Set("X-CSRF-Token", session.CsrfToken)
		if htmx {
			request.Header.Set("HX-Request", "true")
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if !htmx {
			require.Equal(t, http.StatusForbidden, response.Code)
			require.Equal(t, "text/html; charset=utf-8",
				response.Header().Get("Content-Type"))
			require.True(t, strings.Contains(response.Body.String(), denial))
			require.True(t, strings.Contains(
				response.Body.String(),
				`<a href="/projects" x-data="backNavigation" @click="back">Go back</a>`,
			))
			continue
		}
		require.Equal(t, http.StatusOK, response.Code)
		require.Equal(t, "none", response.Header().Get("HX-Reswap"))
		require.Equal(t, "false", response.Header().Get("HX-Push-Url"))
		var events map[string]struct{ Level, Message string }
		require.NoError(t, json.Unmarshal(
			[]byte(response.Header().Get("HX-Trigger")), &events))
		require.Equal(t, "danger", events["makeToast"].Level)
		require.Equal(t, denial, events["makeToast"].Message)
	}
}

func assertAnonymousRoute(
	t *testing.T,
	router http.Handler,
	parameter *regexp.Regexp,
	key string,
	agentRoute bool,
) {
	t.Helper()
	method, pattern, _ := strings.Cut(key, " ")
	path := parameter.ReplaceAllString(pattern, "1")
	request := httptest.NewRequest(method, path, nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	want := http.StatusSeeOther
	if strings.HasPrefix(pattern, "/api/v1/") || agentRoute ||
		sourceAuthentication[key] != "" {
		want = http.StatusUnauthorized
	}
	if response.Code != want {
		t.Fatalf(
			"anonymous request status=%d want=%d: %s",
			response.Code,
			want,
			response.Body,
		)
	}
	if want != http.StatusSeeOther {
		return
	}
	location := "/login"
	if method == http.MethodGet && path != "/" {
		location += "?" + url.Values{"next": {path}}.Encode()
	}
	if got := response.Header().Get("Location"); got != location {
		t.Fatalf("anonymous redirect=%q want=%q", got, location)
	}
}

func TestRegisteredWriteCoverageRejectsMissingDeclaration(t *testing.T) {
	routes, _, _ := registeredRoutes(t)
	actions := audit.RouteActionsForTest()
	delete(actions, "PUT /api/v1/projects/{id}")
	if !slices.Contains(auditCoverageErrors(routes, actions),
		"missing audit declaration: PUT /api/v1/projects/{id}") {
		t.Fatal("coverage did not detect a missing audit declaration")
	}
}
