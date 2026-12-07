package dbfixture

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"
)

const (
	templateDatabase = "fixture_schema"
	sqlServerData    = "/var/opt/mssql/data/"
	sqlServerBackup  = sqlServerData + templateDatabase + ".bak"
	sqlServerLog     = templateDatabase + "_log"
)

// MigratedDSN copies a migrated database template to an independent database.
// The migrate function must return the migrated connection for this server.
// Close any connections before test cleanup removes the database.
func (server *Server) MigratedDSN(
	t *testing.T, engine string, migrate func(string) (*sql.DB, error),
) string {
	t.Helper()
	server.startForTest(t, engine)
	server.templateOnce.Do(func() {
		server.templateErr = server.prepareTemplate(engine, migrate)
	})
	if server.templateErr != nil {
		t.Fatalf("prepare %s fixture template: %v", engine, server.templateErr)
	}
	return server.createForTest(t, engine, true)
}

func (server *Server) prepareTemplate(
	engine string, migrate func(string) (*sql.DB, error),
) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	statement := "CREATE DATABASE " + templateDatabase
	if engine == "SQLServer" {
		// Fix logical names so every restore can move both files.
		statement += " ON (NAME = " + templateDatabase +
			", FILENAME = '" + sqlServerData + templateDatabase + ".mdf')" +
			" LOG ON (NAME = " + sqlServerLog +
			", FILENAME = '" + sqlServerData + sqlServerLog + ".ldf')"
	}
	if _, err := server.admin.ExecContext(ctx, statement); err != nil {
		return fmt.Errorf("create template database: %w", err)
	}
	dsn, err := server.databaseDSN(engine, templateDatabase)
	if err != nil {
		return err
	}
	conn, err := migrate(dsn)
	if err != nil {
		return fmt.Errorf("migrate template database: %w", err)
	}
	if err := conn.Close(); err != nil {
		return fmt.Errorf("close template connection: %w", err)
	}
	if engine == "PostgreSQL" {
		_, err := server.admin.ExecContext(ctx,
			"ALTER DATABASE "+templateDatabase+" ALLOW_CONNECTIONS false")
		return err
	}
	// The backup belongs to the isolated container and is removed with it.
	if _, err := server.admin.ExecContext(ctx,
		"BACKUP DATABASE "+templateDatabase+
			" TO DISK = @p1 WITH COPY_ONLY, CHECKSUM", sqlServerBackup,
	); err != nil {
		return fmt.Errorf("back up template database: %w", err)
	}
	_, err = server.admin.ExecContext(ctx, "DROP DATABASE "+templateDatabase)
	return err
}

func sqlServerRestore(quoted, database string) (string, []any) {
	return "RESTORE DATABASE " + quoted + " FROM DISK = @p1 WITH CHECKSUM, " +
			"MOVE '" + templateDatabase + "' TO @p2, " +
			"MOVE '" + sqlServerLog + "' TO @p3",
		[]any{
			sqlServerBackup,
			sqlServerData + database + ".mdf",
			sqlServerData + database + "_log.ldf",
		}
}
