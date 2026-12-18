//go:build e2e && packagebrowser

package api_test

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestArtifactGateDownloadBrowserE2E(t *testing.T) {
	// Given: an artifact gate awaiting approval in a real deployment.
	f, deployment, _ := newGateDeployment(t)
	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)
	if err := b.wire.call(
		"Browser.setDownloadBehavior",
		"",
		map[string]any{
			"behavior":         "allow",
			"browserContextId": b.contextID,
			"downloadPath":     "/tmp/durpdeploy-downloads",
			"eventsEnabled":    true,
		},
		&struct{}{},
	); err != nil {
		t.Fatalf("enable browser downloads: %v", err)
	}

	pagePath := fmt.Sprintf("/deployments/%d", deployment.ID)
	artifactPath := fmt.Sprintf(
		"/deployments/%d/artifact-gates/0/artifact",
		deployment.ID,
	)
	artifactURL := f.baseURL + artifactPath
	b.navigateBackTest(t, f.baseURL+pagePath)
	b.wait(
		t,
		fmt.Sprintf(
			`document.querySelector('a[href=%q]') && document.querySelector('form[action$="/approve"]')`,
			artifactPath,
		),
	)
	// Wait for at least one HTMX settle on the artifact gate panel so
	// htmx.onLoad has processed the rendered download link.
	b.evaluate(
		t,
		`new Promise(resolve => {
  document.body.addEventListener('htmx:afterSettle', function settled(event) {
    if (!event.target.matches('[data-artifact-gates]')) return;
    document.body.removeEventListener('htmx:afterSettle', settled);
    resolve(true);
  });
})`,
	)

	var linkState struct {
		Href        string
		HasDownload bool
		HXBoost     string
		BareBoosted bool
	}
	if err := json.Unmarshal(
		b.evaluate(
			t,
			fmt.Sprintf(`(() => {
  const link = document.querySelector('a[href=%q]');
  const bare = document.createElement('a');
  bare.setAttribute('href', %q);
  document.body.appendChild(bare);
  htmx.trigger(bare, 'htmx:load', { elt: bare });
  const bareBoosted = bare.getAttribute('hx-boost') === 'true';
  bare.remove();
  return {
    Href: new URL(link.href).pathname,
    HasDownload: link.hasAttribute('download'),
    HXBoost: link.getAttribute('hx-boost') || '',
    BareBoosted: bareBoosted,
  };
})()`, artifactPath, artifactPath),
		),
		&linkState,
	); err != nil {
		t.Fatal(err)
	}
	if linkState.Href != artifactPath || !linkState.HasDownload ||
		linkState.HXBoost != "false" || linkState.BareBoosted {
		t.Fatalf("unexpected artifact download link state: %+v", linkState)
	}

	// When: the user clicks the rendered "Download sensitive artifact" link.
	b.wire.events = nil
	b.evaluate(
		t,
		fmt.Sprintf(`(() => {
  window.artifactDownloadMarker = 'preserved';
  window.artifactDownloadBoosted = false;
  document.addEventListener('htmx:beforeRequest', (event) => {
    const path = event.detail?.pathInfo?.requestPath || '';
    if (path.endsWith('/artifact')) window.artifactDownloadBoosted = true;
  });
  document.querySelector('a[href=%q]').click();
  return true;
})()`, artifactPath),
	)

	// Then: Chromium downloads approved-artifact.bin without HTMX interception.
	var downloadGUID string
	for {
		event, err := b.wire.waitEventData("Browser.downloadWillBegin", "")
		if err != nil {
			t.Fatalf("download did not start: %v", err)
		}
		if event.Parameters.URL != artifactURL {
			continue
		}
		if event.Parameters.SuggestedFilename != "approved-artifact.bin" {
			t.Fatalf(
				"unexpected download filename %q",
				event.Parameters.SuggestedFilename,
			)
		}
		downloadGUID = event.Parameters.GUID
		break
	}
	for {
		event, err := b.wire.waitEventData("Browser.downloadProgress", "")
		if err != nil {
			t.Fatalf("download did not complete: %v", err)
		}
		if event.Parameters.GUID != downloadGUID ||
			event.Parameters.State == "inProgress" {
			continue
		}
		if event.Parameters.State != "completed" {
			t.Fatalf("download ended in state %q", event.Parameters.State)
		}
		break
	}

	if string(
		b.evaluate(
			t,
			fmt.Sprintf(
				`location.pathname === %q && window.artifactDownloadMarker === 'preserved' && !window.artifactDownloadBoosted && !!document.querySelector('#page-content [data-artifact-gates] a[href=%q]')`,
				pagePath,
				artifactPath,
			),
		),
	) != "true" {
		t.Fatal("download click navigated, swapped page content, or used HTMX")
	}

	var response struct {
		Status      int
		ContentType string
		Disposition string
		Body        string
	}
	if err := json.Unmarshal(
		b.evaluate(
			t,
			fmt.Sprintf(`(async () => {
  const link = document.querySelector('a[href=%q]');
  const resp = await fetch(link.href);
  return {
    Status: resp.status,
    ContentType: resp.headers.get('Content-Type') || '',
    Disposition: resp.headers.get('Content-Disposition') || '',
    Body: await resp.text(),
  };
})()`, artifactPath),
		),
		&response,
	); err != nil {
		t.Fatal(err)
	}
	expectedAPI := string(
		f.api(t, "GET", gateAPIPath(deployment.ID)+"/0/artifact", nil, 200),
	)
	if response.Status != 200 ||
		response.ContentType != "application/octet-stream" ||
		response.Disposition != `attachment; filename="approved-artifact.bin"` ||
		response.Body != expectedAPI {
		t.Fatalf("unexpected browser download response: %+v", response)
	}

	b.screenshot(t, "artifact-gate-download")
}
