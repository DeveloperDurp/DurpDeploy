package dbfixture

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"durpdeploy/internal/testutil"

	"github.com/jackc/pgx/v5"
	mssql "github.com/microsoft/go-mssqldb"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// Server owns one package fixture server and creates isolated test databases.
// Use a separate instance per engine and close it after all package tests finish.
type Server struct {
	LoopbackOnly bool

	once         sync.Once
	container    testcontainers.Container
	admin        *sql.DB
	dsn          string
	err          error
	templateOnce sync.Once
	templateErr  error
}

// Run starts both engines during the first tests in coverage shards that
// require them. Each test still waits for its server through Server.Start.
func Run(postgres, sqlServer *Server, run func() int) int {
	var startup sync.WaitGroup
	var pgErr, sqlErr error
	switch os.Getenv("COVERAGE_SHARD") {
	case "api-3", "core", "handlers", "migrations", "repository":
		// Shard selection lists the tests in a separate process.
		flag.Parse()
		if flag.Lookup("test.list").Value.String() == "" &&
			os.Getenv("DURPDEPLOY_RESILIENCE_PROFILE") != "controlled" {
			startup.Go(func() { pgErr = postgres.Start("PostgreSQL") })
			startup.Go(func() { sqlErr = sqlServer.Start("SQLServer") })
		}
	}
	status := run()
	startup.Wait()
	err := errors.Join(pgErr, sqlErr, postgres.Close(), sqlServer.Close())
	if err != nil {
		fmt.Fprintln(os.Stderr, "database fixture setup or cleanup:", err)
		return 1
	}
	return status
}

func (server *Server) Close() error {
	var err error
	if server.admin != nil {
		err = server.admin.Close()
	}
	return errors.Join(err, testutil.TerminateContainer(server.container))
}

func (server *Server) start(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	driver := "sqlserver"
	var err error
	if name == "PostgreSQL" {
		driver = "pgx"
		var pg *postgres.PostgresContainer
		options := []testcontainers.ContainerCustomizer{
			postgres.WithDatabase("postgres"),
			postgres.WithUsername("fixture"),
			postgres.WithPassword(rand.Text()),
			testutil.PostgresStorage(),
			postgres.BasicWaitStrategies(),
		}
		if server.LoopbackOnly {
			options = append(options, testcontainers.WithHostConfigModifier(
				func(config *container.HostConfig) {
					config.PortBindings = network.PortMap{
						network.MustParsePort("5432/tcp"): {
							{HostIP: netip.MustParseAddr("127.0.0.1")},
						},
					}
				},
			))
		}
		pg, err = postgres.Run(ctx,
			"harbor.durp.info/dockerhub/library/postgres:16-alpine",
			options...,
		)
		server.container = pg
		if err == nil {
			server.dsn, err = pg.ConnectionString(ctx, "sslmode=disable")
		}
	} else {
		_, server.dsn, err = testutil.StartSQLServer(ctx,
			"harbor.durp.info/microsoft/mssql/server:2022-latest",
			testutil.SQLServerTmpfs(),
			func(c testcontainers.Container) { server.container = c },
		)
	}
	if err != nil {
		return err
	}
	server.admin, err = sql.Open(driver, server.dsn)
	if err != nil {
		return err
	}
	// Let both repository workers restore and drop independent SQL Server
	// databases. Keep other fixtures on one administration connection.
	if name == "SQLServer" && os.Getenv("COVERAGE_SHARD") == "repository" {
		server.admin.SetMaxOpenConns(2)
	} else {
		server.admin.SetMaxOpenConns(1)
	}
	return server.admin.PingContext(ctx)
}

// DSN creates an empty database for tests that apply their own migrations.
// Close any connections before test cleanup removes the database.
func (server *Server) DSN(t *testing.T, engine string) string {
	t.Helper()
	server.startForTest(t, engine)
	return server.createForTest(t, engine, false)
}

func (server *Server) startForTest(t *testing.T, engine string) {
	t.Helper()
	if err := server.Start(engine); err != nil {
		t.Fatalf("start shared %s fixture: %v", engine, err)
	}
}

// Start lets TestMain start a fixture before the first database request.
func (server *Server) Start(engine string) error {
	if engine != "PostgreSQL" && engine != "SQLServer" {
		return fmt.Errorf("unknown shared database engine %q", engine)
	}
	server.once.Do(func() { server.err = server.start(engine) })
	return server.err
}

func (server *Server) createForTest(
	t *testing.T, engine string, migrated bool,
) string {
	t.Helper()
	database := "fixture_" + strings.ToLower(rand.Text())
	// SQL parameters bind values, so quote the database identifier explicitly.
	quoted := pgx.Identifier{database}.Sanitize()
	if engine == "SQLServer" {
		quoted = (mssql.TSQLQuoter{}).ID(database)
	}
	// Register first so an interrupted setup also removes its database.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if _, err := server.admin.ExecContext(ctx,
			"DROP DATABASE IF EXISTS "+quoted); err != nil {
			t.Errorf("remove %s fixture database: %v", engine, err)
		}
	})
	clauses := []string{"CREATE DATABASE", quoted}
	if migrated && engine == "PostgreSQL" {
		clauses = append(clauses, "TEMPLATE", templateDatabase)
	}
	statement := strings.Join(clauses, " ")
	var args []any
	if migrated && engine == "SQLServer" {
		statement, args = sqlServerRestore(quoted, database)
	}
	if _, err := server.admin.ExecContext(t.Context(), statement,
		args...); err != nil {
		t.Fatalf("create %s fixture database: %v", engine, err)
	}
	dsn, err := server.databaseDSN(engine, database)
	if err != nil {
		t.Fatal(err)
	}
	return dsn
}

func (server *Server) databaseDSN(engine, database string) (string, error) {
	dsn, err := url.Parse(server.dsn)
	if err != nil {
		return "", err
	}
	if engine == "PostgreSQL" {
		dsn.Path = "/" + database
	} else {
		query := dsn.Query()
		query.Set("database", database)
		dsn.RawQuery = query.Encode()
	}
	return dsn.String(), nil
}
