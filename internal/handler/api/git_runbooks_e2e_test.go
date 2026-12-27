package api_test

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"

	"github.com/stretchr/testify/require"
)

const (
	bookManifest = ".durpdeploy/runbooks/runbooks.yaml"
	bookPreview  = "/runbooks/git-preview"
	bookImport   = "/runbooks/git-import"
	bookExport   = "/runbooks/git-export"
)

func gitRunbookFiles(environment string) map[string]string {
	return map[string]string{
		bookManifest: fmt.Sprintf(`version: 1
runbooks:
  - name: Backup
    description: Back up the application database
    steps:
      - name: Save database
        script: backup.sh
        interpreter: bash
        container_image: %s
    schedules:
      - name: Nightly
        environment: %s
        cron: "0 2 * * *"
        enabled: true
        version: latest
`, gitStepsImage, environment),
		".durpdeploy/runbooks/backup.sh": "echo backup\n",
	}
}

type runbookPreview struct {
	Token   string `json:"preview_token"`
	Pending string `json:"pending_sha"`
	Applied string `json:"applied_sha"`
	Error   string `json:"last_error"`
	Adopt   bool   `json:"requires_adoption"`
	Delete  bool   `json:"requires_deletion"`
	Changes []struct{ Name, Action, Diff string }
}

