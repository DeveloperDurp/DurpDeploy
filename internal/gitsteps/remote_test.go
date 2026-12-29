package gitsteps

import (
	"compress/gzip"
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"durpdeploy/internal/testutil/gitfixture"
)

const relayTestAccess = "test-relay-access"

func TestSourceValidatesBranch(t *testing.T) {
	source := Source{RepositoryURL: "https://git.example.test/repo.git"}
	for _, branch := range []string{"main", "release/2026.12", "feature/café"} {
		source.Branch = branch
		if err := source.Validate(); err != nil {
			t.Errorf("valid branch %q: %v", branch, err)
		}
	}
	for _, branch := range []string{
		"main..backup", "release/@{1}", "/main", "release//main", "main/",
		"feature/.tmp", "feature/main.lock", "main.", "feature/x y",
		"feature/*", "feature/x\\y", "feature/x\x7f",
	} {
		source.Branch = branch
		if err := source.Validate(); err == nil {
			t.Errorf("accepted invalid branch %q", branch)
		}
	}
}

func TestGitRelayPreservesEscapedRepositoryPath(t *testing.T) {
	requestURI := make(chan string, 1)
	upstream := httptest.NewTLSServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			requestURI <- r.RequestURI
			w.WriteHeader(http.StatusOK)
		},
	))
	defer upstream.Close()
	remote, err := url.Parse(upstream.URL + "/team%2Frepo.git%2f/")
	if err != nil {
		t.Fatal(err)
	}
	relay := &gitRelay{remote: remote, transport: upstream.Client().Transport,
		endpoint: "/relay", remaining: maxTransferBytes, access: relayTestAccess}
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/relay/info/refs?service=git-upload-pack", nil)
	request.Header.Set(relayAccessHeader, relayTestAccess)
	response := httptest.NewRecorder()
	relay.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("unexpected relay response: %d", response.Code)
	}
	const want = "/team%2Frepo.git%2f/info/refs?service=git-upload-pack"
	if got := <-requestURI; got != want {
		t.Fatalf("upstream request = %q, want %q", got, want)
	}
}

func TestGitRelayRejectsEncodedResponse(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("Accept-Encoding"); got != "identity" {
				t.Errorf("Accept-Encoding = %q, want identity", got)
			}
			w.Header().Set("Content-Encoding", "gzip")
			compressed := gzip.NewWriter(w)
			_, err := compressed.Write([]byte("small response"))
			if err != nil {
				t.Errorf("write fixture body: %v", err)
			}
			if err := compressed.Close(); err != nil {
				t.Errorf("close fixture body: %v", err)
			}
		},
	))
	defer upstream.Close()
	remote, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	relay := &gitRelay{remote: remote, transport: upstream.Client().Transport,
		endpoint: "/relay", remaining: 1024, access: relayTestAccess}
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/relay/info/refs?service=git-upload-pack", nil)
	request.Header.Set(relayAccessHeader, relayTestAccess)
	response := httptest.NewRecorder()
	relay.ServeHTTP(response, request)
	if response.Code != http.StatusBadGateway || relay.remaining != 1024 {
		t.Fatalf("relay accepted an encoded response: %d", response.Code)
	}
}

func TestGitRelayKeepsCredentialAtConfiguredRepository(t *testing.T) {
	var redirected atomic.Bool
	var upstreamReached atomic.Bool
	target := httptest.NewTLSServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			redirected.Store(true)
			w.WriteHeader(http.StatusOK)
		},
	))
	defer target.Close()
	credential := HTTPSCredential{
		Username: "fixture-user", Password: "fixture-token",
	}
	upstream := httptest.NewTLSServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			upstreamReached.Store(true)
			user, pass, ok := r.BasicAuth()
			if !ok || user != credential.Username ||
				pass != credential.Password {
				t.Error(
					"upstream did not receive the configured Git credential",
				)
			}
			if r.Header.Get(relayAccessHeader) != "" {
				t.Error("relay sent its access key to the upstream repository")
			}
			w.Header().Set("Location", target.URL)
			w.WriteHeader(http.StatusFound)
		},
	))
	defer upstream.Close()
	remote, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	relay := &gitRelay{remote: remote, transport: upstream.Client().Transport,
		endpoint: "/relay", remaining: maxTransferBytes,
		credential: credential, access: relayTestAccess}
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/relay/info/refs?service=git-upload-pack", nil)
	request.SetBasicAuth("client-user", "client-token")
	response := httptest.NewRecorder()
	relay.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound || upstreamReached.Load() {
		t.Fatal("the relay accepted a request without its private access key")
	}
	request.Header.Set(relayAccessHeader, relayTestAccess)
	response = httptest.NewRecorder()
	relay.ServeHTTP(response, request)
	if response.Code != http.StatusBadGateway || redirected.Load() ||
		response.Header().Get("Location") != "" {
		t.Fatal("Git relay allowed an upstream redirect")
	}
}

