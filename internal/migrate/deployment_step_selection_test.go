package migrate

import (
	"testing"

	"durpdeploy/internal/testutil"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

func TestDeploymentStepSelectionMigrationUpgradeAndRollback(t *testing.T) {
	forEachRemoteClaimDatabase(
		t, func(t *testing.T, fixture remoteClaimTestDB) {
			fixture.baselineVersion = 93
			if fixture.gooseDialect == "mssql" {
				fixture.baselineVersion = 78
			}
			baseline := fixture.openBaseline(t)
			t.Cleanup(func() { testutil.Close(t, baseline) })
			ctx := t.Context()

			upgraded, err := Run(fixture.dsn)
			require.NoError(t, err)
			t.Cleanup(func() { testutil.Close(t, upgraded) })

			// Safe rollback succeeds when no step-selection or independent
			// staging data exists.
			require.NoError(
				t,
				goose.DownTo(upgraded, ".", fixture.baselineVersion),
			)

			// Re-upgrade, insert an independent step, and confirm rollback
			// refuses data loss.
			reupgraded, err := Run(fixture.dsn)
			require.NoError(t, err)
			t.Cleanup(func() { testutil.Close(t, reupgraded) })
			_, err = reupgraded.ExecContext(
				ctx,
				"INSERT INTO projects (name) VALUES ('Step selection guard')",
			)
			require.NoError(t, err)
			_, err = reupgraded.ExecContext(
				ctx,
				`INSERT INTO steps (project_id, name, script_body, sort_order, requires_previous_staging)
				 VALUES (1, 'Independent', 'true', 1, 0)`,
			)
			require.NoError(t, err)
			require.Error(
				t,
				goose.DownTo(reupgraded, ".", fixture.baselineVersion),
			)
		},
	)
}
