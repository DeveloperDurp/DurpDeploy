package migrate

import (
	"testing"

	"github.com/pressly/goose/v3"

	"durpdeploy/internal/testutil"
)

func TestUserPreferencesMigration(t *testing.T) {
	forEachRemoteClaimDatabase(
		t,
		func(t *testing.T, fixture remoteClaimTestDB) {
			fixture.baselineVersion = 97
			if fixture.gooseDialect == "mssql" {
				fixture.baselineVersion = 82
			}
			conn := fixture.openBaseline(t)
			defer testutil.Close(t, conn)
			ctx := t.Context()

			var userID int64
			requireNoError(
				t,
				conn.QueryRowContext(
					ctx,
					`INSERT INTO users(email, password_hash, name, role)
					VALUES (?, ?, ?, ?) RETURNING id`,
					"prefs-upgrade@example.test",
					"hash",
					"Prefs Upgrade",
					"viewer",
				).Scan(&userID),
				"seed baseline user",
			)

			requireNoError(
				t,
				goose.UpTo(conn, ".", fixture.baselineVersion+1),
				"apply user preferences migration",
			)

			var theme, density string
			requireNoError(
				t,
				conn.QueryRowContext(
					ctx,
					"SELECT theme, ui_density FROM users WHERE id = ?",
					userID,
				).Scan(&theme, &density),
				"read preference defaults",
			)
			if theme != "mocha" || density != "relaxed" {
				t.Fatalf(
					"defaults = (%q, %q), want (mocha, relaxed)",
					theme,
					density,
				)
			}

			if _, err := conn.ExecContext(
				ctx,
				"UPDATE users SET theme = ? WHERE id = ?",
				"neon",
				userID,
			); err == nil {
				t.Fatal("invalid theme bypassed CHECK constraint")
			}
			if _, err := conn.ExecContext(
				ctx,
				"UPDATE users SET ui_density = ? WHERE id = ?",
				"giant",
				userID,
			); err == nil {
				t.Fatal("invalid ui_density bypassed CHECK constraint")
			}
		},
	)
}
