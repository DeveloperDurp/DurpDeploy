package api_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"durpdeploy/internal/config"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/handler/api"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/server"
	"durpdeploy/internal/testutil/gitfixture"
	"durpdeploy/migrations"

	"github.com/pressly/goose/v3"
	"github.com/robfig/cron/v3"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

type gitStepsFixture struct {
	router    http.Handler
	projectID int64
	path      string
	token     string
}

type gitStepsInput struct {
	Preview string `json:"preview_token"`
	Confirm bool   `json:"confirm_replacement,omitempty"`
}

type gitStepsOutput struct {
	Preview  string `json:"preview_token"`
	Commit   string `json:"commit_sha"`
	Revision string `json:"steps_revision"`
	Confirm  bool   `json:"requires_confirmation"`
	Changes  []struct {
		Name   string `json:"name"`
		StepID int64  `json:"step_id"`
		Action string `json:"action"`
		From   int    `json:"from_position"`
		To     int    `json:"to_position"`
		Diff   string `json:"diff"`
	} `json:"changes"`
}

const gitStepsImage = "harbor.durp.info/dockerhub/library/bash:5.2"

const gitTestUsername = "fixture-git-reader"
const gitTestPassword = "fixture-private-git-password"

func TestGitStepPrivateRepositoryAPIE2E(t *testing.T) {
	f, h, remote := privateGitStepsAPI(t)
	sha := remote.Commit(t, gitStepFiles("Deploy"))
	remote.Branch(t, "approved")
	mainSHA := remote.Commit(t, gitStepFiles("Other"))
	const path = "/steps/git-source"
	source := gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}
	f.expect(t, "PUT", path, source, 204, nil)
	f.awaitGitFetchFailure(t, false)

	authenticated := map[string]any{
		"repository_url": remote.URL, "branch": "approved",
		"username": gitTestUsername, "password": gitTestPassword,
	}
	maintainer := seedAPIUser(
		t, h.repo, "git-credential-maintainer@example.test", "maintainer",
	)
	if err := h.repo.Queries.AddProjectMember(t.Context(),
		db.AddProjectMemberParams{
			ProjectID: f.projectID, UserID: maintainer.ID, Role: "maintainer",
		},
	); err != nil {
		t.Fatal(err)
	}
	forbidden := f
	_, forbidden.token = seedAPIToken(t, h.repo, maintainer.ID)
	forbidden.expect(t, "PUT", path, authenticated, 403, nil)
	f.expect(t, "PUT", path, map[string]any{
		"repository_url": remote.URL, "branch": "approved",
		"password": gitTestPassword,
	}, 400, nil)
	f.expect(t, "PUT", path, authenticated, 204, nil)
	preview := f.awaitPreview(t, sha)
	body := f.request(t, "GET", path, nil).Body.String()
	if !strings.Contains(body, `"has_credential":true`) ||
		strings.Contains(
			body,
			gitTestUsername,
		) || strings.Contains(body, gitTestPassword) ||
		strings.Contains(body, "encrypted_credential") {
		t.Fatal("Git source status did not redact the credential")
	}
	row, err := h.repo.Queries.GetProjectGitSteps(t.Context(), f.projectID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(row.SourceJson, "encrypted_credential") ||
		strings.Contains(row.SourceJson, gitTestUsername) ||
		strings.Contains(row.SourceJson, gitTestPassword) {
		t.Fatal("Git credential was not encrypted in storage")
	}
	source.Branch = "approved"
	source.RepositoryURL = remote.URL + "/other"
	f.expect(t, "PUT", path, source, 400, nil)
	if f.awaitPreview(t, sha).Preview != preview.Preview {
		t.Fatal("rejecting a URL change altered the pending preview")
	}

	source.RepositoryURL = remote.URL
	source.Branch = "main"
	f.expect(t, "PUT", path, source, 204, nil)
	f.awaitPreview(t, mainSHA)

	authenticated["password"] = "incorrect-token"
	f.expect(t, "PUT", path, authenticated, 204, nil)
	f.awaitGitFetchFailure(t, true)
	authenticated["password"] = gitTestPassword
	f.expect(t, "PUT", path, authenticated, 204, nil)
	preview = f.awaitPreview(t, sha)
	f.expect(t, "POST", "/steps/git-import",
		gitStepsInput{Preview: preview.Preview}, 200, nil)
	f.expect(t, "POST", "/steps", map[string]string{
		"name": "Manual change", "script_body": "echo drift",
		"container_image": gitStepsImage,
	}, 201, nil)

	f.expect(t, "PUT", path, authenticated, 204, nil)
	status := f.awaitGitSourceCheck(t)
	if !status.HasCredential || status.LastError != "" ||
		status.PendingSHA != "" || status.AppliedSHA != sha || !status.Drifted {
		t.Fatal("replacing credentials changed the applied revision baseline")
	}
	f.expect(t, "PUT", path, map[string]any{
		"repository_url": remote.URL, "branch": "approved",
		"remove_credential": true,
	}, 204, nil)
	status = f.awaitGitFetchFailure(t, false)
	if status.AppliedSHA != sha || !status.Drifted {
		t.Fatal("removing credentials changed the applied revision baseline")
	}
}

type gitSourceTestStatus struct {
	HasCredential bool   `json:"has_credential"`
	CheckedAt     int64  `json:"checked_at"`
	PendingSHA    string `json:"pending_sha"`
	AppliedSHA    string `json:"applied_sha"`
	Drifted       bool   `json:"drifted"`
	LastError     string `json:"last_error"`
}

