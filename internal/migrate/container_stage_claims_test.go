package migrate

import (
	"database/sql"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/testutil"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

func TestStageClaimUpgradeAndRecoveryParity(t *testing.T) {
	forEachRemoteClaimDatabase(
		t,
		func(t *testing.T, fixture remoteClaimTestDB) {
			fixture.baselineVersion = 86
			if fixture.gooseDialect == "mssql" {
				fixture.baselineVersion = 71
			}
			conn := fixture.openBaseline(t)
			t.Cleanup(func() { testutil.Close(t, conn) })
			ctx := t.Context()
			for _, query := range []string{
				"INSERT INTO projects(name) VALUES('stage-claim')",
				"INSERT INTO environments(name) VALUES('stage-claim')",
				"INSERT INTO releases(project_id,version,steps_json) VALUES(1,'stage-claim','[]')",
				"INSERT INTO deployments(release_id,environment_id,status,container_namespace) VALUES(1,1,'cleanup_unconfirmed','podman:fixture')",
			} {
				_, err := conn.ExecContext(ctx, query)
				require.NoError(t, err)
			}
			q := db.New(conn)
			intent := db.BeginContainerCreateParams{
				DeploymentID: 1,
				Namespace:    "podman:fixture",
				ObjectKind:   "container",
				ObjectName:   "attempt",
			}
			require.NoError(t, q.BeginContainerCreate(ctx, intent))
			require.NoError(t, goose.UpTo(conn, ".", fixture.baselineVersion+1))
			claim := db.RecordContainerStageClaimParams{
				DeploymentID: 1,
				Namespace:    intent.Namespace,
				VolumeName:   "stage",
			}
			require.NoError(t, q.RecordContainerStageClaim(ctx, claim))
			clear := db.ReleaseContainerStageClaimsParams{
				DeploymentID: 1,
				Namespace:    intent.Namespace,
			}
			n, err := q.ReleaseContainerStageClaims(ctx, clear)
			require.NoError(t, err)
			require.Zero(t, n)
			claims, err := q.ListContainerStageClaims(ctx, intent.Namespace)
			require.NoError(t, err)
			require.Len(t, claims, 1)
			require.Error(t, goose.DownTo(conn, ".", fixture.baselineVersion))
			n, err = q.SettleContainerCreate(
				ctx,
				db.SettleContainerCreateParams(intent),
			)
			require.NoError(t, err)
			require.EqualValues(t, 1, n)
			require.NoError(t, goose.Up(conn, "."))
			confirm := db.ConfirmContainerCleanupParams{
				Now: sql.NullInt64{Int64: 1, Valid: true},
				Namespace: sql.NullString{
					String: intent.Namespace,
					Valid:  true,
				},
			}
			recovered, err := q.ConfirmContainerCleanup(ctx, confirm)
			require.NoError(t, err)
			require.Empty(t, recovered)
			n, err = q.ReleaseContainerStageClaims(ctx, clear)
			require.NoError(t, err)
			require.EqualValues(t, 1, n)
			recovered, err = q.ConfirmContainerCleanup(ctx, confirm)
			require.NoError(t, err)
			require.Len(t, recovered, 1)
			require.NoError(t, goose.DownTo(conn, ".", fixture.baselineVersion))
		},
	)
}