func (f gitStepsFixture) awaitRunbooks(
	t *testing.T,
	sha string,
) runbookPreview {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); {
		var p runbookPreview
		f.expect(t, "GET", bookPreview, nil, 200, &p)
		require.Empty(t, p.Error)
		if p.Pending == sha && p.Token != "" {
			return p
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("Timed out staging runbooks at %s", sha)
	return runbookPreview{}
}

func (f gitStepsFixture) gitBook(t *testing.T) (string, db.RunbookVersion) {
	t.Helper()
	var list []db.Runbook
	f.expect(t, "GET", "/runbooks", nil, 200, &list)
	require.Len(t, list, 1)
	require.EqualValues(t, 1, list[0].GitManaged)
	path := fmt.Sprintf("/runbooks/%d", list[0].ID)
	var detail struct{ Versions []db.RunbookVersion }
	f.expect(t, "GET", path, nil, 200, &detail)
	require.Len(t, detail.Versions, 1)
	return path, detail.Versions[0]
}

func (f gitStepsFixture) gitSchedule(
	t *testing.T,
	path string,
) db.RunbookSchedule {
	t.Helper()
	var rows []db.RunbookSchedule
	f.expect(t, "GET", path+"/schedules", nil, 200, &rows)
	require.Len(t, rows, 1)
	return rows[0]
}

func TestGitRunbooksImportAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	env := seedEnv(t, h.repo)
	files := gitRunbookFiles(env.Name)
	// An unchanged large script must not hide a schedule-only diff.
	files[".durpdeploy/runbooks/backup.sh"] += "#" + strings.Repeat("x", 33<<10)
	maps.Copy(files, gitStepFiles("Deploy"))
	sha := remote.Commit(t, files)
	f.expect(t, "PUT", "/steps/git-source", gitsteps.Source{
		RepositoryURL: remote.URL, Branch: "main",
	}, 204, nil)
	p := f.awaitRunbooks(t, sha)
	require.Len(t, p.Changes, 1)
	require.Contains(t, p.Changes[0].Diff, "echo backup")
	require.Contains(t, p.Changes[0].Diff, "Nightly")
	steps := f.awaitPreview(t, sha)
	f.expect(
		t,
		"POST",
		"/steps/git-import",
		gitStepsInput{Preview: steps.Preview},
		200,
		nil,
	)
	var books []db.Runbook
	f.expect(t, "GET", "/runbooks", nil, 200, &books)
	require.Empty(t, books)
	input := gitStepsInput{Preview: p.Token}
	denied := f
	viewer := seedAPIUser(t, h.repo, "reader@example.test", "viewer")
	_, denied.token = seedAPIToken(t, h.repo, viewer.ID)
	denied.expect(t, "POST", bookImport, input, 403, nil)
	denied.expect(t, "GET", bookExport, nil, 403, nil)
	f.expect(t, "POST", bookImport, input, 200, nil)
	f.expect(t, "POST", bookImport, input, 409, nil)
	path, version := f.gitBook(t)
	require.Equal(t, remote.URL, version.RepositoryUrl)
	require.Equal(t, sha, version.CommitSha)
	schedule := f.gitSchedule(t, path)
	require.EqualValues(t, 1, schedule.Enabled)
	require.False(t, schedule.VersionID.Valid)
	control := fmt.Sprintf("%s/schedules/%d", path, schedule.ID)
	f.expect(t, "PUT", path, map[string]any{
		"steps": []map[string]string{
			{
				"name":            "Bypass",
				"script_body":     "echo edit",
				"container_image": gitStepsImage,
			},
		},
	}, 409, nil)
	f.expect(t, "DELETE", path, nil, 409, nil)
	f.expect(t, "POST", path+"/schedules", map[string]any{
		"environment_id": env.ID, "cron": "0 3 * * *",
	}, 409, nil)
	f.expect(t, "POST", control+"/disable", nil, 409, nil)
	denied.expect(t, "POST", control+"/pause", nil, 403, nil)
	f.expect(t, "POST", control+"/pause", nil, 204, nil)

	// A schedule-only change must preserve the pause and the original version.
	updated := strings.NewReplacer("0 2", "0 3", "latest", `"1"`).
		Replace(files[bookManifest])
	next := remote.Commit(t, map[string]string{bookManifest: updated})
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	p = f.awaitRunbooks(t, next)
	require.Equal(t, sha, p.Applied)
	require.Len(t, p.Changes, 1)
	require.Contains(t, p.Changes[0].Diff, "0 3 * * *")
	require.Contains(t, p.Changes[0].Diff, "Nightly")
	require.NotContains(t, p.Changes[0].Diff, "omitted")
	f.expect(t, "POST", bookImport, gitStepsInput{Preview: p.Token}, 200, nil)
	_, after := f.gitBook(t)
	require.Equal(t, version, after)
	row := f.gitSchedule(t, path)
	require.Equal(t, schedule.ID, row.ID)
	require.Equal(t, "0 3 * * *", row.Cron)
	require.Equal(t, version.ID, row.VersionID.Int64)
	require.EqualValues(t, 1, row.GitEnabled)
	require.EqualValues(t, 1, row.GitPaused)
	require.Zero(t, row.Enabled)
	f.expect(t, "POST", control+"/resume", nil, 204, nil)
	require.EqualValues(t, 1, f.gitSchedule(t, path).Enabled)
	audit, err := h.repo.Queries.ListAuditLogs(t.Context(), 100)
	require.NoError(t, err)
	counts := map[string]int{}
	for _, event := range audit {
		counts[event.Action]++
	}
	require.Equal(t, 2, counts["import_git_runbooks"])
	require.Equal(t, 1, counts["pause_runbook_schedule"])
	require.Equal(t, 1, counts["resume_runbook_schedule"])

	// Missing input is not approval to remove previously imported runbooks.
	require.NoError(t, os.Remove(filepath.Join(remote.Directory, bookManifest)))
	noBooks := remote.Commit(t, gitStepFiles("Redeploy"))
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	f.awaitPreview(t, noBooks)
	var missing runbookPreview
	f.expect(t, "GET", bookPreview, nil, 200, &missing)
	require.Empty(t, missing.Token)
	require.Equal(t, next, missing.Applied)
	require.EqualValues(t, 1, f.gitSchedule(t, path).Enabled)
}

