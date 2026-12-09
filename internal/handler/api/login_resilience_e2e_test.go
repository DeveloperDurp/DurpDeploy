package api_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"durpdeploy/internal/handler"
	"durpdeploy/internal/server"
	"github.com/robfig/cron/v3"
)

func TestBoundedConcurrentLoginResilienceAPIWebE2E(t *testing.T) {
	h := newAPIHarness(t)
	known := seedAPIUser(t, h.repo, "known@resilience.test", "viewer")
	control := seedAPIUser(t, h.repo, "control@resilience.test", "viewer")
	const attempts = 7
	emails := []string{known.Email, "unknown@resilience.test"}
	total := len(emails) * attempts
	router := server.NewRouter(h.repo, h.runner,
		cron.NewParser(cron.Minute|cron.Hour|cron.Dom|cron.Month|cron.Dow),
		handler.NewAuthHandler(h.repo))
	fixture, entered, release := newLoginResilienceFixture(t, router, total)
	client := *fixture.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	t.Cleanup(client.CloseIdleConnections)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	results := make(chan loginObservation, total)
	var clients sync.WaitGroup
	start := make(chan struct{})
	for _, email := range emails {
		for range attempts {
			clients.Go(func() {
				<-start
				results <- observeResilienceLogin(
					ctx, &client, fixture.URL, email, "incorrect",
				)
			})
		}
	}
	started := time.Now()
	close(start)
	for range total {
		select {
		case <-entered:
		case <-ctx.Done():
			clients.Wait()
			t.Fatal("login handlers did not start before the deadline")
		}
	}
	probeStarted := time.Now()
	healthErr := requestResilienceHealth(ctx, &client, fixture.URL)
	healthTime := time.Since(probeStarted)
	release()
	clients.Wait()
	close(results)
	if healthErr != nil {
		t.Fatal(healthErr)
	}

	throttled := assertThrottledLoginResults(t, results, emails)
	login := observeResilienceLogin(
		ctx, &client, fixture.URL, control.Email, "testpass",
	)
	if login.err != nil || login.status != http.StatusSeeOther ||
		!login.session {
		t.Fatalf("control login status=%d session=%t: %v",
			login.status, login.session, login.err)
	}
	if err := requestResilienceHealth(ctx, &client, fixture.URL); err != nil {
		t.Fatal(err)
	}
	t.Logf("login attempts=%d throttled=%d concurrent health=%s total=%s",
		total, throttled, healthTime, time.Since(started))
}

func newLoginResilienceFixture(
	t *testing.T, router http.Handler, total int,
) (*httptest.Server, <-chan struct{}, func()) {
	t.Helper()
	entered := make(chan struct{}, total)
	ready := make(chan struct{})
	release := sync.OnceFunc(func() { close(ready) })
	fixture := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/login":
				entered <- struct{}{}
				select {
				case <-ready:
				case <-r.Context().Done():
					return
				}
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/healthz":
				// Let the admitted batch start alongside the first probe.
				release()
			}
			router.ServeHTTP(w, r)
		}))
	t.Cleanup(fixture.Close)
	return fixture, entered, release
}

func assertThrottledLoginResults(
	t *testing.T, results <-chan loginObservation, emails []string,
) int {
	t.Helper()
	throttled := make(map[string]int, len(emails))
	for result := range results {
		if result.err != nil ||
			result.status != http.StatusUnprocessableEntity ||
			result.session {
			t.Fatalf(
				"invalid login status=%d session=%t: %v",
				result.status, result.session, result.err,
			)
		}
		switch result.retryAfter {
		case "900":
			throttled[result.email]++
		case "":
		default:
			t.Fatal("unexpected login retry window")
		}
	}
	total := 0
	for _, email := range emails {
		if throttled[email] != 2 {
			t.Fatalf("throttled requests=%d, want 2", throttled[email])
		}
		total += throttled[email]
	}
	return total
}

type loginObservation struct {
	email, retryAfter string
	status            int
	session           bool
	err               error
}

func observeResilienceLogin(
	ctx context.Context, client *http.Client, base, email, password string,
) loginObservation {
	result := loginObservation{email: email}
	form := url.Values{"email": {email}, "password": {password}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		base+"/login", strings.NewReader(form.Encode()))
	if err != nil {
		result.err = err
		return result
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(req)
	if err != nil {
		result.err = err
		return result
	}
	defer response.Body.Close()
	result.status = response.StatusCode
	result.retryAfter = response.Header.Get("Retry-After")
	for _, cookie := range response.Cookies() {
		if cookie.Name == "session" && cookie.Value != "" {
			result.session = true
		}
	}
	_, result.err = io.Copy(io.Discard, response.Body)
	return result
}

func requestResilienceHealth(
	ctx context.Context, client *http.Client, base string,
) error {
	req, err := http.NewRequestWithContext(
		ctx, http.MethodGet, base+"/api/v1/healthz", nil,
	)
	if err != nil {
		return err
	}
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected health response: %d", response.StatusCode)
	}
	_, err = io.Copy(io.Discard, response.Body)
	return err
}
