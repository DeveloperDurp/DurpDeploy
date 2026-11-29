package migrate

import (
	"database/sql"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/testutil"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

func TestProjectRepositoryDefaultUpgrade(t *testing.T) {
	forEachRemoteClaimDatabase(
		t,
		func(t *testing.T, fixture remoteClaimTestDB) {
			fixture.baselineVersion = 77
			if fixture.gooseDialect == "mssql" {
				fixture.baselineVersion = 62
			}
			baseline := fixture.openBaseline(t)
			t.Cleanup(func() { testutil.Close(t, baseline) })
			_, err := baseline.ExecContext(t.Context(),
				"INSERT INTO projects (name) VALUES ('Existing project')")
			require.NoError(t, err)
			_, err = baseline.ExecContext(t.Context(), `INSERT INTO releases
			(project_id, version, steps_json, repository_url)
			VALUES (1, 'existing', '[]', 'https://example.test/existing')`)
			require.NoError(t, err)

			upgraded, err := Run(fixture.dsn)
			require.NoError(t, err)
			t.Cleanup(func() { testutil.Close(t, upgraded) })
			queries := db.New(upgraded)
			current, err := queries.GetProject(t.Context(), 1)
			require.NoError(t, err)
			require.Empty(t, current.DefaultRepositoryUrl)
			const defaultURL = "https://example.test/default"
			_, err = queries.UpdateProject(t.Context(), db.UpdateProjectParams{
				ID: 1, Name: current.Name,
				DefaultRepositoryUrl: sql.NullString{
					String: defaultURL,
					Valid:  true,
				},
			})
			require.NoError(t, err)

			// The previous startup bundle has no migrations after baselineVersion.
			require.NoError(
				t,
				goose.UpTo(baseline, ".", fixture.baselineVersion,
					goose.WithAllowMissing()),
			)
			// The previous application updates metadata and projects explicit columns.
			var name string
			require.NoError(t, baseline.QueryRowContext(
				t.Context(),
				"UPDATE projects SET name = 'Edited by previous server' WHERE id = 1 RETURNING name",
			).Scan(&name))
			require.Equal(t, "Edited by previous server", name)

			restarted, err := Run(fixture.dsn)
			require.NoError(t, err)
			t.Cleanup(func() { testutil.Close(t, restarted) })
			project, err := db.New(restarted).GetProject(t.Context(), 1)
			require.NoError(t, err)
			require.Equal(t, defaultURL, project.DefaultRepositoryUrl)
			assertLegacyReleaseProvenance(t, restarted)

			require.NoError(
				t,
				goose.DownTo(restarted, ".", fixture.baselineVersion),
			)
			assertLegacyReleaseProvenance(t, restarted)
			recovered, err := Run(fixture.dsn)
			require.NoError(t, err)
			t.Cleanup(func() { testutil.Close(t, recovered) })
			project, err = db.New(recovered).GetProject(t.Context(), 1)
			require.NoError(t, err)
			require.Equal(t, "Edited by previous server", project.Name)
			require.Empty(t, project.DefaultRepositoryUrl)
			assertLegacyReleaseProvenance(t, recovered)
		},
	)
}

func assertLegacyReleaseProvenance(t *testing.T, conn *sql.DB) {
	t.Helper()
	release, err := db.New(conn).GetRelease(t.Context(), 1)
	require.NoError(t, err)
	require.Equal(t, "existing", release.Version)
	require.Equal(t, "[]", release.StepsJson)
	require.Equal(t, "https://example.test/existing", release.RepositoryUrl)
}
