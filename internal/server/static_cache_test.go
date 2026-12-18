package server

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"durpdeploy/static"
)

func TestStaticAssetCachingHTTP(t *testing.T) {
	// Given the real router and its embedded production bundles.
	h := newOIDCRouterHarness(t)
	s := httptest.NewServer(
		NewRouter(h.repo, h.runner, h.parser, h.authHandler),
	)
	defer s.Close()
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	for _, path := range []string{
		"/static/", "/static/css", "/static/css/",
		"/static/swagger-ui", "/static/swagger-ui/",
	} {
		response, err := client.Get(s.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("directory %s: status=%d", path, response.StatusCode)
		}
	}
	for _, name := range []string{
		"css/tailwind.min.css",
		"js/app.bundle.js",
		"icons/agent-mark.png",
		"icons/brand-mark.png",
		"icons/mascot-deploying.png",
		"icons/mascot-hero.png",
		"icons/mascot-locked.png",
		"icons/mascot-offline.png",
		"icons/mascot-rollback.png",
		"icons/mascot-sleeping.png",
		"icons/favicon.ico",
	} {
		t.Run(name, func(t *testing.T) {
			assertStaticAssetCaching(t, s.URL, name)
		})
	}
	faviconResp, err := client.Get(s.URL + "/favicon.ico")
	if err != nil {
		t.Fatal(err)
	}
	faviconResp.Body.Close()
	if faviconResp.StatusCode != http.StatusPermanentRedirect ||
		faviconResp.Header.Get("Location") != "/static/icons/favicon.ico" {
		t.Fatalf(
			"favicon redirect status=%d location=%q",
			faviconResp.StatusCode,
			faviconResp.Header.Get("Location"),
		)
	}
	response, err := http.Get(s.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if strings.Contains(response.Header.Get("Cache-Control"), "immutable") {
		t.Fatal("HTML inherited asset caching")
	}
}

func assertStaticAssetCaching(t *testing.T, serverURL, name string) {
	t.Helper()
	// When a client fetches the versioned asset.
	path := static.URL(name)
	response, err := http.Get(serverURL + path)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	// Then its identity follows its content and it is safe to cache.
	parsed, err := url.Parse(path)
	if err != nil {
		t.Fatal(err)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(body))
	if response.StatusCode != 200 || parsed.Query().Get("v") != hash ||
		response.Header.Get(
			"Cache-Control",
		) != "public, max-age=31536000, immutable" ||
		response.Header.Get("ETag") != `"`+hash+`"` {
		t.Fatalf(
			"asset status=%d headers=%v",
			response.StatusCode,
			response.Header,
		)
	}
	request, err := http.NewRequest("GET", serverURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("If-None-Match", response.Header.Get("ETag"))
	conditional, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	conditional.Body.Close()
	if conditional.StatusCode != 304 {
		t.Fatalf("conditional=%d", conditional.StatusCode)
	}
	for _, test := range []struct {
		path   string
		status int
		cache  string
	}{
		{"/static/" + name, 200, "no-cache"},
		{"/static/" + name + "?v=old-build", 404, "no-store"},
	} {
		response, err := http.Get(serverURL + test.path)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != test.status ||
			response.Header.Get("Cache-Control") != test.cache {
			t.Fatalf(
				"%s status=%d cache=%s",
				test.path,
				response.StatusCode,
				response.Header.Get("Cache-Control"),
			)
		}
	}
}
