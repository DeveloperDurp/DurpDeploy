package migrate

import (
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"testing"

	"durpdeploy/internal/mssqldriver"
	"durpdeploy/internal/testutil"
	"durpdeploy/internal/testutil/dbfixture"
)

var migrationPostgres, migrationSQLServer dbfixture.Server

func TestMain(m *testing.M) {
	status := m.Run()
	for _, server := range []*dbfixture.Server{
		&migrationPostgres, &migrationSQLServer,
	} {
		if err := server.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "remove migration fixture server:", err)
			status = 1
		}
	}
	os.Exit(status)
}

func newPostgresTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := migrationPostgres.MigratedDSN(t, "PostgreSQL", Run)
	return openMigratedTestDB(t, "pgx-qmark", dsn)
}

func newSQLServerTestDB(t *testing.T, fixtureFS ...fs.FS) *sql.DB {
	t.Helper()
	if len(fixtureFS) == 0 {
		dsn := migrationSQLServer.MigratedDSN(t, "SQLServer", Run)
		return openMigratedTestDB(
			t, mssqldriver.DriverName, dsnWithSecureDefaults(dsn),
		)
	}
	dsn := migrationSQLServer.DSN(t, "SQLServer")
	config, err := migrationConfig(dsn)
	requireNoError(t, err, "migration configuration")
	db, err := runMigrations(
		config.dsn, config.driverName, config.gooseDialect, fixtureFS[0],
	)
	requireNoError(t, err, "migrate SQL Server")
	t.Cleanup(func() { testutil.Close(t, db) })
	return db
}

func migrateTestDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := Run(dsn)
	requireNoError(t, err, "migrate test database")
	t.Cleanup(func() { requireNoError(t, db.Close(), "close test database") })
	return db
}

func openMigratedTestDB(t *testing.T, driver, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	requireNoError(t, err, "open migrated test database")
	t.Cleanup(func() { requireNoError(t, db.Close(), "close test database") })
	err = db.PingContext(t.Context())
	requireNoError(t, err, "ping migrated test database")
	return db
}
