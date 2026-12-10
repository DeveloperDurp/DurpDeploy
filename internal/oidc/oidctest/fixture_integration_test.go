package oidctest_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"durpdeploy/internal/oidc/oidctest"
)

func TestFixtureAuthorizeRejectsInvalidRequest(t *testing.T) {
	tests := []struct {
		name         string
		redirectURL  string
		responseType string
	}{
		{
			name:         "unregistered redirect",
			redirectURL:  "https://unregistered.example/callback",
			responseType: "code",
		},
		{
			name:         "unexpected response type",
			redirectURL:  "https://deploy.example/login/oidc/callback",
			responseType: "token",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Given
			fixture := newFixture(t)
			values := url.Values{
				"client_id":             {fixture.ClientID()},
				"redirect_uri":          {test.redirectURL},
				"response_type":         {test.responseType},
				"scope":                 {"openid"},
				"state":                 {"fixture-state-123456"},
				"nonce":                 {"fixture-nonce-123456"},
				"code_challenge":        {"fixture-challenge"},
				"code_challenge_method": {"S256"},
			}
			client := *fixture.Client()
			client.CheckRedirect = func(
				_ *http.Request,
				_ []*http.Request,
			) error {
				return http.ErrUseLastResponse
			}

			// When
			response, err := client.Get(
				fixture.URL() + "/authorize?" + values.Encode(),
			)

			// Then
			if err != nil {
				t.Fatalf("GET authorize: %v", err)
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusBadRequest {
				t.Fatalf(
					"authorize status = %d, want %d",
					response.StatusCode,
					http.StatusBadRequest,
				)
			}
		})
	}
}

func newFixture(t *testing.T) *oidctest.Fixture {
	t.Helper()
	fixture, err := oidctest.New(oidctest.Options{
		Now: time.Date(2026, 8, 14, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("oidctest.New() error = %v", err)
	}
	t.Cleanup(fixture.Close)
	return fixture
}
