package audit

import (
	"durpdeploy/internal/testutil"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
)

func TestRolloutAuditRequiresCommittedTarget(t *testing.T) {
	conn, err := migrate.Run(":memory:?_pragma=foreign_keys(1)")
	require.NoError(t, err)
	defer testutil.Close(t, conn)
	router := chi.NewRouter()
	router.Use(Middleware(repository.New(conn)))
	router.Post("/projects/{id}/rollouts/{rolloutId}/resume",
		func(w http.ResponseWriter, _ *http.Request) {
			// A project permission denial can return an HTMX toast.
			w.WriteHeader(http.StatusOK)
		})
	router.Post("/api/v1/projects/{id}/rollouts/{rolloutId}/pause",
		func(w http.ResponseWriter, r *http.Request) {
			SetRolloutTarget(r, 11, 42)
			// An operator handoff can hide the detail after a committed pause.
			w.WriteHeader(http.StatusNotFound)
		})
	for _, path := range []string{
		"/projects/11/rollouts/42/resume",
		"/api/v1/projects/11/rollouts/42/pause",
	} {
		router.ServeHTTP(httptest.NewRecorder(),
			httptest.NewRequest(http.MethodPost, path, nil))
	}
	var count, id int
	var action string
	require.NoError(t, conn.QueryRow(
		"SELECT COUNT(*), MAX(entity_id), MAX(action) FROM audit_log",
	).Scan(&count, &id, &action))
	require.Equal(t, 1, count)
	require.Equal(t, 42, id)
	require.Equal(t, "pause_release_rollout", action)
}

func TestReleaseDeleteAuditUsesReleaseID(t *testing.T) {
	conn, err := migrate.Run(":memory:?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Close(t, conn)
	repo := repository.New(conn)
	for _, path := range []string{
		"/projects/{id}/releases/{releaseId}",
		"/api/v1/projects/{id}/releases/{relId}",
	} {
		t.Run(path, func(t *testing.T) {
			router := chi.NewRouter()
			router.Use(Middleware(repo))
			router.Delete(path, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})
			url := "/projects/11/releases/42"
			if strings.HasPrefix(path, "/api/") {
				url = "/api/v1" + url
			}
			router.ServeHTTP(httptest.NewRecorder(),
				httptest.NewRequest(http.MethodDelete, url, nil))
			var entityType string
			var entityID int64
			if err := conn.QueryRow(`SELECT entity_type, entity_id
FROM audit_log WHERE action = 'delete_release' ORDER BY id DESC LIMIT 1`).
				Scan(&entityType, &entityID); err != nil {
				t.Fatal(err)
			}
			if entityType != "release" || entityID != 42 {
				t.Fatalf("audit entity=%s/%d", entityType, entityID)
			}
		})
	}
}
