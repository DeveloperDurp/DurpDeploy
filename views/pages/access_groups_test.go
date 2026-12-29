package pages

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
)

func TestAccessGroupsPageViewerRendersSingleDocumentWithoutTable(t *testing.T) {
	groups := []db.ListAccessGroupsRow{
		{ID: 7, Name: "payments-team", Description: "Payments"},
	}

	req := httptest.NewRequest(http.MethodGet, "/admin/access-groups", nil)
	req = auth.SetUser(req, &db.User{Role: "viewer"})
	var viewerBuf bytes.Buffer
	if err := AccessGroupsPage(
		groups,
		"",
		req.URL.Path,
	).Render(req.Context(), &viewerBuf); err != nil {
		t.Fatal(err)
	}
	viewerHTML := viewerBuf.String()
	lower := strings.ToLower(viewerHTML)
	if got := strings.Count(lower, "<!doctype html>"); got != 1 {
		t.Fatalf("viewer <!doctype html> count = %d, want 1", got)
	}
	if !strings.Contains(viewerHTML, "manage access groups") {
		t.Fatalf("viewer forbidden message missing: %s", viewerHTML)
	}
	if strings.Contains(viewerHTML, "<table") ||
		strings.Contains(viewerHTML, "payments-team") {
		t.Fatalf("viewer rendered access-groups table: %s", viewerHTML)
	}

	adminReq := httptest.NewRequest(http.MethodGet, "/admin/access-groups", nil)
	adminReq = auth.SetUser(adminReq, &db.User{Role: "admin"})
	var adminBuf bytes.Buffer
	if err := AccessGroupsPage(
		groups,
		"",
		adminReq.URL.Path,
	).Render(adminReq.Context(), &adminBuf); err != nil {
		t.Fatal(err)
	}
	adminHTML := adminBuf.String()
	if got := strings.Count(
		strings.ToLower(adminHTML),
		"<!doctype html>",
	); got != 1 {
		t.Fatalf("admin <!doctype html> count = %d, want 1", got)
	}
	if !strings.Contains(adminHTML, "Create Access Group") ||
		!strings.Contains(adminHTML, "payments-team") {
		t.Fatalf("admin page missing form or table: %s", adminHTML)
	}
}

func TestStatusBadgeClassCleanupUnconfirmed(t *testing.T) {
	if got := statusBadgeClass("cleanup_unconfirmed"); got != "badge-error" {
		t.Fatalf("statusBadgeClass(cleanup_unconfirmed) = %q, want badge-error",
			got)
	}

	var buf bytes.Buffer
	err := StatusBadge(
		db.Deployment{Status: "cleanup_unconfirmed"},
	).Render(t.Context(), &buf)
	if err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if !strings.Contains(got, "badge-error") ||
		!strings.Contains(got, "cleanup unconfirmed") {
		t.Fatalf("StatusBadge(cleanup_unconfirmed) = %q", got)
	}
}