func TestGitRelayRequiresCertificateTrust(t *testing.T) {
	caFile := filepath.Join(t.TempDir(), "relay.pem")
	relay, stop, err := startGitRelay(t.Context(), nil, nil, caFile,
		HTTPSCredential{}, relayTestAccess, false)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		relay, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if response != nil {
		_ = response.Body.Close()
	}
	if !errors.As(err, new(x509.UnknownAuthorityError)) {
		t.Fatalf("want an untrusted certificate error, got %v", err)
	}
}

func TestFetchSelectedGitBranch(t *testing.T) {
	remote := gitfixture.Start(t)
	const manifest = `version: 1
steps:
  - name: Deploy
    script: scripts/task.py
    interpreter: python
`
	sha := remote.Commit(t, map[string]string{
		"configuration/steps.yaml":      manifest,
		"configuration/scripts/task.py": "print('selected')\n",
	})
	const branch = "release/approved\u00a0"
	remote.Branch(t, branch)
	remote.Commit(t, map[string]string{
		"configuration/scripts/task.py": "print('main')\n",
	})
	source := Source{RepositoryURL: remote.URL, Branch: branch,
		Folder: "configuration"}
	// The fetch must ignore configuration in an enclosing checkout.
	t.Setenv("TMPDIR", remote.Directory)
	configure := exec.CommandContext(t.Context(), "git", "-C", remote.Directory,
		"config", "http.proxy", "http://127.0.0.1:1")
	if out, err := configure.CombinedOutput(); err != nil {
		t.Fatalf("prepare enclosing checkout: %v: %s", err, out)
	}
	revision, err := Fetch(t.Context(), remote.Transport, source, "",
		HTTPSCredential{})
	if err != nil {
		t.Fatal(err)
	}
	if revision.CommitSHA != sha || len(revision.Steps) != 1 ||
		revision.Steps[0].ScriptBody != "print('selected')\n" {
		t.Fatalf("read the wrong branch: %+v", revision)
	}
	unchanged, err := Fetch(t.Context(), remote.Transport, source, sha,
		HTTPSCredential{})
	if err != nil || unchanged.CommitSHA != sha || unchanged.Steps != nil {
		t.Fatalf("unchanged branch = %+v, %v", unchanged, err)
	}
}

func TestFetchRejectsGitSymlink(t *testing.T) {
	remote := gitfixture.Start(t)
	if err := os.Mkdir(filepath.Join(remote.Directory, DefaultFolder), 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(remote.Directory, DefaultFolder, "outside.sh")
	if err := os.Symlink("../outside.sh", link); err != nil {
		t.Fatal(err)
	}
	remote.Commit(t, map[string]string{
		DefaultFolder + "/steps.yaml": "version: 1\nsteps: [{name: linked, script: outside.sh}]\n",
		"outside.sh":                  "echo outside\n",
	})
	source := Source{RepositoryURL: remote.URL, Branch: "main"}
	_, err := Fetch(t.Context(), remote.Transport, source, "",
		HTTPSCredential{})
	if err == nil ||
		!strings.Contains(err.Error(), "must be a regular Git file") {
		t.Fatalf("expected Git symlink rejection, got %v", err)
	}
}

func TestFindExactAdvertisedRefAndSuffixBranchFetch(t *testing.T) {
	const (
		suffixSHA = "1111111111111111111111111111111111111111"
		exactSHA  = "2222222222222222222222222222222222222222"
	)
	multi := []byte(
		suffixSHA + "\trefs/heads/archive/refs/heads/main\n" +
			exactSHA + "\trefs/heads/main\n",
	)
	got, ok := findExactAdvertisedRef(multi, "refs/heads/main")
	if !ok || got != exactSHA {
		t.Fatalf("findExactAdvertisedRef(multi) = %q, %v; want %q, true",
			got, ok, exactSHA)
	}
	onlySuffix := []byte(suffixSHA + "\trefs/heads/archive/refs/heads/main\n")
	if got, ok := findExactAdvertisedRef(onlySuffix, "refs/heads/main"); ok {
		t.Fatalf("accepted suffix-only ref match: %q", got)
	}

	remote := gitfixture.Start(t)
	remote.Commit(t, map[string]string{
		DefaultFolder + "/steps.yaml": "version: 1\nsteps: [{name: old, script: s.sh}]\n",
		DefaultFolder + "/s.sh":       "echo old\n",
	})
	remote.Branch(t, "archive/refs/heads/main")
	mainSHA := remote.Commit(t, map[string]string{
		DefaultFolder + "/steps.yaml": "version: 1\nsteps: [{name: current, script: s.sh}]\n",
		DefaultFolder + "/s.sh":       "echo current\n",
	})
	revision, err := Fetch(
		t.Context(),
		remote.Transport,
		Source{RepositoryURL: remote.URL, Branch: "main"},
		"",
		HTTPSCredential{},
	)
	if err != nil {
		t.Fatal(err)
	}
	if revision.CommitSHA != mainSHA || len(revision.Steps) != 1 ||
		revision.Steps[0].Name != "current" {
		t.Fatalf(
			"unexpected revision with suffix branch present: %+v",
			revision,
		)
	}
}

type deadlineTriggerContext struct {
	context.Context
	done chan struct{}
}

func (c *deadlineTriggerContext) Done() <-chan struct{} { return c.done }

func (c *deadlineTriggerContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return c.Context.Err()
	}
}

