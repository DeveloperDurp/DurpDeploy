//go:build e2e && packagebrowser

package api_test

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"durpdeploy/internal/db"
)

func TestCatalogSearchBrowserE2E(t *testing.T) {
	f := newArtifactE2E(t)
	name := "Find%_[!]'"
	var project struct{ ID int64 }
	decodeStepLogTest(
		t,
		f.api(
			t,
			"POST",
			"/api/v1/projects",
			map[string]string{"name": name},
			201,
		),
		&project,
	)
	var env struct{ ID int64 }
	decodeStepLogTest(
		t,
		f.api(
			t,
			"POST",
			"/api/v1/environments",
			map[string]string{"name": name},
			201,
		),
		&env,
	)
	f.api(
		t,
		"POST",
		"/api/v1/environments",
		map[string]string{"name": "Find everything"},
		201,
	)
	for i, order := range []int64{0, 7} {
		f.api(
			t,
			"POST",
			fmt.Sprintf("/api/v1/projects/%d/steps", project.ID),
			map[string]any{
				"name":            fmt.Sprintf("Search step %d", i+1),
				"sort_order":      order,
				"script_body":     "#!/usr/bin/env bash\necho catalog",
				"container_image": "harbor.durp.info/dockerhub/library/bash:5.2",
			},
			201,
		)
	}
	var release db.Release
	decodeStepLogTest(
		t,
		f.api(
			t,
			"POST",
			fmt.Sprintf("/api/v1/projects/%d/releases", project.ID),
			map[string]string{"version": "catalog-release"},
			201,
		),
		&release,
	)
	for i := range 12 {
		_, err := f.h.repo.Queries.CreateDeployment(
			t.Context(),
			db.CreateDeploymentParams{
				ReleaseID:     release.ID,
				EnvironmentID: env.ID,
				Status:        "succeeded",
				Note: sql.NullString{
					String: "note-only-signal",
					Valid:  i == 0,
				},
			},
		)
		if err != nil {
			t.Fatal(err)
		}
	}
	for query, want := range map[string]int{"catalog-release": 12, "note-only-signal": 1} {
		var result struct{ Total int }
		decodeStepLogTest(
			t,
			f.api(t, "GET", "/api/v1/deployments?q="+query, nil, 200),
			&result,
		)
		if result.Total != want {
			t.Fatalf("%s: total %d, want %d", query, result.Total, want)
		}
	}
	for _, endpoint := range []string{"projects", "environments", "deployments"} {
		var result struct {
			Items []map[string]any
			Total int
		}
		decodeStepLogTest(
			t,
			f.api(
				t,
				"GET",
				"/api/v1/"+endpoint+"?q="+url.QueryEscape(
					strings.ToUpper(name),
				)+"&limit=2",
				nil,
				200,
			),
			&result,
		)
		want := 1
		if endpoint == "deployments" {
			want = 12
		}
		if result.Total != want || len(result.Items) != min(want, 2) {
			t.Fatalf(
				"%s total/items = %d/%d",
				endpoint,
				result.Total,
				len(result.Items),
			)
		}
		for _, invalid := range []string{strings.Repeat("x", 1001), "%00", "%FF"} {
			f.api(t, "GET", "/api/v1/"+endpoint+"?q="+invalid, nil, 400)
		}
	}
	var page struct {
		Total int
		Items []map[string]any
	}
	decodeStepLogTest(
		t,
		f.api(
			t,
			"GET",
			"/api/v1/deployments?q="+url.QueryEscape(name)+"&offset=2&limit=2",
			nil,
			200,
		),
		&page,
	)
	if page.Total != 12 || len(page.Items) != 2 {
		t.Fatal("search pagination lost rows or total")
	}
	b := startPackageBrowser(t)
	b.setBackTestSession(t, f.baseURL, f.session)
	for _, item := range []struct{ path, selector, target string }{
		{"/projects", "input[name=q]", "#project-catalog-results"},
		{"/environments", "input[name=q]", "#environments-list"},
		{"/deployments", "input[name=q]", "#deployments-content"},
	} {
		b.navigateBackTest(t, f.baseURL+item.path)
		b.evaluate(t, `window.catalogSentinel=true; true`)
		b.evaluate(
			t,
			fmt.Sprintf(
				`(() => { const input=document.querySelector(%q); input.value=%q; input.dispatchEvent(new Event('input',{bubbles:true})); return true; })()`,
				item.selector,
				name,
			),
		)
		b.wait(
			t,
			fmt.Sprintf(
				`new URL(location.href).searchParams.get('q') === %q && !document.querySelector('.htmx-request') && document.querySelector(%q).textContent.includes(%q)`,
				name,
				item.target,
				name,
			),
		)
		if string(b.evaluate(t, `window.catalogSentinel === true`)) != "true" {
			t.Fatal("live search replaced document")
		}
		if item.path == "/projects" {
			b.wait(
				t,
				`document.querySelector('[data-project-total]').textContent.includes('Matching projects: 1.')`,
			)
		}
		b.captureNavigation(
			t,
			"catalog-search"+strings.ReplaceAll(item.path, "/", "-"),
		)
	}
	b.evaluate(
		t,
		`document.querySelector('#load-more-region button').click(); true`,
	)
	b.wait(
		t,
		`document.querySelectorAll('#deployments-tbody > [data-deployment-id]').length === 12`,
	)
	b.evaluate(
		t,
		`(() => {const input=document.querySelector('#deployment-filters [name=q]');input.value='no-match-anywhere';input.dispatchEvent(new Event('input',{bubbles:true}));return true;})()`,
	)
	b.wait(
		t,
		`document.querySelector('#deployments-content').textContent.includes('No deployments match')`,
	)
	b.navigateBackTest(
		t,
		fmt.Sprintf("%s/projects/%d/steps-page", f.baseURL, project.ID),
	)
	b.wait(
		t,
		`document.querySelector('#step-list tbody tr:first-child td').textContent === '1' && document.querySelector('#step-list tbody tr:nth-child(2) td').textContent === '2'`,
	)
	b.captureNavigation(t, "catalog-step-positions")
}

