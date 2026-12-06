package argocd

import (
	"errors"
	"io"
	"net/http"
	"testing"
)

func TestCheckAuthentication(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"authenticated", 200, `{"loggedIn":true,"username":"service"}`, nil},
		{"signed out", 200, `{"loggedIn":false}`, ErrAuthentication},
		{"forbidden", 403, "upstream detail", ErrAuthentication},
		{"endpoint missing", 404, "upstream detail", ErrUnavailable},
		{"invalid response", 200, "<html>not an API</html>", ErrUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, config := fixtureClient(
				t,
				func(w http.ResponseWriter, r *http.Request) {
					bearer := r.Header.Get("Authorization")
					if r.Method != http.MethodGet ||
						r.URL.Path != "/argocd/api/v1/session/userinfo" ||
						bearer != "Bearer private-token" {
						t.Error(
							"userinfo request lost its method, prefix, or credential",
						)
					}
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				},
			)
			client.config.URL = config.URL + "/argocd"
			err := client.CheckAuthentication(t.Context())
			if !errors.Is(err, tc.want) {
				t.Errorf("authentication result = %v, want %v", err, tc.want)
			}
		})
	}
}
