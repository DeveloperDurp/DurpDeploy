//go:build e2e && packagebrowser

package api_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/events"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/stepdefinition"
	"durpdeploy/internal/testutil"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"golang.org/x/crypto/ssh"
)

func TestCredentialMultilineSSHKeyBrowserE2E(t *testing.T) {
	f := newAnsibleArtifactE2E(t)
	image := ansibleTestImage(t)
	key1, pub1Text := ansibleKey(t)
	key2, pub2Text := ansibleKey(t)
	hostPrivate, hostPublic := ansibleKey(t)
	pub1, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pub1Text))
	require.NoError(t, err)
	pub2, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pub2Text))
	require.NoError(t, err)

	target, err := testcontainers.GenericContainer(
		t.Context(),
		testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image: image,
				User:  "0:0",
				Files: []testcontainers.ContainerFile{
					{
						Reader: strings.NewReader(
							pub1Text + pub2Text,
						),
						ContainerFilePath: "/authorized_keys",
						FileMode:          0600,
					},
					{
						Reader:            strings.NewReader(hostPrivate),
						ContainerFilePath: "/host_key",
						FileMode:          0600,
					},
				},
				Cmd: []string{
					"sh",
					"-c",
					"mkdir -p /run/sshd; passwd -d root >/dev/null; exec /usr/sbin/sshd -D -e -h /host_key -o AuthorizedKeysFile=/authorized_keys -o PermitRootLogin=yes -o PasswordAuthentication=no -o StrictModes=no -o UsePAM=no",
				},
				WaitingFor: wait.ForLog("Server listening").
					WithStartupTimeout(time.Minute),
			},
			Started: true,
		},
	)
	testutil.CleanupContainer(t, target)
	require.NoError(t, err)
	address, err := target.ContainerIP(t.Context())
	require.NoError(t, err)

	var lc struct{ ID int64 }
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			"/api/v1/lifecycles",
			map[string]string{"name": "Multiline browser lifecycle"},
			201,
		),
		&lc,
	)
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/lifecycles/%d/stages", lc.ID),
		map[string]int64{"environment_id": f.environment.ID},
		201,
	)
	f.api(
		t,
		"PUT",
		f.base(),
		map[string]any{"name": f.project.Name, "lifecycle_id": lc.ID},
		200,
	)

	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width":             1280,
		"height":            900,
		"deviceScaleFactor": 1,
		"mobile":            false,
	}, &struct{}{})

	// 1. Create a multiline OpenSSH private key credential via the web UI.
	webProject := strings.TrimPrefix(f.base(), "/api/v1")
	b.navigateBackTest(t, f.baseURL+webProject+"/credentials/new")
	b.wait(t, `!!document.querySelector('[data-credential-create]')`)
	require.Equal(t, "true", string(b.evaluate(t, `(() => {
		const el = document.querySelector('[data-credential-create] [name=value]');
		return el?.tagName === 'TEXTAREA' &&
			el.autocomplete === 'off' &&
			el.spellcheck === false &&
			el.dataset.secretInput === 'true' &&
			getComputedStyle(el).webkitTextSecurity === 'disc';
	})()`)))
	b.screenshot(t, "credential-create-after-1280")

	b.evaluate(
		t,
		`(() => { const f=document.querySelector('[data-credential-create]'); f.querySelector('[name=name]').value='ANSIBLE_SSH_KEY'; f.querySelector('[name=value]').focus(); return true; })()`,
	)
	b.call(t, "Input.insertText", map[string]any{"text": key1}, &struct{}{})
	require.Equal(t, "true", string(b.evaluate(t, `(() => {
		const v = document.querySelector('[data-credential-create] [name=value]').value;
		return v.includes('\n') && v.includes('BEGIN OPENSSH PRIVATE KEY');
	})()`)))
	b.screenshot(t, "credential-create-pasted-1280")

	b.evaluate(
		t,
		`document.querySelector('[data-credential-create]').requestSubmit(); true`,
	)
	b.wait(
		t,
		`!!document.querySelector('.alert-success') && document.body.textContent.includes('ANSIBLE_SSH_KEY')`,
	)
	require.Equal(t, "true", string(b.evaluate(
		t,
		`!document.documentElement.outerHTML.includes('BEGIN OPENSSH PRIVATE KEY')`,
	)))

	var creds []repository.Credential
	decodeLifecycleTest(
		t,
		f.api(t, "GET", f.base()+"/credentials", nil, 200),
		&creds,
	)
	require.Len(t, creds, 1)
	credID := creds[0].ID

	// Configure a native Ansible SSH step referencing the UI-created credential,
	// create a release, and execute it end-to-end against the real sshd target.
	stepDef := stepdefinition.Definition{
		Kind:            stepdefinition.AnsibleKind,
		Name:            "Ansible SSH Multiline Key",
		ExecutionTarget: "local",
		ContainerImage:  image,
		NetworkMode:     "bridge",
		TimeoutSeconds:  60,
		Ansible: &stepdefinition.Ansible{
			Playbook: "- hosts: all\n  gather_facts: false\n  tasks:\n    - name: verify ssh key auth\n      ansible.builtin.raw: echo multiline-ssh-ok\n",
			Inventory: fmt.Sprintf(
				"all:\n  hosts:\n    target:\n      ansible_host: %s\n      ansible_user: root\n",
				address,
			),
			SSHKeyVariable: "ANSIBLE_SSH_KEY",
			KnownHosts:     address + " " + strings.TrimSpace(hostPublic),
		},
	}
	f.api(t, "POST", f.base()+"/steps", stepDef, 201)
	release := verificationRelease(t, f, "1.0.0-ssh-key")
	releaseVars, err := f.h.repo.ListReleaseVariablesByRelease(
		t.Context(),
		release.ID,
	)
	require.NoError(t, err)
	require.Len(t, releaseVars, 1)
	require.Equal(t, key1, releaseVars[0].Value.String)
	require.NotContains(t, releaseVars[0].Value.String, "\r")
	signer1, err := ssh.ParsePrivateKey([]byte(releaseVars[0].Value.String))
	require.NoError(t, err)
	require.True(t, bytes.Equal(signer1.PublicKey().Marshal(), pub1.Marshal()))

	deploy1 := verificationDeploy(t, f, release)
	f.completion(t, deploy1.ID, events.DeploymentSucceeded)
	logs1 := string(
		f.api(
			t,
			"GET",
			fmt.Sprintf("/api/v1/deployments/%d/logs", deploy1.ID),
			nil,
			200,
		),
	)
	require.NotContains(t, logs1, "BEGIN OPENSSH PRIVATE KEY")
	require.NotContains(t, logs1, key1)

	// 2. Rotate the credential with a second multiline OpenSSH key in the UI.
	editURL := fmt.Sprintf(
		"%s%s/credentials/variable/%d/edit",
		f.baseURL,
		webProject,
		credID,
	)
	b.navigateBackTest(t, editURL)
	b.wait(t, `!!document.querySelector('[data-credential-form]')`)
	require.Equal(t, "true", string(b.evaluate(t, `(() => {
		const el = document.querySelector('[data-credential-form] [name=value]');
		return el?.tagName === 'TEXTAREA' &&
			el.value === '' &&
			el.autocomplete === 'off' &&
			el.dataset.secretInput === 'true' &&
			getComputedStyle(el).webkitTextSecurity === 'disc' &&
			!document.documentElement.outerHTML.includes('BEGIN OPENSSH PRIVATE KEY');
	})()`)))
	b.screenshot(t, "credential-edit-after-1280")

	b.evaluate(
		t,
		`document.querySelector('[data-credential-form] [name=value]').focus(); true`,
	)
	b.call(t, "Input.insertText", map[string]any{"text": key2}, &struct{}{})
	b.screenshot(t, "credential-edit-pasted-1280")

	b.evaluate(
		t,
		`document.querySelector('[data-credential-form] button[type=submit]').click(); true`,
	)
	b.wait(
		t,
		`document.querySelector('[data-credential-form] [name=revision]')?.value === '1' && !!document.querySelector('.alert-success')`,
	)
	require.Equal(t, "true", string(b.evaluate(
		t,
		`document.querySelector('[data-credential-form] [name=value]').value === '' && !document.documentElement.outerHTML.includes('BEGIN OPENSSH PRIVATE KEY')`,
	)))

	// Verify release snapshot updated cleanly, parses, and deploys with key2.
	releaseVars, err = f.h.repo.ListReleaseVariablesByRelease(
		t.Context(),
		release.ID,
	)
	require.NoError(t, err)
	require.Len(t, releaseVars, 1)
	require.Equal(t, key2, releaseVars[0].Value.String)
	require.NotContains(t, releaseVars[0].Value.String, "\r")
	signer2, err := ssh.ParsePrivateKey([]byte(releaseVars[0].Value.String))
	require.NoError(t, err)
	require.True(t, bytes.Equal(signer2.PublicKey().Marshal(), pub2.Marshal()))

	deploy2 := verificationDeploy(t, f, release)
	f.completion(t, deploy2.ID, events.DeploymentSucceeded)
	logs2 := string(
		f.api(
			t,
			"GET",
			fmt.Sprintf("/api/v1/deployments/%d/logs", deploy2.ID),
			nil,
			200,
		),
	)
	require.NotContains(t, logs2, "BEGIN OPENSSH PRIVATE KEY")
	require.NotContains(t, logs2, key2)

	// Blank metadata save must preserve the rotated multiline SSH key.
	b.evaluate(
		t,
		`document.querySelector('[data-credential-form] button[type=submit]').click(); true`,
	)
	b.wait(
		t,
		`document.querySelector('[data-credential-form] [name=revision]')?.value === '2' && !!document.querySelector('.alert-success')`,
	)
	releaseVars, err = f.h.repo.ListReleaseVariablesByRelease(
		t.Context(),
		release.ID,
	)
	require.NoError(t, err)
	require.Equal(t, key2, releaseVars[0].Value.String)

	// 3. Multiline project variable (secret) and lifecycle variable (non-secret).
	b.navigateBackTest(t, f.baseURL+webProject+"/variables")
	b.wait(t, `!!document.querySelector('[data-variable-create] > summary')`)
	b.evaluate(
		t,
		`document.querySelector('[data-variable-create] > summary').click(); true`,
	)
	b.wait(t, `document.querySelector('[data-variable-create]').open`)
	b.evaluate(t, `(() => {
		const form = document.querySelector('[data-variable-create] form');
		form.querySelector('[name=name]').value = 'MULTILINE_VAR_SECRET';
		form.querySelector('[name=secret]').click();
		form.querySelector('[name=value]').focus();
		return true;
	})()`)
	b.wait(
		t,
		`document.querySelector('#variable-value').dataset.secretInput === 'true' && getComputedStyle(document.querySelector('#variable-value')).webkitTextSecurity === 'disc'`,
	)
	b.call(
		t,
		"Input.insertText",
		map[string]any{"text": "secret-a\nsecret-b"},
		&struct{}{},
	)
	b.screenshot(t, "variables-multiline-after-1280")
	b.evaluate(
		t,
		`document.querySelector('[data-variable-create] form').requestSubmit(); true`,
	)
	b.wait(
		t,
		`document.querySelector('#variables-content').textContent.includes('MULTILINE_VAR_SECRET') && !document.querySelector('.htmx-request, .htmx-settling')`,
	)
	require.Equal(t, "true", string(b.evaluate(
		t,
		`!document.documentElement.outerHTML.includes('secret-a')`,
	)))

	projVars, err := f.h.repo.ListVariablesByProject(t.Context(), f.project.ID)
	require.NoError(t, err)
	var foundProjSecret string
	for _, v := range projVars {
		if v.Name == "MULTILINE_VAR_SECRET" {
			foundProjSecret = v.Value.String
		}
	}
	require.Equal(t, "secret-a\nsecret-b", foundProjSecret)

	b.navigateBackTest(
		t,
		fmt.Sprintf("%s/lifecycles/%d/variables", f.baseURL, lc.ID),
	)
	b.wait(t, `!!document.querySelector('#shared-variables details')`)
	b.evaluate(t, `(() => {
		document.querySelector('#shared-variables details').open = true;
		document.getElementById('shared-name').value = 'MULTILINE_SHARED';
		document.getElementById('shared-value').focus();
		return true;
	})()`)
	b.call(
		t,
		"Input.insertText",
		map[string]any{"text": "shared-line-1\nshared-line-2"},
		&struct{}{},
	)
	b.evaluate(
		t,
		`document.querySelector('[data-shared-variable-form]').requestSubmit(); true`,
	)
	b.wait(
		t,
		`!!document.querySelector('[data-shared-variable="MULTILINE_SHARED"]') && !document.querySelector('.htmx-request, .htmx-settling')`,
	)
	lcVars, err := f.h.repo.ListLifecycleVariables(t.Context(), lc.ID)
	require.NoError(t, err)
	require.Len(t, lcVars, 1)
	require.Equal(t, "shared-line-1\nshared-line-2", lcVars[0].Value.String)

	// 4. Delayed bundle / pre-Alpine regression: Secret checkbox masks
	// immediately via CSS, survives Alpine init, and project create uses POST.
	assertPreAlpineSecretMaskingAndPost(t, f, b, webProject, lc.ID)

	// Mobile viewport overflow check on credential create and edit forms.
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width":             375,
		"height":            900,
		"deviceScaleFactor": 1,
		"mobile":            true,
	}, &struct{}{})
	for _, targetURL := range []string{f.baseURL + webProject + "/credentials/new", editURL} {
		b.navigateBackTest(t, targetURL)
		b.wait(t, `!!document.querySelector('[name=value]')`)
		require.Equal(t, "true", string(b.evaluate(
			t,
			`document.documentElement.scrollWidth <= innerWidth`,
		)))
	}
}

