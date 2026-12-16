package sqlitefixture_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"durpdeploy/internal/testutil/sqlitefixture"
)

func TestMemoryRestoresIndependentDatabases(t *testing.T) {
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := sqlitefixture.Memory(t)
			var path string
			require.NoError(t, db.QueryRow(
				"SELECT file FROM pragma_database_list WHERE name = 'main'",
			).Scan(&path))
			require.Empty(t, path)
			var enabled int
			require.NoError(t, db.QueryRow("PRAGMA foreign_keys").
				Scan(&enabled))
			require.Equal(t, 1, enabled)
			_, err := db.Exec("INSERT INTO projects(id, name) VALUES(1, 'p')")
			require.NoError(t, err)
		})
	}
}

func TestOpenPreservesPragmasAndIsolation(t *testing.T) {
	scratch := filepath.Join(t.TempDir(), "scratch#%20")
	require.NoError(t, os.Mkdir(scratch, 0o700))
	t.Setenv("DURPDEPLOY_GO_TEST_DIRECTORY", scratch)
	const settings = "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&"
	for _, tc := range []struct{ name, mode, pragmas string }{
		{"default", "wal", ""},
		{"WAL", "wal", settings + "_pragma=journal_mode(wal)"},
		{"DELETE", "delete", settings + "_pragma=journal_mode(delete)"},
		{"web", "wal", sqlitefixture.WebPragmas},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "test#%20.db")
			conn := sqlitefixture.Open(t, path, tc.pragmas)
			var opened string
			require.NoError(t, conn.QueryRow(
				"SELECT file FROM pragma_database_list WHERE name = 'main'",
			).Scan(&opened))
			expectedFile, err := os.Stat(path)
			require.NoError(t, err)
			actualFile, err := os.Stat(opened)
			require.NoError(t, err)
			require.True(t, os.SameFile(expectedFile, actualFile),
				"opened %q for fixture %q", opened, path)
			var actualMode string
			var foreignKeys, timeout, synchronous, count int
			require.NoError(t, conn.QueryRow("PRAGMA journal_mode").
				Scan(&actualMode))
			require.Equal(t, tc.mode, strings.ToLower(actualMode))
			require.NoError(t, conn.QueryRow("PRAGMA foreign_keys").
				Scan(&foreignKeys))
			require.Equal(t, 1, foreignKeys)
			require.NoError(t, conn.QueryRow("PRAGMA busy_timeout").
				Scan(&timeout))
			require.Equal(t, 5000, timeout)
			require.NoError(t, conn.QueryRow("PRAGMA synchronous").
				Scan(&synchronous))
			if tc.name == "web" {
				require.Equal(t, 1, synchronous, "expected NORMAL sync")
			} else {
				require.NotZero(t, synchronous)
			}
			require.NoError(t, conn.QueryRow("SELECT count(*) FROM projects").
				Scan(&count))
			require.Zero(t, count)
			_, err = conn.Exec("INSERT INTO projects(name) VALUES('isolated')")
			require.NoError(t, err)
		})
	}
}
