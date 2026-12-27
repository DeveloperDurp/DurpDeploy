//go:build e2e

package api_test

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/testutil/gitfixture"

	"github.com/stretchr/testify/require"
)

func TestGitRunbooksParityAPIWebE2E(t *testing.T) {
	for _, backend := range []string{"SQLite", "PostgreSQL", "SQLServer"} {
		t.Run(backend, func(t *testing.T) {
			app, restart := newProvenanceE2E(t, provenanceDSN(t, backend))
			remote := gitfixture.Start(t)
			remote.EnablePush(t)
			app.h.repo.ArtifactClient.HTTP.Transport = remote.Transport
			stop := startGitPoller(t, app.h)
			f := gitStepsFixture{
				router: app.server.Config.Handler,
				path:   app.base(),
				token:  app.token,
			}
			files := gitRunbookFiles(app.environment.Name)
			sha := remote.Commit(t, files)
			f.expect(t, "PUT", "/steps/git-source", gitsteps.Source{
				RepositoryURL: remote.URL, Branch: "main",
			}, 204, nil)
			p := f.awaitRunbooks(t, sha)
			f.expect(t, "GET", "/steps/git-preview", nil, 409, nil)
			base := strings.TrimPrefix(app.base(), "/api/v1")
			panel := app.web(t, "GET", base+"/edit?section=git", nil, 200)
			require.Contains(t, panel, p.Token)
			require.Contains(t, panel, base+bookExport)
			form := url.Values{"preview_token": {p.Token}}
			app.web(t, "POST", base+bookImport, form, 303)
			app.web(t, "POST", base+bookImport, form, 409)
			path, version := f.gitBook(t)
			archive := app.web(t, "GET", base+bookExport, nil, 200)
			export := exportedGitFiles(t, []byte(archive))
			require.Contains(t, export[bookManifest], "Backup")
			result := app.web(t, "POST", base+bookExport+"/push",
				url.Values{"branch": {"web-export"}}, 200)
			require.Contains(t, result, "Pushed branch <code>web-export</code>")
			for name, content := range export {
				require.Equal(
					t,
					strings.TrimSpace(content),
					remote.ReadBranchFile(t, "web-export", name),
				)
			}
			web := base + path
			schedule := f.gitSchedule(t, path)
			control := fmt.Sprintf("%s/schedules/%d", web, schedule.ID)
			app.web(t, "GET", web+"/edit", nil, 303)
			app.web(t, "POST", web+"/delete", nil, 409)
			app.web(t, "POST", control+"/disable", nil, 409)
			app.web(t, "POST", control+"/pause", nil, 303)
			if backend == "PostgreSQL" {
				checkPausedRetargetLock(t, app.h.repo, f.gitSchedule(t, path))
			}
			envPath := fmt.Sprintf(
				"/api/v1/environments/%d",
				app.environment.ID,
			)
			require.Contains(
				t,
				string(app.api(t, "DELETE", envPath, nil, 409)),
				"locally paused",
			)
			// A removed schedule still carries the pause if Git restores its name.
			original := files[bookManifest]
			files[bookManifest], _, _ = strings.Cut(original, "    schedules:")
			for _, branch := range []string{"no-schedule", "restored"} {
				sha := remote.Commit(t, files)
				remote.Branch(t, branch)
				f.expect(t, "PUT", "/steps/git-source", gitsteps.Source{
					RepositoryURL: remote.URL, Branch: branch,
				}, 204, nil)
				p := f.awaitRunbooks(t, sha)
				f.expect(
					t,
					"POST",
					bookImport,
					gitStepsInput{Preview: p.Token},
					200,
					nil,
				)
				require.Contains(
					t,
					string(app.api(t, "DELETE", envPath, nil, 409)),
					"locally paused",
				)
				files[bookManifest] = original
			}
			stop()
			restart()
			f.router = app.server.Config.Handler
			detail := app.web(t, "GET", web, nil, 200)
			require.Contains(t, detail, "Paused locally")
			require.Contains(t, detail, control+"/resume")
			require.Contains(t, detail, sha)
			require.NotContains(t, detail, web+"/edit")
			require.NotContains(t, detail, control+"/disable")
			require.Zero(t, f.gitSchedule(t, path).Enabled)
			app.web(t, "POST", control+"/resume", nil, 303)
			require.EqualValues(t, 1, f.gitSchedule(t, path).Enabled)

			// A blocked deletion must roll back the other runbook in the same batch.
			checkRemovalBatch(t, app, f, remote, version, path)
		})
	}
}

