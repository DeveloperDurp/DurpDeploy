//go:build e2e

package api_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/config"
)

func TestBoundedRequestRecoveryAPIWebE2E(t *testing.T) {
	f := newConfiguredBodyFixture(t, config.Defaults().Limits.HTTP)
	f.omitFailurePayloads = true
	before, beforeAudit := proxyBodyState(t, f)
	f.api(t, "POST", "/api/v1/projects", []string{"invalid"}, 400)
	assertSlowLintRequestRejected(t, f)
	if after, afterAudit := proxyBodyState(t, f); before != after ||
		beforeAudit != afterAudit {
		t.Fatal("invalid or incomplete requests changed project or audit state")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := requestResilienceHealth(ctx, f.client, f.baseURL); err != nil {
		t.Fatal(err)
	}
	f.api(
		t,
		"POST",
		"/api/v1/projects",
		map[string]string{"name": "request-recovery"},
		201,
	)
}

func assertSlowLintRequestRejected(t *testing.T, f *artifactE2E) {
	t.Helper()
	fixture := httptest.NewUnstartedServer(f.server.Config.Handler)
	fixture.Config.ReadTimeout = 250 * time.Millisecond
	fixture.Config.WriteTimeout = 2 * time.Second
	fixture.Start()
	t.Cleanup(fixture.Close)
	conn, err := net.DialTimeout(
		"tcp",
		fixture.Listener.Addr().String(),
		time.Second,
	)
	if err != nil {
		t.Fatal("could not connect to the owned deadline fixture")
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal("could not set the fixture transport deadline")
	}
	// Submit one incomplete JSON body to the fixture's real authenticated route.
	if _, err := fmt.Fprintf(conn, "POST /api/v1/lint HTTP/1.1\r\nHost: localhost\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: 16\r\n\r\n{", f.token); err != nil {
		t.Fatal("could not submit the deadline fixture request")
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal("deadline fixture did not return a response")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusRequestTimeout ||
		!strings.HasPrefix(
			response.Header.Get("Content-Type"),
			"application/json",
		) {
		t.Fatalf("deadline fixture status=%d", response.StatusCode)
	}
	if _, err := io.Copy(io.Discard, io.LimitReader(response.Body, 4096)); err != nil {
		t.Fatal("could not finish reading the deadline response")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := requestResilienceHealth(ctx, fixture.Client(), fixture.URL); err != nil {
		t.Fatal("deadline fixture did not recover after the rejected request")
	}
}
