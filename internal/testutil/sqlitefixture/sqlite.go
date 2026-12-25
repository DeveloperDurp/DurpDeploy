// Package sqlitefixture provides isolated copies of a migrated test database.
package sqlitefixture

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"durpdeploy/internal/migrate"
)

// WebPragmas lets the web and API fixtures read committed data during writes.
// NORMAL sync moves disk flushes from individual commits to WAL checkpoints.
const WebPragmas = "_pragma=foreign_keys(1)&" +
	"_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&" +
	"_pragma=synchronous(NORMAL)"

var schema = sync.OnceValues(func() (data []byte, err error) {
	if os.Getenv("DURPDEPLOY_TEST_SQLITE_TEMPLATE") != "true" {
		return NewTemplate()
	}
	// Go places source-built test binaries in separate temporary directories.
	root, err := os.OpenRoot(os.Getenv("CI_PROJECT_DIR"))
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	return root.ReadFile("artifacts/browser-bin/api.test.db")
})

// NewTemplate applies the embedded migrations to a new, empty SQLite file.
func NewTemplate() (data []byte, err error) {
	scratch := os.Getenv("DURPDEPLOY_GO_TEST_DIRECTORY")
	if scratch == "" {
		scratch = os.TempDir()
	}
	root, err := os.OpenRoot(scratch)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	directory := "sqlite-template-" + rand.Text()
	if err := root.Mkdir(directory, 0700); err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, root.RemoveAll(directory)) }()
	path := filepath.Join(directory, "template.db")
	// The scratch template is disposable. Copies use their own pragmas.
	dsn := fileDSN(filepath.Join(scratch, path)) +
		"?_pragma=foreign_keys(1)&_pragma=synchronous(OFF)"
	conn, err := migrate.Run(dsn)
	if err != nil {
		return nil, err
	}
	// Close before copying so each fixture receives a complete, empty schema.
	if err := Close(conn); err != nil {
		return nil, err
	}
	return root.ReadFile(path)
}

// DSN copies the blank schema to a new file owned by the caller's test.
// An empty pragmas string uses the application's SQLite defaults.
// The caller closes its connections before removing the containing directory.
func DSN(t *testing.T, path, pragmas string) string {
	t.Helper()
	data, err := schema()
	if err != nil {
		t.Fatalf("migrate fixture template: %v", err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	dsn := fileDSN(path)
	if pragmas != "" {
		dsn += "?" + pragmas
	}
	return dsn
}

func fileDSN(path string) string {
	file := url.URL{Path: filepath.ToSlash(path)}
	return "file:" + file.EscapedPath()
}

// Open opens an isolated migrated database and drains it during test cleanup.
func Open(t *testing.T, path, pragmas string) *sql.DB {
	t.Helper()
	// Only the template needs migrations. Keep the startup connection settings.
	dsn := migrate.SQLiteDSNWithDefaults(DSN(t, path, pragmas))
	return open(t, dsn)
}

// Memory restores a private copy of the migrated schema into SQLite memory.
func Memory(t *testing.T) *sql.DB {
	t.Helper()
	data, err := schema()
	if err != nil {
		t.Fatalf("migrate fixture template: %v", err)
	}
	db := open(t, ":memory:?_pragma=foreign_keys(1)")
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = conn.Raw(func(driver any) error {
		// The SQLite driver copies the bytes into its own resizable buffer.
		return driver.(interface{ Deserialize([]byte) error }).Deserialize(data)
	})
	if err := errors.Join(err, conn.Close()); err != nil {
		t.Fatalf("restore in-memory SQLite fixture: %v", err)
	}
	return db
}

func open(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open migrated fixture: %v", err)
	}
	t.Cleanup(func() {
		if err := Close(conn); err != nil {
			t.Errorf("close fixture: %v", err)
		}
	})
	if err := conn.PingContext(t.Context()); err != nil {
		t.Fatalf("connect to migrated fixture: %v", err)
	}
	return conn
}

// Close waits for active writes before the caller removes the database files.
func Close(conn *sql.DB) error {
	if err := conn.Close(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for conn.Stats().OpenConnections != 0 {
		select {
		case <-ctx.Done():
			return fmt.Errorf("drain fixture connections: %w", ctx.Err())
		case <-ticker.C:
		}
	}
	return nil
}
