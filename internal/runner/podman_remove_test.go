package runner

import (
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestPodmanRemoveRequiresExactRuntimeResponse(t *testing.T) {
	id := strings.Repeat("a", 64)
	for _, test := range []struct {
		name, body string
		status     int
		confirmed  bool
	}{
		{"removed", fmt.Sprintf(`[{"Id":%q}]`, id), 200, true},
		{"runtime absence", `{"response":404,"cause":"no such container"}`, 404, true},
		{"unknown route", "404 page not found", 404, false},
		{"empty report", "[]", 200, false},
		{"bad id", `[{"Id":"bad"}]`, 200, false},
		{"reported error", fmt.Sprintf(`[{"Id":%q,"Err":{}}]`, id), 200, false},
		{"unavailable", "{}", 503, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "podman.sock")
			listener, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			server := &http.Server{Handler: http.HandlerFunc(
				func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodDelete ||
						r.URL.Path != "/v5.0.0/libpod/containers/owned" ||
						r.URL.RawQuery != "force=true&timeout=0" {
						http.NotFound(w, r)
						return
					}
					w.WriteHeader(test.status)
					_, _ = w.Write([]byte(test.body))
				},
			)}
			go func() { _ = server.Serve(listener) }()
			t.Cleanup(func() { _ = server.Close() })
			p := containerEndpoint{podmanAPI: newPodmanAPIClient(path)}
			if got := p.removePodmanContainer(t.Context(), "owned"); got != test.confirmed {
				t.Fatalf("confirmed %t, want %t", got, test.confirmed)
			}
		})
	}
}
