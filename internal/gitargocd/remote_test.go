package gitargocd

import (
	"archive/zip"
	"bytes"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/testutil/gitfixture"
)

func TestFetchCoexistsWithStepsAndRejectsSymlinks(t *testing.T) {
	cred := gitsteps.HTTPSCredential{
		Username: "reader",
		Password: "secret-token",
	}
	remote := gitfixture.StartPrivate(t, cred.Username, cred.Password)
	sha := remote.Commit(t, map[string]string{
		".durpdeploy/steps.yaml":  "version: 1\nsteps: [{name: Build, script: build.sh}]\n",
		".durpdeploy/build.sh":    "echo ok\n",
		".durpdeploy/argocd.yaml": "version: 1\nworkload_path: workloads\n",
		"workloads/service.yaml":  "apiVersion: v1\nkind: Service\nmetadata:\n  name: web\nspec:\n  ports:\n    - port: 80\n",
	})
	source := gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}
	rev, err := Fetch(t.Context(), remote.Transport, source, "", cred)
	if err != nil {
		t.Fatalf("Fetch failed: %v", err)
	}
	if rev.CommitSHA != sha || rev.Snapshot == nil {
		t.Fatalf("unexpected revision: %+v", rev)
	}
	if _, ok := rev.Snapshot.Files["service.yaml"]; !ok {
		t.Fatalf(
			"expected service.yaml in workload files, got %v",
			rev.Snapshot.Files,
		)
	}
	for name := range rev.Snapshot.Files {
		if strings.HasPrefix(name, ".durpdeploy") {
			t.Fatalf(
				"workload snapshot must exclude .durpdeploy/*, found %q",
				name,
			)
		}
	}
	// Fast path when knownSHA matches remote branch tip.
	unchanged, err := Fetch(t.Context(), remote.Transport, source, sha, cred)
	if err != nil || unchanged.CommitSHA != sha || unchanged.Snapshot != nil {
		t.Fatalf(
			"expected nil snapshot when knownSHA matches: %+v, %v",
			unchanged,
			err,
		)
	}

	// Commit a symlink inside workloads/ and verify Fetch rejects it.
	addSymlinkCommit(t, remote, "workloads/escape.yaml", "/etc/passwd")
	_, err = Fetch(t.Context(), remote.Transport, source, sha, cred)
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink rejection error, got %v", err)
	}
}

