package repository

import (
	"database/sql"
	"errors"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/stepdefinition"
	"durpdeploy/internal/testutil/sqlitefixture"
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

func TestDeleteProjectStepRejectsForeignProject(t *testing.T) {
	conn := sqlitefixture.Memory(t)
	repo := New(conn)
	ctx := t.Context()

	p1, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "p1",
	})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name: "p2",
	})
	if err != nil {
		t.Fatal(err)
	}
	step, err := repo.Queries.CreateStep(ctx, db.CreateStepParams{
		ProjectID:  p1.ID,
		SortOrder:  1,
		Name:       "owned",
		ScriptBody: "echo hi",
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := repo.DeleteProjectStep(ctx, p2.ID, step.ID); !errors.Is(
		err, sql.ErrNoRows,
	) {
		t.Fatalf("cross-project delete err = %v, want sql.ErrNoRows", err)
	}
	if _, err := repo.Queries.GetStep(ctx, step.ID); err != nil {
		t.Fatalf("foreign step must remain intact: %v", err)
	}
	if err := repo.DeleteProjectStep(ctx, p1.ID, step.ID); err != nil {
		t.Fatalf("owner delete failed: %v", err)
	}
	if _, err := repo.Queries.GetStep(ctx, step.ID); !errors.Is(
		err, sql.ErrNoRows,
	) {
		t.Fatalf("deleted step still present: %v", err)
	}
	if err := repo.DeleteProjectStep(ctx, p1.ID, step.ID); err != nil {
		t.Fatalf("concurrent duplicate delete must be a no-op: %v", err)
	}
}