func (f gitStepsFixture) awaitGitFetchFailure(
	t *testing.T, credential bool,
) gitSourceTestStatus {
	t.Helper()
	status := f.awaitGitSourceCheck(t)
	if status.HasCredential != credential || status.PendingSHA != "" ||
		status.LastError != "cannot read the selected Git branch" {
		t.Fatal("unexpected private Git fetch status")
	}
	return status
}

func (f gitStepsFixture) awaitGitSourceCheck(t *testing.T) gitSourceTestStatus {
	t.Helper()
	for deadline := time.Now().Add(12 * time.Second); time.Now().Before(deadline); {
		var status gitSourceTestStatus
		f.expect(t, "GET", "/steps/git-source", nil, 200, &status)
		if status.CheckedAt != 0 {
			return status
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("Git check did not finish")
	return gitSourceTestStatus{}
}

func TestGitStepApprovalValidatesCredentialAfterProjectLockAPIE2E(
	t *testing.T,
) {
	f, h, remote := gitStepsAPI(t)
	credential, err := h.repo.Queries.CreateVariable(
		t.Context(),
		db.CreateVariableParams{
			ProjectID: f.projectID, Name: "SSH_KEY", Secret: 1, IsCredential: 1,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	public := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public()
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		".durpdeploy/steps.yaml": `version: 1
steps:
  - name: Configure
    kind: ansible
    container_image: ` + gitStepsImage + `
    network_mode: bridge
    ansible:
      connection: ssh
      playbook: playbook.yaml
      inventory: inventory.yaml
      ssh_key_variable: SSH_KEY
      known_hosts: known_hosts
`,
		".durpdeploy/playbook.yaml": "- hosts: all\n  tasks: []\n",
		".durpdeploy/inventory.yaml": "all:\n  hosts:\n    target:\n" +
			"      ansible_host: test.example\n",
		".durpdeploy/known_hosts": "test.example " + string(
			ssh.MarshalAuthorizedKey(key),
		),
	}
	sha := remote.Commit(t, files)
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	preview := f.awaitPreview(t, sha)

	// Change the catalog as the approval takes the write lock, after any
	// pretransaction validation would have seen the credential.
	_, err = h.repo.DB.ExecContext(t.Context(), fmt.Sprintf(`
		CREATE TRIGGER remove_git_credential AFTER UPDATE ON projects
		WHEN NEW.id = %d BEGIN DELETE FROM variables WHERE id = %d; END
	`, f.projectID, credential.ID))
	if err != nil {
		t.Fatal(err)
	}
	var rejection struct{ Error string }
	f.expect(t, "POST", "/steps/git-import",
		gitStepsInput{Preview: preview.Preview}, 409, &rejection)
	if !strings.Contains(rejection.Error, "SSH key reference") {
		t.Fatalf("unexpected rejection: %s", rejection.Error)
	}
	var current struct{ Total int }
	f.expect(t, "GET", "/steps", nil, 200, &current)
	if current.Total != 0 {
		t.Fatal("approval wrote steps with a missing credential")
	}
}

func TestGitStepApprovalUsesCurrentLimitsAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	files := gitStepFiles("Limited")
	files[".durpdeploy/steps.yaml"] += "    max_retries: 1\n"
	sha := remote.Commit(t, files)
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	preview := f.awaitPreview(t, sha)
	settings := config.Defaults()
	settings.Limits.Execution.MaxRetries = 0
	repo := repository.NewConfigured(h.repo.DB, settings)
	parser := cron.NewParser(
		cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow,
	)
	f.router = server.NewRouter(
		repo,
		h.runner,
		parser,
		handler.NewAuthHandler(repo),
	)
	f.expect(t, "POST", "/steps/git-import",
		gitStepsInput{Preview: preview.Preview}, 409, nil)
	var current struct{ Total int }
	f.expect(t, "GET", "/steps", nil, 200, &current)
	if current.Total != 0 {
		t.Fatal("approval wrote steps rejected by current limits")
	}
}

func TestGitStepImportAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	const independent = "    requires_previous_staging: false\n"
	files := gitStepFiles("First", "Second")
	files[".durpdeploy/steps.yaml"] += independent
	sha := remote.Commit(t, files)
	remote.Branch(t, "approved")
	remote.Commit(t, gitStepFiles("Unselected", "Branch"))
	alsoSeed := gitsteps.Source{RepositoryURL: remote.URL, Branch: "approved"}
	f.expect(t, "PUT", "/steps/git-source", alsoSeed, 204, nil)
	preview := f.awaitPreview(t, sha)
	if preview.Confirm || len(preview.Changes) != 2 ||
		preview.Changes[0].Name != "First" || preview.Changes[1].To != 2 ||
		!strings.Contains(preview.Changes[0].Diff, "+    echo First") {
		t.Fatalf("initial preview = %+v", preview)
	}
	// Simulate a cached preview created before the staging flag was added.
	if _, err := h.repo.DB.ExecContext(t.Context(), `
		UPDATE project_git_steps
		SET pending_steps = json_remove(pending_steps, '$[0].requires_previous_staging')
		WHERE project_id = ? AND pending_sha = ?`, f.projectID, sha); err != nil {
		t.Fatal(err)
	}
	invalid := alsoSeed
	invalid.Branch = "main..backup"
	f.expect(t, "PUT", "/steps/git-source", invalid, 400, nil)
	var sourceStatus struct{ Source gitsteps.Source }
	f.expect(t, "GET", "/steps/git-source", nil, 200, &sourceStatus)
	if sourceStatus.Source.Branch != alsoSeed.Branch {
		t.Fatalf("invalid branch replaced the source: %+v", sourceStatus)
	}
	var unchanged gitStepsOutput
	f.expect(t, "GET", "/steps/git-preview", nil, 200, &unchanged)
	if unchanged.Commit != sha || unchanged.Preview != preview.Preview {
		t.Fatalf("invalid branch replaced the staged preview: %+v", unchanged)
	}
	var before struct{ Total int }
	f.expect(t, "GET", "/steps", nil, 200, &before)
	if before.Total != 0 {
		t.Fatal("polling applied steps before approval")
	}
	input := gitStepsInput{Preview: preview.Preview}
	assertGitImportPermissions(t, f, h, input)
	var imported gitStepsOutput
	f.expect(t, "POST", "/steps/git-import", input, 200, &imported)
	var applied struct {
		Items []struct {
			RequiresPreviousStaging bool `json:"requires_previous_staging"`
		}
	}
	f.expect(t, "GET", "/steps", nil, 200, &applied)
	if len(applied.Items) != 2 || !applied.Items[0].RequiresPreviousStaging ||
		applied.Items[1].RequiresPreviousStaging {
		t.Fatalf("imported staging requirements = %+v", applied.Items)
	}
	releaseInput := map[string]string{
		"version": "approved", "steps_revision": imported.Revision,
		"commit_sha": sha, "repository_url": remote.URL,
	}
	var release db.Release
	f.expect(t, "POST", "/releases", releaseInput, 201, &release)
	if imported.Revision == "" || release.CommitSha != sha ||
		!strings.Contains(release.StepsJson, "echo First") {
		t.Fatalf("wrong imported release: %+v", release)
	}

	files = gitStepFiles("Second")
	files[".durpdeploy/steps.yaml"] += independent
	newSHA := remote.Commit(t, files)
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	preview = f.awaitPreview(t, newSHA)
	if !preview.Confirm || len(preview.Changes) != 2 ||
		preview.Changes[0].Action != "reorder" || preview.Changes[0].From != 2 ||
		preview.Changes[0].To != 1 || preview.Changes[0].Diff != "" ||
		preview.Changes[1].Action != "remove" ||
		!strings.Contains(preview.Changes[1].Diff, "-    echo First") {
		t.Fatalf("replacement preview = %+v", preview)
	}
	input.Preview = preview.Preview
	f.expect(t, "POST", "/steps/git-import", input, 409, nil)
	input.Confirm = true
	f.expect(t, "POST", "/steps/git-import", input, 200, nil)
	f.expect(t, "POST", "/steps/git-import", input, 409, nil)

	var old db.Release
	f.expect(t, "GET", fmt.Sprintf("/releases/%d", release.ID), nil, 200, &old)
	if old.StepsJson != release.StepsJson {
		t.Fatal("import rewrote an existing release")
	}
	releaseInput["version"] = "stale"
	f.expect(t, "POST", "/releases", releaseInput, 409, nil)
	var current struct{ Items []struct{ ID int64 } }
	f.expect(t, "GET", "/steps", nil, 200, &current)
	if len(current.Items) != 1 ||
		current.Items[0].ID != preview.Changes[0].StepID {
		t.Fatal("replacement failed to preserve the matched step")
	}
	f.expect(t, "DELETE", "/steps/git-source", nil, 204, nil)
	f.expect(t, "GET", "/steps/git-source", nil, 404, nil)
}

func TestGitStepImportConflictAndRollbackAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	sha := remote.Commit(t, gitStepFiles("Before"))
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	preview := f.awaitPreview(t, sha)
	f.expect(t, "POST", "/steps/git-import",
		gitStepsInput{Preview: preview.Preview}, 200, nil)

	updateSHA := remote.Commit(t, gitStepFiles("New", "Rejected"))
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	pending := f.awaitPreview(t, updateSHA)
	if pending.Preview == preview.Preview {
		t.Fatal("periodic check reused a preview from a different commit")
	}
	input := gitStepsInput{Preview: pending.Preview, Confirm: true}
	_, err := h.repo.DB.ExecContext(t.Context(), `
		CREATE TRIGGER fail_git_import BEFORE INSERT ON steps
		WHEN NEW.name = 'Rejected' BEGIN SELECT RAISE(ABORT, 'test rollback'); END`)
	if err != nil {
		t.Fatal(err)
	}
	f.expect(t, "POST", "/steps/git-import", input, 500, nil)
	if after := f.awaitPreview(t, updateSHA); after.Preview != pending.Preview {
		t.Fatal("failed import changed the original steps")
	}
	_, err = h.repo.DB.ExecContext(t.Context(), "DROP TRIGGER fail_git_import")
	if err != nil {
		t.Fatal(err)
	}

	var sourceBefore struct {
		Drifted bool `json:"drifted"`
	}
	f.expect(t, "GET", "/steps/git-source", nil, 200, &sourceBefore)
	if sourceBefore.Drifted {
		t.Fatal("freshly applied steps reported drift")
	}
	f.expect(t, "POST", "/steps", map[string]string{
		"name": "Manual edit", "script_body": "echo manual",
		"container_image": gitStepsImage,
	}, 201, nil)
	var sourceAfter struct {
		Drifted bool `json:"drifted"`
	}
	f.expect(t, "GET", "/steps/git-source", nil, 200, &sourceAfter)
	if !sourceAfter.Drifted {
		t.Fatal("manual edit did not report drift")
	}
	f.expect(t, "POST", "/steps/git-import", input, 409, nil)
	input.Preview = f.awaitPreview(t, updateSHA).Preview
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan int, 2)
	for range 2 {
		go func() {
			results <- f.request(t, "POST", "/steps/git-import", data).Code
		}()
	}
	codes := []int{<-results, <-results}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{200, 409}) {
		t.Fatalf("competing approvals returned %v", codes)
	}
	state, err := h.repo.Queries.GetProjectGitSteps(t.Context(), f.projectID)
	if err != nil || state.PendingSha != "" || state.AppliedSha != updateSHA {
		t.Fatalf("Git source state after approval: %+v %v", state, err)
	}
	var sourceSynced struct {
		Drifted bool `json:"drifted"`
	}
	f.expect(t, "GET", "/steps/git-source", nil, 200, &sourceSynced)
	if sourceSynced.Drifted {
		t.Fatal("re-applied steps still reported drift")
	}
}

