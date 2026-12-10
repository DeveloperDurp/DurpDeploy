//go:build e2e && transportsecurity

package api_test

import (
	"encoding/json"
	"mime"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

const transportZapOrigin = "https://durpdeploy-fixture.invalid"

func writeTransportZapHAR(
	t *testing.T, path string, login, page, identity *http.Response,
) {
	t.Helper()
	control := &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type":              {"text/html"},
			"Strict-Transport-Security": {"max-age=86400"},
			"X-Frame-Options":           {"SAMEORIGIN"},
			"Set-Cookie":                {"session=fixture; Path=/"},
		},
	}
	archive := map[string]any{"log": map[string]any{
		"version": "1.2",
		"creator": map[string]string{"name": "DurpDeploy", "version": "1"},
		"entries": []map[string]any{
			transportZapEntry(t, "POST", "/login", login),
			transportZapEntry(t, "GET", "/", page),
			transportZapEntry(t, "GET", "/api/v1/users/me", identity),
			transportZapEntry(t, "GET", "/detection-fixture", control),
		},
	}}
	data, err := json.Marshal(archive)
	if err != nil || os.WriteFile(path, data, 0o600) != nil {
		t.Fatal("could not write private ZAP input")
	}
}

func transportZapEntry(
	t *testing.T, method, path string, response *http.Response,
) map[string]any {
	t.Helper()
	names := []string{
		"Content-Type", "Strict-Transport-Security", "Content-Security-Policy",
		"X-Content-Type-Options", "X-Frame-Options", "Server", "X-Powered-By",
	}
	headers := []map[string]string{}
	for _, name := range names {
		for _, value := range response.Header.Values(name) {
			if len(value) > 4096 || len(headers) >= 16 {
				t.Fatal("ZAP header input exceeds the fixture limit")
			}
			headers = append(headers, map[string]string{
				"name": name, "value": value,
			})
		}
	}
	for _, cookie := range response.Cookies() {
		if cookie.Name == "session" {
			// Preserve only flags relevant to the selected passive rules.
			sanitized := (&http.Cookie{
				Name: "session", Value: "fixture", Path: "/",
				Secure: cookie.Secure, HttpOnly: cookie.HttpOnly,
				SameSite: cookie.SameSite,
			}).String()
			headers = append(headers, map[string]string{
				"name": "Set-Cookie", "value": sanitized,
			})
			break
		}
	}
	media, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if media == "" {
		media = "application/octet-stream"
	}
	body := ""
	switch media {
	case "text/html":
		body = "<!doctype html><title>Fixture</title>"
	case "application/json":
		body = "{}"
	}
	empty := []any{}
	return map[string]any{
		"startedDateTime": time.Now().UTC().Format(time.RFC3339Nano),
		"time":            0,
		"request": map[string]any{
			"method": method, "url": transportZapOrigin + path,
			"httpVersion": "HTTP/1.1", "headers": empty,
			"cookies": empty, "queryString": empty,
			"headersSize": -1, "bodySize": 0,
		},
		"response": map[string]any{
			"status":      response.StatusCode,
			"statusText":  http.StatusText(response.StatusCode),
			"httpVersion": "HTTP/1.1", "headers": headers, "cookies": empty,
			"content": map[string]any{
				"size": len(body), "mimeType": media, "text": body,
			},
			"redirectURL": "", "headersSize": -1, "bodySize": len(body),
		},
		"cache":   map[string]any{},
		"timings": map[string]int{"send": 0, "wait": 0, "receive": 0},
	}
}

func TestTransportZapRedactsCredentials(t *testing.T) {
	res := &http.Response{
		StatusCode: http.StatusSeeOther,
		Header:     http.Header{},
	}
	res.Header.Set(
		"Set-Cookie",
		"session=private-sentinel; Secure; HttpOnly; SameSite=Lax",
	)
	res.Header.Set("Location", "/?private-sentinel")
	res.Header.Set("Authorization", "Bearer private-sentinel")
	data, err := json.Marshal(transportZapEntry(t, "POST", "/login", res))
	if err != nil || strings.Contains(string(data), "private-sentinel") {
		t.Fatal("ZAP input contained a fixture credential")
	}
	const fixtureCookie = "session=fixture; Path=/; HttpOnly; Secure; SameSite=Lax"
	if !strings.Contains(string(data), fixtureCookie) {
		t.Fatal("ZAP input lost session cookie flags")
	}
}
