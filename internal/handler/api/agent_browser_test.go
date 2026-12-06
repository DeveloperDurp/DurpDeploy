//go:build e2e && agentbrowser

package api_test

import (
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/agentserver"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/server"
	"github.com/robfig/cron/v3"
)

func TestAgentFleetBrowserE2E(t *testing.T) {
	// Given: paired, draining, drained, disabled, offline, and revoked agents.
	h := newAPIHarness(t)
	for i, state := range []string{"active", "draining", "drained", "disabled", "offline", "revoked"} {
		status, draining, age := state, 0, 0
		switch state {
		case "draining", "drained":
			status, draining = "active", 1
		case "offline":
			status, age = "active", 600
		}
		pin := fmt.Sprintf("%064d", i)
		code := sha256.Sum256([]byte(state))
		if _, err := h.repo.DB.Exec(`INSERT INTO agents
			(id,name,endpoint,status,certificate_pem,certificate_fingerprint,
			 encrypted_identity,last_heartbeat_at,draining,agent_protocol,agent_version)
			VALUES (?,?, 'https://fixture.invalid',?,'fixture',?,'fixture',?,?,
			 'agent/2',?)`, state, "Fleet "+state, status, pin,
			time.Now().Unix()-int64(age), draining,
			"v0.0.0-20261002120000-123456789012"); err != nil {
			t.Fatal(err)
		}
		if _, err := h.repo.DB.Exec(`INSERT INTO agent_pairings
			(agent_id,pairing_code_hash,agent_public_identity,agent_pin,
			 server_public_identity,server_pin,encrypted_identity,state,
			 expires_at,paired_at) VALUES (?,?,'fixture',?,'fixture',?,
			 'fixture','paired',0,1)`, state, code[:], pin, pin); err != nil {
			t.Fatal(err)
		}
	}
	project := seedProject(t, h.repo)
	if _, err := h.repo.DB.Exec(
		"UPDATE agents SET agent_version=NULL WHERE id='disabled'",
	); err != nil {
		t.Fatal(err)
	}
	if _, err := h.repo.DB.ExecContext(t.Context(), `
		UPDATE agents SET agent_protocol='agent/3' WHERE id='active';
		INSERT INTO agent_execution_modes VALUES ('active','host'),('active','container');
		INSERT INTO agent_container_runtimes VALUES ('active','podman');
		INSERT INTO agent_container_interpreters VALUES ('active','bash'),('active','python3'),('active','pwsh');
	`); err != nil {
		t.Fatal(err)
	}
	environment := seedEnv(t, h.repo)
	release := seedRelease(t, h.repo, project.ID)
	issued := seedDeployment(t, h.repo, release.ID, environment.ID, "running")
	if _, err := h.repo.DB.Exec(`INSERT INTO remote_deployment_claims
		(deployment_id,agent_id,state,claim_token_hash,ciphertext,
		 claim_expires_at,last_heartbeat_at,started_at)
		VALUES (?,'draining','started',zeroblob(32),'fixture',
		 unixepoch()+60,unixepoch(),unixepoch())`, issued.ID); err != nil {
		t.Fatal(err)
	}
	user := seedAPIUser(t, h.repo, "fleet-admin@example.test", "admin")
	viewer := seedAPIUser(t, h.repo, "fleet-viewer@example.test", "viewer")
	for _, identity := range []*db.User{user, viewer} {
		if _, err := h.repo.Queries.CreateSession(
			t.Context(),
			db.CreateSessionParams{
				ID: fmt.Sprint(
					identity.ID,
				),
				UserID:    identity.ID,
				CsrfToken: "fleet-csrf",
				ExpiresAt: time.Now().Add(time.Hour).Unix(),
			},
		); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(
		server.NewRouterWithAgentManagement(h.repo, h.runner,
			cron.NewParser(cron.Minute|cron.Hour|cron.Dom|cron.Month|cron.Dow),
			handler.NewAuthHandler(h.repo), fleetBrowserPairing{}, false),
	)
	t.Cleanup(srv.Close)
	browser := startPackageBrowser(t)
	fleetBrowserSession(t, browser, srv.URL, user.ID)
	fleetBrowserNavigate(t, browser, srv.URL+"/admin/agents")
	browser.wait(
		t,
		`document.body.innerText.includes('offline') && document.body.innerText.includes('disabled') && document.body.innerText.includes('revoked') && document.body.innerText.includes('drained')`,
	)
	browser.wait(
		t,
		`document.body.innerText.includes('Version: Not reported') && document.body.innerText.includes('Version: v0.0.0-20261002120000-123456789012')`,
	)
	browser.evaluate(t, `(() => {
 const input = document.querySelector('[x-data="inventorySearch"] input[type=search]');
 input.value = 'offline';
 input.dispatchEvent(new Event('input', {bubbles:true}));
 return true;
})()`)
	browser.wait(
		t,
		`[...document.querySelectorAll('[data-inventory-search]')].filter(row => row.getClientRects().length).map(row=>row.querySelector('a').textContent).join() === 'Fleet offline' && !document.querySelector('form[action="/admin/agents/pair"]').closest('details').open`,
	)
	browser.evaluate(t, `(() => {
 const input = document.querySelector('[x-data="inventorySearch"] input[type=search]');
 input.value = '';
 input.dispatchEvent(new Event('input', {bubbles:true}));
 return true;
})()`)

	// When: native Drain and Resume forms are submitted from the fleet list.
	browser.wire.events = nil
	browser.evaluate(
		t,
		`document.querySelector('form[action="/admin/agents/active/drain"] button').click(); true`,
	)
	fleetBrowserLoaded(t, browser)
	browser.wait(
		t,
		`location.pathname === '/admin/agents' && document.querySelector('form[action="/admin/agents/active/resume"]') !== null`,
	)
	agent, err := h.repo.Queries.GetAgent(t.Context(), "active")
	if err != nil || agent.Draining != 1 {
		t.Fatalf("drain agent=%+v err=%v", agent, err)
	}
	browser.screenshot(t, "fleet-drained")
	browser.wire.events = nil
	browser.evaluate(
		t,
		`document.querySelector('form[action="/admin/agents/active/resume"] button').click(); true`,
	)
	fleetBrowserLoaded(t, browser)
	browser.wait(
		t,
		`location.pathname === '/admin/agents' && document.querySelector('form[action="/admin/agents/active/drain"]') !== null`,
	)
	agent, err = h.repo.Queries.GetAgent(t.Context(), "active")
	if err != nil || agent.Draining != 0 {
		t.Fatalf("resume agent=%+v err=%v", agent, err)
	}
	// Detail-page maintenance keeps the detail page open.
	fleetBrowserNavigate(t, browser, srv.URL+"/admin/agents/active")
	for _, action := range []string{"drain", "resume"} {
		browser.wire.events = nil
		browser.evaluate(
			t,
			fmt.Sprintf(
				`document.querySelector('form[action="/admin/agents/active/%s"] button').click(); true`,
				action,
			),
		)
		fleetBrowserLoaded(t, browser)
		browser.wait(t, `location.pathname === '/admin/agents/active'`)
	}
	checkFleetLabelMutations(t, h, srv, browser, user.ID)
	verifyFleetPagesAtBreakpoints(t, browser, srv.URL)
	fleetBrowserNavigate(t, browser, srv.URL+"/admin/agents/active")
	browser.wait(
		t,
		`document.body.innerText.includes('No current work') && document.body.innerText.includes('Compatibility') && document.body.innerText.includes('version unverified') && document.body.innerText.includes('Ready container runtimes') && document.body.innerText.includes('podman')`,
	)
	// An adjacent security regression: viewers cannot open the admin pages.
	fleetBrowserSession(t, browser, srv.URL, viewer.ID)
	fleetBrowserNavigate(t, browser, srv.URL+"/admin/agents")
	browser.wait(
		t,
		`!document.querySelector('form[action$="/drain"]') && document.body.innerText.includes('Unauthorized')`,
	)
	browser.screenshot(t, "fleet-viewer-forbidden")
}

func verifyFleetPagesAtBreakpoints(
	t *testing.T,
	browser *packageBrowser,
	base string,
) {
	t.Helper()
	// Then: health details and fleet states remain readable at every breakpoint.
	for _, width := range []int{375, 768, 1280} {
		browser.call(t, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width":             width,
			"height":            900,
			"deviceScaleFactor": 1,
			"mobile":            false,
		}, &struct{}{})
		for _, page := range []struct {
			name, path string
			back       bool
		}{
			{"list", "/admin/agents", false},
			{"detail", "/admin/agents/active", true},
			{"draining", "/admin/agents/draining", true},
			{"drained", "/admin/agents/drained", true},
			{"revoked", "/admin/agents/revoked", true},
			{"pairing", "/admin/agents/pair/fixture", true},
			{"reference", "/admin/notifications/settings", true},
		} {
			previous := browser.evaluate(t, `location.pathname`)
			fleetBrowserNavigate(t, browser, base+page.path)
			if page.name == "draining" {
				browser.wait(
					t,
					`document.body.innerText.includes('Draining: issued work can finish')`,
				)
			}
			if string(
				browser.evaluate(
					t,
					`document.documentElement.scrollWidth > innerWidth`,
				),
			) != "false" {
				t.Fatalf("fleet page %s overflows at %d", page.path, width)
			}
			if page.name == "list" {
				browser.wait(t, `(() => {
					const versions = [...document.querySelectorAll(
						'[data-agent-version]'
					)].filter(el => el.getClientRects().length > 0);
					return versions.length === 6 && versions.every(el => {
						const lineHeight = parseFloat(getComputedStyle(el).lineHeight);
						return el.clientWidth > 0 && el.scrollWidth <= el.clientWidth
							&& el.clientHeight <= 3 * lineHeight;
					});
				})()`)
			}
			browser.screenshot(
				t,
				fmt.Sprintf("fleet-%d-%s", width, page.name),
			)
			if page.back {
				browser.wire.events = nil
				browser.evaluate(t, `Array.from(document.querySelectorAll('a'))
					.find(a => a.textContent.trim() === 'Back').click(); true`)
				browser.wait(
					t,
					fmt.Sprintf(
						`location.pathname === %s && document.readyState === 'complete' && window.Alpine && document.querySelector('h1')`,
						previous,
					),
				)
			}
		}
	}
}

