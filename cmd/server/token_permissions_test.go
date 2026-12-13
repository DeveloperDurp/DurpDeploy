package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/roles"
	"durpdeploy/internal/testutil"
)

func TestRunTokensCreatePermissionLevels(t *testing.T) {
	const email = "cli-roles@example.test"
	conn := newTokenCLIFixture(t, email)
	q := db.New(conn)
	project, err := q.CreateProject(
		context.Background(),
		db.CreateProjectParams{Name: "CLI project"},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"global", "scoped"} {
		for _, role := range roles.All() {
			t.Run(scope+"/"+role, func(t *testing.T) {
				args := []string{
					"create",
					"--user",
					email,
					"--name",
					scope + role,
					"--scope",
					scope,
					"--role",
					role,
				}
				if scope == "scoped" {
					args = append(args, "--project-id", fmt.Sprint(project.ID))
				}
				captureStdout(t, func() {
					if code := runTokens(args); code != 0 {
						t.Fatalf("exit=%d", code)
					}
				})
				assertCLITokenPermissions(t, q, scope, role, project.ID)
			})
		}
	}
	for _, grant := range []repository.TokenScope{
		{Scope: "scoped", Role: "maintainer"},
		{Scope: "global", Role: "owner"},
	} {
		if runTokens([]string{"create", "--user", email, "--name", "invalid",
			"--scope", grant.Scope, "--role", grant.Role}) == 0 {
			t.Fatal("invalid grant accepted")
		}
	}
}

