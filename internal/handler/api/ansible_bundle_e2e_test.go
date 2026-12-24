//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/handler/api"
	"durpdeploy/internal/testutil/gitfixture"
)

func TestAnsibleMultiFileGitBundleLocalAndSSHE2E(t *testing.T) {
	t.Run("local", func(t *testing.T) {
		f := newAnsibleArtifactE2E(t)
		image := ansibleTestImage(t)
		remote := gitfixture.Start(t)
		f.h.repo.ArtifactClient.HTTP.Transport = remote.Transport

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			api.NewStepHandler(f.h.repo).RunGitStepChecks(ctx)
		}()
		t.Cleanup(func() { cancel(); <-done })

		f.api(
			t,
			"POST",
			f.base()+"/variables",
			map[string]any{
				"name":  "APP_GREETING",
				"value": "hello-from-git-bundle",
			},
			201,
		)

		commit1 := remote.Commit(t, map[string]string{
			".durpdeploy/steps.yaml": fmt.Sprintf(`version: 1
steps:
  - name: Local Multi-File Bundle
    kind: ansible
    execution_target: local
    container_image: %s
    network_mode: none
    timeout_seconds: 90
    ansible:
      connection: local
      project_dir: ansible
      playbook: site.yml
      inventory: inventory.yml
      extra_vars:
        stage_dir: DURPDEPLOY_STAGE_DIR
        greeting: APP_GREETING
`, image),
			".durpdeploy/inventory.yml": "all: {hosts: {localhost: {}}}\n",
			"ansible/site.yml": `- hosts: localhost
  connection: local
  gather_facts: false
  vars_files:
    - vars/common.yml
  roles:
    - demo
  tasks:
    - ansible.builtin.import_tasks: tasks/render.yml
- ansible.builtin.import_playbook: extra.yml
`,
			"ansible/vars/common.yml": "bundle_version: v1\n",
			"ansible/roles/demo/tasks/main.yml": `- name: role task
  ansible.builtin.debug:
    msg: "role-marker-{{ bundle_version }}"
`,
			"ansible/tasks/render.yml": `- name: render template
  ansible.builtin.template:
    src: templates/config.j2
    dest: "{{ stage_dir }}/config.txt"
    mode: "0600"
- name: copy static helper
  ansible.builtin.copy:
    src: files/static.txt
    dest: "{{ stage_dir }}/static.txt"
    mode: "0600"
- name: verify read-only ansible mount
  ansible.builtin.shell: |
    if touch /ansible/project/should-fail 2>/dev/null; then
      echo "ERROR: /ansible/project was writable"
      exit 1
    fi
    echo "ro-mount-verified"
    cat "{{ stage_dir }}/config.txt"
    cat "{{ stage_dir }}/static.txt"
  register: verify_out
  when: not ansible_check_mode
- name: print verified output
  ansible.builtin.debug:
    var: verify_out.stdout_lines
  when: not ansible_check_mode
`,
			"ansible/templates/config.j2": "greeting={{ greeting }} version={{ bundle_version }}\n",
			"ansible/files/static.txt":    "static-payload-v1\n",
			"ansible/extra.yml": `- hosts: localhost
  connection: local
  gather_facts: false
  tasks:
    - name: imported playbook task
      ansible.builtin.debug:
        msg: "extra-playbook-ran"
`,
		})

		f.api(
			t,
			"PUT",
			f.base()+"/steps/git-source",
			gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"},
			204,
		)
		preview1 := awaitArtifactGitPreview(t, f, commit1)
		f.api(
			t,
			"POST",
			f.base()+"/steps/git-import",
			map[string]any{"preview_token": preview1.Preview},
			200,
		)

		release1 := verificationRelease(t, f, "bundle-local-v1")

		// Push commit 2 and import it; release1 must remain immutable at v1.
		commit2 := remote.Commit(t, map[string]string{
			"ansible/vars/common.yml":  "bundle_version: v2\n",
			"ansible/files/static.txt": "static-payload-v2\n",
		})
		f.api(t, "POST", f.base()+"/steps/git-check", nil, 202)
		preview2 := awaitArtifactGitPreview(t, f, commit2)
		if !preview2.Confirm {
			t.Fatal("expected confirmation required for bundle modification")
		}
		f.api(
			t,
			"POST",
			f.base()+"/steps/git-import",
			map[string]any{
				"preview_token":       preview2.Preview,
				"confirm_replacement": true,
			},
			200,
		)

		// Run check mode against release1 first.
		var checkDep db.Deployment
		decodeLifecycleTest(
			t,
			f.api(t, "POST", f.base()+"/deployments", map[string]any{
				"release_id":         release1.ID,
				"environment_id":     f.environment.ID,
				"ansible_check_mode": true,
			}, 201),
			&checkDep,
		)
		f.completion(t, checkDep.ID, events.DeploymentSucceeded)
		checkLogs := string(
			f.api(
				t,
				"GET",
				fmt.Sprintf("/api/v1/deployments/%d/logs", checkDep.ID),
				nil,
				200,
			),
		)
		if !strings.Contains(checkLogs, "role-marker-v1") ||
			!strings.Contains(checkLogs, "extra-playbook-ran") {
			t.Fatalf(
				"check mode did not run v1 multi-file bundle: %s",
				checkLogs,
			)
		}

		// Run apply mode against release1: must still execute v1, not v2!
		dep1 := verificationDeploy(t, f, release1)
		f.completion(t, dep1.ID, events.DeploymentSucceeded)
		logs1 := string(
			f.api(
				t,
				"GET",
				fmt.Sprintf("/api/v1/deployments/%d/logs", dep1.ID),
				nil,
				200,
			),
		)
		for _, want := range []string{
			"role-marker-v1",
			"ro-mount-verified",
			"greeting=hello-from-git-bundle version=v1",
			"static-payload-v1",
			"extra-playbook-ran",
		} {
			if !strings.Contains(logs1, want) {
				t.Fatalf("local bundle log missing %q:\n%s", want, logs1)
			}
		}
		if strings.Contains(logs1, "static-payload-v2") {
			t.Fatalf(
				"release1 executed v2 bundle instead of immutable v1:\n%s",
				logs1,
			)
		}
		assertStagingPolicyCleanup(t, f)
	})

	t.Run("ssh", func(t *testing.T) {
		f, definition, _, target := newAnsibleE2E(t)
		remote := gitfixture.Start(t)
		f.h.repo.ArtifactClient.HTTP.Transport = remote.Transport

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			api.NewStepHandler(f.h.repo).RunGitStepChecks(ctx)
		}()
		t.Cleanup(func() { cancel(); <-done })

		commit := remote.Commit(t, map[string]string{
			".durpdeploy/steps.yaml": fmt.Sprintf(`version: 1
steps:
  - name: SSH Multi-File Bundle
    kind: ansible
    execution_target: local
    container_image: %s
    network_mode: bridge
    timeout_seconds: 90
    ansible:
      connection: ssh
      project_dir: ansible
      playbook: site.yml
      inventory: inventory.yml
      ssh_key_variable: SSH_KEY
      known_hosts: known_hosts
      limit: [target]
      extra_vars:
        message: MESSAGE
`, definition.ContainerImage),
			".durpdeploy/inventory.yml": definition.Ansible.Inventory,
			".durpdeploy/known_hosts":   definition.Ansible.KnownHosts,
			"ansible/site.yml": `- hosts: all
  gather_facts: false
  vars_files:
    - vars/app.yml
  roles:
    - web
  tasks:
    - ansible.builtin.import_tasks: tasks/deploy.yml
`,
			"ansible/vars/app.yml": "app_name: hermes-demo\n",
			"ansible/roles/web/tasks/main.yml": `- name: write role output
  ansible.builtin.copy:
    content: "role={{ app_name }}\n"
    dest: /tmp/bundle-role.txt
    mode: "0600"
`,
			"ansible/tasks/deploy.yml": `- name: render remote template
  ansible.builtin.template:
    src: templates/service.conf.j2
    dest: /tmp/bundle-template.txt
    mode: "0600"
- name: copy remote file
  ansible.builtin.copy:
    src: files/helper.txt
    dest: /tmp/bundle-copy.txt
    mode: "0600"
`,
			"ansible/templates/service.conf.j2": "app={{ app_name }} msg={{ message }}\n",
			"ansible/files/helper.txt":          "ssh-copied-file\n",
		})

		f.api(
			t,
			"PUT",
			f.base()+"/steps/git-source",
			gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"},
			204,
		)
		preview := awaitArtifactGitPreview(t, f, commit)
		f.api(
			t,
			"POST",
			f.base()+"/steps/git-import",
			map[string]any{"preview_token": preview.Preview},
			200,
		)

		release := verificationRelease(t, f, "bundle-ssh-v1")
		dep := verificationDeploy(t, f, release)
		f.completion(t, dep.ID, events.DeploymentSucceeded)

		for filePath, want := range map[string]string{
			"/tmp/bundle-role.txt":     "role=hermes-demo",
			"/tmp/bundle-template.txt": "app=hermes-demo msg=scoped",
			"/tmp/bundle-copy.txt":     "ssh-copied-file",
		} {
			code, reader, err := target.Exec(
				t.Context(),
				[]string{"cat", filePath},
			)
			if err != nil || code != 0 {
				t.Fatalf(
					"remote %s missing (code=%d err=%v)",
					filePath,
					code,
					err,
				)
			}
			var buf bytes.Buffer
			_, _ = buf.ReadFrom(reader)
			if !strings.Contains(buf.String(), want) {
				t.Fatalf(
					"remote %s = %q, want %q",
					filePath,
					buf.String(),
					want,
				)
			}
		}
		assertStagingPolicyCleanup(t, f)
	})
}

func awaitArtifactGitPreview(
	t *testing.T,
	f *artifactE2E,
	sha string,
) gitStepsOutput {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(
			t.Context(),
			"GET",
			f.baseURL+f.base()+"/steps/git-preview",
			nil,
		)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+f.token)
		resp, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := f.readResponse(t, resp)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			var out gitStepsOutput
			if err := json.Unmarshal(body, &out); err == nil &&
				out.Commit == sha && out.Preview != "" {
				return out
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("git-preview did not stage commit %s", sha)
	return gitStepsOutput{}
}
