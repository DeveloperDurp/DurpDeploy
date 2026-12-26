package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/testutil/sqlitefixture"
	"github.com/go-chi/chi/v5"
)

func TestServeProjectAccessReturnsJSONOnAPIRoutes(t *testing.T) {
	conn := sqlitefixture.Memory(t)
	repo := repository.New(conn)

	r := chi.NewRouter()
	r.Route("/api/v1/projects/{id}", func(r chi.Router) {
		r.Use(requireProjectAccess(repo, http.StatusForbidden))
		r.Get("/check", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
	})

	t.Run("missing user returns 401 JSON", func(t *testing.T) {
		req := httptest.NewRequest(
			http.MethodGet, "/api/v1/projects/1/check", nil,
		)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
		assertJSONError(t, rec)
	})

	t.Run("invalid project id returns 400 JSON", func(t *testing.T) {
		req := httptest.NewRequest(
			http.MethodGet, "/api/v1/projects/abc/check", nil,
		)
		req = SetUser(req, &db.User{ID: 1, Role: "admin"})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		assertJSONError(t, rec)
	})

	t.Run("missing project as non-admin returns 404 JSON", func(t *testing.T) {
		req := httptest.NewRequest(
			http.MethodGet, "/api/v1/projects/999/check", nil,
		)
		req = SetUser(req, &db.User{ID: 2, Role: "deployer"})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
		assertJSONError(t, rec)
	})

	t.Run("not-found masked route hides project existence", func(t *testing.T) {
		proj, err := repo.Queries.CreateProject(
			t.Context(), db.CreateProjectParams{Name: "hidden"},
		)
		if err != nil {
			t.Fatal(err)
		}
		masked := chi.NewRouter()
		masked.Route("/api/v1/projects/{id}", func(r chi.Router) {
			r.Use(requireProjectAccess(repo, http.StatusNotFound))
			r.Delete(
				"/runbooks/1",
				func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNoContent)
				},
			)
		})
		do := func(path string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodDelete, path, nil)
			req = SetUser(req, &db.User{ID: 2, Role: "deployer"})
			rec := httptest.NewRecorder()
			masked.ServeHTTP(rec, req)
			return rec
		}
		missing := do("/api/v1/projects/999/runbooks/1")
		denied := do(
			"/api/v1/projects/" + strconv.FormatInt(
				proj.ID,
				10,
			) + "/runbooks/1",
		)
		if missing.Code != http.StatusNotFound ||
			denied.Code != http.StatusNotFound {
			t.Fatalf("codes missing=%d denied=%d, want 404",
				missing.Code, denied.Code)
		}
		if missing.Body.String() != denied.Body.String() {
			t.Fatalf("oracle body mismatch: missing=%q denied=%q",
				missing.Body.String(), denied.Body.String())
		}
	})
}

func assertJSONError(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(
		ct, "application/json",
	) {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid JSON body %q: %v", rec.Body.String(), err)
	}
	if _, ok := payload["error"]; !ok {
		t.Fatalf("missing error key in JSON body %q", rec.Body.String())
	}
}
