//go:build e2e && packagebrowser

package api_test

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGitRunbooksBrowserE2E(t *testing.T) {
	f, h, remote := gitStepsAPI(t)
	_, err := h.repo.Queries.CreateEnvironment(t.Context(),
		db.CreateEnvironmentParams{Name: "Production"})
	require.NoError(t, err)
	sha := remote.Commit(t, gitRunbookFiles("Production"))
	f.expect(t, "PUT", "/steps/git-source", gitsteps.Source{
		RepositoryURL: remote.URL, Branch: "main",
	}, 204, nil)
	f.awaitRunbooks(t, sha)
	srv := httptest.NewServer(f.router)
	t.Cleanup(srv.Close)
	admin := seedAPIUser(t, h.repo, "git-runbooks@example.test", "admin")
	b := startPackageBrowser(t)
	b.setBackTestSession(t, srv.URL, memberRoleSession(t, h, admin.ID))
	b.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1440, "height": 960, "deviceScaleFactor": 1, "mobile": false,
	}, &struct{}{})
	project := srv.URL + strings.TrimPrefix(f.path, "/api/v1")
	b.navigateBackTest(t, project+"/edit?section=git#git-steps")
	b.activateGitControl(t, "#git-runbooks details summary")
	b.gitControl(t, "#git-runbooks details[open] pre")
	b.screenshot(t, "git-runbooks-preview")
	b.activateGitControl(t, `#git-runbooks form[action$="/git-import"] button`)
	b.gitControl(t, "#git-runbooks:not(:has(form)) code")
	b.activateGitControl(t, "[data-git-export-menu] summary")
	b.gitControl(t, "[data-git-export-menu][open]")
	b.screenshot(t, "git-runbooks-export")
	b.activateGitControl(t, "[data-git-runbooks-push-trigger]")
	b.gitControl(t, "#git-runbooks-push-dialog[open]")
	b.screenshot(t, "git-runbooks-push")
	path, _ := f.gitBook(t)
	b.navigateBackTest(t, project+"/runbooks")
	b.screenshot(t, "git-runbooks-list")
	b.call(t, "Page.navigate", map[string]string{
		"url": project + path + "/edit",
	}, &struct{}{})
	b.waitBackTestURL(t, project+path)
	b.screenshot(t, "git-runbooks-enabled")
	b.activateGitControl(t, `table form[action$="/pause"] button`)
	b.gitControl(t, `table form[action$="/resume"] button`)
	b.screenshot(t, "git-runbooks-paused")
	b.activateGitControl(t, `table form[action$="/resume"] button`)
	b.gitControl(t, `table form[action$="/pause"] button`)
	require.EqualValues(t, 1, f.gitSchedule(t, path).Enabled)

	// A replacement can require both independent acknowledgements.
	f.expect(t, "POST", "/runbooks", map[string]any{
		"name": "Archive", "steps": []map[string]string{{
			"name": "Save", "script_body": "echo archive",
			"container_image": gitStepsImage,
		}},
	}, 201, nil)
	files := gitRunbookFiles("Production")
	files[bookManifest] = strings.Replace(
		files[bookManifest],
		"Backup",
		"Archive",
		1,
	)
	sha = remote.Commit(t, files)
	remote.Branch(t, "replacement")
	f.expect(t, "PUT", "/steps/git-source", gitsteps.Source{
		RepositoryURL: remote.URL, Branch: "replacement",
	}, 204, nil)
	f.awaitRunbooks(t, sha)
	b.navigateBackTest(t, project+"/edit?section=git#git-runbooks")
	b.gitControl(t, "#git-runbooks input[name=confirm_adoption]:required")
	b.gitControl(t, "#git-runbooks input[name=confirm_deletion]:required")
	b.screenshot(t, "git-runbooks-confirmations")
}

func (b *packageBrowser) gitControl(t *testing.T, selector string) int {
	t.Helper()
	var node struct{ NodeID int }
	require.Eventually(t, func() bool {
		var doc struct{ Root struct{ NodeID int } }
		if err := b.wire.call("DOM.getDocument", b.session, struct{}{}, &doc); err != nil {
			return false
		}
		err := b.wire.call("DOM.querySelector", b.session, map[string]any{
			"nodeId": doc.Root.NodeID, "selector": selector,
		}, &node)
		return err == nil && node.NodeID > 0
	}, 10*time.Second, 100*time.Millisecond, "waiting for %s", selector)
	return node.NodeID
}

func (b *packageBrowser) activateGitControl(t *testing.T, selector string) {
	t.Helper()
	node := map[string]int{"nodeId": b.gitControl(t, selector)}
	// An open details menu can still be animating its contents into view.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		err := b.wire.call("DOM.focus", b.session, node, &struct{}{})
		assert.NoError(c, err)
	}, 10*time.Second, 25*time.Millisecond, "focusing %s", selector)
	for _, kind := range []string{"keyDown", "keyUp"} {
		b.call(t, "Input.dispatchKeyEvent", map[string]any{
			"type": kind, "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13, "text": "\r",
		}, &struct{}{})
	}
}
