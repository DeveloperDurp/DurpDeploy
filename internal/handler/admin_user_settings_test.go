package handler_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

var flashQueryRE = regexp.MustCompile(`flash=([^&"'>\s]+)`)

func TestAdminUserPreferencesAndTokens_Web(t *testing.T) {
	h := newProjectHarness(t)
	ctx := context.Background()

	// Seed a second admin and a viewer target.
	otherAdmin := seedSessionAs(
		t, h.repo, h.server.URL, "other-admin@example.com", "admin",
	)
	viewer := seedSessionAs(
		t, h.repo, h.server.URL, "target-viewer@example.com", "viewer",
	)
	deployer := seedSessionAs(
		t, h.repo, h.server.URL, "target-deployer@example.com", "deployer",
	)
	maintainer := seedSessionAs(
		t, h.repo, h.server.URL, "target-maint@example.com", "maintainer",
	)

	// /admin/users shows an Impersonate dropdown with Preferences and Tokens
	// links for non-admin, non-self users, and hides it for self and admins.
	usersResp, err := h.authedClient().Get(h.server.URL + "/admin/users")
	if err != nil {
		t.Fatalf("GET /admin/users: %v", err)
	}
	defer func() { _ = usersResp.Body.Close() }()
	usersBody := readBody(t, usersResp)
	for _, u := range []*db.User{viewer.user, deployer.user, maintainer.user} {
		menuAttr := fmt.Sprintf(`data-user-impersonate-menu="%d"`, u.ID)
		prefsLink := fmt.Sprintf("/admin/users/%d/preferences", u.ID)
		tokensLink := fmt.Sprintf("/admin/users/%d/tokens", u.ID)
		if !strings.Contains(usersBody, menuAttr) ||
			!strings.Contains(usersBody, "Impersonate") ||
			!strings.Contains(usersBody, prefsLink) ||
			!strings.Contains(usersBody, tokensLink) {
			t.Fatalf("missing impersonate menu for user %d (%s)", u.ID, u.Role)
		}
	}
	for _, u := range []*db.User{h.sess.user, otherAdmin.user} {
		menuAttr := fmt.Sprintf(`data-user-impersonate-menu="%d"`, u.ID)
		prefsLink := fmt.Sprintf("/admin/users/%d/preferences", u.ID)
		tokensLink := fmt.Sprintf("/admin/users/%d/tokens", u.ID)
		if strings.Contains(usersBody, menuAttr) ||
			strings.Contains(usersBody, prefsLink) ||
			strings.Contains(usersBody, tokensLink) {
			t.Fatalf("unexpected impersonate menu for user %d (%s)",
				u.ID, u.Role)
		}
	}

	// Self-target, other-admin target, missing target, and non-admin caller.
	for _, tc := range []struct {
		name   string
		client *http.Client
		path   string
		want   int
	}{
		{
			"self prefs", h.authedClient(),
			fmt.Sprintf("/admin/users/%d/preferences", h.sess.user.ID),
			http.StatusForbidden,
		},
		{
			"self tokens", h.authedClient(),
			fmt.Sprintf("/admin/users/%d/tokens", h.sess.user.ID),
			http.StatusForbidden,
		},
		{
			"other admin prefs", h.authedClient(),
			fmt.Sprintf("/admin/users/%d/preferences", otherAdmin.user.ID),
			http.StatusForbidden,
		},
		{
			"other admin tokens", h.authedClient(),
			fmt.Sprintf("/admin/users/%d/tokens", otherAdmin.user.ID),
			http.StatusForbidden,
		},
		{
			"missing prefs", h.authedClient(),
			"/admin/users/999999/preferences", http.StatusNotFound,
		},
		{
			"missing tokens", h.authedClient(),
			"/admin/users/999999/tokens", http.StatusNotFound,
		},
		{
			"viewer caller prefs", viewer.client,
			fmt.Sprintf("/admin/users/%d/preferences", deployer.user.ID),
			http.StatusForbidden,
		},
		{
			"maintainer caller tokens", maintainer.client,
			fmt.Sprintf("/admin/users/%d/tokens", deployer.user.ID),
			http.StatusForbidden,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := tc.client.Get(h.server.URL + tc.path)
			if err != nil {
				t.Fatalf("GET %s: %v", tc.path, err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("GET %s status = %d, want %d",
					tc.path, resp.StatusCode, tc.want)
			}
		})
	}

	// Admin updates viewer preferences and does not get self theme preview.
	prefsPath := fmt.Sprintf("/admin/users/%d/preferences", viewer.user.ID)
	prefsGet, err := h.authedClient().Get(h.server.URL + prefsPath)
	if err != nil {
		t.Fatalf("GET %s: %v", prefsPath, err)
	}
	prefsHTML := readBody(t, prefsGet)
	prefsGet.Body.Close()
	if strings.Contains(prefsHTML, "previewTheme(") ||
		strings.Contains(prefsHTML, `x-data="profilePreferences"`) {
		t.Fatalf("admin preferences page must not preview target theme")
	}

	badPrefs := url.Values{
		"csrf_token": {h.csrfToken()},
		"theme":      {"neon"},
		"ui_density": {repository.UIDensityCompact},
	}
	badResp, err := h.authedClient().PostForm(h.server.URL+prefsPath, badPrefs)
	if err != nil {
		t.Fatalf("POST invalid prefs: %v", err)
	}
	_, _ = io.Copy(io.Discard, badResp.Body)
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid prefs status = %d, want 422", badResp.StatusCode)
	}

	goodPrefs := url.Values{
		"csrf_token": {h.csrfToken()},
		"theme":      {repository.ThemeLight},
		"ui_density": {repository.UIDensityCompact},
	}
	goodResp, err := h.authedClient().PostForm(
		h.server.URL+prefsPath, goodPrefs,
	)
	if err != nil {
		t.Fatalf("POST valid prefs: %v", err)
	}
	_, _ = io.Copy(io.Discard, goodResp.Body)
	goodResp.Body.Close()
	if goodResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("valid prefs status = %d, want 303", goodResp.StatusCode)
	}
	updatedViewer, err := h.repo.Queries.GetUserByID(ctx, viewer.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updatedViewer.Theme != repository.ThemeLight ||
		updatedViewer.UiDensity != repository.UIDensityCompact {
		t.Fatalf("viewer prefs = (%s,%s), want (light,compact)",
			updatedViewer.Theme, updatedViewer.UiDensity)
	}

	// Admin creates a viewer-bounded token for viewer; exceeding role -> 422.
	tokensPath := fmt.Sprintf("/admin/users/%d/tokens", viewer.user.ID)
	tooHigh := url.Values{
		"csrf_token": {h.csrfToken()},
		"name":       {"too-high"},
		"scope":      {"global"},
		"role":       {"maintainer"},
	}
	hiResp, err := h.authedClient().PostForm(h.server.URL+tokensPath, tooHigh)
	if err != nil {
		t.Fatalf("POST high role token: %v", err)
	}
	_, _ = io.Copy(io.Discard, hiResp.Body)
	hiResp.Body.Close()
	if hiResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("excess role status = %d, want 422", hiResp.StatusCode)
	}

	createForm := url.Values{
		"csrf_token": {h.csrfToken()},
		"name":       {"viewer-ci"},
		"scope":      {"global"},
		"role":       {"viewer"},
	}
	createResp, err := h.authedClient().PostForm(
		h.server.URL+tokensPath, createForm,
	)
	if err != nil {
		t.Fatalf("POST viewer token: %v", err)
	}
	loc := createResp.Header.Get("Location")
	_, _ = io.Copy(io.Discard, createResp.Body)
	createResp.Body.Close()
	if createResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create viewer token status = %d, want 303",
			createResp.StatusCode)
	}
	if strings.Contains(loc, "ddp_") {
		t.Fatalf("redirect URL leaked plaintext token: %s", loc)
	}
	m := flashQueryRE.FindStringSubmatch(loc)
	if m == nil {
		t.Fatalf("missing flash param in redirect: %s", loc)
	}
	flashURL := h.server.URL + loc

	// Another admin session cannot consume the flash secret.
	foreignResp, err := otherAdmin.client.Get(flashURL)
	if err != nil {
		t.Fatalf("foreign GET flash: %v", err)
	}
	foreignBody := readBody(t, foreignResp)
	foreignResp.Body.Close()

	// Acting admin consumes the flash secret once with no-store/no-referrer.
	showResp, err := h.authedClient().Get(flashURL)
	if err != nil {
		t.Fatalf("admin GET flash: %v", err)
	}
	if cc := showResp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	if rp := showResp.Header.Get("Referrer-Policy"); rp != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", rp)
	}
	showBody := readBody(t, showResp)
	showResp.Body.Close()
	tokRE := regexp.MustCompile(`ddp_[A-Za-z0-9_-]{20,}`)
	plaintext := tokRE.FindString(showBody)
	if plaintext == "" {
		t.Fatalf("acting admin did not receive plaintext token once")
	}
	if strings.Contains(foreignBody, plaintext) ||
		strings.Contains(foreignBody, "Token created.") {
		t.Fatalf("foreign session saw plaintext token")
	}

	// Replaying the flash URL does not show the token again.
	replayResp, err := h.authedClient().Get(flashURL)
	if err != nil {
		t.Fatalf("replay GET flash: %v", err)
	}
	replayBody := readBody(t, replayResp)
	replayResp.Body.Close()
	if strings.Contains(replayBody, plaintext) ||
		strings.Contains(replayBody, "Token created.") {
		t.Fatalf("replayed flash URL revealed plaintext token")
	}

	// Token belongs to viewer in DB.
	viewerTokens, err := h.repo.Queries.ListApiTokensByUser(
		ctx, viewer.user.ID,
	)
	if err != nil || len(viewerTokens) != 1 {
		t.Fatalf("viewer tokens = %v, err = %v", viewerTokens, err)
	}
	viewerTokenID := viewerTokens[0].ID

	// Cross-user token scope/revoke via deployer path returns 404.
	crossScope := url.Values{
		"csrf_token": {h.csrfToken()},
		"scope":      {"global"},
		"role":       {"viewer"},
	}
	crossPath := fmt.Sprintf(
		"%s/admin/users/%d/tokens/%s/scope",
		h.server.URL, deployer.user.ID, viewerTokenID,
	)
	crossResp, err := h.authedClient().PostForm(crossPath, crossScope)
	if err != nil {
		t.Fatalf("cross-user scope: %v", err)
	}
	_, _ = io.Copy(io.Discard, crossResp.Body)
	crossResp.Body.Close()
	if crossResp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-user scope status = %d, want 404",
			crossResp.StatusCode)
	}

	crossRevPath := fmt.Sprintf(
		"%s/admin/users/%d/tokens/%s/revoke",
		h.server.URL, deployer.user.ID, viewerTokenID,
	)
	crossRevResp, err := h.authedClient().PostForm(
		crossRevPath, url.Values{"csrf_token": {h.csrfToken()}},
	)
	if err != nil {
		t.Fatalf("cross-user revoke: %v", err)
	}
	_, _ = io.Copy(io.Discard, crossRevResp.Body)
	crossRevResp.Body.Close()
	if crossRevResp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-user revoke status = %d, want 404",
			crossRevResp.StatusCode)
	}

	// Excessive role ceiling on web scope edit returns 422 and leaves grant.
	badScopeResp, err := h.authedClient().PostForm(
		fmt.Sprintf(
			"%s/admin/users/%d/tokens/%s/scope",
			h.server.URL, viewer.user.ID, viewerTokenID,
		),
		url.Values{
			"csrf_token": {h.csrfToken()},
			"scope":      {"global"},
			"role":       {"admin"},
		},
	)
	if err != nil {
		t.Fatalf("bad scope edit: %v", err)
	}
	_, _ = io.Copy(io.Discard, badScopeResp.Body)
	badScopeResp.Body.Close()
	if badScopeResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("excessive web scope status = %d, want 422",
			badScopeResp.StatusCode)
	}
	unchanged, err := h.repo.Queries.GetApiTokenByID(ctx, viewerTokenID)
	if err != nil || unchanged.Scope != "global" ||
		unchanged.TokenRole != "viewer" {
		t.Fatalf("viewer token mutated after 422: %+v err=%v", unchanged, err)
	}

	// Admin creates a deployer token, edits its scope via HTMX, and checks
	// persisted grant + HX-Redirect + audit log.
	depTokensPath := fmt.Sprintf(
		"%s/admin/users/%d/tokens", h.server.URL, deployer.user.ID,
	)
	depCreateResp, err := h.authedClient().PostForm(depTokensPath, url.Values{
		"csrf_token": {h.csrfToken()},
		"name":       {"deployer-ci"},
		"scope":      {"global"},
		"role":       {"deployer"},
	})
	if err != nil {
		t.Fatalf("create deployer token: %v", err)
	}
	_, _ = io.Copy(io.Discard, depCreateResp.Body)
	depCreateResp.Body.Close()
	if depCreateResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create deployer token status = %d, want 303",
			depCreateResp.StatusCode)
	}
	depTokens, err := h.repo.Queries.ListApiTokensByUser(
		ctx, deployer.user.ID,
	)
	if err != nil || len(depTokens) != 1 {
		t.Fatalf("deployer tokens = %v err = %v", depTokens, err)
	}
	depTokenID := depTokens[0].ID

	htmxScopeForm := url.Values{
		"csrf_token": {h.csrfToken()},
		"scope":      {"global"},
		"role":       {"viewer"},
	}
	htmxReq, _ := http.NewRequest(
		http.MethodPost,
		fmt.Sprintf("%s/%s/scope", depTokensPath, depTokenID),
		strings.NewReader(htmxScopeForm.Encode()),
	)
	htmxReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	htmxReq.Header.Set("HX-Request", "true")
	htmxResp, err := h.authedClient().Do(htmxReq)
	if err != nil {
		t.Fatalf("htmx scope edit: %v", err)
	}
	_, _ = io.Copy(io.Discard, htmxResp.Body)
	htmxResp.Body.Close()
	wantRedirect := fmt.Sprintf("/admin/users/%d/tokens", deployer.user.ID)
	if htmxResp.StatusCode != http.StatusOK ||
		htmxResp.Header.Get("HX-Redirect") != wantRedirect {
		t.Fatalf("htmx scope resp = %d HX-Redirect=%q, want 200 %q",
			htmxResp.StatusCode,
			htmxResp.Header.Get("HX-Redirect"),
			wantRedirect)
	}
	updatedDepTok, err := h.repo.Queries.GetApiTokenByID(ctx, depTokenID)
	if err != nil || updatedDepTok.Scope != "global" ||
		updatedDepTok.TokenRole != "viewer" {
		t.Fatalf("deployer token after scope edit = %+v err=%v",
			updatedDepTok, err)
	}

	// Admin revokes viewer's token cleanly via viewer's route.
	revPath := fmt.Sprintf(
		"%s/admin/users/%d/tokens/%s/revoke",
		h.server.URL, viewer.user.ID, viewerTokenID,
	)
	revResp, err := h.authedClient().PostForm(
		revPath, url.Values{"csrf_token": {h.csrfToken()}},
	)
	if err != nil {
		t.Fatalf("revoke viewer token: %v", err)
	}
	_, _ = io.Copy(io.Discard, revResp.Body)
	revResp.Body.Close()
	if revResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("revoke status = %d, want 303", revResp.StatusCode)
	}

	// Promoting deployer to admin after page load blocks subsequent create.
	if err := h.repo.Queries.UpdateUser(ctx, db.UpdateUserParams{
		ID: deployer.user.ID, Name: deployer.user.Name, Role: "admin",
	}); err != nil {
		t.Fatal(err)
	}
	promoResp, err := h.authedClient().PostForm(
		fmt.Sprintf("%s/admin/users/%d/tokens", h.server.URL, deployer.user.ID),
		url.Values{
			"csrf_token": {h.csrfToken()},
			"name":       {"after-promo"},
			"scope":      {"global"},
			"role":       {"viewer"},
		},
	)
	if err != nil {
		t.Fatalf("create after promotion: %v", err)
	}
	_, _ = io.Copy(io.Discard, promoResp.Body)
	promoResp.Body.Close()
	if promoResp.StatusCode != http.StatusForbidden {
		t.Fatalf("create after promotion status = %d, want 403",
			promoResp.StatusCode)
	}

	// Concurrent promotion regression: while a transaction holds the row
	// lock on maintainer, a promotion waits or fails, and once promoted
	// LockAdminTargetUser rejects with ErrAdminTargetForbidden.
	tx, err := h.repo.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.LockAdminTargetUser(
		ctx, h.repo.Queries.WithTx(tx), *h.sess.user, maintainer.user.ID,
	); err != nil {
		_ = tx.Rollback()
		t.Fatalf("LockAdminTargetUser: %v", err)
	}
	promoDone := make(chan error, 1)
	go func() {
		promoDone <- h.repo.Queries.UpdateUser(ctx, db.UpdateUserParams{
			ID: maintainer.user.ID, Name: maintainer.user.Name, Role: "admin",
		})
	}()
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit lock tx: %v", err)
	}
	if err := <-promoDone; err != nil {
		t.Fatalf("concurrent promotion: %v", err)
	}
	afterTx, err := h.repo.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = afterTx.Rollback() }()
	if _, err := repository.LockAdminTargetUser(
		ctx,
		h.repo.Queries.WithTx(afterTx),
		*h.sess.user,
		maintainer.user.ID,
	); err != repository.ErrAdminTargetForbidden {
		t.Fatalf("LockAdminTargetUser after promotion = %v, want forbidden",
			err)
	}

	// Verify audit rows attribute actions to acting admin, include
	// target_user_id (and token_id for token ops), and omit plaintext.
	rows, err := h.repo.DB.QueryContext(
		ctx,
		`SELECT user_id, action, details FROM audit_log
		 WHERE action IN (
		   'update_admin_user_preferences',
		   'create_admin_user_token',
		   'update_admin_user_token_scope',
		   'revoke_admin_user_token'
		 )`,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	seen := map[string]bool{}
	for rows.Next() {
		var uid int64
		var action, details string
		if err := rows.Scan(&uid, &action, &details); err != nil {
			t.Fatal(err)
		}
		if uid != h.sess.user.ID {
			t.Fatalf(
				"audit %s user_id = %d, want %d",
				action, uid, h.sess.user.ID,
			)
		}
		if plaintext != "" && strings.Contains(details, plaintext) {
			t.Fatalf("audit %s leaked plaintext token", action)
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(details), &parsed); err != nil {
			t.Fatalf("audit details JSON: %v", err)
		}
		gotTarget := int64(parsed["target_user_id"].(float64))
		switch action {
		case "update_admin_user_token_scope":
			if gotTarget != deployer.user.ID ||
				parsed["token_id"] != depTokenID {
				t.Fatalf("audit %s got target=%d token=%v, want %d %s",
					action, gotTarget, parsed["token_id"],
					deployer.user.ID, depTokenID)
			}
		case "create_admin_user_token":
			if gotTarget != viewer.user.ID &&
				gotTarget != deployer.user.ID {
				t.Fatalf("audit %s unexpected target_user_id=%d",
					action, gotTarget)
			}
		default:
			if gotTarget != viewer.user.ID {
				t.Fatalf("audit %s target_user_id = %d, want %d",
					action, gotTarget, viewer.user.ID)
			}
			if action != "update_admin_user_preferences" &&
				parsed["token_id"] != viewerTokenID {
				t.Fatalf("audit %s token_id = %v, want %s",
					action, parsed["token_id"], viewerTokenID)
			}
		}
		seen[action] = true
	}
	for _, want := range []string{
		"update_admin_user_preferences",
		"create_admin_user_token",
		"update_admin_user_token_scope",
		"revoke_admin_user_token",
	} {
		if !seen[want] {
			t.Fatalf("missing audit action %s", want)
		}
	}
}
