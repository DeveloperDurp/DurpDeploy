package handler_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
)

const (
	sqlDropProjects = "PRAGMA foreign_keys = OFF; DROP TABLE projects;"
	sqlDropEnvs     = "DROP TABLE argocd_package_configs;"
	sqlUnscopedUniq = `CREATE UNIQUE INDEX test_vars_unscoped
		ON variables(project_id, name) WHERE environment_id IS NULL;`
)

func TestVariableFormErrors_HandleLookupFailures(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		method     string
		duplicate  bool
		scoped     bool
		fault      string // "missing", "drop_projects", "drop_envs"
		wantStatus int
	}{
		{
			name:       "create_empty_missing_project_404",
			method:     http.MethodPost,
			fault:      "missing",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "create_empty_project_error_500",
			method:     http.MethodPost,
			fault:      "drop_projects",
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "create_empty_environments_error_500",
			method:     http.MethodPost,
			fault:      "drop_envs",
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "create_duplicate_project_error_500",
			method:     http.MethodPost,
			duplicate:  true,
			fault:      "drop_projects",
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "create_duplicate_environments_error_500",
			method:     http.MethodPost,
			duplicate:  true,
			scoped:     true,
			fault:      "drop_envs",
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "update_empty_missing_project_404",
			method:     http.MethodPut,
			fault:      "missing",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "update_empty_project_error_500",
			method:     http.MethodPut,
			fault:      "drop_projects",
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "update_empty_environments_error_500",
			method:     http.MethodPut,
			fault:      "drop_envs",
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "update_duplicate_project_error_500",
			method:     http.MethodPut,
			duplicate:  true,
			fault:      "drop_projects",
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "update_duplicate_environments_error_500",
			method:     http.MethodPut,
			duplicate:  true,
			scoped:     true,
			fault:      "drop_envs",
			wantStatus: http.StatusInternalServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := repository.New(newHandlerDatabase(t))
			ctx := t.Context()
			proj, err := repo.Queries.CreateProject(
				ctx, db.CreateProjectParams{Name: tc.name},
			)
			if err != nil {
				t.Fatalf("create project: %v", err)
			}

			var scope sql.NullInt64
			form := url.Values{"name": {""}}
			if tc.scoped {
				env, err := repo.Queries.CreateEnvironment(
					ctx, db.CreateEnvironmentParams{Name: tc.name + "-env"},
				)
				if err != nil {
					t.Fatalf("create env: %v", err)
				}
				scope = sql.NullInt64{Int64: env.ID, Valid: true}
				form.Set("environment_id", strconv.FormatInt(env.ID, 10))
			}

			var targetVarID int64
			if tc.duplicate {
				form.Set("name", "A")
				if _, err := repo.CreateVariable(ctx, db.CreateVariableParams{
					ProjectID: proj.ID, Name: "A", EnvironmentID: scope,
				}); err != nil {
					t.Fatalf("create existing var: %v", err)
				}
				if !tc.scoped {
					execSQL(t, repo, sqlUnscopedUniq)
				}
			}
			if tc.method == http.MethodPut {
				v, err := repo.CreateVariable(ctx, db.CreateVariableParams{
					ProjectID: proj.ID, Name: "B", EnvironmentID: scope,
				})
				if err != nil {
					t.Fatalf("create target var: %v", err)
				}
				targetVarID = v.ID
			}

			switch tc.fault {
			case "missing":
				execSQL(
					t,
					repo,
					fmt.Sprintf(
						"PRAGMA foreign_keys = OFF; DELETE FROM projects WHERE id = %d;",
						proj.ID,
					),
				)
			case "drop_projects":
				execSQL(t, repo, sqlDropProjects)
			case "drop_envs":
				execSQL(t, repo, sqlDropEnvs)
			}

			vh := handler.NewVariableHandler(repo)
			path := fmt.Sprintf("/projects/%d/variables", proj.ID)
			fn := vh.CreateVariable
			if tc.method == http.MethodPut {
				path = fmt.Sprintf("%s/%d", path, targetVarID)
				fn = vh.UpdateVariable
			}

			req := httptest.NewRequest(
				tc.method, path, strings.NewReader(form.Encode()),
			)
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("id", strconv.FormatInt(proj.ID, 10))
			if targetVarID > 0 {
				rctx.URLParams.Add("varId", strconv.FormatInt(targetVarID, 10))
			}
			req = req.WithContext(
				context.WithValue(req.Context(), chi.RouteCtxKey, rctx),
			)
			rec := httptest.NewRecorder()
			fn(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf(
					"status = %d, want %d; body = %s",
					rec.Code, tc.wantStatus, rec.Body.String(),
				)
			}
		})
	}
}

func execSQL(t *testing.T, repo *repository.Repository, query string) {
	t.Helper()
	if _, err := repo.DB.ExecContext(t.Context(), query); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}
