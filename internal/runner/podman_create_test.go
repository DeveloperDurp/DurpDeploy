package runner

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestPodmanCreateProxyPreservesRouteOnConfiguredSocket(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "engine.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	const route = "/v5.0.0/libpod/images/docker.io%2Flibrary%2Falpine/json"
	const query = "reference=alpine%3Alatest&platform=linux%2Farm64"
	const payload = "{}"
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet:
				if r.Host != "runtime" || r.RequestURI != route+"?"+query {
					t.Errorf(
						"image lookup reached %q at %q",
						r.Host,
						r.RequestURI,
					)
				}
			case http.MethodPost:
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != payload ||
					r.Host != "runtime" ||
					r.Header.Get("Content-Type") != "application/json" ||
					r.ContentLength != int64(len(payload)) {
					t.Errorf(
						"create request changed during forwarding: %v",
						err,
					)
				}
			default:
				t.Errorf("unexpected method %s", r.Method)
			}
			w.WriteHeader(http.StatusCreated)
		}),
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	proxy := &podmanCreateExchange{
		ctx: t.Context(), transport: newPodmanAPIClient(socket).Transport,
	}
	lookup := httptest.NewRequest(http.MethodGet, route+"?"+query, nil)
	lookup.Host = "local-client"
	create := httptest.NewRequest(
		http.MethodPost,
		"/v5.0.0/libpod/containers/create",
		strings.NewReader(payload),
	)
	create.Header.Set("Content-Type", "application/json")
	for _, req := range []*http.Request{lookup, create} {
		out := httptest.NewRecorder()
		proxy.ServeHTTP(out, req)
		if out.Code != http.StatusCreated {
			t.Fatalf("forward %s: status %d", req.Method, out.Code)
		}
	}
	for _, tc := range []struct {
		request *http.Request
		status  int
	}{
		{
			request: httptest.NewRequest(http.MethodPost, create.URL.Path, nil),
			status:  http.StatusConflict,
		},
		{
			request: httptest.NewRequest(
				http.MethodDelete, "/v5.0.0/libpod/containers/other", nil,
			),
			status: http.StatusMethodNotAllowed,
		},
	} {
		out := httptest.NewRecorder()
		proxy.ServeHTTP(out, tc.request)
		if out.Code != tc.status {
			t.Fatalf("deny %s: status %d, want %d",
				tc.request.Method, out.Code, tc.status)
		}
	}
}

func TestPodmanCreateRequiresRequestAfterSuccessfulCLIExit(t *testing.T) {
	p := containerEndpoint{
		kind:   "podman",
		binary: "/bin/true",
		podmanAPI: newPodmanAPIClient(
			filepath.Join(t.TempDir(), "engine.sock"),
		),
	}
	uncertain, err := p.runSocketCreate(
		t.Context(), []string{"create"}, nil, io.Discard, io.Discard,
	)
	if uncertain || err == nil ||
		err.Error() != "container create was not submitted" {
		t.Fatalf(
			"expected a definitive unsent create, got %v, %v",
			uncertain,
			err,
		)
	}
}
