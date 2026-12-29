package migrate

import (
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/testutil"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

func TestProjectGitStepsAppliedRevisionUpgrade(t *testing.T) {
	forEachRemoteClaimDatabase(
		t, func(t *testing.T, fixture remoteClaimTestDB) {
			fixture.baselineVersion = 88
			if fixture.gooseDialect == "mssql" {
				fixture.baselineVersion = 73
			}
			baseline := fixture.openBaseline(t)
			t.Cleanup(func() { testutil.Close(t, baseline) })
			ctx := t.Context()
			_, err := baseline.ExecContext(
				ctx,
				"INSERT INTO projects (name) VALUES ('Existing Git source')",
			)
			require.NoError(t, err)
			const source = `{"repository_url":"https://git.example.test/repo.git","branch":"main"}`
			_, err = baseline.ExecContext(ctx, `INSERT INTO project_git_steps
				(project_id, generation, source_json, next_check_at, applied_sha)
				VALUES (1, 'existing', ?, 1, 'old-commit')`, source)
			require.NoError(t, err)
			upgraded, err := Run(fixture.dsn)
			require.NoError(t, err)
			t.Cleanup(func() { testutil.Close(t, upgraded) })
			q := db.New(upgraded)
			row, err := q.GetProjectGitSteps(ctx, 1)
			require.NoError(t, err)
			require.Equal(t, source, row.SourceJson)
			require.Equal(t, "existing", row.Generation)
			require.Equal(t, "old-commit", row.AppliedSha)
			require.Empty(t, row.AppliedStepsRevision)
			require.NoError(t, q.SetAppliedProjectGitSHA(
				ctx, db.SetAppliedProjectGitSHAParams{
					ProjectID: 1, AppliedSha: "old-commit",
					AppliedStepsRevision: "new-revision",
				},
			))
			require.NoError(t, goose.DownTo(
				upgraded, ".", fixture.baselineVersion,
			))
			var retained string
			require.NoError(t, upgraded.QueryRowContext(
				ctx,
				"SELECT source_json FROM project_git_steps WHERE project_id = 1",
			).Scan(&retained))
			require.Equal(t, source, retained)
		},
	)
}

func TestFailedGitPreviewUpgrade(t *testing.T) {
	forEachRemoteClaimDatabase(
		t,
		func(t *testing.T, fixture remoteClaimTestDB) {
			fixture.baselineVersion = 103
			if fixture.gooseDialect == "mssql" {
				fixture.baselineVersion = 88
			}
			baseline := fixture.openBaseline(t)
			ctx := t.Context()
			_, err := baseline.ExecContext(ctx, `INSERT INTO projects (name)
			VALUES ('Rejected steps'), ('Valid runbooks')`)
			require.NoError(t, err)
			_, err = baseline.ExecContext(ctx, `INSERT INTO project_git_steps
			(project_id, generation, source_json, next_check_at, last_error,
			runbooks_checked_sha, pending_runbooks, applied_runbooks_sha)
			VALUES (1, 'one', '{}', 10, 'invalid steps', 'bad', '[]', 'prior'),
			       (2, 'two', '{}', 20, '', 'good', '[]', 'prior')`)
			require.NoError(t, err)
			_, err = baseline.ExecContext(ctx, `INSERT INTO releases
			(project_id, version, steps_json) VALUES (1, 'saved', '[]')`)
			require.NoError(t, err)

			upgraded, err := Run(fixture.dsn)
			require.NoError(t, err)
			t.Cleanup(func() { testutil.Close(t, upgraded) })
			q := db.New(upgraded)
			rejected, err := q.GetProjectGitSteps(ctx, 1)
			require.NoError(t, err)
			require.Empty(t, rejected.RunbooksCheckedSha)
			require.Empty(t, rejected.PendingRunbooks)
			require.Zero(t, rejected.NextCheckAt)
			require.Equal(t, "prior", rejected.AppliedRunbooksSha)
			valid, err := q.GetProjectGitSteps(ctx, 2)
			require.NoError(t, err)
			require.Equal(t, "good", valid.RunbooksCheckedSha)
			require.Equal(t, "[]", valid.PendingRunbooks)
			require.EqualValues(t, 20, valid.NextCheckAt)
			release, err := q.GetRelease(ctx, 1)
			require.NoError(t, err)
			require.Equal(t, "saved", release.Version)
			require.Equal(t, "[]", release.StepsJson)
		},
	)
}
