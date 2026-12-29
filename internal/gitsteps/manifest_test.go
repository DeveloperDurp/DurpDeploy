package gitsteps

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestReadManifest(t *testing.T) {
	files := map[string]string{
		"steps.yaml": `version: 1
steps:
  - name: Python
    script: scripts/task.py
    interpreter: python
    timeout_seconds: 30
    max_retries: 2
  - name: Ansible
    kind: ansible
    ansible:
      connection: local
      playbook: playbook.yml
      inventory: inventory.yml
`,
		"scripts/task.py": "print('hello')\n",
		"playbook.yml":    "- hosts: localhost\n",
		"inventory.yml":   "all: {hosts: {localhost: {}}}\n",
	}
	steps, err := readSteps(func(name string, limit int) (string, error) {
		if !validPath(name) {
			return "", errors.New("invalid path")
		}
		return checkText(name, []byte(files[name]), limit)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 2 || steps[0].Name != "Python" ||
		steps[0].ScriptBody != "print('hello')\n" ||
		steps[0].TimeoutSeconds != 30 || steps[0].MaxRetries != 2 ||
		steps[1].Ansible.Playbook != "- hosts: localhost\n" ||
		!strings.Contains(steps[1].Ansible.Inventory, "localhost") {
		t.Fatalf("incorrect step definitions: %+v", steps)
	}
}

func TestRejectInvalidManifests(t *testing.T) {
	for _, body := range []string{
		"version: 2\nsteps: []",
		"version: 1\nsteps: []\nsteps: []",
		"version: 1\nsteps: []\n---\nsteps: []",
		"version: 1\nsteps: &alias []",
		"version: 1\nsteps: [{name: x, script: x, typo: x}]",
	} {
		if _, err := decodeManifest(body); err == nil {
			t.Fatal("invalid manifest accepted")
		}
	}
	if _, err := checkText("steps.yaml", make([]byte, maxManifest+1), maxManifest); err == nil {
		t.Fatal("oversized manifest accepted")
	}
}

func TestReadManifestCachesSharedFiles(t *testing.T) {
	files := map[string]string{
		"steps.yaml": `version: 1
steps:
  - name: First
    script: shared.sh
  - name: Second
    script: shared.sh
`,
		"shared.sh": "echo shared\n",
	}
	reads := 0
	steps, err := readSteps(func(name string, limit int) (string, error) {
		if name == "shared.sh" {
			reads++
		}
		return checkText(name, []byte(files[name]), limit)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 2 || reads != 1 {
		t.Fatalf("got %d steps and %d reads, want 2 steps and 1 read",
			len(steps), reads)
	}
	big := strings.Repeat("a", MaxFileBytes)
	bigManifest := "version: 1\nsteps:\n" + strings.Repeat(
		"  - script: big.sh\n", MaxTotalBytes/MaxFileBytes+1,
	)
	if _, err := readSteps(func(name string, limit int) (string, error) {
		if name == "steps.yaml" {
			return bigManifest, nil
		}
		return checkText(name, []byte(big), limit)
	}); err == nil {
		t.Fatal("shared file expansion exceeded MaxTotalBytes without error")
	}
}

func TestReadManifestAnsibleProjectBundle(t *testing.T) {
	folderFiles := map[string]string{
		"steps.yaml": `version: 1
steps:
  - name: Deploy App
    kind: ansible
    container_image: example/ansible:1
    network_mode: none
    ansible:
      connection: local
      project_dir: ansible
      playbook: site.yml
      inventory: inventory.yml
  - name: Secondary
    kind: ansible
    container_image: example/ansible:1
    network_mode: none
    ansible:
      connection: local
      project_dir: ansible
      playbook: playbooks/other.yml
      inventory: inventory.yml
`,
		"inventory.yml": "all: {hosts: {localhost: {}}}\n",
		"site.yml":      "- hosts: localhost\n  tasks: []\n",
	}
	bundleTree := map[string]string{
		"site.yml":            "- hosts: localhost\n  tasks: []\n",
		"playbooks/other.yml": "- hosts: localhost\n  tasks: []\n",
		"tasks/deploy.yml":    "- ansible.builtin.debug: {msg: hi}\n",
		"templates/config.j2": "k=v\n",
	}
	bundleReads := 0
	steps, err := readStepsWithBundle(
		func(name string, limit int) (string, error) {
			return checkText(name, []byte(folderFiles[name]), limit)
		},
		func(dir string) (map[string]string, error) {
			if dir != "ansible" {
				return nil, errors.New("unexpected dir")
			}
			bundleReads++
			return bundleTree, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if bundleReads != 1 || len(steps) != 2 {
		t.Fatalf("got %d steps and %d bundle reads", len(steps), bundleReads)
	}
	first := steps[0].Ansible
	if first.PlaybookPath != "site.yml" ||
		first.Playbook != bundleTree["site.yml"] ||
		len(first.Files) != 3 ||
		first.Files["tasks/deploy.yml"] != bundleTree["tasks/deploy.yml"] {
		t.Fatalf("unexpected first bundle: %+v", first)
	}
	if _, duplicated := first.Files["site.yml"]; duplicated {
		t.Fatal("entrypoint playbook was duplicated into files")
	}
	second := steps[1].Ansible
	if second.PlaybookPath != "playbooks/other.yml" ||
		second.Files["site.yml"] != bundleTree["site.yml"] {
		t.Fatalf("unexpected second bundle: %+v", second)
	}

	for name, badYAML := range map[string]string{
		"inline files rejected": `version: 1
steps:
  - name: Bad
    kind: ansible
    ansible:
      connection: local
      playbook: site.yml
      inventory: inventory.yml
      files:
        tasks/a.yml: "x"
`,
		"empty inline files rejected": `version: 1
steps:
  - name: Bad
    kind: ansible
    ansible:
      connection: local
      playbook: site.yml
      inventory: inventory.yml
      files: {}
`,
		"null inline files rejected": `version: 1
steps:
  - name: Bad
    kind: ansible
    ansible:
      connection: local
      playbook: site.yml
      inventory: inventory.yml
      files: null
`,
		"empty inline playbook_path rejected": `version: 1
steps:
  - name: Bad
    kind: ansible
    ansible:
      connection: local
      playbook: site.yml
      playbook_path: ""
      inventory: inventory.yml
`,
		"inline playbook_path rejected": `version: 1
steps:
  - name: Bad
    kind: ansible
    ansible:
      connection: local
      playbook: site.yml
      playbook_path: site.yml
      inventory: inventory.yml
`,
		"project_dir traversal": `version: 1
steps:
  - name: Bad
    kind: ansible
    ansible:
      connection: local
      project_dir: ../ansible
      playbook: site.yml
      inventory: inventory.yml
`,
		"missing playbook in project_dir": `version: 1
steps:
  - name: Bad
    kind: ansible
    ansible:
      connection: local
      project_dir: ansible
      playbook: missing.yml
      inventory: inventory.yml
`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := readStepsWithBundle(
				func(file string, limit int) (string, error) {
					if file == "steps.yaml" {
						return badYAML, nil
					}
					return checkText(file, []byte(folderFiles[file]), limit)
				},
				func(string) (map[string]string, error) {
					return bundleTree, nil
				},
			)
			if err == nil {
				t.Fatalf("expected error for %s", name)
			}
			if strings.Contains(name, "inline") &&
				!strings.Contains(err.Error(), "use ansible.project_dir") {
				t.Fatalf("%s failed for wrong reason: %v", name, err)
			}
		})
	}

	// Two 256 KiB bundled playbooks plus inventories must NOT trip the
	// non-bundle limit (they count only against the bundle budgets).
	bigPlaybook := "- hosts: localhost\n  tasks: []\n#" +
		strings.Repeat(
			"a",
			MaxFileBytes-len("- hosts: localhost\n  tasks: []\n#"),
		)
	twoBigManifest := `version: 1
steps:
  - name: Bundle One
    kind: ansible
    ansible:
      connection: local
      project_dir: b1
      playbook: site.yml
      inventory: inventory.yml
  - name: Bundle Two
    kind: ansible
    ansible:
      connection: local
      project_dir: b2
      playbook: site.yml
      inventory: inventory.yml
`
	if _, err := readStepsWithBundle(
		func(file string, limit int) (string, error) {
			if file == "steps.yaml" {
				return twoBigManifest, nil
			}
			return checkText(file, []byte(folderFiles[file]), limit)
		},
		func(string) (map[string]string, error) {
			return map[string]string{"site.yml": bigPlaybook}, nil
		},
	); err != nil {
		t.Fatalf("two 256 KiB bundled playbooks hit non-bundle limit: %v", err)
	}
}

func TestAnsibleProjectBundleLimits(t *testing.T) {
	const playbook = "site.yml"
	entries := map[string]string{playbook: strings.Repeat("p", MaxFileBytes)}
	for i := 1; i < 8; i++ {
		entries[fmt.Sprint(i)] = strings.Repeat("x", MaxFileBytes)
	}
	files := newContentFiles(nil, func(string) (map[string]string, error) {
		return entries, nil
	})
	for range 8 {
		if _, _, err := files.readAnsibleProject("ansible", playbook); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := files.readAnsibleProject("ansible", playbook); err == nil ||
		!strings.Contains(err.Error(), "exceeds 16777216 bytes") {
		t.Fatalf("expected combined limit error, got %v", err)
	}
	entries["extra"] = "x"
	files.bundleBytes = 0
	if _, _, err := files.readAnsibleProject("ansible", playbook); err == nil ||
		!strings.Contains(err.Error(), "exceeds 2097152 bytes") {
		t.Fatalf("expected per-step limit error, got %v", err)
	}
}