func checkFleetLabelMutations(
	t *testing.T,
	h *harness,
	srv *httptest.Server,
	browser *packageBrowser,
	userID int64,
) {
	t.Helper()
	_, token := seedAPIToken(t, h.repo, userID)
	f := &artifactE2E{baseURL: srv.URL, client: srv.Client(), token: token}
	// Public API mutations preserve byte limits, idempotence, and missing records.
	label := strings.Repeat("é", 32)
	for _, raw := range []string{"\u2003" + label + "\t", label} {
		f.api(
			t,
			"POST",
			"/api/v1/admin/agents/active/labels",
			map[string]string{"label": raw},
			204,
		)
		checkFleetLabels(t, f, []string{label}, 1, 0)
	}
	for _, raw := range []string{" \t\u2003", strings.Repeat("é", 33)} {
		for _, method := range []string{"POST", "DELETE"} {
			f.api(
				t,
				method,
				"/api/v1/admin/agents/active/labels",
				map[string]string{"label": raw},
				400,
			)
			checkFleetLabels(t, f, []string{label}, 1, 0)
		}
	}
	for _, scenario := range []struct{ method, agent string }{
		{"POST", "missing"}, {"DELETE", "missing"}, {"DELETE", "active"},
	} {
		f.api(
			t,
			scenario.method,
			"/api/v1/admin/agents/"+scenario.agent+"/labels",
			map[string]string{"label": "absent"},
			404,
		)
		checkFleetLabels(t, f, []string{label}, 1, 0)
	}
	f.api(
		t,
		"DELETE",
		"/api/v1/admin/agents/active/labels",
		map[string]string{"label": "\t" + label + "\u2003"},
		204,
	)
	checkFleetLabels(t, f, nil, 1, 1)

	// Native web submissions use the same policy and audit only real changes.
	for range 2 {
		browser.wire.events = nil
		browser.evaluate(t, `(() => {
			const form = document.querySelector('form[action="/admin/agents/active/labels"]');
			form.querySelector('[name="label"]').value = '  Browser label  ';
			form.querySelector('button').click();
			return true;
		})()`)
		fleetBrowserLoaded(t, browser)
		browser.wait(
			t,
			`location.pathname === '/admin/agents/active' && document.querySelector('button[aria-label="Remove label Browser label"]') !== null`,
		)
		checkFleetLabels(t, f, []string{"Browser label"}, 2, 1)
	}
	browser.screenshot(t, "fleet-label-added")
	browser.wire.events = nil
	browser.evaluate(
		t,
		`document.querySelector('button[aria-label="Remove label Browser label"]').click(); true`,
	)
	fleetBrowserLoaded(t, browser)
	browser.wait(
		t,
		`location.pathname === '/admin/agents/active' && document.body.innerText.includes('No labels assigned.')`,
	)
	checkFleetLabels(t, f, nil, 2, 2)
	browser.screenshot(t, "fleet-label-deleted")
}