type switchableTransport struct {
	mu   sync.RWMutex
	base http.RoundTripper
	err  error
}

func (t *switchableTransport) RoundTrip(
	r *http.Request,
) (*http.Response, error) {
	t.mu.RLock()
	base, err := t.base, t.err
	t.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	return base.RoundTrip(r)
}

func (t *switchableTransport) setErr(err error) {
	t.mu.Lock()
	t.err = err
	t.mu.Unlock()
}

func TestGitStepFetchErrorPreservesPreviewAndReadsSkipWriteLockAPIE2E(
	t *testing.T,
) {
	f, h, remote := gitStepsAPI(t)
	transport := &switchableTransport{base: remote.Transport}
	// Set before configuring any Git source so the poller never reads the
	// field concurrently with this assignment.
	h.repo.ArtifactClient.HTTP.Transport = transport
	f.expect(t, "POST", "/steps/git-check", nil, 404, nil)
	sha := remote.Commit(t, gitStepFiles("Deploy"))
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	preview := f.awaitPreview(t, sha)

	// Read endpoints must not acquire a project write lock.
	_, err := h.repo.DB.ExecContext(t.Context(), fmt.Sprintf(`
		CREATE TRIGGER forbid_project_write BEFORE UPDATE ON projects
		WHEN NEW.id = %d BEGIN SELECT RAISE(ABORT, 'read took write lock'); END
	`, f.projectID))
	if err != nil {
		t.Fatal(err)
	}
	f.expect(t, "GET", "/steps/git-source", nil, 200, nil)
	f.expect(t, "GET", "/steps/git-preview", nil, 200, nil)
	if _, err := h.repo.DB.ExecContext(
		t.Context(), "DROP TRIGGER forbid_project_write",
	); err != nil {
		t.Fatal(err)
	}

	// A transient transport failure keeps the staged preview and records last_error.
	transport.setErr(errors.New("temporary network error"))
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	deadline := time.Now().Add(20 * time.Second)
	sawError := false
	for time.Now().Before(deadline) {
		var status struct {
			PendingSHA string `json:"pending_sha"`
			LastError  string `json:"last_error"`
		}
		f.expect(t, "GET", "/steps/git-source", nil, 200, &status)
		if status.LastError != "" {
			if status.PendingSHA != sha {
				t.Fatalf("transient error cleared pending_sha: %+v", status)
			}
			sawError = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !sawError {
		t.Fatal("transient error was not recorded in last_error")
	}
	var stillPending gitStepsOutput
	f.expect(t, "GET", "/steps/git-preview", nil, 200, &stillPending)
	if stillPending.Preview != preview.Preview {
		t.Fatalf("preview changed across transient failure: %+v", stillPending)
	}

	// An invalid commit on the branch clears the stale pending preview.
	transport.setErr(nil)
	remote.Commit(t, map[string]string{
		".durpdeploy/steps.yaml": "version: 99\nsteps: []\n",
	})
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	deadline = time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var status struct {
			PendingSHA string `json:"pending_sha"`
			LastError  string `json:"last_error"`
		}
		f.expect(t, "GET", "/steps/git-source", nil, 200, &status)
		if status.PendingSHA == "" &&
			strings.Contains(status.LastError, "version 1") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("invalid commit did not clear the pending preview")
}

func TestGitStepDiffBoundedAndOmittedOnImportAPIE2E(t *testing.T) {
	f, _, remote := gitStepsAPI(t)
	files := gitStepFiles("Large")
	files[".durpdeploy/large.sh"] = strings.Repeat("echo line\n", 1100)
	sha := remote.Commit(t, files)
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	preview := f.awaitPreview(t, sha)
	if len(preview.Changes) != 1 ||
		!strings.Contains(preview.Changes[0].Diff, "Diff omitted") {
		t.Fatalf("large step preview diff was not bounded: %+v", preview)
	}
	var imported gitStepsOutput
	f.expect(t, "POST", "/steps/git-import",
		gitStepsInput{Preview: preview.Preview}, 200, &imported)
	if len(imported.Changes) != 1 || imported.Changes[0].Diff != "" {
		t.Fatalf("import computed diff during apply: %+v", imported)
	}
}

type blockingGitTransport struct {
	base    http.RoundTripper
	posts   atomic.Int32
	started chan struct{}
	release chan struct{}
}

func (b *blockingGitTransport) RoundTrip(
	r *http.Request,
) (*http.Response, error) {
	if r.Method == http.MethodPost && b.posts.Add(1) == 2 {
		close(b.started)
		<-b.release
	}
	return b.base.RoundTrip(r)
}

func TestGitStepCheckInFlightCoalescesAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	blocker := &blockingGitTransport{
		base:    remote.Transport,
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	h.repo.ArtifactClient.HTTP.Transport = blocker
	firstSHA := remote.Commit(t, gitStepFiles("First"))
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)

	select {
	case <-blocker.started:
	case <-time.After(10 * time.Second):
		t.Fatal("initial Git fetch did not start")
	}

	// Queue manual checks while the first fetch is in flight; they must
	// coalesce without breaking SaveProjectGitCheck for the active fetch.
	secondSHA := remote.Commit(t, gitStepFiles("First", "Second"))
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	close(blocker.release)

	// First fetch must complete and persist firstSHA without its lease
	// being overwritten, then the coalesced recheck must stage secondSHA.
	firstPreview := f.awaitPreview(t, firstSHA)
	if firstPreview.Commit != firstSHA {
		t.Fatalf("in-flight fetch did not save firstSHA: %+v", firstPreview)
	}
	preview := f.awaitPreview(t, secondSHA)
	if preview.Commit != secondSHA {
		t.Fatalf("coalesced recheck did not stage second commit: %+v", preview)
	}
}

func gitStepFiles(names ...string) map[string]string {
	files := make(map[string]string)
	manifest := "version: 1\nsteps:\n"
	for _, name := range names {
		file := strings.ToLower(name) + ".sh"
		manifest += fmt.Sprintf(
			"  - name: %s\n    script: %s\n    container_image: %s\n",
			name,
			file,
			gitStepsImage,
		)
		files[".durpdeploy/"+file] = "echo " + name + "\n"
	}
	files[".durpdeploy/steps.yaml"] = manifest
	return files
}

func assertGitImportPermissions(
	t *testing.T, f gitStepsFixture, h *harness, input gitStepsInput,
) {
	t.Helper()
	for _, role := range []string{"viewer", "deployer"} {
		user := seedAPIUser(t, h.repo, role+"@example.com", role)
		_, f.token = seedAPIToken(t, h.repo, user.ID)
		f.expect(t, "POST", "/steps/git-import", input, 403, nil)
		f.expect(t, "POST", "/steps/git-check", nil, 403, nil)
	}
}

func gitStepsAPI(t *testing.T) (gitStepsFixture, *harness, gitfixture.Remote) {
	t.Helper()
	remote := gitfixture.Start(t)
	f, h := setupGitStepsAPI(t, remote, false)
	return f, h, remote
}

func privateGitStepsAPI(
	t *testing.T,
) (gitStepsFixture, *harness, gitfixture.Remote) {
	t.Helper()
	remote := gitfixture.StartPrivate(t, gitTestUsername, gitTestPassword)
	f, h := setupGitStepsAPI(t, remote, true)
	return f, h, remote
}

func setupGitStepsAPI(
	t *testing.T, remote gitfixture.Remote, encrypted bool,
) (gitStepsFixture, *harness) {
	t.Helper()
	h := newAPIHarness(t)
	if encrypted {
		box, err := secret.NewBox(make([]byte, 32))
		if err != nil {
			t.Fatal(err)
		}
		h.repo.SetSecretBox(box)
	}
	h.repo.ArtifactClient.HTTP.Transport = remote.Transport
	user := seedAPIUser(t, h.repo, "git-steps@example.com", "admin")
	_, token := seedAPIToken(t, h.repo, user.ID)
	parser := cron.NewParser(
		cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow,
	)
	router := server.NewRouter(
		h.repo,
		h.runner,
		parser,
		handler.NewAuthHandler(h.repo),
	)
	var created struct{ ID int64 }
	f := gitStepsFixture{router: router, token: token, path: "/api/v1/projects"}
	f.expect(
		t,
		"POST",
		"",
		map[string]string{"name": "Git steps"},
		201,
		&created,
	)
	f.projectID = created.ID
	f.path = fmt.Sprintf("%s/%d", f.path, created.ID)
	startGitPoller(t, h)
	return f, h
}

func startGitPoller(t *testing.T, h *harness) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		api.NewStepHandler(h.repo).RunGitStepChecks(ctx)
	}()
	stop := func() { cancel(); <-done }
	t.Cleanup(stop)
	return stop
}

