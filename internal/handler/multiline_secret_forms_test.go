package handler_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/secret"
	"golang.org/x/crypto/ssh"
)

func generateTestOpenSSHKey(t *testing.T) (string, ssh.PublicKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "multiline test key")
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("new ssh public key: %v", err)
	}
	return string(pem.EncodeToMemory(block)), sshPub
}

func submitWebForm(
	t *testing.T,
	h *projectHarness,
	method, path string,
	form url.Values,
	hx bool,
) (int, string) {
	t.Helper()
	form.Set("csrf_token", h.csrfToken())
	req, err := http.NewRequestWithContext(
		t.Context(),
		method,
		h.server.URL+path,
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if hx {
		req.Header.Set("HX-Request", "true")
	}
	client := &http.Client{
		Jar: h.authedClient().Jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("submit %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp.StatusCode, string(body)
}

func getWebPage(t *testing.T, h *projectHarness, path string) string {
	t.Helper()
	resp, err := h.authedClient().Get(h.server.URL + path)
	if err != nil {
		t.Fatalf("get %s: %v", path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", path, resp.StatusCode, string(body))
	}
	return string(body)
}

func enableTestSecretBox(t *testing.T, h *projectHarness) {
	t.Helper()
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatalf("new secret box: %v", err)
	}
	h.repo.SetSecretBox(box)
}

func TestCredentialWeb_MultilineSSHKeyCreateAndRotate(t *testing.T) {
	h := newProjectHarness(t)
	enableTestSecretBox(t, h)
	project := h.makeProject("multiline-ssh-creds")
	key1, pub1 := generateTestOpenSSHKey(t)
	key2, pub2 := generateTestOpenSSHKey(t)
	key1CRLF := strings.ReplaceAll(key1, "\n", "\r\n")
	key2CRLF := strings.ReplaceAll(key2, "\n", "\r\n")

	createPage := getWebPage(
		t,
		h,
		fmt.Sprintf("/projects/%d/credentials/new", project.ID),
	)
	if !strings.Contains(createPage, `<textarea`) ||
		!strings.Contains(createPage, `secret-textarea`) ||
		!strings.Contains(createPage, `autocomplete="off"`) {
		t.Fatalf(
			"credential create form missing masked textarea: %s",
			createPage,
		)
	}

	status, body := submitWebForm(
		t,
		h,
		http.MethodPost,
		fmt.Sprintf("/projects/%d/credentials", project.ID),
		url.Values{"name": {"SSH_KEY"}, "value": {key1CRLF}},
		false,
	)
	if status != http.StatusSeeOther {
		t.Fatalf("create credential = %d: %s", status, body)
	}

	vars, err := h.repo.ListVariablesByProject(t.Context(), project.ID)
	if err != nil || len(vars) != 1 {
		t.Fatalf("list variables = %v, %v", vars, err)
	}
	if vars[0].Value.String != key1 {
		t.Fatalf(
			"stored key mismatch: got %q, want %q",
			vars[0].Value.String,
			key1,
		)
	}
	if strings.Contains(vars[0].Value.String, "\r") {
		t.Fatal("stored key still contains CR")
	}
	signer1, err := ssh.ParsePrivateKey([]byte(vars[0].Value.String))
	if err != nil {
		t.Fatalf("ssh.ParsePrivateKey(created): %v", err)
	}
	if string(signer1.PublicKey().Marshal()) != string(pub1.Marshal()) {
		t.Fatal("parsed public key does not match created key")
	}

	// Capture a release so rotation must update the release snapshot too.
	release, err := handler.CreateReleaseSnapshot(
		t.Context(),
		h.repo,
		project.ID,
		"1.0.0",
	)
	if err != nil {
		t.Fatalf("create release snapshot: %v", err)
	}
	editPath := fmt.Sprintf(
		"/projects/%d/credentials/variable/%d/edit",
		project.ID,
		vars[0].ID,
	)
	editPage := getWebPage(t, h, editPath)
	if strings.Contains(editPage, "BEGIN OPENSSH PRIVATE KEY") ||
		strings.Contains(editPage, key1) {
		t.Fatal("credential edit page echoed stored private key")
	}
	if !strings.Contains(editPage, `<textarea`) ||
		!strings.Contains(editPage, `data-secret-input="true"`) {
		t.Fatalf("credential edit form missing masked textarea: %s", editPage)
	}

	savePath := fmt.Sprintf(
		"/projects/%d/credentials/variable/%d",
		project.ID,
		vars[0].ID,
	)
	status, body = submitWebForm(
		t,
		h,
		http.MethodPost,
		savePath,
		url.Values{"revision": {"0"}, "value": {key2CRLF}},
		false,
	)
	if status != http.StatusSeeOther {
		t.Fatalf("rotate credential = %d: %s", status, body)
	}

	// Blank metadata save must preserve the rotated multiline key.
	status, body = submitWebForm(
		t,
		h,
		http.MethodPost,
		savePath,
		url.Values{"revision": {"1"}, "value": {""}},
		false,
	)
	if status != http.StatusSeeOther {
		t.Fatalf("metadata save = %d: %s", status, body)
	}

	vars, err = h.repo.ListVariablesByProject(t.Context(), project.ID)
	if err != nil || len(vars) != 1 || vars[0].Value.String != key2 {
		t.Fatalf("rotated key mismatch: %v, %v", vars, err)
	}
	releaseVars, err := h.repo.ListReleaseVariablesByRelease(
		t.Context(),
		release.ID,
	)
	if err != nil || len(releaseVars) != 1 ||
		releaseVars[0].Value.String != key2 {
		t.Fatalf(
			"release snapshot not updated with rotated key: %v, %v",
			releaseVars,
			err,
		)
	}
	signer2, err := ssh.ParsePrivateKey([]byte(releaseVars[0].Value.String))
	if err != nil {
		t.Fatalf("ssh.ParsePrivateKey(rotated): %v", err)
	}
	if string(signer2.PublicKey().Marshal()) != string(pub2.Marshal()) {
		t.Fatal("parsed public key does not match rotated key")
	}

	// Package credentials remain single-line and reject multiline values.
	pkg, err := h.repo.SaveProjectPackageRepository(
		t.Context(),
		project.ID,
		artifact.Repository{
			URLTemplate: "https://packages.example.test/{version}.zip",
			AuthType:    "bearer",
			Credential:  "initial-token",
		},
	)
	if err != nil {
		t.Fatalf("save package repository: %v", err)
	}
	pkgEditPage := getWebPage(
		t,
		h,
		fmt.Sprintf(
			"/projects/%d/credentials/package/%d/edit",
			project.ID,
			pkg.ID,
		),
	)
	if !strings.Contains(pkgEditPage, `type="password"`) {
		t.Fatal("package credential edit should keep password input")
	}
	status, _ = submitWebForm(
		t,
		h,
		http.MethodPost,
		fmt.Sprintf("/projects/%d/credentials/package/%d", project.ID, pkg.ID),
		url.Values{"revision": {"0"}, "value": {"line1\r\nline2"}},
		false,
	)
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("multiline package credential = %d, want 422", status)
	}
}

func TestVariablesWeb_MultilineProjectLifecycleAndGroupForms(t *testing.T) {
	h := newProjectHarness(t)
	enableTestSecretBox(t, h)
	env := h.makeEnv("multiline-env")
	lifecycle := h.makeLifecycle("multiline-lc", env.ID)
	project := h.makeProject("multiline-vars")
	h.assignLifecycle(project.ID, lifecycle.ID)

	secretVal := "-----BEGIN PRIVATE KEY-----\nsecret-line-1\nsecret-line-2\n-----END PRIVATE KEY-----\n"
	secretCRLF := strings.ReplaceAll(secretVal, "\n", "\r\n")
	plainVal := "\nfirst-line\nsecond-line"
	plainCRLF := strings.ReplaceAll(plainVal, "\n", "\r\n")

	// Project variable create (secret + non-secret with leading newline).
	projVarsPath := fmt.Sprintf("/projects/%d/variables", project.ID)
	if status, body := submitWebForm(
		t,
		h,
		http.MethodPost,
		projVarsPath,
		url.Values{
			"name":   {"MULTILINE_SECRET"},
			"value":  {secretCRLF},
			"secret": {"on"},
		},
		true,
	); status != http.StatusOK {
		t.Fatalf("create project secret = %d: %s", status, body)
	} else if strings.Contains(body, "secret-line-1") {
		t.Fatal("project variable fragment echoed secret value")
	}

	if status, body := submitWebForm(
		t,
		h,
		http.MethodPost,
		projVarsPath,
		url.Values{
			"name":           {"MULTILINE_PLAIN"},
			"value":          {plainCRLF},
			"environment_id": {fmt.Sprint(env.ID)},
		},
		true,
	); status != http.StatusOK {
		t.Fatalf("create project plain = %d: %s", status, body)
	}

	vars, err := h.repo.ListVariablesByProject(t.Context(), project.ID)
	if err != nil || len(vars) != 2 {
		t.Fatalf("list project vars = %v, %v", vars, err)
	}
	byName := map[string]db.Variable{}
	for _, v := range vars {
		byName[v.Name] = v
	}
	if byName["MULTILINE_SECRET"].Value.String != secretVal {
		t.Fatalf(
			"secret = %q, want %q",
			byName["MULTILINE_SECRET"].Value.String,
			secretVal,
		)
	}
	if byName["MULTILINE_PLAIN"].Value.String != plainVal {
		t.Fatalf(
			"plain = %q, want %q",
			byName["MULTILINE_PLAIN"].Value.String,
			plainVal,
		)
	}

	// Blank update on secret preserves the multiline secret.
	if status, body := submitWebForm(
		t,
		h,
		http.MethodPut,
		fmt.Sprintf("%s/%d", projVarsPath, byName["MULTILINE_SECRET"].ID),
		url.Values{
			"name":   {"MULTILINE_SECRET"},
			"value":  {""},
			"secret": {"on"},
		},
		true,
	); status != http.StatusOK {
		t.Fatalf("keep project secret = %d: %s", status, body)
	}
	kept, err := h.repo.GetProjectVariable(
		t.Context(),
		project.ID,
		byName["MULTILINE_SECRET"].ID,
	)
	if err != nil || kept.Value.String != secretVal {
		t.Fatalf("kept secret = %q, %v", kept.Value.String, err)
	}

	// Edit row preserves leading newline in textarea and never echoes secret.
	plainEdit := getWebPage(
		t,
		h,
		fmt.Sprintf("%s/%d/edit", projVarsPath, byName["MULTILINE_PLAIN"].ID),
	)
	if !strings.Contains(plainEdit, ">\n\nfirst-line\nsecond-line</textarea>") {
		t.Fatalf("plain edit textarea lost leading newline: %s", plainEdit)
	}
	secretEdit := getWebPage(
		t,
		h,
		fmt.Sprintf("%s/%d/edit", projVarsPath, byName["MULTILINE_SECRET"].ID),
	)
	if strings.Contains(secretEdit, "secret-line-1") ||
		!strings.Contains(secretEdit, `data-secret-input="true"`) {
		t.Fatalf("secret edit row unsafe or unmasked: %s", secretEdit)
	}

	// Variable group form save normalizes CRLF to LF.
	updatedPlain := "group-line-1\ngroup-line-2"
	plainID := fmt.Sprint(byName["MULTILINE_PLAIN"].ID)
	if status, body := submitWebForm(
		t,
		h,
		http.MethodPost,
		fmt.Sprintf("%s/%s/group?layout=desktop", projVarsPath, plainID),
		url.Values{
			"override_id":         {plainID},
			"revision_" + plainID: {fmt.Sprint(byName["MULTILINE_PLAIN"].RotationRevision)},
			"value_" + plainID:    {strings.ReplaceAll(updatedPlain, "\n", "\r\n")},
		},
		true,
	); status != http.StatusOK {
		t.Fatalf("group save = %d: %s", status, body)
	}
	updated, err := h.repo.GetProjectVariable(
		t.Context(),
		project.ID,
		byName["MULTILINE_PLAIN"].ID,
	)
	if err != nil || updated.Value.String != updatedPlain {
		t.Fatalf("group updated = %q, %v", updated.Value.String, err)
	}

	// Lifecycle shared variable create/edit with multiline CRLF secret.
	lcVarsPath := fmt.Sprintf("/lifecycles/%d/variables", lifecycle.ID)
	if status, body := submitWebForm(
		t,
		h,
		http.MethodPost,
		lcVarsPath,
		url.Values{
			"name":           {"LC_SSH_KEY"},
			"value":          {secretCRLF},
			"environment_id": {"all"},
			"secret":         {"on"},
		},
		true,
	); status != http.StatusOK {
		t.Fatalf("create lifecycle secret = %d: %s", status, body)
	} else if strings.Contains(body, "secret-line-1") {
		t.Fatal("lifecycle variable fragment echoed secret value")
	}
	lcVars, err := h.repo.ListLifecycleVariables(t.Context(), lifecycle.ID)
	if err != nil || len(lcVars) != 1 || lcVars[0].Value.String != secretVal {
		t.Fatalf("lifecycle vars = %v, %v", lcVars, err)
	}
	lcEdit := getWebPage(
		t,
		h,
		fmt.Sprintf("%s/%d/edit", lcVarsPath, lcVars[0].ID),
	)
	if strings.Contains(lcEdit, "secret-line-1") ||
		!strings.Contains(lcEdit, `data-secret-input="true"`) {
		t.Fatalf("lifecycle secret edit unsafe or unmasked: %s", lcEdit)
	}
	// Blank lifecycle secret update keeps existing multiline secret.
	if status, body := submitWebForm(
		t,
		h,
		http.MethodPut,
		fmt.Sprintf("%s/%d", lcVarsPath, lcVars[0].ID),
		url.Values{
			"name":           {"LC_SSH_KEY"},
			"value":          {""},
			"environment_id": {"all"},
			"secret":         {"on"},
		},
		true,
	); status != http.StatusOK {
		t.Fatalf("keep lifecycle secret = %d: %s", status, body)
	}
	keptLC, err := h.repo.GetLifecycleVariable(
		t.Context(),
		db.GetLifecycleVariableParams{
			ID:          lcVars[0].ID,
			LifecycleID: lifecycle.ID,
		},
	)
	if err != nil || keptLC.Value.String != secretVal {
		t.Fatalf("kept lifecycle secret = %q, %v", keptLC.Value.String, err)
	}

	// Lifecycle credential create with CRLF key.
	keyLC, pubLC := generateTestOpenSSHKey(t)
	if status, body := submitWebForm(
		t,
		h,
		http.MethodPost,
		fmt.Sprintf("/lifecycles/%d/credentials", lifecycle.ID),
		url.Values{
			"name":  {"LC_CRED_KEY"},
			"value": {strings.ReplaceAll(keyLC, "\n", "\r\n")},
		},
		false,
	); status != http.StatusSeeOther {
		t.Fatalf("create lifecycle credential = %d: %s", status, body)
	}
	lcVars, err = h.repo.ListLifecycleVariables(t.Context(), lifecycle.ID)
	if err != nil {
		t.Fatalf("list lifecycle vars: %v", err)
	}
	var found string
	for _, v := range lcVars {
		if v.Name == "LC_CRED_KEY" {
			found = v.Value.String
		}
	}
	if found != keyLC {
		t.Fatalf("lifecycle credential key = %q, want %q", found, keyLC)
	}
	signerLC, err := ssh.ParsePrivateKey([]byte(found))
	if err != nil {
		t.Fatalf("ssh.ParsePrivateKey(lifecycle): %v", err)
	}
	if string(signerLC.PublicKey().Marshal()) != string(pubLC.Marshal()) {
		t.Fatal("lifecycle credential public key mismatch")
	}
}
