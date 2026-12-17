package migrate

import (
	"testing"

	"github.com/pressly/goose/v3"

	"durpdeploy/internal/testutil"
)

func TestAutoDeployStageOneMigration(t *testing.T) {
	forEachRemoteClaimDatabase(
		t,
		func(t *testing.T, fixture remoteClaimTestDB) {
			fixture.baselineVersion = 95
			if fixture.gooseDialect == "mssql" {
				fixture.baselineVersion = 80
			}
			conn := fixture.openBaseline(t)
			defer testutil.Close(t, conn)
			ctx := t.Context()

			var projectID, envID, lcID, stageID int64
			requireNoError(
				t,
				conn.QueryRowContext(
					ctx,
					"INSERT INTO projects(name) VALUES (?) RETURNING id",
					"auto-deploy-upgrade",
				).Scan(&projectID),
				"seed project",
			)
			requireNoError(
				t,
				conn.QueryRowContext(
					ctx,
					"INSERT INTO environments(name) VALUES (?) RETURNING id",
					"dev",
				).Scan(&envID),
				"seed env",
			)
			requireNoError(
				t,
				conn.QueryRowContext(
					ctx,
					"INSERT INTO lifecycles(name) VALUES (?) RETURNING id",
					"standard",
				).Scan(&lcID),
				"seed lifecycle",
			)
			requireNoError(
				t,
				conn.QueryRowContext(
					ctx,
					`INSERT INTO lifecycle_stages
					(lifecycle_id, environment_id, sort_order, requires_approval)
					VALUES (?, ?, 1, 0) RETURNING id`,
					lcID, envID,
				).Scan(&stageID),
				"seed stage",
			)

			requireNoError(
				t,
				goose.UpTo(conn, ".", fixture.baselineVersion+1),
				"apply auto-deploy migration",
			)

			var autoDeploy, autoDeployDisabled int64
			requireNoError(
				t,
				conn.QueryRowContext(
					ctx,
					"SELECT auto_deploy FROM lifecycle_stages WHERE id = ?",
					stageID,
				).Scan(&autoDeploy),
				"read auto_deploy default",
			)
			requireNoError(
				t,
				conn.QueryRowContext(
					ctx,
					"SELECT auto_deploy_disabled FROM projects WHERE id = ?",
					projectID,
				).Scan(&autoDeployDisabled),
				"read auto_deploy_disabled default",
			)
			if autoDeploy != 0 || autoDeployDisabled != 0 {
				t.Fatalf(
					"defaults = (%d, %d), want (0, 0)",
					autoDeploy, autoDeployDisabled,
				)
			}

			// CHECK constraints reject non-boolean values.
			if _, err := conn.ExecContext(
				ctx,
				"UPDATE lifecycle_stages SET auto_deploy = 2 WHERE id = ?",
				stageID,
			); err == nil {
				t.Fatal("expected CHECK constraint failure for auto_deploy=2")
			}
			if _, err := conn.ExecContext(
				ctx,
				"UPDATE projects SET auto_deploy_disabled = 2 WHERE id = ?",
				projectID,
			); err == nil {
				t.Fatal(
					"expected CHECK constraint failure for auto_deploy_disabled=2",
				)
			}

			// Down migration cleanly reverts both additive columns.
			requireNoError(
				t,
				goose.DownTo(conn, ".", fixture.baselineVersion),
				"rollback auto-deploy migration",
			)
			requireNoError(
				t,
				goose.UpTo(conn, ".", fixture.baselineVersion+1),
				"re-apply auto-deploy migration",
			)
		},
	)
}
