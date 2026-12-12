package gitsteps

import (
	"errors"
	"net/url"
	"os"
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
		"README.md":                  "keep me\n",
		".durpdeploy/steps.yaml":     "version: 1\nsteps: []\n",
		".durpdeploy/stale-file.txt": "remove me\n",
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
