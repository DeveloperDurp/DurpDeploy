package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

func TestRunTokensCreateExecuteModes(t *testing.T) {
	const email = "cli-exec@example.test"
	conn := newTokenCLIFixture(t, email)
	repo := repository.New(conn)
	ctx := context.Background()

	project, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "CLI Exec Project",
	})
	if err != nil {
		t.Fatal(err)
	}
	env, err := repo.Queries.CreateEnvironment(ctx, db.CreateEnvironmentParams{
		Name: "CLI Exec Env",
	})
	if err != nil {
		t.Fatal(err)
	}
	rb, ver, err := repo.SaveRunbook(ctx, repository.RunbookSave{
		ProjectID: project.ID,
		Name:      "CLI Diag",
		StepsJSON: `[{"name":"check","script_body":"echo ok","interpreter":"bash","execution_target":"local","container_image":"bash:5.2"}]`,
	})
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)

	// Missing expiry fails.
	if runTokens([]string{
		"create", "--user", email, "--name", "no-exp",
		"--scope", "execute", "--execute-coverage", "global", "--execute-projects",
	}) == 0 {
		t.Fatal("execute token without --expires-at succeeded")
	}

	// Global execute token (projects + runbooks).
	captureStdout(t, func() {
		if code := runTokens([]string{
			"create", "--user", email, "--name", "exec-global",
			"--scope", "execute", "--execute-coverage", "global",
			"--execute-projects", "--execute-runbooks", "--expires-at", exp,
		}); code != 0 {
			t.Fatalf("global execute create exit=%d", code)
		}
	})

	// Scoped execute token (project deployments).
	captureStdout(t, func() {
		if code := runTokens([]string{
			"create", "--user", email, "--name", "exec-scoped",
			"--scope", "execute", "--execute-coverage", "scoped",
			"--execute-projects", "--project-id", fmt.Sprint(project.ID),
			"--expires-at", exp,
		}); code != 0 {
			t.Fatalf("scoped execute create exit=%d", code)
		}
	})

	// Pinned runbook execute token.
	grantArg := fmt.Sprintf("%d:%d:%d:%d", project.ID, env.ID, rb.ID, ver.ID)
	captureStdout(t, func() {
		if code := runTokens([]string{
			"create", "--user", email, "--name", "exec-pinned",
			"--scope", "execute", "--execute-coverage", "pinned",
			"--runbook-grant", grantArg, "--expires-at", exp,
		}); code != 0 {
			t.Fatalf("pinned execute create exit=%d", code)
		}
	})

	rows, err := repo.Queries.ListApiTokensByUser(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, row := range rows {
		if row.Scope != repository.TokenScopeExecute {
			continue
		}
		if !row.ExpiresAt.Valid {
			t.Fatalf("execute token %s missing expires_at", row.Name)
		}
		policy, err := repository.LoadTokenExecutePolicy(
			ctx,
			repo.Queries,
			row.ID,
		)
		if err != nil {
			t.Fatalf("load policy for %s: %v", row.Name, err)
		}
		switch row.Name {
		case "exec-global":
			if policy.Coverage != repository.ExecuteCoverageGlobal ||
				!policy.AllowProjects || !policy.AllowRunbooks {
				t.Fatalf("unexpected global policy: %+v", policy)
			}
		case "exec-scoped":
			if policy.Coverage != repository.ExecuteCoverageScoped ||
				!policy.AllowProjects || policy.AllowRunbooks {
				t.Fatalf("unexpected scoped policy: %+v", policy)
			}
		case "exec-pinned":
			if policy.Coverage != repository.ExecuteCoveragePinned ||
				!policy.AllowRunbooks || len(policy.RunbookGrants) != 1 ||
				policy.RunbookGrants[0].VersionDigest == "" {
				t.Fatalf("unexpected pinned policy: %+v", policy)
			}
		}
		seen[row.Name] = true
	}
	for _, want := range []string{"exec-global", "exec-scoped", "exec-pinned"} {
		if !seen[want] {
			t.Fatalf("missing persisted CLI execute token %q", want)
		}
	}
}
