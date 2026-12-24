package gitsteps

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strings"
	"testing"

	"durpdeploy/internal/stepdefinition"
)

func TestExportRejectsInvalidGitContent(t *testing.T) {
	for _, step := range []stepdefinition.Definition{
		{Kind: stepdefinition.AnsibleKind},
		{ScriptBody: "echo invalid\x00"},
		{ScriptBody: strings.Repeat("a", MaxFileBytes+1)},
	} {
		if archive, err := Export([]stepdefinition.Definition{step}); err == nil ||
			archive != nil {
			t.Fatal("export returned an archive for an unimportable step")
		}
	}
}

func TestExportEmptyProject(t *testing.T) {
	data, err := Export(nil)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if len(archive.File) != 1 ||
		archive.File[0].Name != ".durpdeploy/steps.yaml" {
		t.Fatal("empty project should contain only the manifest")
	}
}

func TestExportReusesSharedAnsibleFiles(t *testing.T) {
	steps := make([]stepdefinition.Definition, MaxSteps)
	for i := range steps {
		steps[i] = stepdefinition.Definition{
			Name: fmt.Sprintf(
				"Configure %d",
				i+1,
			), Kind: stepdefinition.AnsibleKind,
			Ansible: &stepdefinition.Ansible{
				Playbook:   "- hosts: all\n  tasks: []\n",
				Inventory:  "all:\n  hosts:\n    target:\n",
				KnownHosts: "test.example host-key\n",
			},
		}
	}
	data, err := Export(steps)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if len(archive.File) != 4 {
		t.Fatalf(
			"got %d files, want manifest and three shared files",
			len(archive.File),
		)
	}
}

func TestExportCompactsLargeManifest(t *testing.T) {
	steps := make([]stepdefinition.Definition, MaxSteps)
	for i := range steps {
		names := make([]string, 4)
		for j := range names {
			names[j] = fmt.Sprintf(
				"VAR_%d_%d_%s",
				i,
				j,
				strings.Repeat("A", 207),
			)
		}
		steps[i] = stepdefinition.Definition{
			Name: fmt.Sprintf("Deploy %d", i+1), Kind: stepdefinition.Script,
			ScriptBody: "echo example\n", Interpreter: "bash",
			ExecutionTarget: "local", AgentExecutionMode: "host",
			ContainerImage: "alpine:3.24", VariableNames: names,
		}
	}
	if _, err := Export(steps); err != nil {
		t.Fatal(err)
	}
}

func TestExportScriptExtensions(t *testing.T) {
	data, err := Export([]stepdefinition.Definition{
		{Name: "Bash", Interpreter: "bash", ScriptBody: "echo bash\n"},
		{Name: "Python", Interpreter: "python3", ScriptBody: "print(1)\n"},
		{
			Name:        "PowerShell",
			Interpreter: "pwsh",
			ScriptBody:  "Write-Output 1\n",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	names := make(map[string]bool, len(archive.File))
	for _, f := range archive.File {
		names[f.Name] = true
	}
	for _, want := range []string{
		".durpdeploy/steps.yaml",
		".durpdeploy/steps/001/script.sh",
		".durpdeploy/steps/002/script.py",
		".durpdeploy/steps/003/script.ps1",
	} {
		if !names[want] {
			t.Fatalf("missing exported file %s in %v", want, names)
		}
	}
}

func TestExportAnsibleBundleRoundTrip(t *testing.T) {
	step := stepdefinition.Definition{
		Name:            "Multi-file Ansible",
		Kind:            stepdefinition.AnsibleKind,
		ExecutionTarget: "local",
		ContainerImage:  "example/ansible:1",
		NetworkMode:     "none",
		Ansible: &stepdefinition.Ansible{
			Connection:   "local",
			Playbook:     "- hosts: localhost\n  tasks:\n    - ansible.builtin.import_tasks: tasks/run.yml\n",
			PlaybookPath: "site.yml",
			Inventory:    "all: {hosts: {localhost: {}}}\n",
			Files: map[string]string{
				"tasks/run.yml":    "- ansible.builtin.debug: {msg: ok}\n",
				"templates/app.j2": "ok=true\n",
			},
		},
	}
	for _, folder := range []string{DefaultFolder, "deploy", "."} {
		t.Run(folder, func(t *testing.T) {
			exported, err := ExportFilesForFolder(
				folder,
				[]stepdefinition.Definition{step},
			)
			if err != nil {
				t.Fatalf("export failed: %v", err)
			}
			if _, ok := exported["steps/001/project/site.yml"]; !ok {
				t.Fatalf("missing exported playbook in %v", exported)
			}
			if _, ok := exported["steps/001/project/tasks/run.yml"]; !ok {
				t.Fatalf("missing exported task file in %v", exported)
			}
			if !strings.Contains(exported["steps.yaml"], "project_dir:") {
				t.Fatalf(
					"steps.yaml missing project_dir: %s",
					exported["steps.yaml"],
				)
			}
		})
	}
}
