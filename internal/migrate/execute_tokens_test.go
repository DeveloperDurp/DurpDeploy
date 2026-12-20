package migrate

import (
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/testutil"
	"durpdeploy/migrations"
)

func TestExecuteTokenUpgradeAndRollbackRefusal(t *testing.T) {
	conn, err := sql.Open("sqlite", ":memory:?_pragma=foreign_keys(1)")
	requireNoError(t, err, "open legacy database")
	t.Cleanup(func() { testutil.Close(t, conn) })
	goose.SetBaseFS(migrations.FS)
	requireNoError(t, goose.SetDialect("sqlite3"), "set dialect")
	requireNoError(t, goose.UpTo(conn, ".", 96), "migrate to 96")

	_, err = conn.ExecContext(t.Context(), `
		INSERT INTO users(id,email,password_hash,name,role)
		VALUES(1,'exec-upgrade@example.test','hash','Owner','admin');
		INSERT INTO api_tokens(id,user_id,name,token_prefix,token_hash,scope,token_role)
		VALUES('legacy-global',1,'Legacy','ddp_pat_','hash1','global',''),
		      ('legacy-scoped',1,'Scoped','ddp_pat_','hash2','scoped','deployer')`)
	requireNoError(t, err, "seed existing tokens")

	requireNoError(t, goose.UpTo(conn, ".", 97), "upgrade to 97")
	q := db.New(conn)
	gRow, err := q.GetApiTokenByID(t.Context(), "legacy-global")
	requireNoError(t, err, "read migrated global token")
	if gRow.Scope != "global" || gRow.TokenRole != "" {
		t.Fatalf("global token mutated: %+v", gRow)
	}
	sRow, err := q.GetApiTokenByID(t.Context(), "legacy-scoped")
	requireNoError(t, err, "read migrated scoped token")
	if sRow.Scope != "scoped" || sRow.TokenRole != "deployer" {
		t.Fatalf("scoped token mutated: %+v", sRow)
	}
	// Clean rollback succeeds when no execute tokens or token-invoked executions exist.
	requireNoError(t, goose.DownTo(conn, ".", 96), "clean rollback to 96")
	requireNoError(t, goose.UpTo(conn, ".", 97), "re-upgrade to 97")

	_, err = conn.ExecContext(t.Context(), `
		INSERT INTO api_tokens(id,user_id,name,token_prefix,token_hash,scope,token_role,expires_at)
		VALUES('exec-token-1',1,'Exec','ddp_pat_','hash3','execute','',2000000000)`)
	requireNoError(t, err, "insert execute token")

	if err := goose.Down(conn, "."); err == nil {
		t.Fatal(
			"unsafe execute token rollback succeeded with active execute token",
		)
	}
	version, err := goose.GetDBVersion(conn)
	requireNoError(t, err, "read version after refused rollback")
	if version != 97 {
		t.Fatalf("refused rollback changed version to %d", version)
	}
}

func TestExecuteTokenGrantsAcrossDatabases(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		conn, err := Run(t.TempDir() + "/execute-tokens.db")
		requireNoError(t, err, "migrate sqlite")
		t.Cleanup(func() { testutil.Close(t, conn) })
		testExecuteTokenGrantsBackend(t, conn)
	})
	t.Run("postgres", func(t *testing.T) {
		conn := migrateTestDB(t, migrationPostgres.DSN(t, "PostgreSQL"))
		testExecuteTokenGrantsBackend(t, conn)
	})
	t.Run("mssql", func(t *testing.T) {
		testExecuteTokenGrantsBackend(t, newSQLServerTestDB(t))
	})
}