func (f gitStepsFixture) awaitPreview(t *testing.T, sha string) gitStepsOutput {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		response := f.request(t, "GET", "/steps/git-preview", nil)
		if response.Code == 200 {
			var result gitStepsOutput
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.Commit == sha && result.Preview != "" {
				return result
			}
		} else if response.Code != 409 {
			t.Fatalf("unexpected preview response: %d %s", response.Code, response.Body)
		}
		time.Sleep(50 * time.Millisecond)
	}
	response := f.request(t, "GET", "/steps/git-source", nil)
	t.Fatalf("periodic check did not stage %s: %s", sha, response.Body)
	return gitStepsOutput{}
}

func (f gitStepsFixture) expect(
	t *testing.T, method, path string, input any, code int, output any,
) {
	t.Helper()
	var body []byte
	if input != nil {
		var err error
		body, err = json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
	}
	response := f.request(t, method, path, body)
	if response.Code != code {
		t.Fatalf("%s %s = %d, want %d: %s",
			method, path, response.Code, code, response.Body)
	}
	if output != nil {
		if err := json.Unmarshal(response.Body.Bytes(), output); err != nil {
			t.Fatal(err)
		}
	}
}

func (f gitStepsFixture) request(
	t *testing.T, method, path string, body []byte,
) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(t.Context(), method, f.path+path,
		bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.token)
	response := httptest.NewRecorder()
	f.router.ServeHTTP(response, req)
	return response
}

func TestReleasePullsLatestGitStepsAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	first := remote.Commit(t, gitStepFiles("Deploy"))
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	preview := f.awaitPreview(t, first)
	f.expect(t, "POST", "/steps/git-import",
		gitStepsInput{Preview: preview.Preview}, 200, nil)

	create := func(version string, code int) db.Release {
		t.Helper()
		var release db.Release
		body := map[string]string{"version": version}
		f.expect(t, "POST", "/releases", body, code, &release)
		return release
	}
	old := create("1", 201)
	require.Equal(t, first, old.CommitSha)
	require.Equal(t, remote.URL, old.RepositoryUrl)
	assertGitImportAuditCount(t, h.repo, first, 0)

	// No poll between pushing to the branch and submitting the release.
	second := remote.Commit(t, map[string]string{
		".durpdeploy/deploy.sh": "echo second\n",
	})
	create("1", 409)
	var status gitSourceTestStatus
	f.expect(t, "GET", "/steps/git-source", nil, 200, &status)
	require.Equal(t, first, status.AppliedSHA)
	require.Equal(t, second, status.PendingSHA)
	assertGitImportAuditCount(t, h.repo, second, 0)

	third := remote.Commit(t, map[string]string{
		".durpdeploy/deploy.sh": "echo third\n",
	})
	release := create("2", 201)
	require.Equal(t, third, release.CommitSha)
	require.Equal(t, remote.URL, release.RepositoryUrl)
	require.Contains(t, release.StepsJson, "echo third")
	assertGitImportAuditCount(t, h.repo, third, 1)
	stored, err := h.repo.Queries.GetRelease(t.Context(), old.ID)
	require.NoError(t, err)
	require.Equal(t, old.StepsJson, stored.StepsJson)
	require.Equal(t, first, stored.CommitSha)

	remote.Commit(
		t,
		map[string]string{".durpdeploy/steps.yaml": "version: 99\n"},
	)
	create("3", 409)
	count, err := h.repo.Queries.CountReleasesByProject(
		t.Context(),
		f.projectID,
	)
	require.NoError(t, err)
	require.EqualValues(t, 2, count)
}

func TestReleaseGitLegacyAppliedSourceAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	sha := remote.Commit(t, gitStepFiles("Deploy"))
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	preview := f.awaitPreview(t, sha)
	f.expect(t, "POST", "/steps/git-import",
		gitStepsInput{Preview: preview.Preview}, 200, nil)

	// Simulate an import from before source tracking and runbook checks.
	_, err := h.repo.DB.ExecContext(t.Context(), `UPDATE project_git_steps
		SET applied_source_json = '', runbooks_checked_sha = ''
		WHERE project_id = ?`, f.projectID)
	require.NoError(t, err)
	var release db.Release
	f.expect(t, "POST", "/releases",
		map[string]string{"version": "1"}, 201, &release)
	require.Equal(t, sha, release.CommitSha)
	require.Equal(t, remote.URL, release.RepositoryUrl)
	row, err := h.repo.Queries.GetProjectGitSteps(t.Context(), f.projectID)
	require.NoError(t, err)
	require.NotEmpty(t, row.AppliedSourceJson)
	require.Empty(t, row.PendingSha)
	assertGitImportAuditCount(t, h.repo, sha, 0)
}

func TestReleaseGitProtectsManualEditsAndRemovalsAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	first := remote.Commit(t, gitStepFiles("Deploy", "Verify"))
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	f.expect(
		t,
		"POST",
		"/releases",
		map[string]string{"version": "1"},
		201,
		nil,
	)
	second := remote.Commit(t, gitStepFiles("Deploy"))
	body := map[string]any{"version": "2"}
	f.expect(t, "POST", "/releases", body, 409, nil)
	var status gitSourceTestStatus
	f.expect(t, "GET", "/steps/git-source", nil, 200, &status)
	require.Equal(t, first, status.AppliedSHA)
	require.Equal(t, second, status.PendingSHA)
	body["git_preview_token"] = f.awaitPreview(t, second).Preview
	f.expect(t, "POST", "/releases", body, 409, nil)
	body["confirm_git_replacement"] = true
	var confirmed db.Release
	f.expect(t, "POST", "/releases", body, 201, &confirmed)
	require.Equal(t, second, confirmed.CommitSha)
	require.NotContains(t, confirmed.StepsJson, "Verify")

	steps, err := h.repo.Queries.ListStepsByProject(t.Context(), f.projectID)
	require.NoError(t, err)
	require.Len(t, steps, 1)
	f.expect(t, "PUT", fmt.Sprintf("/steps/%d", steps[0].ID), map[string]string{
		"name": "Deploy", "script_body": "echo manual",
		"container_image": gitStepsImage,
	}, 200, nil)
	// The branch has not moved. Require an explicit restore of the Git copy.
	restore := map[string]any{"version": "restore"}
	f.expect(t, "POST", "/releases", restore, 409, nil)
	restore["git_preview_token"] = f.awaitPreview(t, second).Preview
	f.expect(t, "POST", "/releases", restore, 409, nil)
	restore["confirm_git_replacement"] = true
	var restored db.Release
	f.expect(t, "POST", "/releases", restore, 201, &restored)
	require.Equal(t, second, restored.CommitSha)
	require.NotContains(t, restored.StepsJson, "echo manual")
	f.expect(t, "PUT", fmt.Sprintf("/steps/%d", steps[0].ID), map[string]string{
		"name": "Deploy", "script_body": "echo manual",
		"container_image": gitStepsImage,
	}, 200, nil)
	remote.Commit(t, map[string]string{".durpdeploy/deploy.sh": "echo next\n"})
	f.expect(
		t,
		"POST",
		"/releases",
		map[string]string{"version": "3"},
		409,
		nil,
	)
	saved, err := h.repo.Queries.GetStep(t.Context(), steps[0].ID)
	require.NoError(t, err)
	require.Equal(t, "echo manual", saved.ScriptBody)
}

