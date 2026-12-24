//go:build e2e && packagebrowser

package api_test

import (
	"crypto/rand"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
)

func TestAnsibleGitBundleBrowserE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)

	commit1 := remote.Commit(t, map[string]string{
		".durpdeploy/steps.yaml": `version: 1
steps:
  - name: Deploy Hermes
    kind: ansible
    container_image: example/ansible:1
    network_mode: none
    ansible:
      connection: local
      project_dir: ansible
      playbook: site.yml
      inventory: inventory.yml
`,
		".durpdeploy/inventory.yml":   "all: {hosts: {localhost: {}}}\n",
		"ansible/site.yml":            "- hosts: localhost\n  tasks:\n    - ansible.builtin.import_tasks: tasks/deploy.yml\n",
		"ansible/tasks/deploy.yml":    "- ansible.builtin.debug: {msg: v1}\n",
		"ansible/templates/config.j2": "mode=staging\n",
		"ansible/files/obsolete.txt":  "legacy\n",
	})

	f.expect(
		t,
		"PUT",
		"/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"},
		204,
		nil,
	)
	p1 := f.awaitPreview(t, commit1)
	f.expect(
		t,
		"POST",
		"/steps/git-import",
		gitStepsInput{Preview: p1.Preview},
		200,
		nil,
	)

	// Stage commit 2 with modified, added, and removed bundle files.
	if err := os.Remove(
		filepath.Join(remote.Directory, "ansible", "files", "obsolete.txt"),
	); err != nil {
		t.Fatal(err)
	}
	commit2 := remote.Commit(t, map[string]string{
		"ansible/templates/config.j2":      "mode=production\n",
		"ansible/roles/app/tasks/main.yml": "- ansible.builtin.debug: {msg: role}\n",
	})
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	_ = f.awaitPreview(t, commit2)

	srv := httptest.NewServer(f.router)
	t.Cleanup(srv.Close)
	user := seedAPIUser(t, h.repo, "bundle-browser@example.com", "admin")
	session := rand.Text()
	if _, err := h.repo.Queries.CreateSession(
		t.Context(),
		db.CreateSessionParams{
			ID:        session,
			UserID:    user.ID,
			CsrfToken: rand.Text(),
			ExpiresAt: time.Now().Add(time.Hour).Unix(),
		},
	); err != nil {
		t.Fatal(err)
	}

	b := startPackageBrowser(t)
	b.setBackTestSession(t, srv.URL, session)
	project := f.path[len("/api/v1"):]

	// 1. Verify Git preview shows bundle summary and per-file diffs.
	b.navigateBackTest(t, srv.URL+project+"/edit?section=git#git-steps")
	b.wait(
		t,
		`document.querySelector('[data-git-ansible-bundle]')?.textContent.includes('Ansible bundle: 3 supporting files') &&
		 document.querySelector('[data-git-ansible-bundle]')?.textContent.includes('templates/config.j2')`,
	)
	b.evaluate(
		t,
		`[...document.querySelectorAll('[data-git-ansible-bundle] details summary')].forEach(s => s.click()); true`,
	)
	b.wait(
		t,
		`document.querySelector('[data-git-ansible-bundle]')?.textContent.includes('+mode=production')`,
	)
	b.screenshot(t, "ansible-bundle-git-preview")

	// Approve the revision through the Git form.
	b.evaluate(
		t,
		`(() => {
			const form = document.querySelector('#git-steps form[action$="/git-import"]');
			form.querySelector('[name=confirm_replacement]').checked = true;
			form.requestSubmit();
			return true;
		})()`,
	)
	b.wait(
		t,
		`document.querySelector('#git-steps')?.textContent.includes('No Git revision awaiting approval')`,
	)

	// 2. Verify Edit Step modal shows bundled files summary and preserves them.
	b.navigateBackTest(t, srv.URL+project+"/steps-page")
	b.wait(
		t,
		`[...document.querySelectorAll('[data-step-action="edit"]')].some(el => el.getClientRects().length)`,
	)
	b.evaluate(
		t,
		`[...document.querySelectorAll('[data-step-action="edit"]')].find(el => el.getClientRects().length).click(); true`,
	)
	b.wait(
		t,
		`document.querySelector('#step-edit-dialog')?.open &&
		 document.querySelector('[data-ansible-bundle-summary]')?.textContent.includes('site.yml')`,
	)
	b.evaluate(
		t,
		`const el = document.querySelector('[data-ansible-bundle-summary]');
		 el.querySelector('details summary').click();
		 el.scrollIntoView({block: 'center'});
		 true`,
	)
	b.wait(
		t,
		`document.querySelector('[data-ansible-bundle-summary]')?.textContent.includes('roles/app/tasks/main.yml')`,
	)
	b.screenshot(t, "ansible-bundle-step-edit")

	// Save a timeout edit and confirm bundled files are preserved.
	b.evaluate(
		t,
		`(() => {
			const form = document.querySelector('#step-edit-content form');
			form.elements.namedItem('timeout_seconds').value = '180';
			form.requestSubmit();
			return true;
		})()`,
	)
	b.wait(
		t,
		`!document.querySelector('#step-edit-dialog').open && !document.querySelector('.htmx-request,.htmx-settling')`,
	)

	var steps struct {
		Items []struct {
			TimeoutSeconds int64 `json:"timeout_seconds"`
			Ansible        struct {
				PlaybookPath string            `json:"playbook_path"`
				Files        map[string]string `json:"files"`
			} `json:"ansible"`
		} `json:"items"`
	}
	f.expect(t, "GET", "/steps", nil, 200, &steps)
	if len(steps.Items) != 1 ||
		steps.Items[0].TimeoutSeconds != 180 ||
		steps.Items[0].Ansible.PlaybookPath != "site.yml" ||
		steps.Items[0].Ansible.Files["templates/config.j2"] != "mode=production\n" ||
		steps.Items[0].Ansible.Files["roles/app/tasks/main.yml"] == "" {
		t.Fatalf("browser step edit lost bundled files: %+v", steps.Items)
	}
	t.Log(
		fmt.Sprintf(
			"verified browser git-preview and step edit preservation for %s",
			commit2,
		),
	)
}