func testExecuteTokenGrantsBackend(t *testing.T, conn *sql.DB) {
	t.Helper()
	ctx := t.Context()
	repo := repository.New(conn)
	q := repo.Queries

	owner, err := q.CreateUser(ctx, db.CreateUserParams{
		Email:        "exec-parity@example.test",
		PasswordHash: "hash",
		Name:         "Exec Parity",
		Role:         "maintainer",
	})
	requireNoError(t, err, "create owner")
	projA, err := q.CreateProject(ctx, db.CreateProjectParams{Name: "Exec A"})
	requireNoError(t, err, "create projA")
	projB, err := q.CreateProject(ctx, db.CreateProjectParams{Name: "Exec B"})
	requireNoError(t, err, "create projB")
	requireNoError(t, q.AddProjectMember(ctx, db.AddProjectMemberParams{
		ProjectID: projA.ID, UserID: owner.ID, Role: "maintainer",
	}), "add projA member")
	requireNoError(t, q.AddProjectMember(ctx, db.AddProjectMemberParams{
		ProjectID: projB.ID, UserID: owner.ID, Role: "viewer",
	}), "add projB viewer")

	env, err := q.CreateEnvironment(ctx, db.CreateEnvironmentParams{
		Name: "Exec Env",
	})
	requireNoError(t, err, "create env")
	rbA, verA, err := repo.SaveRunbook(ctx, repository.RunbookSave{
		ProjectID: projA.ID,
		Name:      "Health",
		StepsJSON: `[{"name":"check","script_body":"echo ok","interpreter":"bash","execution_target":"local","container_image":"bash:5.2"}]`,
	})
	requireNoError(t, err, "save runbook A")
	rbB, verB, err := repo.SaveRunbook(ctx, repository.RunbookSave{
		ProjectID: projB.ID,
		Name:      "Other",
		StepsJSON: `[{"name":"check","script_body":"echo b","interpreter":"bash","execution_target":"local","container_image":"bash:5.2"}]`,
	})
	requireNoError(t, err, "save runbook B")

	futureExp := time.Now().Add(2 * time.Hour).Unix()
	pastExp := time.Now().Add(-time.Minute).Unix()

	// Reject missing/past expiry, empty grants, duplicates, cross-project mismatch, and insufficient authority.
	badScopes := []repository.TokenScope{
		{
			Scope: repository.TokenScopeExecute,
			Execute: &repository.TokenExecutePolicy{
				Coverage:      repository.ExecuteCoverageGlobal,
				AllowProjects: true,
			},
		},
		{
			Scope:     repository.TokenScopeExecute,
			ExpiresAt: &pastExp,
			Execute: &repository.TokenExecutePolicy{
				Coverage:      repository.ExecuteCoverageGlobal,
				AllowProjects: true,
			},
		},
		{
			Scope:     repository.TokenScopeExecute,
			ExpiresAt: &futureExp,
			Execute: &repository.TokenExecutePolicy{
				Coverage: repository.ExecuteCoveragePinned,
			},
		},
		{
			Scope:     repository.TokenScopeExecute,
			ExpiresAt: &futureExp,
			Execute: &repository.TokenExecutePolicy{
				Coverage:      repository.ExecuteCoveragePinned,
				AllowRunbooks: true,
				RunbookGrants: []repository.TokenRunbookGrant{
					{
						ProjectID:     projA.ID,
						EnvironmentID: env.ID,
						RunbookID:     rbA.ID,
						VersionID:     verA.ID,
					},
					{
						ProjectID:     projA.ID,
						EnvironmentID: env.ID,
						RunbookID:     rbA.ID,
						VersionID:     verA.ID,
					},
				},
			},
		},
		{
			Scope:     repository.TokenScopeExecute,
			ExpiresAt: &futureExp,
			Execute: &repository.TokenExecutePolicy{
				Coverage:      repository.ExecuteCoveragePinned,
				AllowRunbooks: true,
				RunbookGrants: []repository.TokenRunbookGrant{
					{
						ProjectID:     projA.ID,
						EnvironmentID: env.ID,
						RunbookID:     rbB.ID,
						VersionID:     verB.ID,
					},
				},
			},
		},
		{
			Scope:     repository.TokenScopeExecute,
			ExpiresAt: &futureExp,
			Execute: &repository.TokenExecutePolicy{
				Coverage:      repository.ExecuteCoveragePinned,
				AllowRunbooks: true,
				RunbookGrants: []repository.TokenRunbookGrant{
					{
						ProjectID:     projB.ID,
						EnvironmentID: env.ID,
						RunbookID:     rbB.ID,
						VersionID:     verB.ID,
					},
				},
			},
		},
	}
	for i, bad := range badScopes {
		if _, err := repo.ValidateTokenMint(ctx, owner, bad); err == nil {
			t.Fatalf("bad scope #%d unexpectedly passed validation", i)
		}
	}

	// Create valid pinned execute token.
	pinnedReq := repository.TokenScope{
		Scope:     repository.TokenScopeExecute,
		ExpiresAt: &futureExp,
		Execute: &repository.TokenExecutePolicy{
			Coverage:      repository.ExecuteCoveragePinned,
			AllowRunbooks: true,
			RunbookGrants: []repository.TokenRunbookGrant{
				{
					ProjectID:     projA.ID,
					EnvironmentID: env.ID,
					RunbookID:     rbA.ID,
					VersionID:     verA.ID,
				},
			},
		},
	}
	pinnedGrant, err := repo.ValidateTokenMint(ctx, owner, pinnedReq)
	requireNoError(t, err, "validate pinned grant")
	if pinnedGrant.Execute.RunbookGrants[0].VersionDigest == "" {
		t.Fatal("pinned grant missing version digest")
	}
	_, prefix, hash, err := auth.MintApiToken()
	requireNoError(t, err, "mint token")
	tokenID := "exec-parity-token"
	requireNoError(t, repo.WithTx(ctx, func(txq *db.Queries) error {
		_, err := repository.CreateTokenWithScope(
			ctx,
			txq,
			db.CreateApiTokenParams{
				ID:          tokenID,
				UserID:      owner.ID,
				Name:        "exec-parity",
				TokenPrefix: prefix,
				TokenHash:   hash,
			},
			pinnedGrant,
		)
		return err
	}), "create execute token")

	// Credential variable mutation on release_variables preserves digest!
	_, err = q.CreateReleaseVariable(ctx, db.CreateReleaseVariableParams{
		ReleaseID: verA.ReleaseID,
		Name:      "ROTATED_CRED",
		Value:     sql.NullString{String: "new-ciphertext-v2", Valid: true},
		Secret:    1,
	})
	requireNoError(t, err, "simulate credential rotation")
	relA, err := q.GetRelease(ctx, verA.ReleaseID)
	requireNoError(t, err, "read release A")
	requireNoError(t, repository.VerifyExecuteTokenForRunbookTx(
		ctx, q,
		repository.TokenInvocation{
			TokenID: tokenID,
			UserID:  owner.ID,
			Scope:   repository.TokenScopeExecute,
		},
		projA.ID, env.ID, rbA.ID, verA, relA,
	), "verify pinned grant after credential rotation")

	// Atomic replacement from pinned -> scoped (projects + runbooks) -> back to pinned.
	scopedExp := time.Now().Add(3 * time.Hour).Unix()
	scopedGrant, err := repo.ValidateTokenScope(
		ctx,
		owner,
		repository.TokenScope{
			Scope:      repository.TokenScopeExecute,
			ProjectIDs: []int64{projA.ID},
			ExpiresAt:  &scopedExp,
			Execute: &repository.TokenExecutePolicy{
				Coverage:      repository.ExecuteCoverageScoped,
				AllowProjects: true,
				AllowRunbooks: true,
			},
		},
	)
	requireNoError(t, err, "validate scoped execute replacement")
	prev, err := repo.ReplaceTokenScope(ctx, tokenID, scopedGrant)
	requireNoError(t, err, "replace pinned with scoped")
	if prev.Scope != repository.TokenScopeExecute ||
		prev.Execute == nil ||
		prev.Execute.Coverage != repository.ExecuteCoveragePinned ||
		len(prev.Execute.RunbookGrants) != 1 {
		t.Fatalf("unexpected previous scope: %+v", prev)
	}

	// Regression: a grant-only edit omitting expires_at must preserve a concurrently
	// shortened expiry rather than writing back an earlier pre-transaction deadline.
	grantOnlyEdit, err := repo.ValidateTokenScope(
		ctx,
		owner,
		repository.TokenScope{
			Scope:             repository.TokenScopeExecute,
			ProjectIDs:        []int64{projA.ID},
			PreserveExpiresAt: true,
			Execute: &repository.TokenExecutePolicy{
				Coverage:      repository.ExecuteCoverageScoped,
				AllowProjects: true,
				AllowRunbooks: false,
			},
		},
	)
	requireNoError(t, err, "validate grant-only execute edit")
	shorterExp := time.Now().Add(30 * time.Minute).Unix()
	shortenedGrant, err := repo.ValidateTokenScope(
		ctx,
		owner,
		repository.TokenScope{
			Scope:      repository.TokenScopeExecute,
			ProjectIDs: []int64{projA.ID},
			ExpiresAt:  &shorterExp,
			Execute: &repository.TokenExecutePolicy{
				Coverage:      repository.ExecuteCoverageScoped,
				AllowProjects: true,
				AllowRunbooks: true,
			},
		},
	)
	requireNoError(t, err, "validate shortened expiry edit")
	_, err = repo.ReplaceTokenScope(ctx, tokenID, shortenedGrant)
	requireNoError(t, err, "commit concurrent expiry reduction")

	grantOnlyPrev, err := repo.ReplaceTokenScope(ctx, tokenID, grantOnlyEdit)
	requireNoError(t, err, "apply grant-only edit after expiry reduction")
	if grantOnlyPrev.ExpiresAt == nil ||
		*grantOnlyPrev.ExpiresAt != shorterExp {
		t.Fatalf(
			"grant-only edit saw stale previous expiry: %+v, want %d",
			grantOnlyPrev.ExpiresAt, shorterExp,
		)
	}
	afterGrantOnly, err := q.GetApiTokenByID(ctx, tokenID)
	requireNoError(t, err, "read token after grant-only edit")
	if !afterGrantOnly.ExpiresAt.Valid ||
		afterGrantOnly.ExpiresAt.Int64 != shorterExp {
		t.Fatalf(
			"grant-only edit overwrote shorter deadline: got %+v, want %d",
			afterGrantOnly.ExpiresAt, shorterExp,
		)
	}

	// A grant-only edit must fail inside the transaction if the token expired concurrently.
	_, err = q.SetApiTokenScopeAndExpiry(
		ctx,
		db.SetApiTokenScopeAndExpiryParams{
			ID:        tokenID,
			Scope:     repository.TokenScopeExecute,
			TokenRole: "",
			ExpiresAt: sql.NullInt64{Int64: pastExp, Valid: true},
		},
	)
	requireNoError(t, err, "expire token before grant-only edit")
	if _, err := repo.ReplaceTokenScope(ctx, tokenID, grantOnlyEdit); !errors.Is(
		err,
		repository.ErrTokenExpiryRequired,
	) {
		t.Fatalf(
			"grant-only edit succeeded on expired execute token: %v", err,
		)
	}
	// Restore future scoped grant with both targets for subsequent tests.
	_, err = repo.ReplaceTokenScope(ctx, tokenID, scopedGrant)
	requireNoError(t, err, "restore scoped execute grant")

	// Owner demotion to deployer: project deployment still allowed, runbooks denied!
	requireNoError(t, q.AddProjectMember(ctx, db.AddProjectMemberParams{
		ProjectID: projA.ID, UserID: owner.ID, Role: "deployer",
	}), "demote owner to deployer")
	execInv := repository.TokenInvocation{
		TokenID: tokenID,
		UserID:  owner.ID,
		Scope:   repository.TokenScopeExecute,
	}
	requireNoError(t, repository.VerifyExecuteTokenForDeploymentTx(
		ctx, q, execInv, projA.ID,
	), "deployer owner still allows project deploy")
	if err := repository.VerifyExecuteTokenForRunbookTx(
		ctx, q, execInv, projA.ID, env.ID, rbA.ID, verA, relA,
	); !errors.Is(err, repository.ErrTokenExecutionDenied) {
		t.Fatalf("demoted deployer still allowed runbook: %v", err)
	}

	// Idempotent project deployment creation and replay must succeed across all DBs (incl. MSSQL VARCHAR(20)).
	deployRel, err := q.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: projA.ID,
		Version:   "v1.0.0-exec-idemp",
		StepsJson: `[{"name":"deploy","script_body":"echo deploy","interpreter":"bash","execution_target":"local","container_image":"bash:5.2"}]`,
	})
	requireNoError(t, err, "create deployment release")
	idempReq, err := repository.NewIdempotencyRequest(
		owner.ID,
		projA.ID,
		"deployment_exec",
		"execute:"+tokenID+":key-1",
		map[string]any{"release_id": deployRel.ID, "environment_id": env.ID},
	)
	requireNoError(t, err, "build execute idempotency request")
	createdDep, err := repo.CreateDeploymentIdempotentWithSelectionForToken(
		ctx,
		db.CreateDeploymentParams{
			ReleaseID:     deployRel.ID,
			EnvironmentID: env.ID,
			Status:        "pending",
		},
		idempReq,
		nil,
		execInv,
	)
	requireNoError(t, err, "create idempotent execute deployment")
	replayed, err := repo.LookupIdempotency(ctx, idempReq)
	requireNoError(t, err, "replay idempotent execute deployment")
	if len(replayed) == 0 {
		t.Fatal("expected persisted idempotency response body")
	}
	if !createdDep.Deployment.InvokingTokenID.Valid ||
		createdDep.Deployment.InvokingTokenID.String != tokenID {
		t.Fatalf(
			"deployment missing invoking_token_id: %+v",
			createdDep.Deployment.InvokingTokenID,
		)
	}

	// Deterministic scope-transition TOCTOU check: changing an authenticated execute token
	// to an ordinary global viewer token must cause admission rechecks to deny.
	viewerGlobal, err := repo.ValidateTokenScope(
		ctx, owner, repository.TokenScope{
			Scope: repository.TokenScopeGlobal, Role: "viewer",
		},
	)
	requireNoError(t, err, "validate global viewer replacement")
	_, err = repo.ReplaceTokenScope(ctx, tokenID, viewerGlobal)
	requireNoError(t, err, "switch execute token to global viewer")
	if err := repository.VerifyExecuteTokenForDeploymentTx(
		ctx, q, execInv, projA.ID,
	); !errors.Is(err, repository.ErrTokenExecutionDenied) {
		t.Fatalf(
			"scope-changed execute token admitted deployment: %v", err,
		)
	}
	if err := repository.VerifyExecuteTokenForRunbookTx(
		ctx, q, execInv, projA.ID, env.ID, rbA.ID, verA, relA,
	); !errors.Is(err, repository.ErrTokenExecutionDenied) {
		t.Fatalf(
			"scope-changed execute token admitted runbook: %v", err,
		)
	}

	// Restore maintainer, switch back to pinned, test script tamper invalidation.
	requireNoError(t, q.AddProjectMember(ctx, db.AddProjectMemberParams{
		ProjectID: projA.ID, UserID: owner.ID, Role: "maintainer",
	}), "restore maintainer")
	_, err = repo.ReplaceTokenScope(ctx, tokenID, pinnedGrant)
	requireNoError(t, err, "restore pinned grant")

	tampered := relA
	tampered.StepsJson = `[{"name":"tampered","script_body":"id"}]`
	if err := repository.VerifyExecuteTokenForRunbookTx(
		ctx, q, execInv, projA.ID, env.ID, rbA.ID, verA, tampered,
	); !errors.Is(err, repository.ErrTokenVersionDigestMismatch) {
		t.Fatalf("tampered steps_json did not fail digest check: %v", err)
	}

	// Concurrent revocation vs execution admission must either deny or commit cleanly with token attribution.
	var wg sync.WaitGroup
	var revokeErr error
	var raceExec db.RunbookExecution
	var raceErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		revokeErr = q.RevokeApiToken(ctx, tokenID)
	}()
	go func() {
		defer wg.Done()
		raceExec, _, raceErr = repo.CreateRunbookExecution(
			ctx,
			repository.RunbookExecutionRequest{
				ProjectID:     projA.ID,
				RunbookID:     rbA.ID,
				VersionID:     verA.ID,
				EnvironmentID: env.ID,
				ActorUserID:   sql.NullInt64{Int64: owner.ID, Valid: true},
				InvokingToken: execInv,
			},
		)
	}()
	wg.Wait()
	requireNoError(t, revokeErr, "revoke token concurrently")
	if raceErr != nil {
		if !errors.Is(raceErr, repository.ErrTokenExecutionDenied) {
			t.Fatalf("unexpected concurrent admission error: %v", raceErr)
		}
	} else {
		if raceExec.ID <= 0 || !raceExec.InvokingTokenID.Valid ||
			raceExec.InvokingTokenID.String != tokenID {
			t.Fatalf(
				"admitted concurrent execution missing token attribution: %+v",
				raceExec,
			)
		}
	}
	// After revocation, new admission must fail with ErrTokenExecutionDenied.
	if _, _, err := repo.CreateRunbookExecution(ctx, repository.RunbookExecutionRequest{
		ProjectID:     projA.ID,
		RunbookID:     rbA.ID,
		VersionID:     verA.ID,
		EnvironmentID: env.ID,
		ActorUserID:   sql.NullInt64{Int64: owner.ID, Valid: true},
		InvokingToken: execInv,
	}); !errors.Is(
		err,
		repository.ErrTokenExecutionDenied,
	) {
		t.Fatalf("revoked token admitted execution: %v", err)
	}

	// Project deletion cleans up pinned grants cleanly across all backends (including MSSQL NO ACTION FKs).
	// Mark any deployment admitted during the concurrency race as completed before deleting the project.
	_, err = conn.ExecContext(
		ctx,
		"UPDATE deployments SET status = 'succeeded'",
	)
	requireNoError(t, err, "mark race deployments terminal")
	_, prefix2, hash2, err := auth.MintApiToken()
	requireNoError(t, err, "mint second token")
	requireNoError(t, repo.WithTx(ctx, func(txq *db.Queries) error {
		_, err := repository.CreateTokenWithScope(
			ctx,
			txq,
			db.CreateApiTokenParams{
				ID:          "exec-cleanup-token",
				UserID:      owner.ID,
				Name:        "cleanup",
				TokenPrefix: prefix2,
				TokenHash:   hash2,
			},
			pinnedGrant,
		)
		return err
	}), "create cleanup token")
	requireNoError(
		t,
		repo.DeleteProject(ctx, projA.ID),
		"delete project with pinned grants",
	)
	remaining, err := q.ListApiTokenRunbookGrants(ctx, "exec-cleanup-token")
	requireNoError(t, err, "list remaining grants")
	if len(remaining) != 0 {
		t.Fatalf(
			"expected 0 remaining grants after project delete, got %d",
			len(remaining),
		)
	}
}
