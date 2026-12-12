package migrate

import (
	"database/sql"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/testutil"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

func TestQueueOperatorResolutionMigrationParity(t *testing.T) {
	forEachRemoteClaimDatabase(
		t,
		func(t *testing.T, fixture remoteClaimTestDB) {
			fixture.baselineVersion = 89
			if fixture.gooseDialect == "mssql" {
				fixture.baselineVersion = 74
			}
			conn := fixture.openBaseline(t)
			t.Cleanup(func() { testutil.Close(t, conn) })
			ctx := t.Context()
			for _, query := range []string{
				"INSERT INTO projects(name) VALUES('queue-override')",
				"INSERT INTO environments(name) VALUES('queue-override')",
				"INSERT INTO releases(project_id,version,steps_json) VALUES(1,'v1','[]')",
				"INSERT INTO agents(id,name,endpoint,status) VALUES('a1','a1','https://a1.invalid','revoked')",
				"INSERT INTO deployments(release_id,environment_id,status,assigned_agent_id) VALUES(1,1,'failed','a1')",
			} {
				_, err := conn.ExecContext(ctx, query)
				require.NoError(t, err)
			}
			require.NoError(t, goose.UpTo(conn, ".", fixture.baselineVersion+1))
			q := db.New(conn)
			require.NoError(
				t,
				q.MarkDeploymentCleanupOverridden(
					ctx,
					db.MarkDeploymentCleanupOverriddenParams{
						Now:          sql.NullInt64{Int64: 500, Valid: true},
						DeploymentID: 1,
					},
				),
			)
			// Rollback refuses to drop non-null operator override evidence.
			require.Error(t, goose.DownTo(conn, ".", fixture.baselineVersion))
			_, err := conn.ExecContext(
				ctx,
				"UPDATE deployments SET cleanup_overridden_at = NULL WHERE id = 1",
			)
			require.NoError(t, err)
			require.NoError(
				t,
				goose.DownTo(conn, ".", fixture.baselineVersion),
			)
		},
	)
}
