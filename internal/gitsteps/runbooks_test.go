package gitsteps

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"durpdeploy/internal/stepdefinition"
	"durpdeploy/internal/testutil/gitfixture"
)

func TestGitRunbooksRoundTrip(t *testing.T) {
	input := []Runbook{
		{
			Name:              "Backup",
			Description:       "Back up the database",
			ArtifactReleaseID: 123,
			Steps: []stepdefinition.Definition{{
				Name: "Execute", Interpreter: "pwsh", ScriptBody: "Write-Output 1\n",
				ExecutionTarget: "agent", AgentSelectors: []string{"prod"},
				VariableNames: []string{"PASSWORD"}, MaxRetries: 2,
				RequiresPreviousStaging: stepdefinition.RequiresPreviousStagingPtr(
					false,
				),
			}},
			Schedules: []RunbookSchedule{
				{
					Name:        "Nightly",
					Cron:        "0 2 * * *",
					Environment: "Production",
					Version:     "2",
					Enabled:     true,
				},
				{
					Name:        "Disabled",
					Cron:        "0 3 * * *",
					Environment: "Staging",
					Version:     "latest",
				},
			},
		},
		{
			Name:            "Provision",
			KeepArtifactPin: true,
			Steps: []stepdefinition.Definition{{
				Name: "Deploy", Kind: "ansible",
				ContainerImage: "ansible:1", NetworkMode: "none",
				Ansible: &stepdefinition.Ansible{
					Playbook: "- hosts: localhost\n", PlaybookPath: "site.yaml",
					Inventory: "all: {hosts: {localhost: {}}}\n", Connection: "local",
					Files: map[string]string{
						"roles/task.yaml": "- debug: msg=ok\n",
					},
				},
			}},
		},
	}
	const folder = "custom/config"
	files, err := ExportRunbooks(folder, input)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = folder + "/runbooks/"
	manifest := string(files[folder+"/"+RunbooksManifest])
	if strings.Contains(manifest, "Write-Output") ||
		strings.Contains(manifest, "script_body") ||
		!strings.Contains(manifest, "001/steps/001/script.ps1") {
		t.Fatal("export must reference separate script files")
	}
	remote := gitfixture.Start(t)
	remote.EnablePush(t)
	const project = prefix + "002/steps/001/project"
	remote.Commit(t, map[string]string{
		prefix + "README.md":   "keep",
		folder + "/steps.yaml": "version: 1\nsteps: []\n",
		project + "/stale.txt": "old config",
	})
	src := Source{RepositoryURL: remote.URL, Branch: "main", Folder: folder}
	result, err := PushFiles(
		t.Context(),
		remote.Transport,
		files,
		RunbookReplaceFolders(folder, files),
		nil,
		PushRequest{Source: src, TargetBranch: "books"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if remote.ReadBranchFile(t, result.Branch, prefix+"README.md") != "keep" ||
		remote.ReadBranchFile(
			t,
			result.Branch,
			folder+"/steps.yaml",
		) != "version: 1\nsteps: []" {
		t.Fatal("runbook push replaced unrelated files")
	}
	src.Branch = result.Branch
	_, err = FetchCommit(
		t.Context(),
		remote.Transport,
		src,
		"",
		HTTPSCredential{},
		func(_ string, reader *CommitReader) error {
			got, err := ReadRunbooks(reader, folder)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(input, got) {
				t.Fatalf("unexpected round trip: %#v\n%s", got, manifest)
			}
			if _, err = ReadRunbooks(reader, folder, project); !errors.Is(
				err,
				ErrStepPathDenied,
			) {
				t.Fatalf("read project inside denied tree: %v", err)
			}
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
}

func TestGitRunbookManifestValidation(t *testing.T) {
	files := newExportFiles()
	files.byPath["x.sh"] = "echo ok"
	read := func(raw string) ([]Runbook, error) {
		files.byPath["runbooks.yaml"] = "version: 1\n" + raw
		return files.contentFiles("runbooks").readRunbooks()
	}
	if books, err := read("runbooks: []"); err != nil || books == nil ||
		len(books) != 0 {
		t.Fatalf("explicit removal: %#v %v", books, err)
	}
	const valid = `runbooks:
  - name: X
    steps: [{name: Task, script: x.sh}]
    schedules:
      - {name: Test, environment: Env, cron: '0 2 * * *', version: 2}
`
	books, err := read(valid)
	if err != nil || books[0].Schedules[0].Version != "2" {
		t.Fatalf("numeric version: %#v %v", books, err)
	}
	for _, raw := range []string{
		"", "runbooks: null", "runbooks: []\n---\nrunbooks: []",
		"runbooks: [{name: X, steps: []}]",
		valid + "  - name: X\n    steps: [{name: Task, script: x.sh}]",
		valid + "      - {name: Test, environment: Env, cron: '0 3 * * *'}",
		strings.Replace(valid, "version: 2", "version: 0", 1),
		strings.Replace(valid, "version: 2", "unexpected: true", 1),
		strings.Replace(valid, "script: x.sh", "script_body: inline", 1),
		strings.Replace(valid, "script: x.sh", "script: missing", 1),
	} {
		if _, err := read(raw); err == nil {
			t.Fatalf("accepted invalid manifest: %s", raw)
		}
	}
	files.byPath["x.sh"] = strings.Repeat("x", MaxFileBytes)
	extra := "  - name: Another\n    steps:\n" + strings.Repeat(
		"      - {script: x.sh}\n", MaxTotalBytes/MaxFileBytes,
	)
	if _, err := read(valid + extra); err == nil {
		t.Fatal("failed to bound aggregate bytes across runbooks")
	}
}

func BenchmarkReadGitRunbooks(b *testing.B) {
	files := newExportFiles()
	files.byPath["runbooks.yaml"] = `version: 1
runbooks:
  - name: Backup
    steps: [{name: Backup, script: backup.sh, container_image: bash:5.2}]
    schedules:
      - {name: Daily, environment: Prod, cron: '0 2 * * *', version: 2}
`
	files.byPath["backup.sh"] = "echo backup\n"
	for b.Loop() {
		if _, err := files.contentFiles("runbooks").readRunbooks(); err != nil {
			b.Fatal(err)
		}
	}
}