func assertPreAlpineSecretMaskingAndPost(
	t *testing.T,
	f *artifactE2E,
	b *packageBrowser,
	webProject string,
	lifecycleID int64,
) {
	t.Helper()
	b.call(t, "Network.enable", map[string]any{}, &struct{}{})
	t.Cleanup(func() {
		b.call(
			t,
			"Network.setBlockedURLs",
			map[string]any{"urls": []string{}},
			&struct{}{},
		)
	})
	b.call(
		t,
		"Network.setBlockedURLs",
		map[string]any{"urls": []string{"*/static/js/app.bundle.js*"}},
		&struct{}{},
	)

	navigateBlocked := func(targetURL, readySelector string) {
		t.Helper()
		b.call(
			t,
			"Page.navigate",
			map[string]any{"url": targetURL},
			&struct{}{},
		)
		b.wait(t, fmt.Sprintf(
			`location.href === %q && document.readyState === 'complete' && !!document.querySelector(%q)`,
			targetURL,
			readySelector,
		))
	}

	// Project variable create form before Alpine/HTMX loads.
	navigateBlocked(
		f.baseURL+webProject+"/variables",
		`[data-variable-create] form`,
	)
	require.Equal(t, "true", string(b.evaluate(t, `(() => {
		const details = document.querySelector('[data-variable-create]');
		details.open = true;
		const form = details.querySelector('form');
		const secret = form.querySelector('input[name="secret"]');
		const val = form.querySelector('textarea[name="value"]');
		secret.click();
		return !window.Alpine &&
			form.method.toLowerCase() === 'post' &&
			form.getAttribute('action')?.endsWith('/variables') &&
			!!form.querySelector('input[name="csrf_token"]')?.value &&
			secret.checked === true &&
			getComputedStyle(val).webkitTextSecurity === 'disc';
	})()`)))

	// Unblock bundle and load it after user already toggled Secret.
	b.call(
		t,
		"Network.setBlockedURLs",
		map[string]any{"urls": []string{}},
		&struct{}{},
	)
	b.evaluate(t, `(() => {
		const existing = document.querySelector('script[src*="/static/js/app.bundle.js"]');
		const script = document.createElement('script');
		script.src = existing.src;
		document.head.appendChild(script);
		return true;
	})()`)
	b.wait(t, `!!window.Alpine`)
	require.Equal(t, "true", string(b.evaluate(t, `(() => {
		const form = document.querySelector('[data-variable-create] form');
		const secret = form.querySelector('input[name="secret"]');
		const val = form.querySelector('textarea[name="value"]');
		return secret.checked === true &&
			val.dataset.secretInput === 'true' &&
			getComputedStyle(val).webkitTextSecurity === 'disc';
	})()`)))

	// Block bundle again and submit project create form via native POST before
	// HTMX loads: secret must never appear in URL query string and must save.
	b.call(
		t,
		"Network.setBlockedURLs",
		map[string]any{"urls": []string{"*/static/js/app.bundle.js*"}},
		&struct{}{},
	)
	navigateBlocked(
		f.baseURL+webProject+"/variables",
		`[data-variable-create] form`,
	)
	b.evaluate(t, `(() => {
		const details = document.querySelector('[data-variable-create]');
		details.open = true;
		const form = details.querySelector('form');
		form.querySelector('[name=name]').value = 'PRE_JS_SECRET';
		form.querySelector('input[name="secret"]').click();
		form.querySelector('[name=value]').focus();
		return true;
	})()`)
	b.call(
		t,
		"Input.insertText",
		map[string]any{"text": "pre-js-line-1\npre-js-line-2"},
		&struct{}{},
	)
	b.evaluate(
		t,
		`document.querySelector('[data-variable-create] form').requestSubmit(); true`,
	)
	b.wait(
		t,
		`document.querySelector('#variables-content')?.textContent.includes('PRE_JS_SECRET')`,
	)
	require.Equal(t, "true", string(b.evaluate(
		t,
		`location.search === '' && !location.href.includes('pre-js-line-1') && !document.documentElement.outerHTML.includes('pre-js-line-1')`,
	)))
	projVars, err := f.h.repo.ListVariablesByProject(t.Context(), f.project.ID)
	require.NoError(t, err)
	var preJSVal string
	var preJSSecret int64
	for _, v := range projVars {
		if v.Name == "PRE_JS_SECRET" {
			preJSVal = v.Value.String
			preJSSecret = v.Secret
		}
	}
	require.Equal(t, int64(1), preJSSecret)
	require.Equal(t, "pre-js-line-1\npre-js-line-2", preJSVal)

	// Lifecycle shared variable create form before Alpine loads + after load.
	navigateBlocked(
		fmt.Sprintf("%s/lifecycles/%d/variables", f.baseURL, lifecycleID),
		`[data-shared-variable-form]`,
	)
	require.Equal(t, "true", string(b.evaluate(t, `(() => {
		document.querySelector('#shared-variables details').open = true;
		const form = document.querySelector('[data-shared-variable-form]');
		const secret = form.querySelector('input[name="secret"]');
		const val = form.querySelector('textarea[name="value"]');
		secret.click();
		return !window.Alpine &&
			form.method.toLowerCase() === 'post' &&
			!!form.querySelector('input[name="csrf_token"]')?.value &&
			secret.checked === true &&
			getComputedStyle(val).webkitTextSecurity === 'disc';
	})()`)))
	b.call(
		t,
		"Network.setBlockedURLs",
		map[string]any{"urls": []string{}},
		&struct{}{},
	)
	b.evaluate(t, `(() => {
		const existing = document.querySelector('script[src*="/static/js/app.bundle.js"]');
		const script = document.createElement('script');
		script.src = existing.src;
		document.head.appendChild(script);
		return true;
	})()`)
	b.wait(t, `!!window.Alpine`)
	require.Equal(t, "true", string(b.evaluate(t, `(() => {
		const form = document.querySelector('[data-shared-variable-form]');
		const secret = form.querySelector('input[name="secret"]');
		const val = form.querySelector('textarea[name="value"]');
		return secret.checked === true &&
			val.dataset.secretInput === 'true' &&
			getComputedStyle(val).webkitTextSecurity === 'disc';
	})()`)))
}