func TestCatalogSearchRequestPriorityBrowserE2E(t *testing.T) {
	for _, order := range []string{"filter-first", "more-first"} {
		t.Run(order, func(t *testing.T) {
			f := newArtifactE2E(t)
			var release db.Release
			decodeStepLogTest(
				t,
				f.api(
					t,
					"POST",
					f.base()+"/releases",
					map[string]string{"version": "race-release"},
					201,
				),
				&release,
			)
			for range 12 {
				seedDeployment(
					t,
					f.h.repo,
					release.ID,
					f.environment.ID,
					"succeeded",
				)
			}
			started, gate := make(chan struct{}), make(chan struct{})
			var startedOnce, released sync.Once
			unblock := func() { released.Do(func() { close(gate) }) }
			server := httptest.NewServer(
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					delay := order == "filter-first" &&
						r.URL.Query().Get("q") == "no-match-race" ||
						order == "more-first" &&
							r.URL.Query().Get("offset") == "10"
					if r.URL.Path == "/deployments" && delay {
						startedOnce.Do(func() { close(started) })
						select {
						case <-gate:
						case <-r.Context().Done():
							return
						}
					}
					f.server.Config.Handler.ServeHTTP(w, r)
				}),
			)
			t.Cleanup(server.Close)
			t.Cleanup(unblock)
			b := startPackageBrowser(t)
			b.setBackTestSession(t, server.URL, f.session)
			b.navigateBackTest(t, server.URL+"/deployments")
			filter := func() {
				b.evaluate(
					t,
					`(() => { const input=document.querySelector('#deployment-filters [name=q]'); input.value='no-match-race'; input.dispatchEvent(new Event('input',{bubbles:true})); return true; })()`,
				)
			}
			more := func() { b.evaluate(t, `document.querySelector('#load-more-region button').click(); true`) }
			if order == "filter-first" {
				filter()
			} else {
				more()
			}
			select {
			case <-started:
			case <-time.After(10 * time.Second):
				t.Fatal("request did not reach delay gate")
			}
			if order == "filter-first" {
				more()
			} else {
				filter()
			}
			// Let the competing request dispatch before releasing the held response.
			b.evaluate(
				t,
				`new Promise(resolve=>setTimeout(()=>resolve(true),500))`,
			)
			unblock()
			b.wait(
				t,
				`new URL(location.href).searchParams.get('q') === 'no-match-race' && !document.querySelector('.htmx-request') && document.querySelector('#deployments-content').textContent.includes('No deployments match') && !document.querySelector('[data-deployment-id]')`,
			)
			b.screenshot(t, "catalog-race-"+order)
		})
	}
}
