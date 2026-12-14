package migrate

import (
	"testing"

	"durpdeploy/internal/testutil"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

func TestArtifactGateNoChangesMigrationUpgradeAndRollback(t *testing.T) {
	forEachRemoteClaimDatabase(
		t, func(t *testing.T, fixture remoteClaimTestDB) {
			fixture.baselineVersion = 91
			if fixture.gooseDialect == "mssql" {
				fixture.baselineVersion = 76
			}
			baseline := fixture.openBaseline(t)
			t.Cleanup(func() { testutil.Close(t, baseline) })
			ctx := t.Context()

			upgraded, err := Run(fixture.dsn)
			require.NoError(t, err)
			t.Cleanup(func() { testutil.Close(t, upgraded) })

			// Safe rollback succeeds when no new toggle or classification data exists.
			require.NoError(
				t,
				goose.DownTo(upgraded, ".", fixture.baselineVersion),
			)

			// Re-upgrade, insert an enabled toggle, and confirm rollback refuses data loss.
			reupgraded, err := Run(fixture.dsn)
			require.NoError(t, err)
			t.Cleanup(func() { testutil.Close(t, reupgraded) })
			_, err = reupgraded.ExecContext(
				ctx,
				"INSERT INTO projects (name) VALUES ('No-change guard project')",
			)
			require.NoError(t, err)
			_, err = reupgraded.ExecContext(
				ctx,
				`INSERT INTO steps (project_id, name, script_body, sort_order, approval_artifact_path, approval_review_path, approval_review_format, skip_approval_when_no_changes)
				 VALUES (1, 'Plan', 'true', 1, 'tfplan', 'review.json', 'terraform', 1)`,
			)
			require.NoError(t, err)
			require.Error(
				t,
				goose.DownTo(reupgraded, ".", fixture.baselineVersion),
			)
		},
	)
}
