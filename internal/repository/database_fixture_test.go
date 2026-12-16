package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"durpdeploy/internal/migrate"
	"durpdeploy/internal/testenv"
	"durpdeploy/internal/testutil/dbfixture"
	"durpdeploy/internal/testutil/sqlitefixture"
	"github.com/testcontainers/testcontainers-go"
)

var repositoryPostgres, repositorySQLServer dbfixture.Server

const repositorySQLitePragmas = "_pragma=foreign_keys(1)&" +
	"_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"

const repositoryFixturePragmas = repositorySQLitePragmas +
	"&_pragma=synchronous(NORMAL)"

func TestMain(m *testing.M) {
	if os.Getenv("DURPDEPLOY_RESILIENCE_PROFILE") == "controlled" {
		if err := requireResilienceDockerEndpoint(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		repositoryPostgres.LoopbackOnly = true
	}
	os.Exit(dbfixture.Run(&repositoryPostgres, &repositorySQLServer,
		func() int { return testenv.Run(m) }))
}

func requireResilienceDockerEndpoint() error {
	socket := os.Getenv("DURPDEPLOY_CONTAINER_URL")
	if !strings.HasPrefix(socket, "unix:///") ||
		socket != os.Getenv("DOCKER_HOST") {
		return errors.New("resilience requires its local Docker endpoint")
	}
	settings := testcontainers.ReadConfig().Config
	if !settings.RyukDisabled ||
		os.Getenv("TESTCONTAINERS_HOST_OVERRIDE") != "127.0.0.1" {
		return errors.New(
			"resilience requires loopback database fixtures without Ryuk",
		)
	}
	for _, configured := range []string{settings.TestcontainersHost, settings.Host} {
		if configured != "" && configured != socket {
			return errors.New(
				"Testcontainers overrides the resilience Docker endpoint",
			)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	runtime, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		return errors.New("could not verify the resilience Docker endpoint")
	}
	host := runtime.DaemonHost()
	if err := runtime.Close(); err != nil || host != socket {
		return errors.New(
			"Testcontainers could not confirm the resilience Docker endpoint",
		)
	}
	return nil
}

// Goose sets the dialect and migration filesystem globally. Serialize template
// migrations, but let each server create and use its own test databases.
var repositoryMigration sync.Mutex

// OpenRepositoryDatabase opens a private copy of the migrated template.
func OpenRepositoryDatabase(t *testing.T, engine string) *sql.DB {
	t.Helper()
	return newDeploymentCreationEngine(t, engine).open(t)
}

func repositoryDatabaseDSN(t *testing.T, engine string) string {
	t.Helper()
	if engine == "SQLite" {
		repositoryMigration.Lock()
		defer repositoryMigration.Unlock()
		return sqlitefixture.DSN(t, filepath.Join(t.TempDir(), "repository.db"),
			repositoryFixturePragmas)
	}
	return repositoryDatabaseServer(engine).MigratedDSN(t, engine,
		func(dsn string) (*sql.DB, error) {
			repositoryMigration.Lock()
			defer repositoryMigration.Unlock()
			return migrate.Run(dsn)
		})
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