func TestReleaseGitRunbookOnlyOfflineAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	transport := &switchableTransport{base: remote.Transport}
	h.repo.ArtifactClient.HTTP.Transport = transport
	sha := remote.Commit(t, gitRunbookFiles(seedEnv(t, h.repo).Name))
	f.expect(t, "POST", "/steps", map[string]string{
		"name": "Local", "script_body": "echo local",
		"container_image": gitStepsImage,
	}, 201, nil)
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	f.awaitRunbooks(t, sha)
	transport.setErr(errors.New("offline"))
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	require.Eventually(t, func() bool {
		var status gitSourceTestStatus
		f.expect(t, "GET", "/steps/git-source", nil, 200, &status)
		return status.LastError != ""
	}, 15*time.Second, 100*time.Millisecond)
	var release db.Release
	f.expect(
		t,
		"POST",
		"/releases",
		map[string]string{"version": "1"},
		201,
		&release,
	)
	require.Empty(t, release.CommitSha)
	require.Contains(t, release.StepsJson, "echo local")
}

type gatedGitTransport struct {
	base    http.RoundTripper
	started chan struct{}
	resume  chan struct{}
}

func (g *gatedGitTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodGet {
		g.started <- struct{}{}
		<-g.resume
	}
	return g.base.RoundTrip(r)
}

func TestReleaseGitFetchLimitAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	gate := &gatedGitTransport{
		remote.Transport,
		make(chan struct{}, 8),
		make(chan struct{}),
	}
	h.repo.ArtifactClient.HTTP.Transport = gate
	resume := sync.OnceFunc(func() { close(gate.resume) })
	defer resume()
	remote.Commit(t, gitStepFiles("Deploy"))
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	// Hold the poller and three release requests in their HTTPS calls.
	wait := func() {
		t.Helper()
		select {
		case <-gate.started:
		case <-time.After(10 * time.Second):
			t.Fatal("Git fetch did not start")
		}
	}
	wait()
	done := make(chan int, 4)
	for i := range 4 {
		go func() {
			body := fmt.Appendf(nil, `{"version":"%d"}`, i)
			done <- f.request(t, "POST", "/releases", body).Code
		}()
	}
	for range 3 {
		wait()
	}
	select {
	case <-gate.started:
		t.Error("more than four concurrent Git fetches")
	case <-time.After(500 * time.Millisecond):
	}
	resume()
	for range 4 {
		require.Contains(t, []int{201, 409}, <-done)
	}
}

