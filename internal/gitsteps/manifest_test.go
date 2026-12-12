package gitsteps

import (
	"errors"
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
	bigManifest := `version: 1
steps:
  - name: First
    script: big.sh
  - name: Second
    script: big.sh
  - name: Third
    script: big.sh
`
	if _, err := readSteps(func(name string, limit int) (string, error) {
		if name == "steps.yaml" {
			return bigManifest, nil
		}
		return checkText(name, []byte(big), limit)
	}); err == nil {
		t.Fatal("shared file expansion exceeded MaxTotalBytes without error")
	}
}