func checkFleetLabels(
	t *testing.T,
	f *artifactE2E,
	labels []string,
	adds, deletes int,
) {
	t.Helper()
	var detail struct{ Labels []string }
	decodeStepLogTest(
		t,
		f.api(t, "GET", "/api/v1/admin/agents/active", nil, 200),
		&detail,
	)
	if !reflect.DeepEqual(detail.Labels, labels) {
		t.Fatalf("labels=%v want=%v", detail.Labels, labels)
	}
	for action, want := range map[string]int{"add_agent_label": adds, "delete_agent_label": deletes} {
		var audit struct{ Items []db.AuditLog }
		decodeStepLogTest(
			t,
			f.api(t, "GET", "/api/v1/admin/audit?action="+action, nil, 200),
			&audit,
		)
		if len(audit.Items) != want {
			t.Fatalf("%s audits=%d want=%d", action, len(audit.Items), want)
		}
		for _, entry := range audit.Items {
			var details map[string]any
			decodeStepLogTest(t, []byte(entry.Details.String), &details)
			if details["label"] != strings.Repeat("é", 32) &&
				details["label"] != "Browser label" {
				t.Fatalf(
					"audit label is not normalized: %s",
					entry.Details.String,
				)
			}
			if _, exists := details["environment_id"]; exists {
				t.Fatalf(
					"custom label recorded an environment: %s",
					entry.Details.String,
				)
			}
		}
	}
}

