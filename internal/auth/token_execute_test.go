package auth_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
)

func seedExecuteAuthTestRepo(
	t *testing.T,
) (*repository.Repository, db.User, db.Project, db.Environment, db.Runbook, db.RunbookVersion) {
	t.Helper()
	conn, err := migrate.Run(t.TempDir() + "/auth-exec.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	repo := repository.New(conn)
	ctx := t.Context()

	user, err := repo.Queries.CreateUser(ctx, db.CreateUserParams{
		Email:        "exec-auth@example.test",
		PasswordHash: "hash",
		Name:         "Exec Owner",
		Role:         "admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	project, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "Exec Project",
	})
	if err != nil {
		t.Fatal(err)
	}
	env, err := repo.Queries.CreateEnvironment(ctx, db.CreateEnvironmentParams{
		Name: "Exec Env",
	})
	if err != nil {
		t.Fatal(err)
	}
	rb, ver, err := repo.SaveRunbook(ctx, repository.RunbookSave{
		ProjectID: project.ID,
		Name:      "Diag",
		StepsJSON: `[{"name":"check","script_body":"echo ok","interpreter":"bash","execution_target":"local","container_image":"bash:5.2"}]`,
	})
	if err != nil {
		t.Fatal(err)
	}
	return repo, user, project, env, rb, ver
}

func mintExecuteToken(
	t *testing.T,
	repo *repository.Repository,
	user db.User,
	id string,
	scope repository.TokenScope,
) string {
	t.Helper()
	grant, err := repo.ValidateTokenMint(t.Context(), user, scope)
	if err != nil {
		t.Fatalf("validate token mint: %v", err)
	}
	full, prefix, hash, err := auth.MintApiToken()
	if err != nil {
		t.Fatal(err)
	}
	err = repo.WithTx(t.Context(), func(q *db.Queries) error {
		_, err := repository.CreateTokenWithScope(
			t.Context(),
			q,
			db.CreateApiTokenParams{
				ID:          id,
				UserID:      user.ID,
				Name:        id,
				TokenPrefix: prefix,
				TokenHash:   hash,
			},
			grant,
		)
		return err
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	return full
}

func TestExecuteToken_RoutePolicyAndFailClosedRole(t *testing.T) {
	repo, user, project, env, rb, ver := seedExecuteAuthTestRepo(t)
	exp := time.Now().Add(time.Hour).Unix()

	pinnedToken := mintExecuteToken(
		t,
		repo,
		user,
		"tok-pinned",
		repository.TokenScope{
			Scope:     repository.TokenScopeExecute,
			ExpiresAt: &exp,
			Execute: &repository.TokenExecutePolicy{
				Coverage:      repository.ExecuteCoveragePinned,
				AllowRunbooks: true,
				RunbookGrants: []repository.TokenRunbookGrant{{
					ProjectID:     project.ID,
					EnvironmentID: env.ID,
					RunbookID:     rb.ID,
					VersionID:     ver.ID,
				}},
			},
		},
	)
	projToken := mintExecuteToken(
		t,
		repo,
		user,
		"tok-proj",
		repository.TokenScope{
			Scope:      repository.TokenScopeExecute,
			ProjectIDs: []int64{project.ID},
			ExpiresAt:  &exp,
			Execute: &repository.TokenExecutePolicy{
				Coverage:      repository.ExecuteCoverageScoped,
				AllowProjects: true,
			},
		},
	)

	okHandler := func(w http.ResponseWriter, r *http.Request) {
		if auth.RoleFromContext(r.Context()) != "" {
			t.Errorf(
				"execute token leaked role %q",
				auth.RoleFromContext(r.Context()),
			)
		}
		if auth.CanAuthor(r.Context()) || auth.CanDeploy(r.Context()) {
			t.Errorf("execute token passed ordinary CanAuthor/CanDeploy")
		}
		w.WriteHeader(http.StatusNoContent)
	}
	r := chi.NewRouter()
	r.Route("/api/v1", func(ar chi.Router) {
		ar.Use(auth.ApiTokenMiddleware(repo))
		ar.Use(auth.TokenScopeMiddleware())
		ar.Use(auth.WriteBlockMiddleware())
		ar.Get("/execute-grants", okHandler)
		ar.Get("/execute-grants/projects/{id}/releases", okHandler)
		ar.Get("/execute-grants/projects/{id}/runbooks", okHandler)
		ar.Post("/projects/{id}/runbooks/{runbookId}/executions", okHandler)
		ar.Post(
			"/projects/{id}/runbook-executions/{executionId}/cancel",
			okHandler,
		)
		ar.Post(
			"/projects/{id}/runbook-executions/{executionId}/retry",
			okHandler,
		)
		ar.Post(
			"/projects/{id}/runbook-executions/{executionId}/approve",
			okHandler,
		)
		ar.Post("/projects/{id}/deployments", okHandler)
		ar.Get("/deployments/{id}", okHandler)
		ar.Post("/deployments/{id}/cancel", okHandler)
		ar.Post("/deployments/{id}/retry", okHandler)
		ar.Post("/deployments/{id}/redeploy", okHandler)
		ar.Post("/deployments/{id}/approve", okHandler)
		ar.Post("/deployments/{id}/rollback", okHandler)
		ar.Get("/projects/{id}/steps", okHandler)
		ar.Get("/projects/{id}/variables", okHandler)
		ar.Get("/projects/{id}/releases", okHandler)
		ar.Get("/projects/{id}/runbooks", okHandler)
		ar.Post("/tokens", okHandler)
		ar.Post("/lint", okHandler)
		ar.With(auth.RequireRole("admin")).Get("/admin/users", okHandler)
	})

	cases := []struct {
		name   string
		token  string
		method string
		path   string
		want   int
	}{
		{"pinned grants", pinnedToken, "GET", "/api/v1/execute-grants", 204},
		{
			"pinned runbook exec",
			pinnedToken,
			"POST",
			"/api/v1/projects/1/runbooks/1/executions",
			204,
		},
		{
			"pinned runbook cancel",
			pinnedToken,
			"POST",
			"/api/v1/projects/1/runbook-executions/1/cancel",
			204,
		},
		{
			"pinned runbook retry",
			pinnedToken,
			"POST",
			"/api/v1/projects/1/runbook-executions/1/retry",
			204,
		},
		{
			"pinned runbook approve denied",
			pinnedToken,
			"POST",
			"/api/v1/projects/1/runbook-executions/1/approve",
			403,
		},
		{
			"pinned deployment denied",
			pinnedToken,
			"POST",
			"/api/v1/projects/1/deployments",
			403,
		},
		{
			"pinned backing dep denied",
			pinnedToken,
			"GET",
			"/api/v1/deployments/1",
			403,
		},
		{
			"pinned steps denied",
			pinnedToken,
			"GET",
			"/api/v1/projects/1/steps",
			403,
		},
		{
			"pinned vars denied",
			pinnedToken,
			"GET",
			"/api/v1/projects/1/variables",
			403,
		},
		{
			"pinned runbooks def denied",
			pinnedToken,
			"GET",
			"/api/v1/projects/1/runbooks",
			403,
		},
		{"pinned tokens denied", pinnedToken, "POST", "/api/v1/tokens", 403},
		{"pinned lint denied", pinnedToken, "POST", "/api/v1/lint", 403},
		{"pinned admin denied", pinnedToken, "GET", "/api/v1/admin/users", 403},
		{
			"proj deploy allowed",
			projToken,
			"POST",
			"/api/v1/projects/1/deployments",
			204,
		},
		{
			"proj safe releases allowed",
			projToken,
			"GET",
			"/api/v1/execute-grants/projects/1/releases",
			204,
		},
		{
			"proj dep cancel allowed",
			projToken,
			"POST",
			"/api/v1/deployments/1/cancel",
			204,
		},
		{
			"proj dep retry allowed",
			projToken,
			"POST",
			"/api/v1/deployments/1/retry",
			204,
		},
		{
			"proj dep redeploy denied",
			projToken,
			"POST",
			"/api/v1/deployments/1/redeploy",
			403,
		},
		{
			"proj dep approve denied",
			projToken,
			"POST",
			"/api/v1/deployments/1/approve",
			403,
		},
		{
			"proj dep rollback denied",
			projToken,
			"POST",
			"/api/v1/deployments/1/rollback",
			403,
		},
		{
			"proj runbook exec denied",
			projToken,
			"POST",
			"/api/v1/projects/1/runbooks/1/executions",
			403,
		},
		{
			"proj raw releases denied",
			projToken,
			"GET",
			"/api/v1/projects/1/releases",
			403,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.Header.Set("Authorization", "Bearer "+tc.token)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("%s %s = %d, want %d: %s",
					tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func TestExecuteToken_CanStreamDeploymentRechecks(t *testing.T) {
	repo, user, project, env, rb, ver := seedExecuteAuthTestRepo(t)
	exp := time.Now().Add(time.Hour).Unix()

	pinnedToken := mintExecuteToken(
		t,
		repo,
		user,
		"tok-stream",
		repository.TokenScope{
			Scope:     repository.TokenScopeExecute,
			ExpiresAt: &exp,
			Execute: &repository.TokenExecutePolicy{
				Coverage:      repository.ExecuteCoveragePinned,
				AllowRunbooks: true,
				RunbookGrants: []repository.TokenRunbookGrant{{
					ProjectID:     project.ID,
					EnvironmentID: env.ID,
					RunbookID:     rb.ID,
					VersionID:     ver.ID,
				}},
			},
		},
	)

	execOwn, resOwn, err := repo.CreateRunbookExecution(
		t.Context(),
		repository.RunbookExecutionRequest{
			ProjectID:     project.ID,
			RunbookID:     rb.ID,
			VersionID:     ver.ID,
			EnvironmentID: env.ID,
			ActorUserID:   sql.NullInt64{Int64: user.ID, Valid: true},
			InvokingToken: repository.TokenInvocation{
				TokenID: "tok-stream", UserID: user.ID,
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	_, resOther, err := repo.CreateRunbookExecution(
		t.Context(),
		repository.RunbookExecutionRequest{
			ProjectID:     project.ID,
			RunbookID:     rb.ID,
			VersionID:     ver.ID,
			EnvironmentID: env.ID,
			ActorUserID:   sql.NullInt64{Int64: user.ID, Valid: true},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	_ = execOwn

	makeReq := func() *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/stream", nil)
		req.Header.Set("Authorization", "Bearer "+pinnedToken)
		return auth.SetUser(req, &user)
	}

	if !auth.CanStreamDeployment(makeReq(), repo, resOwn.Deployment.ID) {
		t.Fatal("expected own pinned execution stream to be allowed")
	}
	if auth.CanStreamDeployment(makeReq(), repo, resOther.Deployment.ID) {
		t.Fatal("admin-owned execute token streamed another execution")
	}

	// Revoke token and confirm stream immediately denies.
	if err := repo.Queries.RevokeApiToken(t.Context(), "tok-stream"); err != nil {
		t.Fatal(err)
	}
	if auth.CanStreamDeployment(makeReq(), repo, resOwn.Deployment.ID) {
		t.Fatal("revoked execute token still allowed stream")
	}
}
