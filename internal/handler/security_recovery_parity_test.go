package handler_test

import (
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	mssql "github.com/microsoft/go-mssqldb"
	"modernc.org/sqlite"
	sqlitecodes "modernc.org/sqlite/lib"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/mfa"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/testutil"
)

func TestSecurityRecoveryBackendParity(t *testing.T) {
	for _, backend := range []string{"SQLite", "PostgreSQL", "SQLServer"} {
		t.Run(backend, func(t *testing.T) {
			conn, err := migrate.Run(projectUpdateDSN(t, backend))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { testutil.Close(t, conn) })
			checkRecoveryBackend(t, repository.New(conn), backend)
		})
	}
}

func checkRecoveryBackend(
	t *testing.T,
	repo *repository.Repository,
	backend string,
) {
	t.Helper()
	ctx := t.Context()
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	store := mfa.NewFactorStore(mfa.FactorStoreConfig{
		Repository: repo, Box: box, TOTP: mfa.NewTOTP(nil, nil),
	})
	owner := recoveryFixtureUser(t, repo, "owner@example.test")
	other := recoveryFixtureUser(t, repo, "other@example.test")
	issue := auth.BrowserSessionIssue{
		UserID: owner.ID, Audit: func(db.Session) {},
	}
	if _, err := store.ActivateTOTP(
		ctx,
		owner.ID,
		"JBSWY3DPEHPK3PXP",
		1,
	); err != nil {
		t.Fatal(err)
	}
	previous, err := repo.Queries.ListUnusedRecoveryCodesByUserID(ctx, owner.ID)
	if err != nil || len(previous) == 0 {
		t.Fatalf("initial recovery hashes missing: %v", err)
	}

	now := time.Now()
	validUntil := now.Add(time.Hour)
	source := recoveryFixtureSession(t, repo, owner.ID, validUntil)
	foreign := recoveryFixtureSession(t, repo, other.ID, validUntil)
	stale := recoveryFixtureSession(t, repo, owner.ID, validUntil)
	unconfirmed := recoveryFixtureSession(t, repo, owner.ID, validUntil)
	expired := recoveryFixtureSession(t, repo, owner.ID, now.Add(-time.Minute))
	revoked := recoveryFixtureSession(t, repo, owner.ID, validUntil)
	checkRecoverySessionWriteLock(t, repo, backend, revoked)
	for _, mark := range []db.MarkSessionReauthenticatedParams{
		{ID: stale.ID, ReauthenticatedAt: sql.NullInt64{
			Int64: now.Add(-time.Hour).Unix(), Valid: true,
		}},
		{ID: unconfirmed.ID},
	} {
		if err := repo.Queries.MarkSessionReauthenticated(
			ctx,
			mark,
		); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct{ name, id string }{
		{"missing", "fixture-missing"}, {"foreign", foreign.ID},
		{"stale", stale.ID}, {"unconfirmed", unconfirmed.ID},
		{"expired", expired.ID}, {"revoked", revoked.ID},
	} {
		t.Run(test.name, func(t *testing.T) {
			codes, session, err := store.RegenerateRecovery(ctx, test.id, issue)
			if !errors.Is(err, mfa.ErrMFAFactorOperation) ||
				codes != nil || session != (db.Session{}) {
				t.Fatal("invalid source did not fail closed")
			}
		})
	}
	otherIssue := issue
	otherIssue.UserID = other.ID
	if _, _, err := store.RegenerateRecovery(
		ctx,
		foreign.ID,
		otherIssue,
	); !errors.Is(
		err,
		mfa.ErrMFAFactorRequired,
	) {
		t.Fatalf("factorless account result: %v", err)
	}

	// A late issuance failure must restore the original browser state.
	withoutAudit := issue
	withoutAudit.Audit = nil
	if codes, session, err := store.RegenerateRecovery(
		ctx,
		source.ID,
		withoutAudit,
	); err == nil || codes != nil ||
		session != (db.Session{}) {
		t.Fatal("failed issue returned credentials")
	}
	after, err := repo.Queries.ListUnusedRecoveryCodesByUserID(ctx, owner.ID)
	if err != nil || !reflect.DeepEqual(after, previous) {
		t.Fatalf("rejected writes changed recovery hashes: %v", err)
	}
	checkRecoveryBackendCommit(t, store, repo, source, foreign, issue)
}

func checkRecoverySessionWriteLock(
	t *testing.T,
	repo *repository.Repository,
	backend string,
	session db.Session,
) {
	t.Helper()
	ctx := t.Context()
	other, err := repo.DB.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Close(t, other)
	// Use the database's lock timeout to distinguish lock contention from a
	// client-side timeout or a goroutine that has not reached the database.
	lockTimeout := map[string]string{
		"SQLite":     "PRAGMA busy_timeout = 250",
		"PostgreSQL": "SET lock_timeout = '250ms'",
		"SQLServer":  "SET LOCK_TIMEOUT 250",
	}
	if _, err := other.ExecContext(ctx, lockTimeout[backend]); err != nil {
		t.Fatal(err)
	}
	tx, err := repo.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	locked, err := repo.Queries.WithTx(tx).LockSessionForUser(ctx,
		db.LockSessionForUserParams{ID: session.ID, UserID: session.UserID},
	)
	if err != nil || locked != 1 {
		t.Fatalf("lock fixture session: %d rows, %v", locked, err)
	}
	queries := db.New(other)
	if err := queries.DeleteSession(
		ctx,
		session.ID,
	); !recoveryLockTimedOut(
		err,
	) {
		t.Fatalf("second connection did not wait for the session lock: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := queries.DeleteSession(ctx, session.ID); err != nil {
		t.Fatalf("delete after releasing session lock: %v", err)
	}
}

func recoveryLockTimedOut(err error) bool {
	var sqliteErr *sqlite.Error
	var pgErr *pgconn.PgError
	var mssqlErr mssql.Error
	return (errors.As(err, &sqliteErr) && sqliteErr.Code() == sqlitecodes.SQLITE_BUSY) ||
		(errors.As(err, &pgErr) && pgErr.Code == "55P03") ||
		(errors.As(err, &mssqlErr) && mssqlErr.Number == 1222)
}

func checkRecoveryBackendCommit(
	t *testing.T,
	store *mfa.FactorStore,
	repo *repository.Repository,
	source, foreign db.Session,
	issue auth.BrowserSessionIssue,
) {
	t.Helper()
	ctx := t.Context()
	issue.Audit = func(session db.Session) {
		if _, err := repo.Queries.GetSession(ctx, db.GetSessionParams{
			ID: session.ID,
		}); err != nil {
			t.Fatalf("audit ran before replacement committed: %v", err)
		}
	}
	codes, replacement, err := store.RegenerateRecovery(ctx, source.ID, issue)
	if err != nil || len(codes) == 0 || replacement.ID == source.ID {
		t.Fatalf("valid recovery regeneration failed: %v", err)
	}
	if _, err := repo.Queries.GetSession(
		ctx,
		db.GetSessionParams{ID: source.ID},
	); !errors.Is(
		err,
		sql.ErrNoRows,
	) {
		t.Fatalf("source session not retired: %v", err)
	}
	if _, err := repo.Queries.GetSession(
		ctx,
		db.GetSessionParams{ID: foreign.ID},
	); err != nil {
		t.Fatalf("other user's session changed: %v", err)
	}
}

func recoveryFixtureUser(
	t *testing.T,
	repo *repository.Repository,
	email string,
) db.User {
	t.Helper()
	user, err := repo.Queries.CreateUser(t.Context(), db.CreateUserParams{
		Email:        email,
		Name:         "Recovery fixture",
		Role:         "viewer",
		PasswordHash: "fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	return user
}

func recoveryFixtureSession(
	t *testing.T,
	repo *repository.Repository,
	userID int64,
	expiry time.Time,
) db.Session {
	t.Helper()
	id, csrf, err := auth.NewSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	session, err := repo.Queries.CreateSession(
		t.Context(),
		db.CreateSessionParams{
			ID: id, UserID: userID, CsrfToken: csrf, ExpiresAt: expiry.Unix(),
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return session
}