func TestFetchCommitWrapsDeadlineExceededOnReadTimeout(t *testing.T) {
	remote := gitfixture.Start(t)
	sha := remote.Commit(t, map[string]string{
		"file.txt": "hello\n",
	})
	gotSHA, err := FetchCommit(
		t.Context(),
		remote.Transport,
		Source{RepositoryURL: remote.URL, Branch: "main"},
		"",
		HTTPSCredential{},
		func(_ string, reader *CommitReader) error {
			expired, expCancel := context.WithDeadline(
				t.Context(),
				time.Now().Add(-time.Second),
			)
			defer expCancel()
			reader.ctx = expired
			_, readErr := reader.ListTree(".", 10)
			if readErr == nil {
				t.Fatal("expected ListTree to fail on expired deadline")
			}
			return readErr
		},
	)
	if gotSHA != sha || err == nil {
		t.Fatalf("FetchCommit = (%q, %v), want (%q, err)", gotSHA, err, sha)
	}

	// Verify FetchCommit itself wraps context.DeadlineExceeded when its ctx
	// expires during the read callback, without racing git subprocess setup.
	readCtx := &deadlineTriggerContext{
		Context: context.Background(),
		done:    make(chan struct{}),
	}
	expireRead := sync.OnceFunc(func() { close(readCtx.done) })
	t.Cleanup(expireRead)
	gotSHA2, err2 := FetchCommit(
		readCtx,
		remote.Transport,
		Source{RepositoryURL: remote.URL, Branch: "main"},
		"",
		HTTPSCredential{},
		func(_ string, reader *CommitReader) error {
			expireRead()
			<-reader.ctx.Done()
			_, readErr := reader.ListTree(".", 10)
			return readErr
		},
	)
	if gotSHA2 != sha {
		t.Fatalf("FetchCommit sha = %q, want %q", gotSHA2, sha)
	}
	if !errors.Is(err2, context.DeadlineExceeded) {
		t.Fatalf(
			"FetchCommit err = %v, want wrapped context.DeadlineExceeded",
			err2,
		)
	}
}

