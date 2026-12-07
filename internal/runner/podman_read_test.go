package runner

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNativePodmanProbeRequiresSupportedLibpodVersion(t *testing.T) {
	for _, test := range []struct {
		name, version string
		supported     bool
	}{
		{"supported Podman", "5.8.0", true},
		{"older Podman", "4.9.1", false},
		{"missing Podman header", "", false},
		{"invalid version", "unstable.0.0", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			endpoint := serveTestPodmanSocket(t, http.HandlerFunc(func(
				w http.ResponseWriter, r *http.Request,
			) {
				assert.Equal(t, http.MethodHead, r.Method)
				assert.Equal(t, "/_ping", r.URL.Path)
				w.Header().Set("Libpod-API-Version", test.version)
				w.WriteHeader(http.StatusOK)
			}))
			require.Equal(
				t,
				test.supported,
				supportsNativePodmanAPI(endpoint.podmanAPI),
			)
		})
	}
}

func TestNativePodmanProbeDoesNotFollowRedirects(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("HEAD /_ping", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/replacement", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("HEAD /replacement", func(
		w http.ResponseWriter, _ *http.Request,
	) {
		t.Error("runtime client followed a redirect")
		w.Header().Set("Libpod-API-Version", "5.8.0")
		w.WriteHeader(http.StatusOK)
	})
	endpoint := serveTestPodmanSocket(t, mux)
	require.False(t, supportsNativePodmanAPI(endpoint.podmanAPI))
}