func TestExportZIPAndPushPreservesStepsYAML(t *testing.T) {
	cred := gitsteps.HTTPSCredential{
		Username: "writer",
		Password: "write-token",
	}
	remote := gitfixture.StartPrivate(t, cred.Username, cred.Password)
	remoteURL, err := url.Parse(remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	wantMR := "https://" + remoteURL.Host + "/team/workloads/-/merge_requests/42"
	remote.EnableMergeRequestPushOptions(t, wantMR)
	remote.Commit(t, map[string]string{
		".durpdeploy/steps.yaml": "version: 1\nsteps: [{name: KeepMe, script: run.sh}]\n",
		".durpdeploy/run.sh":     "echo keep\n",
		"workloads/old.yaml":     "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: old\n",
	})
	manifest := Manifest{
		Version:      1,
		WorkloadPath: "workloads",
		Targets:      map[string]TargetConfig{"dev": {ManifestPath: "."}},
	}
	files := map[string][]byte{
		"cm.yaml": []byte(
			"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app-cfg\n",
		),
	}

	zipBytes, err := ExportZIP(".durpdeploy", manifest, files)
	if err != nil {
		t.Fatalf("ExportZIP failed: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatalf("invalid exported zip: %v", err)
	}
	gotNames := map[string]bool{}
	for _, f := range zr.File {
		gotNames[f.Name] = true
	}
	if !gotNames[".durpdeploy/argocd.yaml"] || !gotNames["workloads/cm.yaml"] {
		t.Fatalf("unexpected exported zip entries: %v", gotNames)
	}

	pushReq := gitsteps.PushRequest{
		Source: gitsteps.Source{
			RepositoryURL: remote.URL,
			Branch:        "main",
		},
		TargetBranch:       "durpdeploy/export-argocd",
		CreateMergeRequest: true,
		Credential:         cred,
	}
	result, err := PushExport(
		t.Context(),
		remote.Transport,
		manifest,
		files,
		pushReq,
	)
	if err != nil {
		t.Fatalf("PushExport failed: %v", err)
	}
	if result.Branch != "durpdeploy/export-argocd" ||
		result.MergeRequestURL != wantMR ||
		result.MergeRequestStatus != "created" {
		t.Fatalf("unexpected push result: %+v", result)
	}

	// Verify steps.yaml survived untouched and old.yaml was replaced on new branch.
	stepRev, err := gitsteps.Fetch(
		t.Context(),
		remote.Transport,
		gitsteps.Source{
			RepositoryURL: remote.URL,
			Branch:        "durpdeploy/export-argocd",
		},
		"",
		cred,
	)
	if err != nil || len(stepRev.Steps) != 1 ||
		stepRev.Steps[0].Name != "KeepMe" {
		t.Fatalf(
			"expected .durpdeploy/steps.yaml to remain intact: %+v, %v",
			stepRev,
			err,
		)
	}
	argoRev, err := Fetch(
		t.Context(),
		remote.Transport,
		gitsteps.Source{
			RepositoryURL: remote.URL,
			Branch:        "durpdeploy/export-argocd",
		},
		"",
		cred,
	)
	if err != nil || argoRev.Snapshot == nil {
		t.Fatalf("Fetch exported branch failed: %v", err)
	}
	if _, ok := argoRev.Snapshot.Files["old.yaml"]; ok {
		t.Fatal("expected old.yaml under workloads/ to be replaced")
	}
	if _, ok := argoRev.Snapshot.Files["cm.yaml"]; !ok {
		t.Fatal("expected cm.yaml under workloads/ on exported branch")
	}

	// Pushing again to the same branch must fail with ErrBranchExists.
	_, err = PushExport(t.Context(), remote.Transport, manifest, files, pushReq)
	if !errors.Is(err, gitsteps.ErrBranchExists) {
		t.Fatalf("expected ErrBranchExists, got %v", err)
	}
}

func TestRejectsOverlappingWorkloadPath(t *testing.T) {
	cred := gitsteps.HTTPSCredential{Username: "git", Password: "secret"}
	remote := gitfixture.StartPrivate(t, cred.Username, cred.Password)
	remote.Commit(t, map[string]string{
		"ops/argo/argocd.yaml":       "version: 1\nworkload_path: ops/argo/workloads\n",
		"ops/argo/workloads/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\n",
	})
	if _, err := Fetch(
		t.Context(),
		remote.Transport,
		gitsteps.Source{
			RepositoryURL: remote.URL,
			Branch:        "main",
			Folder:        "ops/argo",
		},
		"",
		cred,
	); err == nil {
		t.Fatal("expected workload_path overlapping manifest folder to fail")
	}
	if _, _, err := ExportFiles(
		"ops/argo",
		Manifest{Version: 1, WorkloadPath: "ops/argo/workloads"},
		nil,
	); err == nil {
		t.Fatal("expected ExportFiles to reject overlapping workload_path")
	}
}

func addSymlinkCommit(
	t *testing.T,
	remote gitfixture.Remote,
	linkPath, target string,
) {
	t.Helper()
	full := filepath.Join(remote.Directory, filepath.FromSlash(linkPath))
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(remote.Directory, ".durpdeploy", "argocd.yaml"),
		[]byte("version: 1\nworkload_path: workloads\n"),
		0600,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, full); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "--all"},
		{"-c", "core.hooksPath=/dev/null", "commit", "-m", "Add symlink"},
	} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = remote.Directory
		cmd.Env = append(
			os.Environ(),
			"GIT_CONFIG_GLOBAL="+os.DevNull,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_TERMINAL_PROMPT=0",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}
