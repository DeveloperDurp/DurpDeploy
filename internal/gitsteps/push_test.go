package gitsteps

import (
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"durpdeploy/internal/stepdefinition"
	"durpdeploy/internal/testutil/gitfixture"
)

func TestPushExportCreatesNewBranchWithMergeRequestPushOptions(t *testing.T) {
	const user, pass = "git-writer", "write-token-secret"
	remote := gitfixture.StartPrivate(t, user, pass)
	baseURL, err := url.Parse(remote.URL)
	if err != nil {
		t.Fatal(err)
	}
	wantMR := "https://" + baseURL.Host + "/team/deploy/-/merge_requests/42"
	optionsFile := remote.EnableMergeRequestPushOptions(t, wantMR)
	remote.Commit(t, map[string]string{
		"README.md":                           "keep me\n",
		".durpdeploy/steps.yaml":              "version: 1\nsteps: []\n",
		".durpdeploy/stale-file.txt":          "remove me\n",
		".durpdeploy/runbooks/backup/task.sh": "echo keep\n",
	})

	steps := []stepdefinition.Definition{
		{
			Name:               "Deploy",
			Kind:               stepdefinition.Script,
			Interpreter:        "bash",
			ScriptBody:         "echo deploy\n",
			ExecutionTarget:    "local",
			AgentExecutionMode: "host",
			ContainerImage:     "alpine:3.24",
		},
	}
	result, err := PushExport(
		t.Context(),
		remote.Transport,
		steps,
		PushRequest{
			Source: Source{
				RepositoryURL: remote.URL,
				Branch:        "main",
			},
			TargetBranch:       "durpdeploy/export-test",
			CommitMessage:      "Seed steps from DurpDeploy",
			AuthorName:         "Admin User",
			AuthorEmail:        "admin@example.test",
			CreateMergeRequest: true,
			MergeRequestTitle:  "Export deployment steps",
			Credential:         HTTPSCredential{Username: user, Password: pass},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if result.Branch != "durpdeploy/export-test" ||
		result.BaseBranch != "main" ||
		result.CommitSHA == "" ||
		result.MergeRequestStatus != "created" ||
		result.MergeRequestURL != wantMR {
		t.Fatalf("unexpected push result: %+v", result)
	}
	if got := remote.ReadBranchFile(t, result.Branch, "README.md"); got != "keep me" {
		t.Fatalf("unrelated file altered: %q", got)
	}
	if got := remote.ReadBranchFile(
		t, result.Branch, ".durpdeploy/steps/001/script.sh",
	); got != "echo deploy" {
		t.Fatalf("exported script = %q", got)
	}
	if remote.ReadBranchFile(
		t, result.Branch, ".durpdeploy/runbooks/backup/task.sh",
	) != "echo keep" {
		t.Fatal("step export removed a runbook script")
	}
	manifest := remote.ReadBranchFile(
		t,
		result.Branch,
		".durpdeploy/steps.yaml",
	)
	if !strings.Contains(manifest, "steps/001/script.sh") {
		t.Fatalf("unexpected manifest: %s", manifest)
	}
	optsRaw, err := os.ReadFile(optionsFile)
	if err != nil {
		t.Fatal(err)
	}
	opts := string(optsRaw)
	for _, want := range []string{
		"merge_request.create",
		"merge_request.target=main",
		"merge_request.title=Export deployment steps",
	} {
		if !strings.Contains(opts, want) {
			t.Fatalf("missing push option %q in %q", want, opts)
		}
	}

	// Pushing to the same branch again must fail without overwriting.
	_, err = PushExport(
		t.Context(),
		remote.Transport,
		steps,
		PushRequest{
			Source:       Source{RepositoryURL: remote.URL, Branch: "main"},
			TargetBranch: result.Branch,
			Credential:   HTTPSCredential{Username: user, Password: pass},
		},
	)
	if !errors.Is(err, ErrBranchExists) {
		t.Fatalf("existing branch push error = %v, want ErrBranchExists", err)
	}

	// Pushing identical steps against the pushed branch must report no changes.
	_, err = PushExport(
		t.Context(),
		remote.Transport,
		steps,
		PushRequest{
			Source: Source{
				RepositoryURL: remote.URL,
				Branch:        result.Branch,
			},
			TargetBranch: "durpdeploy/export-noop",
			Credential:   HTTPSCredential{Username: user, Password: pass},
		},
	)
	if !errors.Is(err, ErrNoExportChanges) {
		t.Fatalf("unchanged push error = %v, want ErrNoExportChanges", err)
	}
}

func TestPushExportFallbackWhenPushOptionsUnsupported(t *testing.T) {
	remote := gitfixture.Start(t)
	remote.EnablePush(t)
	remote.Commit(t, map[string]string{"README.md": "hello\n"})

	steps := []stepdefinition.Definition{
		{
			Name:               "Build",
			Kind:               stepdefinition.Script,
			Interpreter:        "python3",
			ScriptBody:         "print('ok')\n",
			ExecutionTarget:    "local",
			AgentExecutionMode: "host",
			ContainerImage:     "python:3.12",
		},
	}
	result, err := PushExport(
		t.Context(),
		remote.Transport,
		steps,
		PushRequest{
			Source: Source{
				RepositoryURL: remote.URL,
				Branch:        "main",
				Folder:        "ops/deploy",
			},
			CreateMergeRequest: true,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(result.Branch, "durpdeploy/export-") ||
		result.MergeRequestStatus != "unsupported" ||
		result.MergeRequestURL != "" {
		t.Fatalf("unexpected fallback result: %+v", result)
	}
	if got := remote.ReadBranchFile(
		t, result.Branch, "ops/deploy/steps/001/script.py",
	); got != "print('ok')" {
		t.Fatalf("custom folder script = %q", got)
	}
}

func TestPushExportValidationAndExtractMergeRequestURL(t *testing.T) {
	remoteURL, _ := url.Parse("https://gitlab.example.test/team/deploy.git")
	// Reject cross-host, non-HTTPS, and GitLab "create new MR" form URLs.
	evil := []byte(
		"remote: https://evil.example.test/team/deploy/-/merge_requests/1\n" +
			"remote: javascript:alert(1)\n" +
			"remote: http://gitlab.example.test/team/deploy/-/merge_requests/2\n" +
			"remote: To create a merge request for durpdeploy/export, visit:\n" +
			"remote:   https://gitlab.example.test/team/deploy/-/merge_requests/new?merge_request%5Bsource_branch%5D=durpdeploy%2Fexport\n",
	)
	if got := extractMergeRequestURL(evil, remoteURL); got != "" {
		t.Fatalf("accepted untrusted or uncreated MR URL: %q", got)
	}
	good := []byte(
		"remote: View merge request for durpdeploy/export:\n" +
			"remote:   https://gitlab.example.test/team/deploy/-/merge_requests/7.\n",
	)
	if got := extractMergeRequestURL(good, remoteURL); got !=
		"https://gitlab.example.test/team/deploy/-/merge_requests/7" {
		t.Fatalf("extracted MR URL = %q", got)
	}

	req := PushRequest{
		Source:       Source{RepositoryURL: remoteURL.String(), Branch: "main"},
		TargetBranch: "main",
	}
	if err := req.normalize(); !errors.Is(err, ErrBranchExists) {
		t.Fatalf("same branch normalize = %v, want ErrBranchExists", err)
	}
	dashBranch := PushRequest{
		Source:       Source{RepositoryURL: remoteURL.String(), Branch: "main"},
		TargetBranch: "-x",
	}
	if err := dashBranch.normalize(); !errors.Is(err, ErrPushInvalid) {
		t.Fatalf("leading dash branch = %v, want ErrPushInvalid", err)
	}
	badTitle := PushRequest{
		Source: Source{
			RepositoryURL: remoteURL.String(),
			Branch:        "main",
		},
		TargetBranch:      "durpdeploy/test",
		MergeRequestTitle: "line1\nline2",
	}
	if err := badTitle.normalize(); !errors.Is(err, ErrPushInvalid) {
		t.Fatalf("newline MR title = %v, want ErrPushInvalid", err)
	}
	// Multibyte UTF-8 truncation must preserve valid UTF-8.
	multibyte := PushRequest{
		Source: Source{
			RepositoryURL: remoteURL.String(),
			Branch:        "main",
		},
		TargetBranch:  "durpdeploy/utf8",
		CommitMessage: strings.Repeat("é", 200),
		AuthorName:    strings.Repeat("é", 100),
	}
	if err := multibyte.normalize(); err != nil {
		t.Fatalf("multibyte normalize failed: %v", err)
	}
	if !utf8.ValidString(multibyte.MergeRequestTitle) ||
		len(multibyte.MergeRequestTitle) > maxMergeRequestTitleBytes ||
		!utf8.ValidString(multibyte.AuthorName) ||
		len(multibyte.AuthorName) > 128 {
		t.Fatalf("invalid UTF-8 after truncation: %+v", multibyte)
	}
}

func TestPushExportPreservesArgoCDManifest(t *testing.T) {
	const user, pass = "git-writer", "write-token-secret"
	remote := gitfixture.StartPrivate(t, user, pass)
	remote.EnablePush(t)
	const argoManifest = "version: 1\nworkload_path: workloads\ntargets:\n  dev:\n    manifest_path: .\n"
	remote.Commit(t, map[string]string{
		".durpdeploy/argocd.yaml":      argoManifest,
		".durpdeploy/argo/argocd.yaml": argoManifest,
		".durpdeploy/steps.yaml":       "version: 1\nsteps: []\n",
		".durpdeploy/stale.sh":         "echo stale\n",
	})
	steps := []stepdefinition.Definition{
		{
			Name:               "Deploy",
			Kind:               stepdefinition.Script,
			Interpreter:        "bash",
			ScriptBody:         "echo deploy\n",
			ExecutionTarget:    "local",
			AgentExecutionMode: "host",
			ContainerImage:     "alpine:3.24",
		},
	}
	result, err := PushExport(
		t.Context(),
		remote.Transport,
		steps,
		PushRequest{
			Source: Source{
				RepositoryURL: remote.URL,
				Branch:        "main",
				Folder:        DefaultFolder,
			},
			Credential:   HTTPSCredential{Username: user, Password: pass},
			TargetBranch: "durpdeploy/steps-coexist",
		},
	)
	if err != nil {
		t.Fatalf("PushExport failed: %v", err)
	}
	if got := remote.ReadBranchFile(
		t, result.Branch, ".durpdeploy/argocd.yaml",
	); got != strings.TrimSpace(argoManifest) {
		t.Fatalf(".durpdeploy/argocd.yaml = %q, want %q", got, argoManifest)
	}
	if got := remote.ReadBranchFile(
		t, result.Branch, ".durpdeploy/argo/argocd.yaml",
	); got != strings.TrimSpace(argoManifest) {
		t.Fatalf("nested argocd.yaml = %q, want %q", got, argoManifest)
	}
	var sawStale bool
	_, err = FetchCommit(
		t.Context(),
		remote.Transport,
		Source{RepositoryURL: remote.URL, Branch: result.Branch},
		"",
		HTTPSCredential{Username: user, Password: pass},
		func(_ string, reader *CommitReader) error {
			entries, listErr := reader.ListTree(".durpdeploy", 100)
			if listErr != nil {
				return listErr
			}
			for _, e := range entries {
				if e.Path == ".durpdeploy/stale.sh" {
					sawStale = true
				}
			}
			return nil
		},
	)
	if err != nil {
		t.Fatalf("FetchCommit after push failed: %v", err)
	}
	if sawStale {
		t.Fatal("expected .durpdeploy/stale.sh to be pruned")
	}

	// A bundled Ansible file named argocd.yaml inside steps/NNN/project must
	// still be staged and updated rather than skipped by */argocd.yaml.
	remote.Commit(t, map[string]string{
		".durpdeploy/steps/001/project/tasks/argocd.yaml": "- ansible.builtin.debug: {msg: old}\n",
	})
	bundleSteps := []stepdefinition.Definition{
		{
			Name:            "Deploy Bundle",
			Kind:            stepdefinition.AnsibleKind,
			ExecutionTarget: "local",
			ContainerImage:  "example/ansible:1",
			NetworkMode:     "none",
			Ansible: &stepdefinition.Ansible{
				Connection:   "local",
				Playbook:     "- hosts: localhost\n  tasks: []\n",
				PlaybookPath: "site.yml",
				Inventory:    "all: {hosts: {localhost: {}}}\n",
				Files: stepdefinition.BundleFiles{
					"tasks/argocd.yaml": "- ansible.builtin.debug: {msg: new}\n",
				},
			},
		},
	}
	res2, err := PushExport(
		t.Context(),
		remote.Transport,
		bundleSteps,
		PushRequest{
			Source: Source{
				RepositoryURL: remote.URL,
				Branch:        "main",
				Folder:        DefaultFolder,
			},
			TargetBranch: "durpdeploy/export-bundle-argocd-task",
			Credential:   HTTPSCredential{Username: user, Password: pass},
		},
	)
	if err != nil {
		t.Fatalf("PushExport bundle with tasks/argocd.yaml failed: %v", err)
	}
	if got := remote.ReadBranchFile(
		t, res2.Branch, ".durpdeploy/steps/001/project/tasks/argocd.yaml",
	); got != "- ansible.builtin.debug: {msg: new}" {
		t.Fatalf("bundled tasks/argocd.yaml was not updated: %q", got)
	}
	if got := remote.ReadBranchFile(
		t, res2.Branch, ".durpdeploy/argocd.yaml",
	); got != strings.TrimSpace(argoManifest) {
		t.Fatalf(".durpdeploy/argocd.yaml was not preserved: %q", got)
	}
	if !isPreservedPath(
		"deploy/steps/custom/project/argocd.yaml",
		[]string{"*/argocd.yaml"},
		[]string{"deploy/steps/custom/project"},
	) {
		t.Fatal("custom manifest folder argocd.yaml must stay preserved")
	}
	if isPreservedPath(
		"deploy/steps/custom/project/steps/001/project/tasks/argocd.yaml",
		[]string{"*/argocd.yaml"},
		[]string{"deploy/steps/custom/project"},
	) {
		t.Fatal("generated bundle tasks/argocd.yaml must not be skipped")
	}
}

func TestPushFilesPreservesExecutableMode(t *testing.T) {
	const user, pass = "git-writer", "write-token-secret"
	remote := gitfixture.StartPrivate(t, user, pass)
	remote.EnablePush(t)
	remote.Commit(t, map[string]string{
		".durpdeploy/argocd.yaml": "version: 1\nworkload_path: workloads\n",
		"workloads/bin/helper.sh": "#!/bin/sh\necho v1\n",
	})
	helperPath := filepath.Join(
		remote.Directory, "workloads", "bin", "helper.sh",
	)
	if err := os.Chmod(helperPath, 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "workloads/bin/helper.sh"},
		{"-c", "core.hooksPath=/dev/null", "commit", "-m", "chmod +x"},
	} {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = remote.Directory
		cmd.Env = append(
			os.Environ(),
			"GIT_CONFIG_GLOBAL="+os.DevNull,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_TERMINAL_PROMPT=0",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	req := PushRequest{
		Source:        Source{RepositoryURL: remote.URL, Branch: "main"},
		TargetBranch:  "durpdeploy/exec-noop",
		CommitMessage: "export",
		Credential:    HTTPSCredential{Username: user, Password: pass},
	}
	if _, err := PushFiles(
		t.Context(),
		remote.Transport,
		map[string][]byte{
			".durpdeploy/argocd.yaml": []byte(
				"version: 1\nworkload_path: workloads\n",
			),
			"workloads/bin/helper.sh": []byte("#!/bin/sh\necho v1\n"),
		},
		[]string{"workloads"},
		nil,
		req,
	); !errors.Is(err, ErrNoExportChanges) {
		t.Fatalf("unchanged push err = %v, want ErrNoExportChanges", err)
	}
	req.TargetBranch = "durpdeploy/exec-updated"
	res, err := PushFiles(
		t.Context(),
		remote.Transport,
		map[string][]byte{
			".durpdeploy/argocd.yaml": []byte(
				"version: 1\nworkload_path: workloads\n",
			),
			"workloads/bin/helper.sh": []byte("#!/bin/sh\necho v2\n"),
		},
		[]string{"workloads"},
		nil,
		req,
	)
	if err != nil {
		t.Fatalf("updated push failed: %v", err)
	}
	cmd := exec.CommandContext(
		t.Context(),
		"git",
		"ls-tree",
		res.Branch,
		"--",
		"workloads/bin/helper.sh",
	)
	cmd.Dir = remote.Directory
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git ls-tree: %v\n%s", err, out)
	}
	if !strings.HasPrefix(string(out), "100755 blob ") {
		t.Fatalf("executable mode lost after export push: %q", string(out))
	}
}
