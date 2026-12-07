package auth_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	mssql "github.com/microsoft/go-mssqldb"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/testutil"
)

func TestApiTokenMiddlewareLookupErrors(t *testing.T) {
	for _, scenario := range []string{
		"unknown", "revoked", "expired", "invalid-scope",
		"closed-database", "canceled", "deadline",
		"scoped-transaction",
	} {
		t.Run(scenario, func(t *testing.T) {
			repo := newAccessTestRepo(t)
			user := seedUser(t, repo, "token-errors@example.test", "admin")
			token := seedLookupErrorToken(t, repo, user.ID, scenario)
			request := httptest.NewRequest("GET", "/api/v1/users/me", nil)
			request.Header.Set("Authorization", "Bearer "+token)
			status, message := 401, "invalid or revoked token"
			switch scenario {
			case "revoked":
				if err := repo.Queries.RevokeApiToken(
					t.Context(), "token-error",
				); err != nil {
					t.Fatal(err)
				}
			case "closed-database":
				testutil.Close(t, repo.DB)
				status, message = 503, "internal server error"
			case "scoped-transaction":
				// Keep the lookup connection live, but fail transaction setup.
				closed, err := sql.Open("sqlite", ":memory:")
				if err != nil {
					t.Fatal(err)
				}
				testutil.Close(t, closed)
				repo.DB = closed
				status, message = 503, "internal server error"
			case "canceled", "deadline":
				var ctx context.Context
				var cancel context.CancelFunc
				if scenario == "canceled" {
					ctx, cancel = context.WithCancel(request.Context())
				} else {
					ctx, cancel = context.WithDeadline(
						request.Context(), time.Now().Add(-time.Second),
					)
				}
				cancel()
				request = request.WithContext(ctx)
				status, message = 503, "internal server error"
			}
			check := func(t *testing.T, status int, message string) {
				t.Helper()
				response := httptest.NewRecorder()
				next := http.HandlerFunc(
					func(http.ResponseWriter, *http.Request) {
						t.Fatal(
							"failed authentication reached protected handler",
						)
					},
				)
				auth.ApiTokenMiddleware(repo)(next).ServeHTTP(response, request)
				if response.Code != status ||
					response.Body.String() != "{\"error\":\""+message+"\"}\n" {
					t.Fatalf("response=%d %s", response.Code, response.Body)
				}
			}
			check(t, status, message)
			if scenario == "revoked" {
				t.Run("deadlock-then-revoked", func(t *testing.T) {
					injectTokenLookupDeadlocks(t, repo, 1)
					check(t, status, message)
				})
				t.Run("deadlock-exhausted", func(t *testing.T) {
					injectTokenLookupDeadlocks(t, repo, 3)
					check(t, 503, "internal server error")
				})
			}
		})
	}
}

func injectTokenLookupDeadlocks(
	t *testing.T, repo *repository.Repository, count int,
) {
	t.Helper()
	failure := sql.OpenDB(deadlockedTokenConnector{})
	t.Cleanup(func() { testutil.Close(t, failure) })
	lookup := &deadlockedTokenLookup{
		DBTX: repo.DB, failure: failure, remaining: count,
	}
	queries := repo.Queries
	repo.Queries = db.New(lookup)
	t.Cleanup(func() {
		repo.Queries = queries
		if lookup.remaining != 0 {
			t.Errorf("unused deadlock responses: %d", lookup.remaining)
		}
	})
}

type deadlockedTokenLookup struct {
	db.DBTX
	failure   *sql.DB
	remaining int
}

func (lookup *deadlockedTokenLookup) QueryRowContext(
	ctx context.Context, query string, args ...any,
) *sql.Row {
	if lookup.remaining > 0 {
		lookup.remaining--
		return lookup.failure.QueryRowContext(ctx, query, args...)
	}
	return lookup.DBTX.QueryRowContext(ctx, query, args...)
}

type deadlockedTokenConnector struct{}

func (deadlockedTokenConnector) Driver() driver.Driver { return nil }

func (deadlockedTokenConnector) Connect(context.Context) (driver.Conn, error) {
	return nil, fmt.Errorf("read token: %w", mssql.Error{Number: 1205})
}

func seedLookupErrorToken(
	t *testing.T, repo *repository.Repository, userID int64, scenario string,
) string {
	t.Helper()
	token, prefix, hash, err := auth.MintApiToken()
	if err != nil {
		t.Fatal(err)
	}
	if scenario == "unknown" {
		return token
	}
	expiry := sql.NullInt64{}
	if scenario == "expired" {
		expiry = sql.NullInt64{Int64: 1, Valid: true}
	}
	scope := "global"
	if scenario == "invalid-scope" || scenario == "scoped-transaction" {
		scope = "scoped" // No selected projects is invalid.
	}
	_, err = repo.Queries.CreateApiToken(t.Context(), db.CreateApiTokenParams{
		ID: "token-error", UserID: userID, Name: scenario,
		TokenPrefix: prefix, TokenHash: hash, Scope: scope, ExpiresAt: expiry,
	})
	if err != nil {
		t.Fatal(err)
	}
	return token
}