func assertCLITokenPermissions(
	t *testing.T, q *db.Queries, scope, role string, projectID int64,
) {
	t.Helper()
	rows, err := q.ListApiTokensByUser(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rows {
		if row.Name != scope+role {
			continue
		}
		found = true
		if row.Scope != scope || row.TokenRole != role {
			t.Fatal("CLI lost permission ceiling")
		}
		ids, err := q.ListApiTokenProjectIDs(t.Context(), row.ID)
		if err != nil {
			t.Fatal(err)
		}
		if scope == "scoped" &&
			(len(ids) != 1 || ids[0] != projectID) {
			t.Fatal("CLI lost project selection")
		}
	}
	if !found {
		t.Fatal("CLI did not persist token")
	}
}

func captureStdoutStderr(t *testing.T, fn func()) (string, string) {
	t.Helper()
	origStdout, origStderr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	os.Stdout, os.Stderr = outW, errW
	fn()
	testutil.Close(t, outW)
	testutil.Close(t, errW)
	os.Stdout, os.Stderr = origStdout, origStderr

	var outBuf, errBuf bytes.Buffer
	if _, err := io.Copy(&outBuf, outR); err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	if _, err := io.Copy(&errBuf, errR); err != nil {
		t.Fatalf("read stderr: %v", err)
	}
	testutil.Close(t, outR)
	testutil.Close(t, errR)
	return strings.TrimSpace(
			outBuf.String(),
		), strings.TrimSpace(
			errBuf.String(),
		)
}

func TestRunTokensCreateFailureDiagnosticsAndRollback(t *testing.T) {
	t.Run("token creation failure", func(t *testing.T) {
		const email = "cli-fail-create@example.test"
		conn := newTokenCLIFixture(t, email)
		if _, err := conn.ExecContext(t.Context(), `
			CREATE TRIGGER reject_cli_token_create
			BEFORE INSERT ON api_tokens
			BEGIN
				SELECT RAISE(ABORT, 'inject token insert failure');
			END;
		`); err != nil {
			t.Fatalf("create trigger: %v", err)
		}

		var code int
		stdout, stderr := captureStdoutStderr(t, func() {
			code = runTokens([]string{
				"create", "--user", email, "--name", "fail-create",
			})
		})
		if code != 1 {
			t.Fatalf("exit = %d, want 1", code)
		}
		if stdout != "" || strings.Contains(stderr, "ddp_pat_") {
			t.Fatalf("plaintext leaked: stdout=%q stderr=%q", stdout, stderr)
		}
		if !strings.Contains(stderr, "error: create token:") {
			t.Fatalf("stderr = %q, want prefix 'error: create token:'", stderr)
		}

		var tokens int
		if err := conn.QueryRowContext(
			t.Context(), "SELECT COUNT(*) FROM api_tokens",
		).Scan(&tokens); err != nil || tokens != 0 {
			t.Fatalf("tokens = %d, err = %v; want 0", tokens, err)
		}
	})

	t.Run("scope persistence failure rolls back", func(t *testing.T) {
		const email = "cli-fail-scope@example.test"
		conn := newTokenCLIFixture(t, email)
		q := db.New(conn)
		proj, err := q.CreateProject(t.Context(), db.CreateProjectParams{
			Name: "CLI Rollback Project",
		})
		if err != nil {
			t.Fatalf("create project: %v", err)
		}
		if _, err := conn.ExecContext(t.Context(), `
			CREATE TRIGGER reject_cli_token_grant
			BEFORE INSERT ON api_token_projects
			BEGIN
				SELECT RAISE(ABORT, 'inject grant failure');
			END;
		`); err != nil {
			t.Fatalf("create trigger: %v", err)
		}

		var code int
		stdout, stderr := captureStdoutStderr(t, func() {
			code = runTokens([]string{
				"create",
				"--user", email,
				"--name", "fail-scope",
				"--scope", "scoped",
				"--role", "deployer",
				"--project-id", fmt.Sprint(proj.ID),
			})
		})
		if code != 1 {
			t.Fatalf("exit = %d, want 1", code)
		}
		if stdout != "" || strings.Contains(stderr, "ddp_pat_") {
			t.Fatalf("plaintext leaked: stdout=%q stderr=%q", stdout, stderr)
		}
		if !strings.Contains(stderr, "error: save token permissions:") {
			t.Fatalf(
				"stderr = %q, want prefix 'error: save token permissions:'",
				stderr,
			)
		}

		for _, table := range []string{"api_tokens", "api_token_projects"} {
			var count int
			if err := conn.QueryRowContext(
				t.Context(), "SELECT COUNT(*) FROM "+table,
			).Scan(&count); err != nil || count != 0 {
				t.Fatalf("%s count = %d, err = %v; want 0", table, count, err)
			}
		}
	})

	t.Run("commit failure rolls back", func(t *testing.T) {
		const email = "cli-fail-commit@example.test"
		conn := newTokenCLIFixture(t, email)
		q := db.New(conn)
		proj, err := q.CreateProject(t.Context(), db.CreateProjectParams{
			Name: "CLI Commit Rollback Project",
		})
		if err != nil {
			t.Fatalf("create project: %v", err)
		}
		if _, err := conn.ExecContext(t.Context(), `
			CREATE TABLE cli_commit_guard_parent (id INTEGER PRIMARY KEY);
			CREATE TABLE cli_commit_guard (
				parent_id INTEGER NOT NULL
					REFERENCES cli_commit_guard_parent(id)
					DEFERRABLE INITIALLY DEFERRED
			);
			CREATE TRIGGER fail_cli_token_commit
			AFTER INSERT ON api_tokens
			BEGIN
				INSERT INTO cli_commit_guard (parent_id) VALUES (999999);
			END;
		`); err != nil {
			t.Fatalf("create commit guard: %v", err)
		}

		var code int
		stdout, stderr := captureStdoutStderr(t, func() {
			code = runTokens([]string{
				"create",
				"--user", email,
				"--name", "fail-commit",
				"--scope", "scoped",
				"--role", "deployer",
				"--project-id", fmt.Sprint(proj.ID),
			})
		})
		if code != 1 {
			t.Fatalf("exit = %d, want 1", code)
		}
		if stdout != "" || strings.Contains(stderr, "ddp_pat_") {
			t.Fatalf("plaintext leaked: stdout=%q stderr=%q", stdout, stderr)
		}
		if !strings.Contains(stderr, "error: commit token:") {
			t.Fatalf(
				"stderr = %q, want prefix 'error: commit token:'",
				stderr,
			)
		}

		for _, table := range []string{"api_tokens", "api_token_projects"} {
			var count int
			if err := conn.QueryRowContext(
				t.Context(), "SELECT COUNT(*) FROM "+table,
			).Scan(&count); err != nil || count != 0 {
				t.Fatalf("%s count = %d, err = %v; want 0", table, count, err)
			}
		}
	})
}