func checkRemovalBatch(t *testing.T, app *artifactE2E, f gitStepsFixture,
	remote gitfixture.Remote, version db.RunbookVersion, path string) {
	t.Helper()
	app.h.repo.ArtifactClient.HTTP.Transport = remote.Transport
	startGitPoller(t, app.h)
	files := gitRunbookFiles(app.environment.Name)
	files[bookManifest] = strings.Replace(
		files[bookManifest],
		"name: Backup",
		"name: Archive",
		1,
	)
	sha := remote.Commit(t, files)
	remote.Branch(t, "replacement")
	f.expect(t, "PUT", "/steps/git-source", gitsteps.Source{
		RepositoryURL: remote.URL, Branch: "replacement",
	}, 204, nil)
	p := f.awaitRunbooks(t, sha)
	require.True(t, p.Delete)
	input := map[string]any{"preview_token": p.Token}
	f.expect(t, "POST", bookImport, input, 409, nil)
	active, _, err := app.h.repo.CreateRunbookExecution(t.Context(),
		repository.RunbookExecutionRequest{
			ProjectID: app.project.ID, RunbookID: version.RunbookID,
			EnvironmentID: app.environment.ID,
		})
	require.NoError(t, err)
	input["confirm_deletion"] = true
	f.expect(t, "POST", bookImport, input, 409, nil)
	_, unchanged := f.gitBook(t)
	require.Equal(t, version, unchanged)
	require.EqualValues(t, 1, f.gitSchedule(t, path).Enabled)
	q := app.h.repo.Queries
	require.NoError(
		t,
		q.UpdateDeploymentStatus(t.Context(), db.UpdateDeploymentStatusParams{
			ID: active.DeploymentID, Status: "succeeded",
		}),
	)
	f.expect(t, "POST", bookImport, input, 200, nil)
	f.expect(t, "GET", path, nil, 404, nil)
	history := fmt.Sprintf("/runbook-executions/%d", active.ID)
	var execution db.GetRunbookExecutionRow
	f.expect(t, "GET", history, nil, 200, &execution)
	require.Equal(t, version.ID, execution.RunbookVersionID)
	replacement, _ := f.gitBook(t)
	require.NotEqual(t, path, replacement)
	schedules, err := q.ListRunbookSchedules(t.Context(), version.RunbookID)
	require.NoError(t, err)
	require.Len(t, schedules, 1)
	require.Zero(t, schedules[0].Enabled)
	retained, err := q.GetLatestRunbookVersion(t.Context(), version.RunbookID)
	require.NoError(t, err)
	require.Equal(t, version, retained)
}

// Hold the same non-key lock as DeleteEnvironment between its reference
// check and its DELETE. PostgreSQL permits concurrent foreign key checks.
func checkPausedRetargetLock(
	t *testing.T,
	repo *repository.Repository,
	row db.RunbookSchedule,
) {
	t.Helper()
	ctx := t.Context()
	dest, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "Retarget"},
	)
	require.NoError(t, err)
	deletion, err := repo.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = deletion.Rollback() }()
	_, err = repo.Queries.WithTx(deletion).
		LockDeploymentEnvironment(ctx, dest.ID)
	require.NoError(t, err)
	approval, err := repo.DB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = approval.Rollback() }()
	_, err = approval.ExecContext(ctx, "SET LOCAL lock_timeout = '500ms'")
	require.NoError(t, err)
	row.EnvironmentID = dest.ID
	err = repository.SaveGitSchedule(ctx, repo.Queries.WithTx(approval), row)
	var state interface{ SQLState() string }
	require.ErrorAs(t, err, &state)
	require.Equal(t, "55P03", state.SQLState())
}
