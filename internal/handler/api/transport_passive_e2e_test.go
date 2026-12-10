//go:build e2e && transportsecurity

package api_test

import (
	"encoding/json"
	"mime"
	"net/http"
	"os"
	"slices"
	"testing"
)

type transportPassiveRoute struct {
	Method       string   `json:"method"`
	Path         string   `json:"path"`
	Auth         string   `json:"auth"`
	Role         string   `json:"role"`
	FailedChecks []string `json:"failed_checks"`
}

func transportPassiveFailures(header http.Header, media string) []string {
	required := [...]struct {
		name  string
		value string
	}{
		{"Strict-Transport-Security", "max-age=86400"},
		{"X-Content-Type-Options", "nosniff"},
		{"X-Frame-Options", "SAMEORIGIN"},
		{"Content-Security-Policy", "frame-ancestors 'self'"},
	}
	failures := []string{}
	for _, rule := range required {
		values := header.Values(rule.name)
		if len(values) != 1 || values[0] != rule.value {
			failures = append(failures, rule.name)
		}
	}
	contentType, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil || contentType != media ||
		len(header.Values("Content-Type")) != 1 {
		failures = append(failures, "Content-Type")
	}
	return failures
}

func verifyTransportPassiveRoutes(
	t *testing.T, web, api *http.Response,
) {
	t.Helper()
	routes := []transportPassiveRoute{
		{
			Method: "GET", Path: "/", Auth: "session", Role: "admin",
			FailedChecks: transportPassiveFailures(web.Header, "text/html"),
		},
		{
			Method: "GET", Path: "/api/v1/users/me", Auth: "bearer", Role: "admin",
			FailedChecks: transportPassiveFailures(
				api.Header,
				"application/json",
			),
		},
	}
	if path := os.Getenv("HTTPS_SECURITY_PASSIVE_REPORT"); path != "" {
		data, err := json.MarshalIndent(routes, "", "  ")
		if err != nil || os.WriteFile(path, data, 0o600) != nil {
			t.Fatal("could not write passive transport evidence")
		}
	}
	for _, route := range routes {
		if len(route.FailedChecks) > 0 {
			t.Errorf(
				"%s failed passive checks: %v",
				route.Path,
				route.FailedChecks,
			)
		}
	}
}

func TestTransportPassiveHeaderDetection(t *testing.T) {
	healthy := http.Header{}
	healthy.Set("Strict-Transport-Security", "max-age=86400")
	healthy.Set("X-Content-Type-Options", "nosniff")
	healthy.Set("X-Frame-Options", "SAMEORIGIN")
	healthy.Set("Content-Security-Policy", "frame-ancestors 'self'")
	healthy.Set("Content-Type", "text/html; charset=utf-8")
	violations := transportPassiveFailures(healthy, "text/html")
	if len(violations) > 0 {
		t.Fatalf("healthy response failed passive checks: %v", violations)
	}
	for _, name := range []string{"Strict-Transport-Security",
		"X-Content-Type-Options", "X-Frame-Options",
		"Content-Security-Policy", "Content-Type"} {
		missing := healthy.Clone()
		missing.Del(name)
		violations := transportPassiveFailures(missing, "text/html")
		if !slices.Equal(violations, []string{name}) {
			t.Errorf("missing %s produced check IDs %v", name, violations)
		}
	}
	conflict := healthy.Clone()
	conflict.Add("X-Frame-Options", "DENY")
	violations = transportPassiveFailures(conflict, "text/html")
	if !slices.Equal(violations, []string{"X-Frame-Options"}) {
		t.Fatalf(
			"conflicting headers produced unexpected check IDs: %v",
			violations,
		)
	}
	violations = transportPassiveFailures(healthy, "application/json")
	if !slices.Equal(violations, []string{"Content-Type"}) {
		t.Fatalf("wrong content type produced check IDs: %v", violations)
	}
}
