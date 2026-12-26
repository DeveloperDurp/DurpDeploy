//go:build e2e

package api_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/repository"
)

func TestAdminUserPreferencesAndTokensAPI_E2E(t *testing.T) {
	f := newProjectGroupsE2E(t)
	project := seedProject(t, f.h.repo)

	admin := seedAPIUser(t, f.h.repo, "uadmin@example.test", "admin")
	_, adminToken := seedAPIToken(t, f.h.repo, admin.ID)
	otherAdmin := seedAPIUser(t, f.h.repo, "oadmin@example.test", "admin")
	viewer := seedAPIUser(t, f.h.repo, "uviewer@example.test", "viewer")
	deployer := seedAPIUser(t, f.h.repo, "udeployer@example.test", "deployer")
	maint := seedAPIUser(t, f.h.repo, "umaint@example.test", "maintainer")
	_, viewerToken := seedAPIToken(t, f.h.repo, viewer.ID)

	// Mint a global admin token with an explicit role ceiling, a scoped
	// admin token, and an execute-only admin token; all must be rejected
	// across GET/PUT/POST/PATCH/DELETE on the new admin user routes.
	f.token = adminToken
	var ceilingResp, scopedResp, execResp struct {
		ID string `json:"id"`
	}
	decodeLifecycleTest(
		t,
		f.api(t, "POST", "/api/v1/tokens", map[string]any{
			"name":  "admin-ceiling",
			"scope": "global",
			"role":  "admin",
		}, 201),
		&ceilingResp,
	)
	decodeLifecycleTest(
		t,
		f.api(t, "POST", "/api/v1/tokens", map[string]any{
			"name":        "admin-scoped",
			"scope":       "scoped",
			"role":        "admin",
			"project_ids": []int64{project.ID},
		}, 201),
		&scopedResp,
	)
	decodeLifecycleTest(
		t,
		f.api(t, "POST", "/api/v1/tokens", map[string]any{
			"name":       "admin-exec",
			"scope":      "execute",
			"expires_at": time.Now().Add(time.Hour).Unix(),
			"execute": map[string]any{
				"coverage":       "global",
				"allow_projects": true,
			},
		}, 201),
		&execResp,
	)

	// Ceiling-restricted, scoped, and execute-only admin tokens are rejected.
	for _, tok := range []string{ceilingResp.ID, scopedResp.ID, execResp.ID} {
		f.token = tok
		f.api(t, "GET", fmt.Sprintf("/api/v1/admin/users/%d/preferences",
			viewer.ID), nil, 403)
		f.api(t, "PUT", fmt.Sprintf("/api/v1/admin/users/%d/preferences",
			viewer.ID), map[string]string{"theme": "light"}, 403)
		f.api(t, "GET", fmt.Sprintf("/api/v1/admin/users/%d/tokens",
			viewer.ID), nil, 403)
		f.api(t, "POST", fmt.Sprintf("/api/v1/admin/users/%d/tokens",
			viewer.ID), map[string]any{"name": "blocked"}, 403)
		f.api(t, "PATCH", fmt.Sprintf(
			"/api/v1/admin/users/%d/tokens/fake-id", viewer.ID,
		), map[string]any{"scope": "global", "role": "viewer"}, 403)
		f.api(t, "DELETE", fmt.Sprintf(
			"/api/v1/admin/users/%d/tokens/fake-id", viewer.ID,
		), nil, 403)
	}

	// Non-admin caller receives 403.
	f.token = viewerToken
	f.api(t, "GET", fmt.Sprintf("/api/v1/admin/users/%d/preferences",
		deployer.ID), nil, 403)
	f.api(t, "POST", fmt.Sprintf("/api/v1/admin/users/%d/tokens",
		deployer.ID), map[string]any{"name": "blocked"}, 403)

	// Unrestricted admin token checks guards.
	f.token = adminToken
	f.api(t, "GET", fmt.Sprintf("/api/v1/admin/users/%d/preferences",
		admin.ID), nil, 403)
	f.api(t, "GET", fmt.Sprintf("/api/v1/admin/users/%d/tokens",
		admin.ID), nil, 403)
	f.api(t, "GET", fmt.Sprintf("/api/v1/admin/users/%d/preferences",
		otherAdmin.ID), nil, 403)
	f.api(t, "GET", fmt.Sprintf("/api/v1/admin/users/%d/tokens",
		otherAdmin.ID), nil, 403)
	f.api(t, "GET", "/api/v1/admin/users/999999/preferences", nil, 404)
	f.api(t, "GET", "/api/v1/admin/users/999999/tokens", nil, 404)

	// Preferences GET/PUT + 422 validation.
	var prefs repository.UserPreferences
	decodeLifecycleTest(
		t,
		f.api(t, "GET", fmt.Sprintf("/api/v1/admin/users/%d/preferences",
			viewer.ID), nil, 200),
		&prefs,
	)
	if prefs.Theme != "mocha" || prefs.UIDensity != "relaxed" {
		t.Fatalf("unexpected default prefs: %+v", prefs)
	}
	f.api(t, "PUT", fmt.Sprintf("/api/v1/admin/users/%d/preferences",
		viewer.ID), map[string]string{"theme": "bad"}, 422)
	decodeLifecycleTest(
		t,
		f.api(t, "PUT", fmt.Sprintf("/api/v1/admin/users/%d/preferences",
			viewer.ID), map[string]string{
			"theme": "light", "ui_density": "compact",
		}, 200),
		&prefs,
	)
	if prefs.Theme != "light" || prefs.UIDensity != "compact" {
		t.Fatalf("unexpected updated prefs: %+v", prefs)
	}

	// Token create bounded by target permissions (deployer, viewer, maint).
	f.api(t, "POST", fmt.Sprintf("/api/v1/admin/users/%d/tokens",
		viewer.ID), map[string]any{
		"name": "exceed", "scope": "global", "role": "deployer",
	}, 422)

	var created struct {
		ID      string `json:"id"`
		TokenID string `json:"token_id"`
		Scope   string `json:"scope"`
		Role    string `json:"role"`
	}
	decodeLifecycleTest(
		t,
		f.api(t, "POST", fmt.Sprintf("/api/v1/admin/users/%d/tokens",
			deployer.ID), map[string]any{
			"name": "dep-tok", "scope": "global", "role": "deployer",
		}, 201),
		&created,
	)
	if created.TokenID == "" || !strings.HasPrefix(created.ID, "ddp_") {
		t.Fatalf("unexpected created token response: %+v", created)
	}

	// List tokens for deployer returns the created token.
	var list struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
		Total int64 `json:"total"`
	}
	decodeLifecycleTest(
		t,
		f.api(t, "GET", fmt.Sprintf("/api/v1/admin/users/%d/tokens",
			deployer.ID), nil, 200),
		&list,
	)
	if list.Total != 1 || len(list.Items) != 1 ||
		list.Items[0].ID != created.TokenID {
		t.Fatalf("unexpected token list: %+v", list)
	}

	// Cross-user PATCH/DELETE returns 404 and leaves token unchanged.
	f.api(t, "PATCH", fmt.Sprintf("/api/v1/admin/users/%d/tokens/%s",
		maint.ID, created.TokenID), map[string]any{
		"scope": "global", "role": "viewer",
	}, 404)
	f.api(t, "DELETE", fmt.Sprintf("/api/v1/admin/users/%d/tokens/%s",
		maint.ID, created.TokenID), nil, 404)

	// Excessive role ceiling on PATCH returns 422 and leaves grant unchanged.
	f.api(t, "PATCH", fmt.Sprintf("/api/v1/admin/users/%d/tokens/%s",
		deployer.ID, created.TokenID), map[string]any{
		"scope": "global", "role": "admin",
	}, 422)
	afterBadPatch, err := f.h.repo.Queries.GetApiTokenByID(
		t.Context(), created.TokenID,
	)
	if err != nil || afterBadPatch.Scope != "global" ||
		afterBadPatch.TokenRole != "deployer" {
		t.Fatalf("deployer token mutated after 422: %+v err=%v",
			afterBadPatch, err)
	}

	// PATCH valid scope update succeeds; DELETE revokes.
	f.api(t, "PATCH", fmt.Sprintf("/api/v1/admin/users/%d/tokens/%s",
		deployer.ID, created.TokenID), map[string]any{
		"scope": "global", "role": "viewer",
	}, 200)
	f.api(t, "DELETE", fmt.Sprintf("/api/v1/admin/users/%d/tokens/%s",
		deployer.ID, created.TokenID), nil, 204)

	// Audit log attributes mutations to admin with target_user_id and
	// never leaks token plaintext.
	rows, err := f.h.repo.DB.QueryContext(
		t.Context(),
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
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var uid int64
		var action, details string
		if err := rows.Scan(&uid, &action, &details); err != nil {
			t.Fatal(err)
		}
		if uid != admin.ID {
			t.Fatalf("audit %s user_id = %d, want %d", action, uid, admin.ID)
		}
		if strings.Contains(details, created.ID) {
			t.Fatalf("audit %s leaked plaintext token", action)
		}
		var parsed map[string]any
		if err := json.Unmarshal([]byte(details), &parsed); err != nil {
			t.Fatalf("bad audit json: %v", err)
		}
		if parsed["target_user_id"] == nil {
			t.Fatalf("audit %s missing target_user_id: %s", action, details)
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
