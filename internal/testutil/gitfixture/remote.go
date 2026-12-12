// Package gitfixture serves one isolated Git checkout over smart HTTPS.
package gitfixture

import (
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type Remote struct {
	Directory string
	URL       string
	Transport http.RoundTripper
}

func Start(t *testing.T) Remote {
	t.Helper()
	return start(t, "", "")
}

func StartPrivate(t *testing.T, username, password string) Remote {
	t.Helper()
	return start(t, username, password)
}

func start(t *testing.T, username, password string) Remote {
	t.Helper()
	root := t.TempDir()
	worktree := filepath.Join(root, "repo.git")
	git(t, root, "init", "--initial-branch=main", worktree)
	git(t, worktree, "config", "user.email", "fixture@example.test")
	git(t, worktree, "config", "user.name", "Git fixture")
	backend := filepath.Join(git(t, root, "--exec-path"), "git-http-backend")
	httpBackend := &cgi.Handler{
		Path: backend,
		Dir:  root,
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	}
	server := httptest.NewTLSServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if username != "" {
				user, pass, ok := r.BasicAuth()
				if !ok || user != username || pass != password {
					w.Header().Set("WWW-Authenticate", `Basic realm="Git"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
			}
			r.Header.Del("Authorization")
			httpBackend.ServeHTTP(w, r)
		},
	))
	t.Cleanup(server.Close)
	return Remote{
		Directory: worktree, URL: server.URL + "/repo.git",
		Transport: server.Client().Transport,
	}
}

func (r Remote) Commit(t *testing.T, files map[string]string) string {
	t.Helper()
	for name, body := range files {
		file := filepath.Join(r.Directory, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git(t, r.Directory, "add", "--all")
	git(
		t,
		r.Directory,
		"-c",
		"core.hooksPath=/dev/null",
		"commit",
		"-m",
		"Fixture",
	)
	return git(t, r.Directory, "rev-parse", "HEAD")
}

func (r Remote) Branch(t *testing.T, name string) {
	t.Helper()
	git(t, r.Directory, "branch", name)
}

func (r Remote) EnablePush(t *testing.T) {
	t.Helper()
	git(t, r.Directory, "config", "http.receivepack", "true")
}

// EnableMergeRequestPushOptions configures the fixture repository to advertise
// Git push options, record received options in a temp file, and emit a GitLab
// style merge request URL on remote stderr.
func (r Remote) EnableMergeRequestPushOptions(
	t *testing.T,
	mrURL string,
) string {
	t.Helper()
	r.EnablePush(t)
	git(t, r.Directory, "config", "receive.advertisePushOptions", "true")
	optionsFile := filepath.Join(filepath.Dir(r.Directory), "push-options.txt")
	hookPath := filepath.Join(r.Directory, ".git", "hooks", "post-receive")
	script := fmt.Sprintf(`#!/usr/bin/env bash
set -euo pipefail
: > %q
count="${GIT_PUSH_OPTION_COUNT:-0}"
for ((i=0; i<count; i++)); do
  var="GIT_PUSH_OPTION_$i"
  printf '%%s\n' "${!var:-}" >> %q
done
if [[ "$count" -gt 0 ]]; then
  printf 'To create a merge request, visit:\n  %s\n' >&2
fi
`, optionsFile, optionsFile, mrURL)
	if err := os.WriteFile(hookPath, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return optionsFile
}

func (r Remote) ReadBranchFile(t *testing.T, branch, file string) string {
	t.Helper()
	return git(t, r.Directory, "show", "refs/heads/"+branch+":"+file)
}

func git(t *testing.T, directory string, args ...string) string {
	t.Helper()
	binary, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(binary) {
		t.Fatalf(
			"Git fixture requires an absolute Git executable path: %s",
			binary,
		)
	}
	command := exec.CommandContext(t.Context(), binary, args...)
	command.Dir = directory
	command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	data, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, data)
	}
	return strings.TrimSpace(string(data))
}
