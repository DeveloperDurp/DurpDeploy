package api_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/stepdefinition"
	"durpdeploy/internal/testutil/gitfixture"

	"github.com/stretchr/testify/require"
)

type gitBundlePreviewOutput struct {
	Preview  string `json:"preview_token"`
	Commit   string `json:"commit_sha"`
	Revision string `json:"steps_revision"`
	Confirm  bool   `json:"requires_confirmation"`
	Changes  []struct {
		Name          string `json:"name"`
		StepID        int64  `json:"step_id"`
		Action        string `json:"action"`
		Diff          string `json:"diff"`
		AnsibleBundle *struct {
			FileCount   int `json:"file_count"`
			TotalBytes  int `json:"total_bytes"`
			FileChanges []struct {
				Path      string `json:"path"`
				Action    string `json:"action"`
				SizeBytes int    `json:"size_bytes"`
				Diff      string `json:"diff"`
			} `json:"file_changes"`
		} `json:"ansible_bundle"`
	} `json:"changes"`
}

func TestGitStepAnsibleBundlePreviewSnapshotAndWebPreservation(t *testing.T) {
	f, h, remote := gitStepsAPI(t)

	commit1 := remote.Commit(t, map[string]string{
		".durpdeploy/steps.yaml": `version: 1
steps:
  - name: Deploy Bundle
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
		"ansible/templates/config.j2": "version=v1\n",
		"ansible/files/obsolete.txt":  "remove-me\n",
	})

	f.expect(
		t,
		"PUT",
		"/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"},
		204,
		nil,
	)
	_ = f.awaitPreview(t, commit1)

	var p1 gitBundlePreviewOutput
	f.expect(t, "GET", "/steps/git-preview", nil, 200, &p1)
	if len(p1.Changes) != 1 || p1.Changes[0].AnsibleBundle == nil {
		t.Fatalf("missing ansible_bundle in preview: %+v", p1)
	}
	bundle1 := p1.Changes[0].AnsibleBundle
	if bundle1.FileCount != 3 || bundle1.TotalBytes == 0 ||
		len(bundle1.FileChanges) != 3 {
		t.Fatalf("unexpected initial bundle summary: %+v", bundle1)
	}
	for _, fc := range bundle1.FileChanges {
		if fc.Action != "added" || fc.Diff == "" {
			t.Fatalf("expected added file with diff, got %+v", fc)
		}
	}

	// Approve commit 1 and create an immutable release snapshot.
	f.expect(
		t,
		"POST",
		"/steps/git-import",
		gitStepsInput{Preview: p1.Preview},
		200,
		nil,
	)
	var release struct {
		ID        int64  `json:"id"`
		StepsJSON string `json:"steps_json"`
	}
	f.expect(
		t,
		"POST",
		"/releases",
		map[string]any{
			"version":        "v1-bundle",
			"steps_revision": p1.Revision,
		},
		201,
		&release,
	)
	if !strings.Contains(release.StepsJSON, `"playbook_path":"site.yml"`) ||
		!strings.Contains(release.StepsJSON, "version=v1") {
		t.Fatalf("release snapshot missing v1 bundle: %s", release.StepsJSON)
	}

	// Export ZIP should include exported bundle files and pass round-trip.
	exportResp := f.request(t, "GET", "/steps/git-export", nil)
	if exportResp.Code != 200 {
		t.Fatalf("git-export = %d: %s", exportResp.Code, exportResp.Body)
	}
	archive, err := zip.NewReader(
		bytes.NewReader(exportResp.Body.Bytes()),
		int64(exportResp.Body.Len()),
	)
	if err != nil {
		t.Fatal(err)
	}
	exportedNames := map[string]bool{}
	for _, entry := range archive.File {
		exportedNames[entry.Name] = true
	}
	for _, want := range []string{
		".durpdeploy/steps.yaml",
		".durpdeploy/steps/001/project/site.yml",
		".durpdeploy/steps/001/project/tasks/deploy.yml",
		".durpdeploy/steps/001/project/templates/config.j2",
	} {
		if !exportedNames[want] {
			t.Fatalf("exported archive missing %s: %v", want, exportedNames)
		}
	}

	// Commit 2 modifies one bundled file, removes one, and adds one with a
	// private key header to test redaction + confirmation enforcement.
	if err := os.Remove(
		filepath.Join(remote.Directory, "ansible", "files", "obsolete.txt"),
	); err != nil {
		t.Fatal(err)
	}
	commit2 := remote.Commit(t, map[string]string{
		"ansible/templates/config.j2": "version=v2\n",
		"ansible/files/secret.pem":    "-----BEGIN OPENSSH PRIVATE KEY-----\nSUPERSECRET\n-----END OPENSSH PRIVATE KEY-----\n",
	})
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	_ = f.awaitPreview(t, commit2)

	var p2 gitBundlePreviewOutput
	f.expect(t, "GET", "/steps/git-preview", nil, 200, &p2)
	if !p2.Confirm || len(p2.Changes) != 1 ||
		p2.Changes[0].Action != "update" ||
		p2.Changes[0].AnsibleBundle == nil {
		t.Fatalf("unexpected commit2 preview: %+v", p2)
	}
	byPath := map[string]struct {
		Action string
		Diff   string
	}{}
	for _, fc := range p2.Changes[0].AnsibleBundle.FileChanges {
		byPath[fc.Path] = struct {
			Action string
			Diff   string
		}{fc.Action, fc.Diff}
	}
	if byPath["templates/config.j2"].Action != "modified" ||
		!strings.Contains(byPath["templates/config.j2"].Diff, "+version=v2") {
		t.Fatalf("missing modified diff for templates/config.j2: %+v", byPath)
	}
	if byPath["files/obsolete.txt"].Action != "removed" {
		t.Fatalf("missing removed entry for files/obsolete.txt: %+v", byPath)
	}
	if byPath["files/secret.pem"].Action != "added" ||
		strings.Contains(byPath["files/secret.pem"].Diff, "SUPERSECRET") ||
		!strings.Contains(byPath["files/secret.pem"].Diff, "redacted") {
		t.Fatalf("private key material was not redacted in bundle preview: %+v",
			byPath["files/secret.pem"])
	}

	// Viewer web edit page sees bundle metadata without raw bundle diffs.
	viewer := seedAPIUser(t, h.repo, "bundle-viewer@example.test", "viewer")
	if err := h.repo.Queries.AddProjectMember(
		t.Context(),
		db.AddProjectMemberParams{
			ProjectID: f.projectID,
			UserID:    viewer.ID,
			Role:      "viewer",
		},
	); err != nil {
		t.Fatal(err)
	}
	viewerCookie := &http.Cookie{
		Name:  "session",
		Value: memberRoleSession(t, h, viewer.ID),
	}
	viewerReq := httptest.NewRequestWithContext(
		t.Context(),
		"GET",
		fmt.Sprintf("/projects/%d/edit?section=git", f.projectID),
		nil,
	)
	viewerReq.AddCookie(viewerCookie)
	viewerRec := httptest.NewRecorder()
	f.router.ServeHTTP(viewerRec, viewerReq)
	if viewerRec.Code != 200 {
		t.Fatalf("viewer edit page = %d", viewerRec.Code)
	}
	viewerHTML := viewerRec.Body.String()
	if !strings.Contains(viewerHTML, "data-git-ansible-bundle") ||
		!strings.Contains(viewerHTML, "templates/config.j2") ||
		strings.Contains(viewerHTML, "+version=v2") {
		t.Fatalf("viewer git preview did not redact raw bundle diff")
	}

	// Approval must reject without confirm_replacement, then succeed with it.
	f.expect(
		t,
		"POST",
		"/steps/git-import",
		gitStepsInput{Preview: p2.Preview, Confirm: false},
		409,
		nil,
	)
	f.expect(
		t,
		"POST",
		"/steps/git-import",
		gitStepsInput{Preview: p2.Preview, Confirm: true},
		200,
		nil,
	)

	// Earlier release snapshot remains immutable after commit 2 approval.
	storedRelease, err := h.repo.Queries.GetRelease(t.Context(), release.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(storedRelease.StepsJson, "version=v1") ||
		strings.Contains(storedRelease.StepsJson, "version=v2") {
		t.Fatalf("earlier release snapshot mutated after Git approval: %s",
			storedRelease.StepsJson)
	}

	// Web step edit form shows bundle summary and preserves bundled files.
	steps, err := h.repo.Queries.ListStepsByProject(t.Context(), f.projectID)
	if err != nil || len(steps) != 1 {
		t.Fatalf("unexpected steps: %v %v", steps, err)
	}
	adminUser, err := h.repo.Queries.GetUserByEmail(
		t.Context(),
		"git-steps@example.com",
	)
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := &http.Cookie{
		Name:  "session",
		Value: memberRoleSession(t, h, adminUser.ID),
	}
	// A release includes new supporting files without a separate Git import.
	commit3 := remote.Commit(t, map[string]string{
		"ansible/framegen.yml":          "- ansible.builtin.debug: {msg: framegen}\n",
		"ansible/files/framegen.sha256": "new checksum\n",
	})
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	f.awaitPreview(t, commit3)
	path := fmt.Sprintf("/projects/%d/releases", f.projectID)
	newReq := httptest.NewRequestWithContext(
		t.Context(),
		"GET",
		path+"/new",
		nil,
	)
	newReq.AddCookie(adminCookie)
	newRec := httptest.NewRecorder()
	f.router.ServeHTTP(newRec, newReq)
	require.Equal(t, 200, newRec.Code)
	require.Contains(t, newRec.Body.String(), "framegen.yml")
	require.Contains(t, newRec.Body.String(), "updates project steps from Git")
	require.NotContains(t, newRec.Body.String(), "approve_git_revision")

	createReq := httptest.NewRequestWithContext(t.Context(), "POST", path,
		strings.NewReader("version=v3-bundle&csrf_token=member-role-csrf"))
	createReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	createReq.AddCookie(adminCookie)
	createRec := httptest.NewRecorder()
	f.router.ServeHTTP(createRec, createReq)
	require.Equal(t, 303, createRec.Code, createRec.Body.String())
	releases, err := h.repo.Queries.ListReleasesByProject(
		t.Context(),
		f.projectID,
	)
	require.NoError(t, err)
	require.Len(t, releases, 2)
	for _, saved := range releases {
		if saved.ID == release.ID {
			require.Equal(t, release.StepsJSON, saved.StepsJson)
			continue
		}
		require.Equal(t, commit3, saved.CommitSha)
		require.Equal(t, remote.URL, saved.RepositoryUrl)
		require.Contains(t, saved.StepsJson, "framegen.yml")
		require.Contains(t, saved.StepsJson, "new checksum")
	}
	steps[0], err = h.repo.Queries.GetStep(t.Context(), steps[0].ID)
	require.NoError(t, err)
	require.Contains(t, steps[0].AnsibleJson, "framegen.yml")
	var after gitSourceTestStatus
	f.expect(t, "GET", "/steps/git-source", nil, 200, &after)
	require.Equal(t, commit3, after.AppliedSHA)
	require.Empty(t, after.PendingSHA)
	require.False(t, after.Drifted)

	editReq := httptest.NewRequestWithContext(
		t.Context(),
		"GET",
		fmt.Sprintf(
			"/projects/%d/steps/%d/edit?dialog=1",
			f.projectID,
			steps[0].ID,
		),
		nil,
	)
	editReq.AddCookie(adminCookie)
	editRec := httptest.NewRecorder()
	f.router.ServeHTTP(editRec, editReq)
	if editRec.Code != 200 ||
		!strings.Contains(
			editRec.Body.String(),
			"data-ansible-bundle-summary",
		) ||
		!strings.Contains(editRec.Body.String(), "templates/config.j2") {
		t.Fatalf("step edit form missing bundle summary: %d %s",
			editRec.Code, editRec.Body.String())
	}

	stepBeforeEdit, err := stepdefinition.DecodeAnsible(steps[0].AnsibleJson)
	if err != nil || stepBeforeEdit == nil {
		t.Fatalf("decode stored step: %v", err)
	}
	if !strings.Contains(
		editRec.Body.String(),
		stepBeforeEdit.BundleRevision(),
	) {
		t.Fatalf("step edit form missing ansible_bundle_revision hidden input")
	}

	csrfToken := "member-role-csrf"
	form := url.Values{
		"csrf_token":                {csrfToken},
		"name":                      {steps[0].Name},
		"kind":                      {"ansible"},
		"execution_target":          {"local"},
		"container_image":           {steps[0].ContainerImage},
		"network_mode":              {"none"},
		"timeout_seconds":           {"120"},
		"max_retries":               {"0"},
		"requires_previous_staging": {"true"},
		"ansible_connection":        {"local"},
		"ansible_bundle_revision":   {stepBeforeEdit.BundleRevision()},
		"ansible_playbook": {
			"- hosts: localhost\n  tasks:\n    - ansible.builtin.import_tasks: tasks/deploy.yml\n",
		},
		"ansible_inventory":  {"all: {hosts: {localhost: {}}}\n"},
		"ansible_extra_vars": {"{}"},
	}
	saveReq := httptest.NewRequestWithContext(
		t.Context(),
		"PUT",
		fmt.Sprintf("/projects/%d/steps/%d", f.projectID, steps[0].ID),
		strings.NewReader(form.Encode()),
	)
	saveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	saveReq.AddCookie(adminCookie)
	saveRec := httptest.NewRecorder()
	f.router.ServeHTTP(saveRec, saveReq)
	if saveRec.Code != 200 {
		t.Fatalf("web step update failed: %d %s", saveRec.Code, saveRec.Body)
	}
	reloaded, err := h.repo.Queries.GetStep(t.Context(), steps[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	a, err := stepdefinition.DecodeAnsible(reloaded.AnsibleJson)
	if err != nil || a == nil || a.PlaybookPath != "site.yml" ||
		a.Files["templates/config.j2"] != "version=v2\n" {
		t.Fatalf("web step edit did not preserve bundled files: %+v %v", a, err)
	}
}

func TestAnsibleBundleDirectAPIExportPushAndEdgeCases(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	remote.EnablePush(t)

	// 1. HTTP-boundary rejection of null file values and malformed UTF-8 / lone surrogates.
	for _, badBody := range []string{
		`{"name":"BadNull","kind":"ansible","execution_target":"local","container_image":"example/ansible:1","network_mode":"none","ansible":{"connection":"local","playbook":"- hosts: localhost\n  tasks: []\n","inventory":"all: {hosts: {localhost: {}}}","files":{"a.txt":null}}}`,
		`{"name":"BadSurrogate","kind":"ansible","execution_target":"local","container_image":"example/ansible:1","network_mode":"none","ansible":{"connection":"local","playbook":"- hosts: localhost\n  tasks: []\n","inventory":"all: {hosts: {localhost: {}}}","files":{"a.txt":"\ud800"}}}`,
		"{\"name\":\"BadUTF8\",\"kind\":\"ansible\",\"execution_target\":\"local\",\"container_image\":\"example/ansible:1\",\"network_mode\":\"none\",\"ansible\":{\"connection\":\"local\",\"playbook\":\"- hosts: localhost\\n  tasks: []\\n\",\"inventory\":\"all: {hosts: {localhost: {}}}\",\"files\":{\"a.txt\":\"\xff\xfe\"}}}",
	} {
		rec := f.request(t, "POST", "/steps", []byte(badBody))
		if rec.Code != 400 {
			t.Fatalf("expected 400 for invalid bundle JSON, got %d: %s",
				rec.Code, rec.Body)
		}
	}

	// 2. Direct API POST/GET/PUT with omitted playbook_path canonicalizes to "playbook.yml",
	//    and export -> commit -> git-preview produces zero false updates.
	var created struct {
		ID      int64                   `json:"id"`
		Ansible *stepdefinition.Ansible `json:"ansible"`
	}
	f.expect(t, "POST", "/steps", stepdefinition.Definition{
		Name:            "API Bundle",
		Kind:            stepdefinition.AnsibleKind,
		ExecutionTarget: "local",
		ContainerImage:  "example/ansible:1",
		NetworkMode:     "none",
		Ansible: &stepdefinition.Ansible{
			Connection: "local",
			Playbook:   "- hosts: localhost\n  tasks: []\n",
			Inventory:  "all: {hosts: {localhost: {}}}\n",
			Files: stepdefinition.BundleFiles{
				"files/no-newline.txt":   "old",
				"files/remove-later.txt": "bye\n",
			},
		},
	}, 201, &created)
	if created.Ansible == nil ||
		created.Ansible.PlaybookPath != "playbook.yml" {
		t.Fatalf("expected canonical playbook_path=playbook.yml, got %+v",
			created.Ansible)
	}

	// Export ZIP -> commit into Git -> preview must report zero changes.
	exportResp := f.request(t, "GET", "/steps/git-export", nil)
	if exportResp.Code != 200 {
		t.Fatalf("git-export = %d: %s", exportResp.Code, exportResp.Body)
	}
	zr, err := zip.NewReader(
		bytes.NewReader(exportResp.Body.Bytes()),
		int64(exportResp.Body.Len()),
	)
	if err != nil {
		t.Fatal(err)
	}
	exportedFiles := make(map[string]string, len(zr.File))
	for _, entry := range zr.File {
		rc, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		exportedFiles[entry.Name] = string(data)
	}
	shaRoundTrip := remote.Commit(t, exportedFiles)
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	_ = f.awaitPreview(t, shaRoundTrip)
	var roundTripPreview gitBundlePreviewOutput
	f.expect(t, "GET", "/steps/git-preview", nil, 200, &roundTripPreview)
	if len(roundTripPreview.Changes) != 0 || roundTripPreview.Confirm {
		t.Fatalf("export->reimport produced false changes: %+v",
			roundTripPreview)
	}

	// 3. Diff without trailing newlines must preserve exact hunk ranges
	//    and separate lines, plus newline-only changes, plus bundled entrypoint
	//    private-key redaction and Viewer redaction of changed entrypoints.
	shaDiff := remote.Commit(t, map[string]string{
		".durpdeploy/steps/001/project/files/no-newline.txt":   "new",
		".durpdeploy/steps/001/project/files/remove-later.txt": "bye",
		".durpdeploy/steps/001/project/playbook.yml":           "- hosts: localhost\n  vars:\n    key: |\n      -----BEGIN OPENSSH PRIVATE KEY-----\n      ENTRYPOINTSECRET\n      -----END OPENSSH PRIVATE KEY-----\n  tasks: []\n",
	})
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	_ = f.awaitPreview(t, shaDiff)
	var diffPreview gitBundlePreviewOutput
	f.expect(t, "GET", "/steps/git-preview", nil, 200, &diffPreview)
	if len(diffPreview.Changes) != 1 ||
		diffPreview.Changes[0].AnsibleBundle == nil {
		t.Fatalf("unexpected diff preview: %+v", diffPreview)
	}
	if strings.Contains(diffPreview.Changes[0].Diff, "ENTRYPOINTSECRET") ||
		!strings.Contains(diffPreview.Changes[0].Diff, "redacted") {
		t.Fatalf("bundled entrypoint private key not redacted: %q",
			diffPreview.Changes[0].Diff)
	}
	var noNL, nlOnly string
	for _, fc := range diffPreview.Changes[0].AnsibleBundle.FileChanges {
		if fc.Path == "files/no-newline.txt" {
			noNL = fc.Diff
		}
		if fc.Path == "files/remove-later.txt" {
			nlOnly = fc.Diff
		}
	}
	if !strings.Contains(noNL, "@@ -1 +1 @@\n") ||
		!strings.Contains(
			noNL,
			"-old\n\\ No newline at end of file\n+new\n\\ No newline at end of file\n",
		) {
		t.Fatalf("no-newline diff corrupted hunk or lines: %q", noNL)
	}
	if !strings.Contains(nlOnly, "@@ -1 +1 @@\n") ||
		!strings.Contains(
			nlOnly,
			"-bye\n+bye\n\\ No newline at end of file\n",
		) {
		t.Fatalf("newline-only diff corrupted hunk or lines: %q", nlOnly)
	}

	// Verify Viewer web preview omits BOTH changed entrypoint diff and
	// supporting file diffs.
	viewer2 := seedAPIUser(t, h.repo, "bundle-viewer2@example.test", "viewer")
	if err := h.repo.Queries.AddProjectMember(
		t.Context(),
		db.AddProjectMemberParams{
			ProjectID: f.projectID, UserID: viewer2.ID, Role: "viewer",
		},
	); err != nil {
		t.Fatal(err)
	}
	vCookie := &http.Cookie{
		Name:  "session",
		Value: memberRoleSession(t, h, viewer2.ID),
	}
	vReq := httptest.NewRequestWithContext(
		t.Context(),
		"GET",
		fmt.Sprintf("/projects/%d/edit?section=git", f.projectID),
		nil,
	)
	vReq.AddCookie(vCookie)
	vRec := httptest.NewRecorder()
	f.router.ServeHTTP(vRec, vReq)
	if vRec.Code != 200 ||
		strings.Contains(vRec.Body.String(), "View diff") ||
		strings.Contains(vRec.Body.String(), "View file diff") ||
		strings.Contains(vRec.Body.String(), "ENTRYPOINTSECRET") {
		t.Fatalf("viewer web preview leaked bundled entrypoint or file diff")
	}

	// 4. Reorder and playbook-only bundle still emit ansible_bundle.
	//    Restore playbook.yml and files to match current DB step so "API Bundle"
	//    is a pure reorder (not an update).
	shaReorder := remote.Commit(t, map[string]string{
		".durpdeploy/steps.yaml": `version: 1
steps:
  - name: Playbook Only Bundle
    kind: ansible
    container_image: example/ansible:1
    network_mode: none
    ansible:
      connection: local
      project_dir: only
      playbook: site.yml
      inventory: steps/001/inventory.yml
  - name: API Bundle
    kind: ansible
    container_image: example/ansible:1
    network_mode: none
    ansible:
      connection: local
      project_dir: .durpdeploy/steps/001/project
      playbook: playbook.yml
      inventory: steps/001/inventory.yml
`,
		".durpdeploy/steps/001/project/playbook.yml":           "- hosts: localhost\n  tasks: []\n",
		".durpdeploy/steps/001/project/files/no-newline.txt":   "old",
		".durpdeploy/steps/001/project/files/remove-later.txt": "bye\n",
		"only/site.yml": "- hosts: localhost\n  tasks: []\n",
	})
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	_ = f.awaitPreview(t, shaReorder)
	var reorderPreview gitBundlePreviewOutput
	f.expect(t, "GET", "/steps/git-preview", nil, 200, &reorderPreview)
	if len(reorderPreview.Changes) != 2 ||
		reorderPreview.Changes[0].AnsibleBundle == nil ||
		reorderPreview.Changes[0].AnsibleBundle.FileCount != 0 ||
		reorderPreview.Changes[1].Action != "reorder" ||
		reorderPreview.Changes[1].AnsibleBundle == nil ||
		reorderPreview.Changes[1].AnsibleBundle.FileCount != 2 {
		t.Fatalf("reorder or playbook-only bundle missing ansible_bundle: %+v",
			reorderPreview.Changes)
	}

	// 5. Root-folder push clears deleted supporting files in steps/001/project.
	rootRemote := gitfixture.Start(t)
	rootRemote.EnablePush(t)
	rootRemote.Commit(t, map[string]string{
		"README.md":                         "keep me\n",
		"steps/001/project/playbook.yml":    "- hosts: localhost\n  tasks: []\n",
		"steps/001/project/files/stale.txt": "should-be-removed\n",
	})
	f.expect(
		t,
		"PUT",
		"/steps/git-source",
		gitsteps.Source{
			RepositoryURL: rootRemote.URL,
			Branch:        "main",
			Folder:        ".",
		},
		204,
		nil,
	)
	// Update API Bundle via API removing files/remove-later.txt, then push.
	f.expect(t, "PUT", fmt.Sprintf("/steps/%d", created.ID),
		stepdefinition.Definition{
			Name:            "API Bundle",
			Kind:            stepdefinition.AnsibleKind,
			ExecutionTarget: "local",
			ContainerImage:  "example/ansible:1",
			NetworkMode:     "none",
			Ansible: &stepdefinition.Ansible{
				Connection: "local",
				Playbook:   "- hosts: localhost\n  tasks: []\n",
				Inventory:  "all: {hosts: {localhost: {}}}\n",
				Files: stepdefinition.BundleFiles{
					"files/kept.txt": "kept\n",
				},
			},
		}, 200, nil)
	f.expect(t, "POST", "/steps/git-export/push", map[string]any{
		"branch":               "export-root-bundle",
		"create_merge_request": false,
	}, 201, nil)
	if got := rootRemote.ReadBranchFile(t, "export-root-bundle", "README.md"); got != "keep me" {
		t.Fatalf("root push clobbered README.md: %q", got)
	}
	if got := rootRemote.ReadBranchFile(t, "export-root-bundle", "steps/001/project/files/kept.txt"); got != "kept" {
		t.Fatalf("root push missing kept file: %q", got)
	}
	// Stale file must have been cleared on the pushed branch.
	rev, err := gitsteps.Fetch(
		t.Context(),
		rootRemote.Transport,
		gitsteps.Source{
			RepositoryURL: rootRemote.URL,
			Branch:        "export-root-bundle",
			Folder:        ".",
		},
		"",
		gitsteps.HTTPSCredential{},
	)
	if err != nil {
		t.Fatalf("re-fetch pushed root branch failed: %v", err)
	}
	if len(rev.Steps) != 1 || rev.Steps[0].Ansible == nil {
		t.Fatalf("unexpected pushed steps: %+v", rev.Steps)
	}
	if _, stalePresent := rev.Steps[0].Ansible.Files["files/stale.txt"]; stalePresent {
		t.Fatal("root-folder push retained deleted bundle file files/stale.txt")
	}

	// 6. Template web edit preserves bundled files with API readback.
	var tpl struct {
		ID      int64                   `json:"id"`
		Ansible *stepdefinition.Ansible `json:"ansible"`
	}
	tplReq := httptest.NewRequestWithContext(
		t.Context(),
		"POST",
		"/api/v1/templates",
		bytes.NewReader(mustMarshalJSON(t, map[string]any{
			"name":             "Bundled Template",
			"kind":             stepdefinition.AnsibleKind,
			"execution_target": "local",
			"container_image":  "example/ansible:1",
			"network_mode":     "none",
			"ansible": stepdefinition.Ansible{
				Connection:   "local",
				Playbook:     "- hosts: localhost\n  tasks: []\n",
				PlaybookPath: "site.yml",
				Inventory:    "all: {hosts: {localhost: {}}}\n",
				Files: stepdefinition.BundleFiles{
					"tasks/t.yml": "- ansible.builtin.debug: {msg: tpl}\n",
				},
			},
		})),
	)
	tplReq.Header.Set("Content-Type", "application/json")
	tplReq.Header.Set("Authorization", "Bearer "+f.token)
	tplRec := httptest.NewRecorder()
	f.router.ServeHTTP(tplRec, tplReq)
	if tplRec.Code != 201 {
		t.Fatalf("create template = %d: %s", tplRec.Code, tplRec.Body)
	}
	if err := json.Unmarshal(tplRec.Body.Bytes(), &tpl); err != nil {
		t.Fatal(err)
	}
	adminUser, err := h.repo.Queries.GetUserByEmail(
		t.Context(),
		"git-steps@example.com",
	)
	if err != nil {
		t.Fatal(err)
	}
	adminCookie := &http.Cookie{
		Name:  "session",
		Value: memberRoleSession(t, h, adminUser.ID),
	}
	putForm := func(path string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(
			t.Context(),
			"PUT",
			path,
			strings.NewReader(form.Encode()),
		)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(adminCookie)
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		return rec
	}
	tplForm := url.Values{
		"csrf_token":                {"member-role-csrf"},
		"name":                      {"Bundled Template Updated"},
		"kind":                      {"ansible"},
		"execution_target":          {"local"},
		"container_image":           {"example/ansible:1"},
		"network_mode":              {"none"},
		"requires_previous_staging": {"true"},
		"ansible_connection":        {"local"},
		"ansible_bundle_revision":   {tpl.Ansible.BundleRevision()},
		"ansible_playbook":          {"- hosts: localhost\n  tasks: []\n"},
		"ansible_inventory":         {"all: {hosts: {localhost: {}}}\n"},
		"ansible_extra_vars":        {"{}"},
	}
	tplPutRec := putForm(fmt.Sprintf("/templates/%d", tpl.ID), tplForm)
	if tplPutRec.Code != 200 && tplPutRec.Code != 303 {
		t.Fatalf("web template update = %d: %s", tplPutRec.Code, tplPutRec.Body)
	}
	tplGet := httptest.NewRequestWithContext(
		t.Context(),
		"GET",
		fmt.Sprintf("/api/v1/templates/%d", tpl.ID),
		nil,
	)
	tplGet.Header.Set("Authorization", "Bearer "+f.token)
	tplGetRec := httptest.NewRecorder()
	f.router.ServeHTTP(tplGetRec, tplGet)
	if tplGetRec.Code != 200 {
		t.Fatalf("GET template = %d: %s", tplGetRec.Code, tplGetRec.Body)
	}
	var tplRead struct {
		Name    string                  `json:"name"`
		Ansible *stepdefinition.Ansible `json:"ansible"`
	}
	if err := json.Unmarshal(tplGetRec.Body.Bytes(), &tplRead); err != nil {
		t.Fatal(err)
	}
	if tplRead.Name != "Bundled Template Updated" ||
		tplRead.Ansible == nil ||
		tplRead.Ansible.PlaybookPath != "site.yml" ||
		tplRead.Ansible.Files["tasks/t.yml"] == "" {
		t.Fatalf("web template edit lost bundled files: %+v", tplRead)
	}

	// 7. Oversized playbook edit on an exact 2 MiB bundled step returns 422,
	//    not 500.
	basePlaybook := "- hosts: localhost\n  tasks: []\n"
	exactFiles := make(stepdefinition.BundleFiles, 8)
	rem := stepdefinition.MaxAnsibleBundleTotalBytes - len(basePlaybook)
	for i := 0; rem > 0; i++ {
		chunk := min(rem, stepdefinition.MaxAnsibleBundleFileBytes)
		exactFiles[fmt.Sprintf("files/p%d.txt", i)] = strings.Repeat("a", chunk)
		rem -= chunk
	}
	var exactStep struct {
		ID      int64                   `json:"id"`
		Ansible *stepdefinition.Ansible `json:"ansible"`
	}
	f.expect(t, "POST", "/steps", stepdefinition.Definition{
		Name:            "Exact Limit Bundle",
		Kind:            stepdefinition.AnsibleKind,
		ExecutionTarget: "local",
		ContainerImage:  "example/ansible:1",
		NetworkMode:     "none",
		Ansible: &stepdefinition.Ansible{
			Connection:   "local",
			Playbook:     basePlaybook,
			PlaybookPath: "site.yml",
			Inventory:    "all: {hosts: {localhost: {}}}\n",
			Files:        exactFiles,
		},
	}, 201, &exactStep)
	overForm := url.Values{
		"csrf_token":                {"member-role-csrf"},
		"name":                      {"Exact Limit Bundle"},
		"kind":                      {"ansible"},
		"execution_target":          {"local"},
		"container_image":           {"example/ansible:1"},
		"network_mode":              {"none"},
		"requires_previous_staging": {"true"},
		"ansible_connection":        {"local"},
		"ansible_bundle_revision":   {exactStep.Ansible.BundleRevision()},
		"ansible_playbook":          {basePlaybook + "#1"},
		"ansible_inventory":         {"all: {hosts: {localhost: {}}}\n"},
		"ansible_extra_vars":        {"{}"},
	}
	overPut := httptest.NewRequestWithContext(
		t.Context(),
		"PUT",
		fmt.Sprintf("/projects/%d/steps/%d", f.projectID, exactStep.ID),
		strings.NewReader(overForm.Encode()),
	)
	overPut.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	overPut.AddCookie(adminCookie)
	overRec := httptest.NewRecorder()
	f.router.ServeHTTP(overRec, overPut)
	if overRec.Code != 422 {
		t.Fatalf("oversized merged bundle web edit = %d, want 422: %s",
			overRec.Code, overRec.Body)
	}

	// 8. Stale web form save cannot mix v1 playbook with v2 bundle files
	//    after a concurrent Git/API bundle update, and v2 stays intact.
	v1Playbook := "- hosts: localhost\n  tasks:\n    - ansible.builtin.import_tasks: tasks/v1.yml\n"
	v2Playbook := "- hosts: localhost\n  tasks:\n    - ansible.builtin.import_tasks: tasks/v2.yml\n"
	var mixStep struct {
		ID      int64                   `json:"id"`
		Ansible *stepdefinition.Ansible `json:"ansible"`
	}
	f.expect(t, "POST", "/steps", stepdefinition.Definition{
		Name:            "Bundle Mix Guard",
		Kind:            stepdefinition.AnsibleKind,
		ExecutionTarget: "local",
		ContainerImage:  "example/ansible:1",
		NetworkMode:     "none",
		Ansible: &stepdefinition.Ansible{
			Connection:   "local",
			Playbook:     v1Playbook,
			PlaybookPath: "site.yml",
			Inventory:    "all: {hosts: {localhost: {}}}\n",
			Files: stepdefinition.BundleFiles{
				"tasks/v1.yml": "- ansible.builtin.debug: {msg: v1}\n",
			},
		},
	}, 201, &mixStep)
	v1Rev := mixStep.Ansible.BundleRevision()
	// Concurrent update moves bundle to v2 and removes tasks/v1.yml.
	f.expect(t, "PUT", fmt.Sprintf("/steps/%d", mixStep.ID),
		stepdefinition.Definition{
			Name:            "Bundle Mix Guard",
			Kind:            stepdefinition.AnsibleKind,
			ExecutionTarget: "local",
			ContainerImage:  "example/ansible:1",
			NetworkMode:     "none",
			Ansible: &stepdefinition.Ansible{
				Connection:   "local",
				Playbook:     v2Playbook,
				PlaybookPath: "site.yml",
				Inventory:    "all: {hosts: {localhost: {}}}\n",
				Files: stepdefinition.BundleFiles{
					"tasks/v2.yml": "- ansible.builtin.debug: {msg: v2}\n",
				},
			},
		}, 200, nil)
	staleForm := url.Values{
		"csrf_token":                {"member-role-csrf"},
		"name":                      {"Bundle Mix Guard"},
		"kind":                      {"ansible"},
		"execution_target":          {"local"},
		"container_image":           {"example/ansible:1"},
		"network_mode":              {"none"},
		"timeout_seconds":           {"99"},
		"requires_previous_staging": {"true"},
		"ansible_connection":        {"local"},
		"ansible_bundle_revision":   {v1Rev},
		"ansible_playbook":          {v1Playbook},
		"ansible_inventory":         {"all: {hosts: {localhost: {}}}\n"},
		"ansible_extra_vars":        {"{}"},
	}
	stalePut := httptest.NewRequestWithContext(
		t.Context(),
		"PUT",
		fmt.Sprintf("/projects/%d/steps/%d", f.projectID, mixStep.ID),
		strings.NewReader(staleForm.Encode()),
	)
	stalePut.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	stalePut.AddCookie(adminCookie)
	staleRec := httptest.NewRecorder()
	f.router.ServeHTTP(staleRec, stalePut)
	if staleRec.Code != 422 {
		t.Fatalf("stale v1 web save = %d, want 422: %s",
			staleRec.Code, staleRec.Body)
	}
	if strings.Contains(staleRec.Body.String(), "tasks/v1.yml") {
		t.Fatalf(
			"stale 422 response must not pair v1 playbook with v2 revision",
		)
	}
	storedMix, err := h.repo.Queries.GetStep(t.Context(), mixStep.ID)
	if err != nil {
		t.Fatal(err)
	}
	decodedMix, err := stepdefinition.DecodeAnsible(storedMix.AnsibleJson)
	if err != nil || decodedMix == nil || decodedMix.Playbook != v2Playbook ||
		decodedMix.Files["tasks/v2.yml"] == "" ||
		decodedMix.Files["tasks/v1.yml"] != "" {
		t.Fatalf("stale web save corrupted v2 bundle: %+v %v", decodedMix, err)
	}

	// 8b. Template web save with a stale bundle revision also returns 422 and
	//     preserves the newer template bundle.
	tplAPIUpdate := httptest.NewRequestWithContext(
		t.Context(),
		"PUT",
		fmt.Sprintf("/api/v1/templates/%d", tpl.ID),
		bytes.NewReader(mustMarshalJSON(t, map[string]any{
			"name":             "Bundled Template Updated",
			"kind":             stepdefinition.AnsibleKind,
			"execution_target": "local",
			"container_image":  "example/ansible:1",
			"network_mode":     "none",
			"ansible": map[string]any{
				"connection":    "local",
				"playbook":      v2Playbook,
				"playbook_path": "playbooks/site.yml",
				"inventory":     "all: {hosts: {localhost: {}}}\n",
				"files": map[string]string{
					"tasks/v2.yml": "- debug:\n",
				},
			},
		})),
	)
	tplAPIUpdate.Header.Set("Authorization", "Bearer "+f.token)
	tplAPIUpdate.Header.Set("Content-Type", "application/json")
	tplAPIUpdateRec := httptest.NewRecorder()
	f.router.ServeHTTP(tplAPIUpdateRec, tplAPIUpdate)
	if tplAPIUpdateRec.Code != 200 {
		t.Fatalf("PUT template = %d: %s",
			tplAPIUpdateRec.Code, tplAPIUpdateRec.Body)
	}
	staleTplPut := httptest.NewRequestWithContext(
		t.Context(),
		"PUT",
		fmt.Sprintf("/templates/%d", tpl.ID),
		strings.NewReader(tplForm.Encode()),
	)
	staleTplPut.Header.Set(
		"Content-Type",
		"application/x-www-form-urlencoded",
	)
	staleTplPut.AddCookie(adminCookie)
	staleTplRec := httptest.NewRecorder()
	f.router.ServeHTTP(staleTplRec, staleTplPut)
	if staleTplRec.Code != 422 {
		t.Fatalf("stale template web save = %d, want 422: %s",
			staleTplRec.Code, staleTplRec.Body)
	}
	tplGet2 := httptest.NewRequestWithContext(
		t.Context(),
		"GET",
		fmt.Sprintf("/api/v1/templates/%d", tpl.ID),
		nil,
	)
	tplGet2.Header.Set("Authorization", "Bearer "+f.token)
	tplGet2Rec := httptest.NewRecorder()
	f.router.ServeHTTP(tplGet2Rec, tplGet2)
	if tplGet2Rec.Code != 200 {
		t.Fatalf("GET template after stale = %d: %s",
			tplGet2Rec.Code, tplGet2Rec.Body)
	}
	var tplAfterStale struct {
		Ansible *stepdefinition.Ansible `json:"ansible"`
	}
	if err := json.Unmarshal(
		tplGet2Rec.Body.Bytes(),
		&tplAfterStale,
	); err != nil {
		t.Fatal(err)
	}
	if tplAfterStale.Ansible == nil ||
		tplAfterStale.Ansible.Playbook != v2Playbook ||
		tplAfterStale.Ansible.Files["tasks/v2.yml"] == "" {
		t.Fatalf("stale template save corrupted v2 bundle: %+v", tplAfterStale)
	}

	// 8c. Validation errors on stale v1 forms (step and template) must reject
	//     as stale immediately and never emit v1 playbook paired with v2 rev.
	staleBadInv := url.Values{
		"csrf_token":                {"member-role-csrf"},
		"name":                      {"Bundle Mix Guard"},
		"kind":                      {"ansible"},
		"execution_target":          {"local"},
		"container_image":           {"example/ansible:1"},
		"network_mode":              {"none"},
		"requires_previous_staging": {"true"},
		"ansible_connection":        {"local"},
		"ansible_bundle_revision":   {v1Rev},
		"ansible_playbook":          {v1Playbook},
		"ansible_inventory":         {"not: [valid"},
		"ansible_extra_vars":        {"{}"},
	}
	staleBadRec := putForm(
		fmt.Sprintf("/projects/%d/steps/%d", f.projectID, mixStep.ID),
		staleBadInv,
	)
	if staleBadRec.Code != 422 ||
		strings.Contains(staleBadRec.Body.String(), "tasks/v1.yml") {
		t.Fatalf(
			"stale step with invalid inventory leaked v1 playbook: code=%d",
			staleBadRec.Code,
		)
	}
	staleTplBad := url.Values{
		"csrf_token":                {"member-role-csrf"},
		"name":                      {""},
		"kind":                      {"ansible"},
		"execution_target":          {"local"},
		"container_image":           {"example/ansible:1"},
		"network_mode":              {"none"},
		"requires_previous_staging": {"true"},
		"ansible_connection":        {"local"},
		"ansible_bundle_revision":   {tpl.Ansible.BundleRevision()},
		"ansible_playbook":          {v1Playbook},
		"ansible_inventory":         {"all: {hosts: {localhost: {}}}\n"},
		"ansible_extra_vars":        {"{}"},
	}
	staleTplBadRec := putForm(fmt.Sprintf("/templates/%d", tpl.ID), staleTplBad)
	if staleTplBadRec.Code != 422 ||
		strings.Contains(staleTplBadRec.Body.String(), "tasks/v1.yml") {
		t.Fatalf(
			"stale template with empty name leaked v1 playbook: code=%d",
			staleTplBadRec.Code,
		)
	}

	// 8c-2. Editing playbook locally and hitting a validation error retains
	//       the original stored revision token so fixing the error succeeds.
	v2Rev := decodedMix.BundleRevision()
	editedPlaybook := "- hosts: localhost\n  tasks:\n    - ansible.builtin.debug: {msg: edited}\n"
	editRetryForm := url.Values{
		"csrf_token":                {"member-role-csrf"},
		"name":                      {""},
		"kind":                      {"ansible"},
		"execution_target":          {"local"},
		"container_image":           {"example/ansible:1"},
		"network_mode":              {"none"},
		"requires_previous_staging": {"true"},
		"ansible_connection":        {"local"},
		"ansible_bundle_revision":   {v2Rev},
		"ansible_playbook":          {editedPlaybook},
		"ansible_inventory":         {"all: {hosts: {localhost: {}}}\n"},
		"ansible_extra_vars":        {"{}"},
	}
	editErrRec := putForm(
		fmt.Sprintf("/projects/%d/steps/%d", f.projectID, mixStep.ID),
		editRetryForm,
	)
	if editErrRec.Code != 422 ||
		!strings.Contains(
			editErrRec.Body.String(),
			`name="ansible_bundle_revision" value="`+v2Rev+`"`,
		) {
		t.Fatalf(
			"playbook edit validation 422 must keep original stored revision: code=%d",
			editErrRec.Code,
		)
	}
	editRetryForm.Set("name", "Bundle Mix Guard")
	if rec := putForm(
		fmt.Sprintf("/projects/%d/steps/%d", f.projectID, mixStep.ID),
		editRetryForm,
	); rec.Code != 200 && rec.Code != 303 {
		t.Fatalf("retry after playbook edit validation failed: %d %s",
			rec.Code, rec.Body)
	}
	// A stale save holding the previous v2Rev (same files/path, only playbook
	// changed) is now rejected with 422 and preserves editedPlaybook.
	stalePlaybookOnly := url.Values{
		"csrf_token":                {"member-role-csrf"},
		"name":                      {"Bundle Mix Guard"},
		"kind":                      {"ansible"},
		"execution_target":          {"local"},
		"container_image":           {"example/ansible:1"},
		"network_mode":              {"none"},
		"timeout_seconds":           {"77"},
		"requires_previous_staging": {"true"},
		"ansible_connection":        {"local"},
		"ansible_bundle_revision":   {v2Rev},
		"ansible_playbook":          {v2Playbook},
		"ansible_inventory":         {"all: {hosts: {localhost: {}}}\n"},
		"ansible_extra_vars":        {"{}"},
	}
	if rec := putForm(
		fmt.Sprintf("/projects/%d/steps/%d", f.projectID, mixStep.ID),
		stalePlaybookOnly,
	); rec.Code != 422 {
		t.Fatalf("stale save after playbook-only change = %d, want 422",
			rec.Code)
	}
	afterPlaybookEdit, err := h.repo.Queries.GetStep(t.Context(), mixStep.ID)
	if err != nil {
		t.Fatal(err)
	}
	decodedAfterEdit, err := stepdefinition.DecodeAnsible(
		afterPlaybookEdit.AnsibleJson,
	)
	if err != nil || decodedAfterEdit == nil ||
		decodedAfterEdit.Playbook != editedPlaybook {
		t.Fatalf("stale playbook-only save overwrote playbook: %+v %v",
			decodedAfterEdit, err)
	}
	v2Rev = decodedAfterEdit.BundleRevision()

	// 8d. Converting a bundled step or template to Script keeps the hidden
	//     revision outside the disabled fieldset across validation retries.
	stepToScriptErr := url.Values{
		"csrf_token":                {"member-role-csrf"},
		"name":                      {""},
		"kind":                      {"script"},
		"execution_target":          {"local"},
		"container_image":           {"example/ansible:1"},
		"network_mode":              {"none"},
		"requires_previous_staging": {"true"},
		"interpreter":               {"bash"},
		"script_body":               {"echo converted\n"},
		"ansible_bundle_revision":   {v2Rev},
	}
	stepScriptErrRec := putForm(
		fmt.Sprintf("/projects/%d/steps/%d", f.projectID, mixStep.ID),
		stepToScriptErr,
	)
	errHTML := stepScriptErrRec.Body.String()
	revIdx := strings.Index(
		errHTML,
		`name="ansible_bundle_revision" value="`+v2Rev+`"`,
	)
	fsIdx := strings.Index(errHTML, `<fieldset`)
	if stepScriptErrRec.Code != 422 || revIdx < 0 || fsIdx < 0 ||
		revIdx > fsIdx {
		t.Fatalf(
			"script conversion 422 must keep revision before fieldset: code=%d rev=%d fs=%d",
			stepScriptErrRec.Code,
			revIdx,
			fsIdx,
		)
	}
	stepToScriptErr.Set("name", "Bundle Mix Guard")
	stepScriptOKRec := putForm(
		fmt.Sprintf("/projects/%d/steps/%d", f.projectID, mixStep.ID),
		stepToScriptErr,
	)
	if stepScriptOKRec.Code != 200 && stepScriptOKRec.Code != 303 {
		t.Fatalf(
			"converting bundled step to script failed: %d %s",
			stepScriptOKRec.Code, stepScriptOKRec.Body,
		)
	}
	convertedStep, err := h.repo.Queries.GetStep(t.Context(), mixStep.ID)
	if err != nil || convertedStep.Kind != stepdefinition.Script {
		t.Fatalf("step did not convert to script: %+v %v", convertedStep, err)
	}
	tplV2Rev := tplAfterStale.Ansible.BundleRevision()
	tplToScript := url.Values{
		"csrf_token":                {"member-role-csrf"},
		"name":                      {""},
		"kind":                      {"script"},
		"execution_target":          {"local"},
		"container_image":           {"example/ansible:1"},
		"network_mode":              {"none"},
		"requires_previous_staging": {"true"},
		"interpreter":               {"bash"},
		"script_body":               {"echo tpl-script\n"},
		"ansible_bundle_revision":   {tplV2Rev},
	}
	tplScriptErrRec := putForm(
		fmt.Sprintf("/templates/%d", tpl.ID),
		tplToScript,
	)
	tplErrHTML := tplScriptErrRec.Body.String()
	tplRevIdx := strings.Index(
		tplErrHTML,
		`name="ansible_bundle_revision" value="`+tplV2Rev+`"`,
	)
	tplFSIdx := strings.Index(tplErrHTML, `<fieldset`)
	if tplScriptErrRec.Code != 422 || tplRevIdx < 0 || tplFSIdx < 0 ||
		tplRevIdx > tplFSIdx {
		t.Fatalf(
			"template script 422 must keep revision before fieldset: code=%d rev=%d fs=%d",
			tplScriptErrRec.Code,
			tplRevIdx,
			tplFSIdx,
		)
	}
	tplToScript.Set("name", "Converted Script Template")
	tplScriptOKRec := putForm(fmt.Sprintf("/templates/%d", tpl.ID), tplToScript)
	if tplScriptOKRec.Code != 200 && tplScriptOKRec.Code != 303 {
		t.Fatalf(
			"converting bundled template to script failed: %d %s",
			tplScriptOKRec.Code, tplScriptOKRec.Body,
		)
	}

	// 9. Concurrent bundle removal is rejected when form holds a stale revision,
	//    and never resurrected.
	exactRev := exactStep.Ansible.BundleRevision()
	f.expect(t, "PUT", fmt.Sprintf("/steps/%d", exactStep.ID),
		stepdefinition.Definition{
			Name:            "Exact Limit Bundle",
			Kind:            stepdefinition.AnsibleKind,
			ExecutionTarget: "local",
			ContainerImage:  "example/ansible:1",
			NetworkMode:     "none",
			Ansible: &stepdefinition.Ansible{
				Connection: "local",
				Playbook:   basePlaybook,
				Inventory:  "all: {hosts: {localhost: {}}}\n",
			},
		}, 200, nil)
	staleRemovedForm := url.Values{
		"csrf_token":                {"member-role-csrf"},
		"name":                      {"Exact Limit Bundle"},
		"kind":                      {"ansible"},
		"execution_target":          {"local"},
		"container_image":           {"example/ansible:1"},
		"network_mode":              {"none"},
		"requires_previous_staging": {"true"},
		"ansible_connection":        {"local"},
		"ansible_bundle_revision":   {exactRev},
		"ansible_playbook":          {basePlaybook},
		"ansible_inventory":         {"all: {hosts: {localhost: {}}}\n"},
		"ansible_extra_vars":        {"{}"},
	}
	staleRemovedPut := httptest.NewRequestWithContext(
		t.Context(),
		"PUT",
		fmt.Sprintf("/projects/%d/steps/%d", f.projectID, exactStep.ID),
		strings.NewReader(staleRemovedForm.Encode()),
	)
	staleRemovedPut.Header.Set(
		"Content-Type",
		"application/x-www-form-urlencoded",
	)
	staleRemovedPut.AddCookie(adminCookie)
	staleRemovedRec := httptest.NewRecorder()
	f.router.ServeHTTP(staleRemovedRec, staleRemovedPut)
	if staleRemovedRec.Code != 422 {
		t.Fatalf("stale save after bundle removal = %d, want 422",
			staleRemovedRec.Code)
	}
	staleParams := db.UpdateStepParams{
		ID: exactStep.ID, Name: "Exact Limit Bundle",
		Kind: stepdefinition.AnsibleKind,
		AnsibleJson: (&stepdefinition.Ansible{
			Connection:   "local",
			Playbook:     basePlaybook,
			PlaybookPath: "site.yml",
			Inventory:    "all: {hosts: {localhost: {}}}\n",
			Files:        stepdefinition.BundleFiles{"stale.txt": "zombie"},
		}).JSON(),
		ContainerImage:     "example/ansible:1",
		AgentExecutionMode: "host",
		NetworkMode:        "none",
		VariableNames:      "[]",
	}
	saved, err := h.repo.UpdateStepWithPlacementPreservingAnsibleBundle(
		t.Context(), f.projectID, staleParams, "local", nil, "",
	)
	if err != nil {
		t.Fatalf("non-stale web save after bundle removal failed: %v", err)
	}
	decodedSaved, err := stepdefinition.DecodeAnsible(saved.AnsibleJson)
	if err != nil || decodedSaved == nil || decodedSaved.HasProjectBundle() {
		t.Fatalf("stale save resurrected deleted bundle: %+v %v",
			decodedSaved, err)
	}
}

func mustMarshalJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGitStepSharedAnsibleProjectLimitsAPIE2E(t *testing.T) {
	f, _, remote := gitStepsAPI(t)
	files := gitStepFiles("One", "Two", "Three")
	const manifest = ".durpdeploy/steps.yaml"
	// Exercise manifests over 64 KiB and non-bundle content over 512 KiB.
	header := files[manifest] + "#" + strings.Repeat("x", 64<<10) + "\n"
	for _, name := range []string{"one", "two", "three"} {
		files[".durpdeploy/"+name+".sh"] = strings.Repeat("x", 200<<10)
	}
	files[".durpdeploy/inventory.yml"] = "all: {hosts: {localhost: {}}}\n"
	files["ansible/site.yml"] = "- hosts: localhost\n  tasks: []\n"
	files["ansible/files/a"] = strings.Repeat("a", gitsteps.MaxFileBytes)
	files["ansible/files/b"] = strings.Repeat("b", gitsteps.MaxFileBytes)
	steps := func(n int) string {
		var body strings.Builder
		body.WriteString(header)
		for i := range n {
			fmt.Fprintf(&body, `  - name: Deploy %d
    kind: ansible
    container_image: example/ansible:1
    network_mode: none
    ansible:
      connection: local
      project_dir: ansible
      playbook: site.yml
      inventory: inventory.yml
`, i)
		}
		return body.String()
	}

	// The supporting files alone reach 16 MiB. The playbooks put it over.
	files[manifest] = steps(32)
	remote.Commit(t, files)
	f.expect(t, "PUT", "/steps/git-source",
		gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}, 204, nil)
	status := f.awaitGitSourceCheck(t)
	if status.PendingSHA != "" || !strings.Contains(status.LastError,
		"combined Ansible bundle content exceeds 16777216 bytes") {
		t.Fatalf("expected rejected Git revision, got %+v", status)
	}
	f.expect(t, "GET", "/steps/git-preview", nil, 409, nil)

	sha := remote.Commit(t, map[string]string{manifest: steps(6)})
	f.expect(t, "POST", "/steps/git-check", nil, 202, nil)
	preview := f.awaitPreview(t, sha)
	f.expect(t, "POST", "/steps/git-import",
		gitStepsInput{Preview: preview.Preview}, 200, nil)
	var release struct {
		StepsJSON string `json:"steps_json"`
	}
	f.expect(t, "POST", "/releases", map[string]string{
		"version": "shared", "steps_revision": preview.Revision,
	}, 201, &release)
	if strings.Count(release.StepsJSON, files["ansible/files/b"]) != 6 {
		t.Fatal("release did not retain all six copies of the shared project")
	}
}