func TestReleaseGitInvalidStepsWithRunbooksAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	files := gitRunbookFiles(seedEnv(t, h.repo).Name)
	files[".durpdeploy/steps.yaml"] = `version: 1
steps:
  - name: Deploy
    script: deploy.sh
    execution_target: agent
    agent_selectors: [missing]
`
	files[".durpdeploy/deploy.sh"] = "echo remote\n"
	remote.Commit(t, files)
	f.expect(t, "POST", "/steps", map[string]string{
		"name": "Local", "script_body": "echo local",
		"container_image": gitStepsImage,
	}, 201, nil)
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	require.Contains(t, f.awaitGitSourceCheck(t).LastError, "agent label")
	for range 2 {
		f.expect(
			t,
			"POST",
			"/releases",
			map[string]string{"version": "1"},
			409,
			nil,
		)
	}
	count, err := h.repo.Queries.CountReleasesByProject(
		t.Context(),
		f.projectID,
	)
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestReleaseGitFailedPreviewUpgradeOfflineAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	transport := &switchableTransport{base: remote.Transport}
	h.repo.ArtifactClient.HTTP.Transport = transport
	f.expect(t, "POST", "/steps", map[string]string{
		"name": "Local", "script_body": "echo local",
		"container_image": gitStepsImage,
	}, 201, nil)
	sha := remote.Commit(t, gitRunbookFiles(seedEnv(t, h.repo).Name))
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	f.awaitRunbooks(t, sha)
	transport.setErr(errors.New("offline"))

	// Reproduce the legacy row with runbooks staged before step rejection.
	ctx := t.Context()
	provider, err := goose.NewProvider(
		goose.DialectSQLite3,
		h.repo.DB,
		migrations.FS,
	)
	require.NoError(t, err)
	_, err = provider.ApplyVersion(ctx, 105, false)
	require.NoError(t, err)
	_, err = h.repo.DB.ExecContext(ctx, `UPDATE project_git_steps
		SET last_error = 'steps[0]: Select an available agent label'
		WHERE project_id = ?`, f.projectID)
	require.NoError(t, err)
	_, err = provider.ApplyVersion(ctx, 105, true)
	require.NoError(t, err)
	for range 2 {
		f.expect(
			t,
			"POST",
			"/releases",
			map[string]string{"version": "1"},
			409,
			nil,
		)
	}
	count, err := h.repo.Queries.CountReleasesByProject(ctx, f.projectID)
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestReleaseGitFirstReorderAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	source := gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}
	first := remote.Commit(t, gitStepFiles("Backup", "Deploy"))
	f.expect(t, "PUT", "/steps/git-source", source, 204, nil)
	f.expect(t, "POST", "/steps/git-import",
		gitStepsInput{Preview: f.awaitPreview(t, first).Preview}, 200, nil)
	f.expect(t, "DELETE", "/steps/git-source", nil, 204, nil)

	// The project retains the steps but has no baseline for the new source.
	second := remote.Commit(t, gitStepFiles("Deploy", "Backup"))
	f.expect(t, "PUT", "/steps/git-source", source, 204, nil)
	preview := f.awaitPreview(t, second)
	require.Len(t, preview.Changes, 2)
	require.Equal(t, "reorder", preview.Changes[0].Action)
	admin := seedAPIUser(t, h.repo, "review@example.com", "admin")
	path := fmt.Sprintf("/projects/%d/releases", f.projectID)
	req := httptest.NewRequestWithContext(t.Context(), "POST", path,
		strings.NewReader("version=reorder&csrf_token=member-role-csrf"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{
		Name: "session", Value: memberRoleSession(t, h, admin.ID),
	})
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	require.Equal(t, 422, rec.Code)
	require.Contains(t, rec.Body.String(), "approve_git_revision")
	require.Contains(t, rec.Body.String(), preview.Preview)

	body := map[string]string{"version": "reorder"}
	f.expect(t, "POST", "/releases", body, 409, nil)
	steps, err := h.repo.Queries.ListStepsByProject(t.Context(), f.projectID)
	require.NoError(t, err)
	require.Equal(t, "Backup", steps[0].Name)

	body["git_preview_token"] = preview.Preview
	var release db.Release
	f.expect(t, "POST", "/releases", body, 201, &release)
	require.Equal(t, second, release.CommitSha)
	var frozen []struct{ Name string }
	require.NoError(t, json.Unmarshal([]byte(release.StepsJson), &frozen))
	require.Len(t, frozen, 2)
	require.Equal(t, "Deploy", frozen[0].Name)
	steps, err = h.repo.Queries.ListStepsByProject(t.Context(), f.projectID)
	require.NoError(t, err)
	require.Equal(t, "Deploy", steps[0].Name)
}

func TestReleaseGitSourceSwitchDuringFetchAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	remote.Commit(t, gitRunbookFiles(seedEnv(t, h.repo).Name))
	remote.Branch(t, "books")
	remote.Commit(t, gitStepFiles("Deploy"))
	f.expect(t, "POST", "/steps", map[string]string{
		"name": "Local", "script_body": "echo local",
		"container_image": gitStepsImage,
	}, 201, nil)
	gate := &gatedGitTransport{
		remote.Transport,
		make(chan struct{}, 16),
		make(chan struct{}),
	}
	h.repo.ArtifactClient.HTTP.Transport = gate
	resume := sync.OnceFunc(func() { close(gate.resume) })
	defer resume()
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "books"}, 204, nil)
	done := make(chan int, 1)
	go func() {
		done <- f.request(t, "POST", "/releases", []byte(`{"version":"1"}`)).Code
	}()
	// The initial poll and the release both hold the old source.
	for range 2 {
		select {
		case <-gate.started:
		case <-time.After(10 * time.Second):
			t.Fatal("Git fetch did not start")
		}
	}
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	resume()
	require.Equal(t, 409, <-done)
	count, err := h.repo.Queries.CountReleasesByProject(
		t.Context(),
		f.projectID,
	)
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestReleaseGitSourceSwitchUnderLockAPIE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	sha := remote.Commit(t, gitRunbookFiles(seedEnv(t, h.repo).Name))
	f.expect(t, "POST", "/steps", map[string]string{
		"name": "Local", "script_body": "echo local",
		"container_image": gitStepsImage,
	}, 201, nil)
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	f.awaitRunbooks(t, sha)
	// Change the generation as the release takes the project lock, after
	// the runbook-only check has selected a local snapshot.
	_, err := h.repo.DB.ExecContext(t.Context(), `
		CREATE TRIGGER switch_git_source AFTER UPDATE ON projects
		BEGIN UPDATE project_git_steps SET generation = 'new'
		WHERE project_id = NEW.id; END`)
	require.NoError(t, err)
	f.expect(
		t,
		"POST",
		"/releases",
		map[string]string{"version": "1"},
		409,
		nil,
	)
}