// Only the read-only confirmation page is used; other pairing calls must fail.
type fleetBrowserPairing struct{ agentserver.PairingManager }

func (fleetBrowserPairing) Challenge(
	id string,
) (agentserver.PairingChallenge, error) {
	if id != "fixture" {
		return agentserver.PairingChallenge{}, agentserver.ErrPairingChallenge
	}
	return agentserver.PairingChallenge{
		ID: id, Name: "Fleet pairing", Address: "https://fixture.invalid",
		Fingerprint: fmt.Sprintf("%064d", 1),
	}, nil
}

func fleetBrowserSession(
	t *testing.T,
	browser *packageBrowser,
	origin string,
	userID int64,
) {
	t.Helper()
	var result struct {
		Success bool `json:"success"`
	}
	browser.call(t, "Network.setCookie", map[string]any{
		"name":     "session",
		"value":    fmt.Sprint(userID),
		"url":      origin,
		"httpOnly": true,
	}, &result)
	if !result.Success {
		t.Fatal("fleet browser session was not established")
	}
}

func fleetBrowserNavigate(
	t *testing.T,
	browser *packageBrowser,
	target string,
) {
	t.Helper()
	browser.wire.events = nil
	browser.call(
		t,
		"Page.navigate",
		map[string]string{"url": target},
		&struct{}{},
	)
	fleetBrowserLoaded(t, browser)
	browser.wait(
		t,
		fmt.Sprintf(
			`location.href === %q && document.readyState === 'complete'`,
			target,
		),
	)
}

func fleetBrowserLoaded(t *testing.T, browser *packageBrowser) {
	t.Helper()
	if err := browser.wire.waitEvent(
		"Page.frameStoppedLoading",
		browser.session,
	); err != nil {
		t.Fatal(err)
	}
}
