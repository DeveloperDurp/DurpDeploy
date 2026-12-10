package auth_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
)

func TestMintApiToken_Format(t *testing.T) {
	full, prefix, hash, err := auth.MintApiToken()
	if err != nil {
		t.Fatalf("mint api token: %v", err)
	}
	if !strings.HasPrefix(full, "ddp_pat_") {
		t.Fatalf("full token %q does not start with ddp_pat_", full)
	}
	if len(full) != 72 {
		t.Fatalf("expected full token length 72, got %d", len(full))
	}
	if len(prefix) != 12 {
		t.Fatalf("expected prefix length 12, got %d", len(prefix))
	}
	if prefix != full[:12] {
		t.Fatalf("prefix %q != full[:12] %q", prefix, full[:12])
	}
	if len(hash) != 64 {
		t.Fatalf("expected hash length 64, got %d", len(hash))
	}
	if auth.HashApiToken(full) != hash {
		t.Fatal("minted token hash changed during parsing")
	}
}

func TestMintApiToken_DifferentCallsDiffer(t *testing.T) {
	full1, _, _, err := auth.MintApiToken()
	if err != nil {
		t.Fatalf("first mint: %v", err)
	}
	full2, _, _, err := auth.MintApiToken()
	if err != nil {
		t.Fatalf("second mint: %v", err)
	}
	if full1 == full2 {
		t.Fatal("two minted tokens are identical")
	}
}

func TestApiTokenMiddleware_NoHeader(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})

	mw := auth.ApiTokenMiddleware(nil)
	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	rec := httptest.NewRecorder()

	mw(next).ServeHTTP(rec, req)

	if called {
		t.Fatal(
			"next handler should not be called without Authorization header",
		)
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestWriteBlockMiddleware_ViewerBlocked(t *testing.T) {
	tests := []struct {
		method string
		block  bool
	}{
		{http.MethodGet, false},
		{http.MethodHead, false},
		{http.MethodPost, true},
		{http.MethodPut, true},
		{http.MethodPatch, true},
		{http.MethodDelete, true},
	}

	viewer := &db.User{
		ID:    1,
		Email: "viewer@example.com",
		Name:  "Viewer",
		Role:  "viewer",
	}
	admin := &db.User{
		ID:    2,
		Email: "admin@example.com",
		Name:  "Admin",
		Role:  "admin",
	}

	for _, tc := range tests {
		t.Run(tc.method+"_viewer", func(t *testing.T) {
			called := false
			next := http.HandlerFunc(
				func(w http.ResponseWriter, r *http.Request) {
					called = true
				},
			)

			req := httptest.NewRequest(tc.method, "/api/test", nil)
			req = auth.SetUser(req, viewer)
			rec := httptest.NewRecorder()

			auth.WriteBlockMiddleware()(next).ServeHTTP(rec, req)

			if tc.block {
				assertViewerWriteBlocked(t, rec, called)
			} else {
				if !called {
					t.Fatal("next handler should be called for viewer read")
				}
			}
		})
	}

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		t.Run(method+"_admin", func(t *testing.T) {
			called := false
			next := http.HandlerFunc(
				func(w http.ResponseWriter, r *http.Request) {
					called = true
				},
			)

			req := httptest.NewRequest(method, "/api/test", nil)
			req = auth.SetUser(req, admin)
			rec := httptest.NewRecorder()

			auth.WriteBlockMiddleware()(next).ServeHTTP(rec, req)

			if !called {
				t.Fatal("next handler should be called for admin write")
			}
		})
	}
}

func assertViewerWriteBlocked(
	t *testing.T,
	rec *httptest.ResponseRecorder,
	called bool,
) {
	t.Helper()
	if called {
		t.Fatal(
			"next handler should not be called for viewer write",
		)
	}
	if rec.Code != http.StatusForbidden {
		t.Fatalf(
			"status = %d, want %d",
			rec.Code,
			http.StatusForbidden,
		)
	}
	body, _ := io.ReadAll(rec.Body)
	if !strings.Contains(
		string(body),
		"viewers cannot perform write operations",
	) {
		t.Fatalf("body = %q, want viewer block message", body)
	}
}
