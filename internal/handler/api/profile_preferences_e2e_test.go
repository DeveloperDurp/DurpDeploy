//go:build e2e

package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler/api"
	"durpdeploy/internal/repository"
)

func TestProfilePreferencesAPIWebE2E(t *testing.T) {
	f := newProjectGroupsE2E(t)
	f.project = seedProject(t, f.h.repo)
	env := seedEnv(t, f.h.repo)

	for _, role := range []string{"admin", "deployer", "viewer"} {
		t.Run(role, func(t *testing.T) {
			user := seedAPIUser(
				t,
				f.h.repo,
				fmt.Sprintf("prefs-%s@example.test", role),
				role,
			)
			_, token := seedAPIToken(t, f.h.repo, user.ID)
			session := memberRoleSession(t, f.h, user.ID)
			prevToken, prevSession, prevCSRF := f.token, f.session, f.csrf
			f.token, f.session, f.csrf = token, session, "member-role-csrf"
			defer func() {
				f.token, f.session, f.csrf = prevToken, prevSession, prevCSRF
			}()

			// GET /api/v1/users/me includes default preferences.
			var me struct {
				ID        int64  `json:"id"`
				Theme     string `json:"theme"`
				UIDensity string `json:"ui_density"`
			}
			decodeLifecycleTest(
				t,
				f.api(t, "GET", "/api/v1/users/me", nil, 200),
				&me,
			)
			if me.ID != user.ID || me.Theme != "mocha" ||
				me.UIDensity != "relaxed" {
				t.Fatalf("unexpected /users/me defaults: %+v", me)
			}

			// PUT partial update via API (theme only).
			var prefs repository.UserPreferences
			decodeLifecycleTest(
				t,
				f.api(
					t,
					"PUT",
					"/api/v1/users/me/preferences",
					map[string]string{"theme": "light"},
					200,
				),
				&prefs,
			)
			if prefs.Theme != "light" || prefs.UIDensity != "relaxed" {
				t.Fatalf("partial theme update failed: %+v", prefs)
			}

			// PUT partial update via API (ui_density only).
			decodeLifecycleTest(
				t,
				f.api(
					t,
					"PUT",
					"/api/v1/users/me/preferences",
					map[string]string{"ui_density": "compact"},
					200,
				),
				&prefs,
			)
			if prefs.Theme != "light" || prefs.UIDensity != "compact" {
				t.Fatalf("partial density update failed: %+v", prefs)
			}

			// GET /api/v1/users/me/preferences agrees.
			decodeLifecycleTest(
				t,
				f.api(t, "GET", "/api/v1/users/me/preferences", nil, 200),
				&prefs,
			)
			if prefs.Theme != "light" || prefs.UIDensity != "compact" {
				t.Fatalf("GET preferences mismatch: %+v", prefs)
			}

			// Invalid values return 422.
			f.api(
				t,
				"PUT",
				"/api/v1/users/me/preferences",
				map[string]string{"theme": "invalid"},
				422,
			)
			f.api(
				t,
				"PUT",
				"/api/v1/users/me/preferences",
				map[string]string{"ui_density": "invalid"},
				422,
			)

			// Web /settings/profile renders saved values & SSR theme.
			page := f.web(t, "GET", "/settings/profile", nil, 200)
			if !strings.Contains(page, `data-theme="light"`) ||
				!strings.Contains(page, `data-saved-density="compact"`) ||
				strings.Contains(page, `aria-label="Toggle theme"`) {
				t.Fatalf("profile page SSR mismatch for %s", role)
			}

			// Web POST updates preferences (including for viewers).
			form := url.Values{
				"theme":      {"mocha"},
				"ui_density": {"relaxed"},
			}
			f.web(t, "POST", "/settings/profile", form, 303)
			decodeLifecycleTest(
				t,
				f.api(t, "GET", "/api/v1/users/me/preferences", nil, 200),
				&prefs,
			)
			if prefs.Theme != "mocha" || prefs.UIDensity != "relaxed" {
				t.Fatalf("web POST did not persist for %s: %+v", role, prefs)
			}

			// Invalid web form returns 422.
			badForm := url.Values{
				"theme":      {"invalid"},
				"ui_density": {"relaxed"},
			}
			f.web(t, "POST", "/settings/profile", badForm, 422)

			// Invalid CSRF token is rejected with 403 and does not mutate prefs.
			prevCSRFVal := f.csrf
			f.csrf = "wrong-csrf-token"
			f.web(t, "POST", "/settings/profile", url.Values{
				"theme":      {"light"},
				"ui_density": {"compact"},
			}, 403)
			f.csrf = prevCSRFVal
			decodeLifecycleTest(
				t,
				f.api(t, "GET", "/api/v1/users/me/preferences", nil, 200),
				&prefs,
			)
			if prefs.Theme != "mocha" || prefs.UIDensity != "relaxed" {
				t.Fatalf("bad CSRF mutated preferences: %+v", prefs)
			}

			// Verify audit log recorded update_user_preferences for API and web.
			var auditCount int
			if err := f.h.repo.DB.QueryRowContext(
				t.Context(),
				`SELECT COUNT(*) FROM audit_log
				WHERE user_id = ? AND action = 'update_user_preferences'`,
				user.ID,
			).Scan(&auditCount); err != nil {
				t.Fatal(err)
			}
			if auditCount < 3 {
				t.Fatalf(
					"expected >= 3 update_user_preferences audit entries for %s, got %d",
					role,
					auditCount,
				)
			}
		})
	}

	// Verify overlapping partial updates with stale context snapshots preserve both fields.
	raceUser := seedAPIUser(t, f.h.repo, "prefs-overlap@example.test", "viewer")
	userHandler := api.NewUserHandler(f.h.repo)
	staleSnapshot := func(body string) *http.Request {
		req := httptest.NewRequest(
			http.MethodPut,
			"/api/v1/users/me/preferences",
			strings.NewReader(body),
		)
		req.Header.Set("Content-Type", "application/json")
		return auth.SetUser(req, &db.User{
			ID:        raceUser.ID,
			Email:     raceUser.Email,
			Name:      raceUser.Name,
			Role:      raceUser.Role,
			Theme:     "mocha",
			UiDensity: "relaxed",
		})
	}
	rec1 := httptest.NewRecorder()
	userHandler.UpdateCurrentUserPreferences(
		rec1,
		staleSnapshot(`{"theme":"light"}`),
	)
	if rec1.Code != http.StatusOK {
		t.Fatalf("theme-only update status = %d", rec1.Code)
	}
	rec2 := httptest.NewRecorder()
	userHandler.UpdateCurrentUserPreferences(
		rec2,
		staleSnapshot(`{"ui_density":"compact"}`),
	)
	if rec2.Code != http.StatusOK {
		t.Fatalf("density-only update status = %d", rec2.Code)
	}
	var merged repository.UserPreferences
	decodeLifecycleTest(t, rec2.Body.Bytes(), &merged)
	if merged.Theme != "light" || merged.UIDensity != "compact" {
		t.Fatalf("overlapping partial update lost change: %+v", merged)
	}

	// Verify SSR compact class on project page follows DB preference.
	f.api(
		t,
		"PUT",
		"/api/v1/users/me/preferences",
		map[string]string{"theme": "light", "ui_density": "compact"},
		200,
	)
	projPage := f.web(
		t,
		"GET",
		fmt.Sprintf("/projects/%d", f.project.ID),
		nil,
		200,
	)
	if !strings.Contains(projPage, `data-theme="light"`) ||
		!strings.Contains(projPage, `project-env-compact`) ||
		!strings.Contains(projPage, env.Name) ||
		strings.Contains(projPage, `data-project-environment-density`) {
		t.Fatal("project page did not render saved DB theme and compact layout")
	}

	// Project-scoped and explicit-role global tokens are denied GET and PUT.
	adminToken := f.token
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{
			name: "project-scoped",
			body: map[string]any{
				"name":        "scoped-prefs-check",
				"scope":       "scoped",
				"role":        "maintainer",
				"project_ids": []int64{f.project.ID},
			},
		},
		{
			name: "explicit-role-global",
			body: map[string]any{
				"name":  "role-ceiling-prefs-check",
				"scope": "global",
				"role":  "viewer",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.token = adminToken
			var restricted struct {
				ID string `json:"id"`
			}
			decodeLifecycleTest(
				t,
				f.api(t, "POST", "/api/v1/tokens", tc.body, 201),
				&restricted,
			)
			f.token = restricted.ID
			var meRaw map[string]any
			decodeLifecycleTest(
				t,
				f.api(t, "GET", "/api/v1/users/me", nil, 200),
				&meRaw,
			)
			if _, ok := meRaw["theme"]; ok {
				t.Fatalf("%s /users/me leaked theme: %v", tc.name, meRaw)
			}
			if _, ok := meRaw["ui_density"]; ok {
				t.Fatalf("%s /users/me leaked ui_density: %v", tc.name, meRaw)
			}
			f.api(t, "GET", "/api/v1/users/me/preferences", nil, 403)
			f.api(
				t,
				"PUT",
				"/api/v1/users/me/preferences",
				map[string]string{"theme": "mocha"},
				403,
			)
		})
	}
	f.token = adminToken
}
