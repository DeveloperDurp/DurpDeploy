package migrate

import (
	"database/sql"
	"testing"

	"durpdeploy/internal/testutil"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

func TestDeploymentStepRetriesMigrationUpgradeAndRollback(t *testing.T) {
	forEachRemoteClaimDatabase(
		t, func(t *testing.T, fixture remoteClaimTestDB) {
			fixture.baselineVersion = 94
			if fixture.gooseDialect == "mssql" {
				fixture.baselineVersion = 79
			}
			baseline := fixture.openBaseline(t)
			ctx := t.Context()
			for _, statement := range []string{
				"INSERT INTO projects (name) VALUES ('Step selection')",
				"INSERT INTO environments (name) VALUES ('retry-upgrade')",
				"INSERT INTO releases (project_id, version, steps_json) VALUES (1, 'v1', '[]')",
				"INSERT INTO deployments (release_id, environment_id) VALUES (1, 1)",
				`INSERT INTO deployment_steps
				 (deployment_id, step_index, name, script_body, included, skip_reason, requires_previous_staging)
				 VALUES (1, 0, 'Existing exclusion', 'true', 0, 'operator_excluded', 0)`,
			} {
				_, err := baseline.ExecContext(ctx, statement)
				require.NoError(t, err)
			}

			upgraded, err := Run(fixture.dsn)
			require.NoError(t, err)
			t.Cleanup(func() { testutil.Close(t, upgraded) })

			assertExistingSelection := func(conn *sql.DB) {
				t.Helper()
				var reason string
				var included, requiresStaging int
				require.NoError(t, conn.QueryRowContext(
					ctx,
					"SELECT included, skip_reason, requires_previous_staging FROM deployment_steps WHERE deployment_id = 1",
				).Scan(&included, &reason, &requiresStaging))
				require.Zero(t, included)
				require.Equal(t, "operator_excluded", reason)
				require.Zero(t, requiresStaging)
			}
			assertExistingSelection(upgraded)

			_, err = upgraded.ExecContext(ctx, `INSERT INTO deployment_steps
				(deployment_id, step_index, name, script_body, included, skip_reason)
				VALUES (1, 1, 'Retry exclusion', 'true', 0, 'outside_retry')`)
			require.NoError(t, err)
			require.Error(
				t,
				goose.DownTo(upgraded, ".", fixture.baselineVersion),
			)

			_, err = upgraded.ExecContext(
				ctx,
				"DELETE FROM deployment_steps WHERE deployment_id = 1 AND step_index = 1",
			)
			require.NoError(t, err)
			require.NoError(
				t,
				goose.DownTo(upgraded, ".", fixture.baselineVersion),
			)
			assertExistingSelection(upgraded)
		},
	)
}