func TestGitRunbooksExportAndAdoptionAPIE2E(t *testing.T) {
	f, h, remote := privateGitStepsAPI(t)
	env := seedEnv(t, h.repo)
	const secret = "runbook-secret-value"
	f.expect(t, "POST", "/variables", map[string]any{
		"name": "TOKEN", "value": secret, "secret": true,
	}, 201, nil)
	var local struct {
		Runbook db.Runbook
		Version db.RunbookVersion
	}
	f.expect(t, "POST", "/runbooks", map[string]any{
		"name": "Backup", "steps": []map[string]any{{
			"name": "Archive", "script_body": "echo archive\n",
			"container_image": gitStepsImage, "variable_names": []string{"TOKEN"},
		}, {
			"name": "Archive", "script_body": "echo second\n",
			"container_image": gitStepsImage,
		}},
	}, 201, &local)
	path := fmt.Sprintf("/runbooks/%d", local.Runbook.ID)
	var schedule db.RunbookSchedule
	f.expect(t, "POST", path+"/schedules", map[string]any{
		"version_id": local.Version.ID, "environment_id": env.ID, "cron": "0 4 * * *",
	}, 201, &schedule)
	files := gitStepFiles("Deploy")
	files[".durpdeploy/notes"] = "keep me"
	remote.Commit(t, files)
	mr := strings.TrimSuffix(
		remote.URL,
		"/repo.git",
	) + "/team/deploy/-/merge_requests/29"
	remote.EnableMergeRequestPushOptions(t, mr)
	source := map[string]string{
		"repository_url": remote.URL, "branch": "main",
		"username": gitTestUsername, "password": gitTestPassword,
	}
	f.expect(t, "PUT", "/steps/git-source", source, 204, nil)
	zip := f.request(t, "GET", bookExport, nil)
	require.Equal(t, 200, zip.Code)
	require.Equal(t, "application/zip", zip.Header().Get("Content-Type"))
	archive := exportedGitFiles(t, zip.Body.Bytes())
	require.Contains(t, archive[bookManifest], "TOKEN")
	for _, body := range archive {
		require.NotContains(t, body, secret)
		require.NotContains(t, body, gitTestPassword)
	}
	branch := map[string]any{"branch": "export", "create_merge_request": true,
		"username": gitTestUsername, "password": gitTestPassword}
	var pushed gitsteps.PushResult
	f.expect(t, "POST", bookExport+"/push", branch, 201, &pushed)
	require.Equal(t, mr, pushed.MergeRequestURL)
	f.expect(t, "POST", bookExport+"/push", branch, 409, nil)
	maps.Copy(files, archive)
	for name, body := range files {
		require.Equal(
			t,
			strings.TrimSpace(body),
			remote.ReadBranchFile(t, "export", name),
		)
	}
	source["branch"] = "export"
	f.expect(t, "PUT", "/steps/git-source", source, 204, nil)
	p := f.awaitRunbooks(t, pushed.CommitSHA)
	require.True(t, p.Adopt)
	input := map[string]any{"preview_token": p.Token}
	f.expect(t, "POST", bookImport, input, 409, nil)
	input["confirm_adoption"] = true
	f.expect(t, "POST", bookImport, input, 200, nil)
	adopted, version := f.gitBook(t)
	require.Equal(t, path, adopted)
	require.Equal(t, local.Version.ID, version.ID)
	row := f.gitSchedule(t, path)
	require.Equal(t, schedule.ID, row.ID)
	require.Equal(t, local.Version.ID, row.VersionID.Int64)
}

func TestGitRunbooksRejectStalePreviewAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	files := gitRunbookFiles(seedEnv(t, h.repo).Name)
	target := func(branch string) {
		t.Helper()
		remote.Branch(t, branch)
		f.expect(t, "PUT", "/steps/git-source", gitsteps.Source{
			RepositoryURL: remote.URL, Branch: branch,
		}, 204, nil)
	}
	original := remote.Commit(t, files)
	target("original")
	p := f.awaitRunbooks(t, original)
	f.expect(t, "POST", bookImport, gitStepsInput{Preview: p.Token}, 200, nil)
	path, first := f.gitBook(t)
	row := f.gitSchedule(t, path)
	control := fmt.Sprintf("%s/schedules/%d", path, row.ID)
	f.expect(t, "POST", control+"/pause", nil, 204, nil)

	files[".durpdeploy/runbooks/backup.sh"] = "echo reviewed\n"
	files[bookManifest] = strings.Replace(
		files[bookManifest],
		"enabled: true",
		"enabled: false",
		1,
	)
	change := remote.Commit(t, files)
	target("changed")
	p = f.awaitRunbooks(t, change)
	require.Len(t, p.Changes, 1)
	require.Contains(t, p.Changes[0].Diff, "echo reviewed")
	stale := gitStepsInput{Preview: p.Token}
	target("reviewed")
	f.expect(t, "POST", bookImport, stale, 409, nil)
	p = f.awaitRunbooks(t, change)
	f.expect(t, "POST", bookImport, gitStepsInput{Preview: p.Token}, 200, nil)
	f.expect(t, "POST", control+"/resume", nil, 409, nil)
	require.Zero(t, f.gitSchedule(t, path).Enabled)

	// Removing and restoring a named schedule must not bypass a local pause.
	manifest, _, _ := strings.Cut(files[bookManifest], "    schedules:")
	removed := remote.Commit(t, map[string]string{bookManifest: manifest})
	target("removed")
	p = f.awaitRunbooks(t, removed)
	f.expect(t, "POST", bookImport, gitStepsInput{Preview: p.Token}, 200, nil)
	var schedules []db.RunbookSchedule
	f.expect(t, "GET", path+"/schedules", nil, 200, &schedules)
	require.Empty(t, schedules)
	files[bookManifest] = strings.Replace(
		files[bookManifest],
		"enabled: false",
		"enabled: true",
		1,
	)
	restored := remote.Commit(t, files)
	target("restored")
	p = f.awaitRunbooks(t, restored)
	f.expect(t, "POST", bookImport, gitStepsInput{Preview: p.Token}, 200, nil)
	paused := f.gitSchedule(t, path)
	require.Equal(t, row.ID, paused.ID)
	require.EqualValues(t, 1, paused.GitPaused)
	require.Zero(t, paused.Enabled)

	for _, tc := range []struct{ branch, old, replacement string }{
		{"bad-cron", "0 2 * * *", "not a cron"},
		{"bad-env", "environment: ", "environment: unknown-"},
		{"bad-version", "version: latest", "version: 999"},
		{"bad-pin", "description:", "artifact_release_id: 99999\n    description:"},
	} {
		body := strings.Replace(files[bookManifest], tc.old, tc.replacement, 1)
		remote.Commit(t, map[string]string{bookManifest: body})
		target(tc.branch)
		f.awaitGitSourceCheck(t)
		f.expect(t, "GET", bookPreview, nil, 409, nil)
		require.Equal(t, paused, f.gitSchedule(t, path))
	}

	remote.Commit(
		t,
		map[string]string{bookManifest: "version: 1\nrunbooks: null\n"},
	)
	target("invalid")
	f.awaitGitSourceCheck(t)
	var invalid runbookPreview
	f.expect(t, "GET", bookPreview, nil, 200, &invalid)
	require.NotEmpty(t, invalid.Error)
	require.Empty(t, invalid.Token)
	var detail struct{ Versions []db.RunbookVersion }
	f.expect(t, "GET", path, nil, 200, &detail)
	require.Len(t, detail.Versions, 2)
	require.Equal(t, change, detail.Versions[0].CommitSha)
	require.Equal(t, first, detail.Versions[1])
}

func TestGitRunbooksScheduleIdentityAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	files := gitRunbookFiles(seedEnv(t, h.repo).Name)
	files[bookManifest] = strings.Replace(
		files[bookManifest],
		`cron: "0 2 * * *"`,
		"cron: |\n          0 2 * * *",
		1,
	)
	_, schedule, ok := strings.Cut(files[bookManifest], "    schedules:\n")
	require.True(t, ok)
	files[bookManifest] += strings.Replace(schedule, "Nightly", "Second", 1)
	stage := func(branch string) runbookPreview {
		t.Helper()
		sha := remote.Commit(t, files)
		remote.Branch(t, branch)
		f.expect(t, "PUT", "/steps/git-source", gitsteps.Source{
			RepositoryURL: remote.URL, Branch: branch,
		}, 204, nil)
		return f.awaitRunbooks(t, sha)
	}
	p := stage("two-schedules")
	f.expect(t, "POST", bookImport, gitStepsInput{Preview: p.Token}, 200, nil)
	files[bookManifest] = strings.Replace(
		files[bookManifest],
		"enabled: true",
		"enabled: false",
		1,
	)
	p = stage("disabled")
	require.Len(t, p.Changes, 1)
	diff := p.Changes[0].Diff
	require.Regexp(t, `(?m)^-\{"name":"Nightly",.*"enabled":true\}$`, diff)
	require.Regexp(t, `(?m)^\+\{"name":"Nightly",.*"enabled":false\}$`, diff)
	require.Contains(t, diff, `"cron":"0 2 * * *\n"`)
}
