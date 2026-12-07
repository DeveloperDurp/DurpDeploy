package migrate

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"

	"durpdeploy/internal/testutil"
	"durpdeploy/migrations"
)

type remoteClaimTestDB struct {
	name            string
	dsn             string
	driverName      string
	gooseDialect    string
	baselineVersion int64
}

func forEachRemoteClaimDatabase(
	t *testing.T,
	test func(*testing.T, remoteClaimTestDB),
) {
	t.Helper()
	for _, name := range []string{"SQLite", "PostgreSQL", "SQLServer"} {
		t.Run(name, func(t *testing.T) {
			test(t, newRemoteClaimTestDB(t, name))
		})
	}
}

func newRemoteClaimTestDB(t *testing.T, name string) remoteClaimTestDB {
	t.Helper()
	switch name {
	case "SQLite":
		return remoteClaimTestDB{
			name: name,
			dsn: filepath.Join(t.TempDir(), "claims.db") +
				"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)",
			driverName: "sqlite", gooseDialect: "sqlite3", baselineVersion: 27,
		}
	case "PostgreSQL":
		return remoteClaimTestDB{
			name: name, dsn: migrationPostgres.DSN(t, name),
			driverName:   "pgx-qmark",
			gooseDialect: "postgres", baselineVersion: 27,
		}
	case "SQLServer":
		dsn := migrationSQLServer.DSN(t, name)
		config, err := migrationConfig(dsn)
		requireNoError(t, err, "SQL Server migration config")
		return remoteClaimTestDB{
			name: name, dsn: dsn, driverName: config.driverName,
			gooseDialect: "mssql", baselineVersion: 12,
		}
	default:
		t.Fatalf("unknown database %q", name)
		return remoteClaimTestDB{}
	}
}

func (fixture remoteClaimTestDB) openBaseline(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := sql.Open(fixture.driverName, fixture.dsn)
	requireNoError(t, err, "open "+fixture.name)
	t.Cleanup(func() { testutil.Close(t, conn) })
	requireNoError(t, conn.PingContext(t.Context()), "ping "+fixture.name)
	if fixture.gooseDialect == "mssql" {
		config, configErr := migrationConfig(fixture.dsn)
		requireNoError(t, configErr, "SQL Server migration config")
		goose.SetBaseFS(config.migrationFS)
	} else {
		goose.SetBaseFS(migrations.FS)
	}
	requireNoError(t, goose.SetDialect(fixture.gooseDialect), "set dialect")
	requireNoError(
		t,
		goose.UpTo(conn, ".", fixture.baselineVersion),
		"migrate "+fixture.name+" baseline",
	)
	return conn
}
