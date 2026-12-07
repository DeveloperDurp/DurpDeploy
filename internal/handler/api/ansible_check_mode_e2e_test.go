//go:build e2e

package api_test

import (
	"encoding/json"
	"fmt"
	"html"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/stepdefinition"
)

func TestAnsibleCheckModeRequiresAnsibleAPIE2E(t *testing.T) {
	f := newArtifactE2E(t)
	script := map[string]string{
		"name": "Script remains available", "script_body": "echo script-ran",
		"container_image": "harbor.durp.info/dockerhub/library/bash:5.2",
	}
	f.api(t, "POST", f.base()+"/steps", script, 201)
	release := verificationRelease(t, f, "script-check-validation")
	f.api(t, "POST", f.base()+"/deployments", map[string]any{
		"release_id": release.ID, "environment_id": f.environment.ID,
		"ansible_check_mode": true,
	}, 422)
	f.api(t, "POST", f.base()+"/deployments", map[string]any{
		"release_id": release.ID, "environment_id": f.environment.ID,
		"ansible_check_mode": "true",
	}, 400)
	var book struct{ Runbook db.Runbook }
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/runbooks", map[string]any{
			"name": "Script validation", "steps": []any{script},
		}, 201),
		&book,
	)
	f.api(
		t,
		"POST",
		fmt.Sprintf("%s/runbooks/%d/executions", f.base(), book.Runbook.ID),
		map[string]any{
			"environment_id": f.environment.ID, "ansible_check_mode": true,
		},
		422,
	)
	deployment := verificationDeploy(t, f, release)
	f.completion(t, deployment.ID, events.DeploymentSucceeded)
}

func TestAnsibleLegacyCheckModeAPIE2E(t *testing.T) {
	f := newAnsibleArtifactE2E(t)
	// Historical snapshots omit connection. Run this play in the workload.
	private, public := ansibleKey(t)
	rotationAPIVariable(t, f, f.base(), "SSH_KEY", strings.TrimSpace(private))
	definition := stepdefinition.Definition{
		Kind: stepdefinition.AnsibleKind, Name: "Legacy check mode",
		ExecutionTarget: "local", NetworkMode: "none",
		ContainerImage: ansibleTestImage(t),
		Ansible: &stepdefinition.Ansible{
			Inventory:      "all: {hosts: {fixture: {}}}",
			SSHKeyVariable: "SSH_KEY",
			KnownHosts:     "fixture " + public,
			Playbook: `- hosts: fixture
  connection: local
  gather_facts: false
  vars:
    ansible_remote_tmp: /tmp/legacy-ansible
  tasks:
    - ansible.builtin.copy:
        content: ansible-legacy-apply
        dest: /tmp/ansible-legacy-result
        mode: '0600'
    - ansible.builtin.stat:
        path: /tmp/ansible-legacy-result
      register: result
    - ansible.builtin.debug:
        msg: "legacy-result-exists={{ result.stat.exists }}"
`,
		},
	}
	f.api(t, "POST", f.base()+"/steps", definition, 201)
	release := verificationRelease(t, f, "legacy-check-snapshot")
	check := true
	definition.Ansible.Check = &check
	raw, err := json.Marshal([]stepdefinition.Definition{definition})
	if err != nil {
		t.Fatal(err)
	}
	// Restore a historical release and accepted run from before this migration.
	if _, err := f.h.repo.Queries.UpdateRelease(t.Context(), db.UpdateReleaseParams{
		ID: release.ID, ProjectID: f.project.ID, Version: release.Version, StepsJson: string(raw),
	}); err != nil {
		t.Fatal(err)
	}
	legacy, err := f.h.repo.CreateDeployment(
		t.Context(),
		db.CreateDeploymentParams{
			ReleaseID: release.ID, EnvironmentID: f.environment.ID, Status: "pending",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.DB.ExecContext(t.Context(), "UPDATE deployments SET ansible_check_mode = NULL WHERE id = ?", legacy.Deployment.ID); err != nil {
		t.Fatal(err)
	}
	go f.h.runner.Run(
		t.Context(),
		legacy.Deployment.ID,
		release.ID,
		f.environment.ID,
	)
	f.completion(t, legacy.Deployment.ID, events.DeploymentSucceeded)
	assertAnsibleLegacyResult(t, f, legacy.Deployment.ID, "False")
	var rerun db.Deployment
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			fmt.Sprintf(
				"/api/v1/deployments/%d/redeploy",
				legacy.Deployment.ID,
			),
			nil,
			201,
		),
		&rerun,
	)
	f.completion(t, rerun.ID, events.DeploymentSucceeded)
	if rerun.AnsibleCheckMode.Valid {
		t.Fatal("legacy redeploy lost per-step mode")
	}
	assertAnsibleLegacyResult(t, f, rerun.ID, "False")
	assertAnsibleCheckDoesNotPromote(t, f, release)
	f.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/deployments/%d/rollback", rerun.ID),
		nil,
		409,
	)
	assertAnsibleProjectApplied(t, f, false)
	fresh := verificationDeploy(t, f, release)
	f.completion(t, fresh.ID, events.DeploymentSucceeded)
	assertAnsibleProjectApplied(t, f, true)
	assertAnsibleLegacyResult(t, f, fresh.ID, "True")
	source, err := f.h.repo.Queries.GetDeploymentStepSource(
		t.Context(),
		legacy.Deployment.ID,
	)
	if err != nil || source.StepsJson != string(raw) {
		t.Fatal("legacy snapshot changed", err)
	}
}

func assertAnsibleLegacyResult(
	t *testing.T,
	f *artifactE2E,
	id int64,
	exists string,
) {
	t.Helper()
	path := fmt.Sprintf("/api/v1/deployments/%d/logs", id)
	logs := string(f.api(t, "GET", path, nil, 200))
	if !strings.Contains(logs, "legacy-result-exists="+exists) {
		t.Fatalf(
			"legacy check mode produced an unexpected file state: %s",
			logs,
		)
	}
}

func assertAnsibleProjectApplied(t *testing.T, f *artifactE2E, applied bool) {
	t.Helper()
	body := f.web(t, "GET", fmt.Sprintf("/projects/%d", f.project.ID), nil, 200)
	marker := "<span data-project-environment-name>" + html.EscapeString(
		f.environment.Name,
	) + "</span>"
	_, row, found := strings.Cut(body, marker)
	if !found {
		t.Fatal("project environment panel missing")
	}
	row, _, _ = strings.Cut(row, "</tr>")
	if strings.Contains(row, "No successful deploys") == applied {
		t.Fatal("project panel misclassified legacy check or fresh apply")
	}
}
