package repository

import (
	"database/sql"
	"slices"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/testutil"
)

func openTokenScopeTestRepo(t *testing.T) (*Repository, db.User, db.Project) {
	t.Helper()
	conn, err := migrate.Run(":memory:?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { testutil.Close(t, conn) })
	repo := New(conn)
	user, err := repo.Queries.CreateUser(t.Context(), db.CreateUserParams{
		Email:        "token-scope@example.test",
		PasswordHash: "unused",
		Name:         "Token Scope",
		Role:         "admin",
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	proj, err := repo.Queries.CreateProject(t.Context(), db.CreateProjectParams{
		Name: "Token Scope Project",
	})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	return repo, user, proj
}

func TestCreateTokenWithScope_GlobalAndScoped(t *testing.T) {
	repo, user, proj := openTokenScopeTestRepo(t)
	ctx := t.Context()

	var globalRow db.ApiToken
	err := repo.WithTx(ctx, func(q *db.Queries) error {
		var err error
		globalRow, err = CreateTokenWithScope(
			ctx,
			q,
			db.CreateApiTokenParams{
				ID:          "tok-global",
				UserID:      user.ID,
				Name:        "global-token",
				TokenPrefix: "ddp_pat_glob",
				TokenHash:   "hash-global",
				Scope:       "scoped", // overridden by grant.Scope
				ExpiresAt:   sql.NullInt64{},
			},
			TokenScope{
				Scope:      "global",
				Role:       "viewer",
				ProjectIDs: []int64{},
			},
		)
		return err
	})
	if err != nil {
		t.Fatalf("global create: %v", err)
	}
	if globalRow.ID != "tok-global" || globalRow.Scope != "global" ||
		globalRow.TokenRole != "viewer" {
		t.Fatalf("unexpected global row: %+v", globalRow)
	}

	var scopedRow db.ApiToken
	err = repo.WithTx(ctx, func(q *db.Queries) error {
		var err error
		scopedRow, err = CreateTokenWithScope(
			ctx,
			q,
			db.CreateApiTokenParams{
				ID:          "tok-scoped",
				UserID:      user.ID,
				Name:        "scoped-token",
				TokenPrefix: "ddp_pat_scop",
				TokenHash:   "hash-scoped",
				ExpiresAt:   sql.NullInt64{},
			},
			TokenScope{
				Scope:      "scoped",
				Role:       "deployer",
				ProjectIDs: []int64{proj.ID},
			},
		)
		return err
	})
	if err != nil {
		t.Fatalf("scoped create: %v", err)
	}
	if scopedRow.ID != "tok-scoped" || scopedRow.Scope != "scoped" ||
		scopedRow.TokenRole != "deployer" {
		t.Fatalf("unexpected scoped row: %+v", scopedRow)
	}

	gotIDs, err := repo.Queries.ListApiTokenProjectIDs(ctx, "tok-scoped")
	if err != nil {
		t.Fatalf("list project ids: %v", err)
	}
	if !slices.Equal(gotIDs, []int64{proj.ID}) {
		t.Fatalf("project ids = %v, want [%d]", gotIDs, proj.ID)
	}
}

func TestCreateTokenWithScope_FailureRowsAndRollback(t *testing.T) {
	repo, user, proj := openTokenScopeTestRepo(t)
	ctx := t.Context()

	if row, err := CreateTokenWithScope(
		ctx, nil, db.CreateApiTokenParams{ID: "nil-q"}, TokenScope{
			Scope: "global",
		},
	); err == nil || row != (db.ApiToken{}) {
		t.Fatalf("nil queries: row=%+v err=%v", row, err)
	}

	// Token-row creation failure returns a zero row.
	var createFailRow db.ApiToken
	err := repo.WithTx(ctx, func(q *db.Queries) error {
		var err error
		createFailRow, err = CreateTokenWithScope(
			ctx,
			q,
			db.CreateApiTokenParams{
				ID:          "tok-bad-user",
				UserID:      999999,
				Name:        "bad-user",
				TokenPrefix: "ddp_pat_badu",
				TokenHash:   "hash-bad-user",
			},
			TokenScope{Scope: "global"},
		)
		return err
	})
	if err == nil {
		t.Fatal("expected foreign-key failure on token creation")
	}
	if createFailRow != (db.ApiToken{}) {
		t.Fatalf("creation failure returned non-zero row: %+v", createFailRow)
	}

	// Scope persistence failure returns the created row and rolls back via tx.
	if _, err := repo.DB.ExecContext(ctx, `
		CREATE TRIGGER reject_token_projects
		BEFORE INSERT ON api_token_projects
		BEGIN
			SELECT RAISE(ABORT, 'inject grant failure');
		END;
	`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	var scopeFailRow db.ApiToken
	err = repo.WithTx(ctx, func(q *db.Queries) error {
		var err error
		scopeFailRow, err = CreateTokenWithScope(
			ctx,
			q,
			db.CreateApiTokenParams{
				ID:          "tok-scope-fail",
				UserID:      user.ID,
				Name:        "scope-fail",
				TokenPrefix: "ddp_pat_fail",
				TokenHash:   "hash-scope-fail",
			},
			TokenScope{
				Scope:      "scoped",
				Role:       "deployer",
				ProjectIDs: []int64{proj.ID},
			},
		)
		return err
	})
	if err == nil {
		t.Fatal("expected trigger error during scope persistence")
	}
	if scopeFailRow.ID != "tok-scope-fail" {
		t.Fatalf("scope failure row.ID = %q, want tok-scope-fail",
			scopeFailRow.ID)
	}

	rows, err := repo.Queries.ListAllApiTokens(ctx)
	if err != nil {
		t.Fatalf("list tokens: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("expected rollback to leave 0 tokens, got %d", len(rows))
	}
	var grantCount int
	if err := repo.DB.QueryRowContext(
		ctx, "SELECT COUNT(*) FROM api_token_projects",
	).Scan(&grantCount); err != nil {
		t.Fatalf("count grants: %v", err)
	}
	if grantCount != 0 {
		t.Fatalf("expected 0 grants after rollback, got %d", grantCount)
	}
}
