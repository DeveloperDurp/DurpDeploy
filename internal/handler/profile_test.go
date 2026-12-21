package handler_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
)

func TestProfileUpdateValidationSetsHXReselectUnset(t *testing.T) {
	repo := repository.New(newHandlerDatabase(t))
	h := handler.NewProfileHandler(repo)
	user := &db.User{
		ID:        1,
		Email:     "viewer@example.test",
		Name:      "Viewer",
		Role:      "viewer",
		Theme:     repository.ThemeMocha,
		UiDensity: repository.UIDensityRelaxed,
	}

	newBadReq := func(htmx bool) *http.Request {
		form := url.Values{
			"theme":      {"invalid"},
			"ui_density": {repository.UIDensityRelaxed},
		}
		req := httptest.NewRequest(
			http.MethodPost,
			"/settings/profile",
			strings.NewReader(form.Encode()),
		)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if htmx {
			req.Header.Set("HX-Request", "true")
			req.Header.Set("HX-Boosted", "true")
		}
		return auth.SetUser(req, user)
	}

	t.Run("htmx boosted 422 clears hx-select", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.UpdateProfile(rec, newBadReq(true))
		res := rec.Result()
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422", res.StatusCode)
		}
		if got := res.Header.Get("HX-Retarget"); got != "#form-container" {
			t.Fatalf("HX-Retarget = %q, want #form-container", got)
		}
		if got := res.Header.Get("HX-Reswap"); got != "innerHTML" {
			t.Fatalf("HX-Reswap = %q, want innerHTML", got)
		}
		if got := res.Header.Get("HX-Reselect"); got != "unset" {
			t.Fatalf("HX-Reselect = %q, want unset", got)
		}
		body := rec.Body.String()
		if !strings.Contains(body, `id="profile-settings"`) ||
			!strings.Contains(body, "data-form-error") ||
			strings.Contains(body, `id="page-content"`) {
			t.Fatalf("unexpected HTMX fragment body: %s", body)
		}
	})

	t.Run(
		"non-htmx 422 returns full page without HX-Reselect",
		func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.UpdateProfile(rec, newBadReq(false))
			res := rec.Result()
			defer func() { _ = res.Body.Close() }()
			if res.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422", res.StatusCode)
			}
			if got := res.Header.Get("HX-Reselect"); got != "" {
				t.Fatalf("HX-Reselect = %q, want empty", got)
			}
			body := rec.Body.String()
			if !strings.Contains(body, `id="page-content"`) ||
				!strings.Contains(body, "data-form-error") {
				t.Fatalf("unexpected full-page body: %s", body)
			}
		},
	)
}