func TestFetchAnsibleProjectBundleAndSecurity(t *testing.T) {
	remote := gitfixture.Start(t)
	sha := remote.Commit(t, map[string]string{
		".durpdeploy/steps.yaml": `version: 1
steps:
  - name: Deploy Multi-File
    kind: ansible
    container_image: example/ansible:1
    network_mode: none
    ansible:
      connection: local
      project_dir: ansible
      playbook: site.yml
      inventory: inventory.yml
`,
		".durpdeploy/inventory.yml":        "all: {hosts: {localhost: {}}}\n",
		"ansible/site.yml":                 "- hosts: localhost\n  tasks:\n    - ansible.builtin.import_tasks: tasks/deploy.yml\n",
		"ansible/tasks/deploy.yml":         "- ansible.builtin.debug: {msg: ok}\n",
		"ansible/templates/config.j2":      "env=prod\n",
		"ansible/roles/app/tasks/main.yml": "- ansible.builtin.debug: {msg: role}\n",
	})
	rev, err := Fetch(
		t.Context(),
		remote.Transport,
		Source{RepositoryURL: remote.URL, Branch: "main"},
		"",
		HTTPSCredential{},
	)
	if err != nil {
		t.Fatalf("Fetch failed: %v", err)
	}
	if rev.CommitSHA != sha || len(rev.Steps) != 1 ||
		rev.Steps[0].Ansible == nil {
		t.Fatalf("unexpected revision: %+v", rev)
	}
	a := rev.Steps[0].Ansible
	if a.PlaybookPath != "site.yml" || len(a.Files) != 3 ||
		a.Files["tasks/deploy.yml"] == "" ||
		a.Files["templates/config.j2"] == "" ||
		a.Files["roles/app/tasks/main.yml"] == "" {
		t.Fatalf("unexpected bundled Ansible step: %+v", a)
	}

	// Reject project_dir overlapping denyPaths (ArgoCD workload_path).
	_, err = FetchCommit(
		t.Context(),
		remote.Transport,
		Source{RepositoryURL: remote.URL, Branch: "main"},
		"",
		HTTPSCredential{},
		func(_ string, reader *CommitReader) error {
			_, readErr := ReadSteps(reader, DefaultFolder, "ansible")
			return readErr
		},
	)
	if !errors.Is(err, ErrStepPathDenied) {
		t.Fatalf(
			"expected ErrStepPathDenied for overlapping denyPath, got %v",
			err,
		)
	}

	// Reject NUL byte (binary file) inside project_dir.
	remote.Commit(t, map[string]string{
		"ansible/files/binary.dat": "hello\x00world",
	})
	if _, err := Fetch(
		t.Context(),
		remote.Transport,
		Source{RepositoryURL: remote.URL, Branch: "main"},
		"",
		HTTPSCredential{},
	); err == nil {
		t.Fatal("expected binary NUL file inside project_dir to be rejected")
	}

	// Reject symlink inside project_dir.
	symlinkRemote := gitfixture.Start(t)
	symlinkRemote.Commit(t, map[string]string{
		".durpdeploy/steps.yaml": `version: 1
steps:
  - name: Symlink Bundle
    kind: ansible
    container_image: example/ansible:1
    network_mode: none
    ansible:
      connection: local
      project_dir: ansible
      playbook: site.yml
      inventory: inventory.yml
`,
		".durpdeploy/inventory.yml": "all: {hosts: {localhost: {}}}\n",
		"ansible/site.yml":          "- hosts: localhost\n  tasks: []\n",
	})
	if err := os.Symlink(
		"../.durpdeploy/inventory.yml",
		filepath.Join(symlinkRemote.Directory, "ansible", "link.yml"),
	); err != nil {
		t.Fatal(err)
	}
	runGitFixtureCmd(t, symlinkRemote.Directory, "add", "ansible/link.yml")
	runGitFixtureCmd(t, symlinkRemote.Directory, "commit", "-m", "add symlink")
	if _, err := Fetch(
		t.Context(),
		symlinkRemote.Transport,
		Source{RepositoryURL: symlinkRemote.URL, Branch: "main"},
		"",
		HTTPSCredential{},
	); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink rejection, got %v", err)
	}

	// Reject git submodule inside project_dir.
	subRemote := gitfixture.Start(t)
	baseSHA := subRemote.Commit(t, map[string]string{
		".durpdeploy/steps.yaml": `version: 1
steps:
  - name: Submodule Bundle
    kind: ansible
    container_image: example/ansible:1
    network_mode: none
    ansible:
      connection: local
      project_dir: ansible
      playbook: site.yml
      inventory: inventory.yml
`,
		".durpdeploy/inventory.yml": "all: {hosts: {localhost: {}}}\n",
		"ansible/site.yml":          "- hosts: localhost\n  tasks: []\n",
	})
	runGitFixtureCmd(
		t,
		subRemote.Directory,
		"update-index",
		"--add",
		"--cacheinfo",
		"160000,"+baseSHA+",ansible/submod",
	)
	runGitFixtureCmd(t, subRemote.Directory, "commit", "-m", "add submodule")
	if _, err := Fetch(
		t.Context(),
		subRemote.Transport,
		Source{RepositoryURL: subRemote.URL, Branch: "main"},
		"",
		HTTPSCredential{},
	); err == nil || !strings.Contains(err.Error(), "submodule") {
		t.Fatalf("expected submodule rejection, got %v", err)
	}
}

func runGitFixtureCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(
		os.Environ(),
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}
