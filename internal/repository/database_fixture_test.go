package repository

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"durpdeploy/internal/migrate"
	"durpdeploy/internal/testenv"
	"durpdeploy/internal/testutil/dbfixture"
	"durpdeploy/internal/testutil/sqlitefixture"
)

var repositoryPostgres, repositorySQLServer dbfixture.Server

const repositorySQLitePragmas = "_pragma=foreign_keys(1)&" +
	"_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"

const repositoryFixturePragmas = repositorySQLitePragmas +
	"&_pragma=synchronous(NORMAL)"

func TestMain(m *testing.M) {
	status := testenv.Run(m)
	for _, server := range []*dbfixture.Server{
		&repositoryPostgres, &repositorySQLServer,
	} {
		if err := server.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "remove repository fixture server:", err)
			status = 1
		}
	}
	os.Exit(status)
}

// RepositoryDatabaseDSN returns a migrated database for repository tests.
func RepositoryDatabaseDSN(t *testing.T, engine string) string {
	t.Helper()
	if engine == "SQLite" {
		return sqlitefixture.DSN(t, filepath.Join(t.TempDir(), "repository.db"),
			repositoryFixturePragmas)
	}
	return repositoryDatabaseServer(engine).MigratedDSN(t, engine, migrate.Run)
}

func blankRepositoryDatabaseDSN(t *testing.T, engine string) string {
	t.Helper()
	if engine == "SQLite" {
		return "file:" + filepath.Join(t.TempDir(), "repository.db") +
			"?" + repositorySQLitePragmas
	}
	return repositoryDatabaseServer(engine).DSN(t, engine)
}

func repositoryDatabaseServer(engine string) *dbfixture.Server {
	if engine == "SQLServer" {
		return &repositorySQLServer
	}
	return &repositoryPostgres
}
