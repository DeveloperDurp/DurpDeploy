package repository

import (
	"errors"
	"testing"

	"durpdeploy/internal/stepdefinition"
)

func TestMergePreservedAnsibleBundleRejectsStalePlaybookOnlyUpdate(
	t *testing.T,
) {
	v1 := &stepdefinition.Ansible{
		Connection:   "local",
		Playbook:     "- hosts: localhost\n  tasks:\n    - ansible.builtin.import_tasks: tasks/a.yml\n",
		PlaybookPath: "site.yml",
		Inventory:    "all: {hosts: {localhost: {}}}\n",
		Files: stepdefinition.BundleFiles{
			"tasks/a.yml": "- ansible.builtin.debug: {msg: keep}\n",
		},
	}
	v2 := &stepdefinition.Ansible{
		Connection:   "local",
		Playbook:     "- hosts: localhost\n  tasks: []\n",
		PlaybookPath: "site.yml",
		Inventory:    "all: {hosts: {localhost: {}}}\n",
		Files: stepdefinition.BundleFiles{
			"tasks/a.yml": "- ansible.builtin.debug: {msg: keep}\n",
		},
	}
	v1Rev := v1.BundleRevision()
	v2Rev := v2.BundleRevision()
	if v1Rev == "" || v1Rev == v2Rev {
		t.Fatalf("playbook-only change must alter BundleRevision: %q == %q",
			v1Rev, v2Rev)
	}
	if _, err := mergePreservedAnsibleBundle(
		stepdefinition.AnsibleKind, v1.JSON(), v2.JSON(), v1Rev,
	); !errors.Is(err, ErrStaleAnsibleBundle) {
		t.Fatalf(
			"stale playbook-only merge err = %v, want ErrStaleAnsibleBundle",
			err,
		)
	}
	merged, err := mergePreservedAnsibleBundle(
		stepdefinition.AnsibleKind, v1.JSON(), v2.JSON(), v2Rev,
	)
	if err != nil {
		t.Fatalf("fresh merge failed: %v", err)
	}
	got, err := stepdefinition.DecodeAnsible(merged)
	if err != nil || got == nil || got.Playbook != v1.Playbook ||
		got.Files["tasks/a.yml"] == "" {
		t.Fatalf("unexpected merged bundle: %+v %v", got, err)
	}
}
