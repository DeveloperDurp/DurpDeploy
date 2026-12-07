package runner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testPodmanVolumeCLI(t *testing.T, script string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "podman")
	require.NoError(
		t,
		os.WriteFile(binary, []byte("#!/bin/sh\n"+script), 0o700),
	)
	return binary
}

func TestClaimedPodmanVolumeCLIRequiresExactReceipt(t *testing.T) {
	tests := []struct {
		name, inspection, inspectCode, existsCode string
		exists, fails                             bool
	}{
		{"owned volume", `[{"Name":"stage"}]`, "0", "64", true, false},
		{"different volume", `[{"Name":"other"}]`, "0", "64", false, true},
		{"missing volume", "", "125", "1", false, false},
		{"runtime error", "", "125", "125", false, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("PODMAN_VOLUME_INSPECTION", test.inspection)
			t.Setenv("PODMAN_VOLUME_INSPECT_CODE", test.inspectCode)
			t.Setenv("PODMAN_VOLUME_EXISTS_CODE", test.existsCode)
			endpoint := containerEndpoint{
				kind: "podman",
				binary: testPodmanVolumeCLI(t, `
case "$1:$2:$3" in
volume:inspect:stage)
    printf '%s\n' "$PODMAN_VOLUME_INSPECTION"
    exit "$PODMAN_VOLUME_INSPECT_CODE";;
volume:exists:stage)
    exit "$PODMAN_VOLUME_EXISTS_CODE";;
esac
exit 64
`),
			}
			volume, exists, err := endpoint.inspectClaimedVolume(
				t.Context(),
				"stage",
			)
			require.Equal(
				t,
				test.fails,
				err != nil,
				"inspection error: %v",
				err,
			)
			require.Equal(t, test.exists, exists)
			if exists {
				require.Equal(t, "stage", volume.Name)
			}
		})
	}
}

func TestNativePodmanVolumeRemovesOwnedStageWithoutForce(t *testing.T) {
	var inspected, removed atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v5.0.0/libpod/volumes/stage/json", func(
		w http.ResponseWriter, _ *http.Request,
	) {
		inspected.Store(true)
		_, _ = io.WriteString(w, ownedTestPodmanVolume)
	})
	mux.HandleFunc("DELETE /v5.0.0/libpod/volumes/stage", func(
		w http.ResponseWriter, r *http.Request,
	) {
		assert.True(t, inspected.Load(), "cleanup checked the stage labels")
		assert.Empty(
			t,
			r.URL.RawQuery,
			"cleanup must allow in-use volumes to remain",
		)
		removed.Store(true)
		w.WriteHeader(http.StatusNoContent)
	})
	endpoint := serveTestPodmanSocket(t, mux)
	require.NoError(t, endpoint.removeStageVolume(t.Context(), "stage"))
	require.True(t, removed.Load())
}

const ownedTestPodmanVolume = `{"Name":"stage","Labels":{"io.durpdeploy.artifact":"true","io.durpdeploy.namespace":"podman:test"}}`

func TestNativePodmanVolumeChecksPresenceAfterFallbackError(t *testing.T) {
	for _, test := range []struct {
		name        string
		disappeared bool
	}{
		{"removed despite lost receipt", true},
		{"still present", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var inspections atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("GET /v5.0.0/libpod/volumes/stage/json", func(
				w http.ResponseWriter, _ *http.Request,
			) {
				if inspections.Add(1) == 2 && test.disappeared {
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w,
						`{"response":404,"cause":"no such volume"}`,
					)
					return
				}
				_, _ = io.WriteString(w, ownedTestPodmanVolume)
			})
			mux.HandleFunc("DELETE /v5.0.0/libpod/volumes/stage", func(
				w http.ResponseWriter, r *http.Request,
			) {
				assert.Empty(t, r.URL.RawQuery)
				w.WriteHeader(http.StatusConflict)
			})
			endpoint := serveTestPodmanSocket(t, mux)
			trace := filepath.Join(t.TempDir(), "trace")
			t.Setenv("PODMAN_VOLUME_TRACE", trace)
			endpoint.binary = testPodmanVolumeCLI(t, `
printf '%s\n' "$@" > "$PODMAN_VOLUME_TRACE"
echo 'volume remove failed' >&2
exit 125
`)
			err := endpoint.removeStageVolume(t.Context(), "stage")
			require.Equal(
				t,
				test.disappeared,
				err == nil,
				"cleanup error: %v",
				err,
			)
			require.EqualValues(t, 2, inspections.Load())
			args, err := os.ReadFile(trace)
			require.NoError(t, err)
			require.Equal(
				t,
				"--remote\n--url="+endpoint.url+"\nvolume\nrm\nstage\n",
				string(args),
			)
		})
	}
}

func TestNativePodmanWorkloadInitRequiresAcknowledgment(t *testing.T) {
	for _, test := range []struct {
		name string
		code int
	}{
		{"confirmed", http.StatusNoContent},
		{"rejected", http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("POST /v5.0.0/libpod/containers/attempt/init", func(
				w http.ResponseWriter, _ *http.Request,
			) {
				w.WriteHeader(test.code)
			})
			endpoint := serveTestPodmanSocket(t, mux)
			err := endpoint.initWorkload(t.Context(), "attempt")
			require.Equal(t, test.code == http.StatusNoContent, err == nil,
				"workload initialization error: %v", err)
		})
	}
}

func TestNativePodmanStageRequiresMatchingCreateReceipt(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		status  int
		handled bool
		reject  bool
	}{
		{"confirmed", http.StatusCreated, true, false},
		{"wrong limits", http.StatusCreated, true, true},
		{"unverified not found", http.StatusNotFound, true, true},
		{"upstream error", http.StatusInternalServerError, true, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "podman.sock")
			socket, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			endpoint := containerEndpoint{
				kind: "podman", namespace: "test",
				podmanAPI: newPodmanAPIClient(path),
			}
			server := &http.Server{
				Handler: http.HandlerFunc(
					func(w http.ResponseWriter, r *http.Request) {
						if r.Method != http.MethodPost ||
							r.URL.Path != "/v5.0.0/libpod/volumes/create" {
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						var volume podmanVolume
						if err := json.NewDecoder(r.Body).
							Decode(&volume); err != nil {
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						if scenario.name == "wrong limits" {
							volume.Options["o"] = "size=1"
						}
						w.WriteHeader(scenario.status)
						_ = json.NewEncoder(w).Encode(volume)
					},
				),
			}
			go func() { _ = server.Serve(socket) }()
			t.Cleanup(func() { _ = server.Close() })
			handled, err := endpoint.createPodmanStage(
				t.Context(), "owned-volume", "size=4096,nr_inodes=32",
			)
			if handled != scenario.handled || (err != nil) != scenario.reject {
				t.Fatalf("handled=%t, create error=%v", handled, err)
			}
		})
	}
}

func TestNativePodmanStageDialFailureDoesNotSubmitCreate(t *testing.T) {
	endpoint := containerEndpoint{
		kind: "podman", namespace: "test",
		podmanAPI: newPodmanAPIClient(
			filepath.Join(t.TempDir(), "missing.sock"),
		),
	}
	handled, err := endpoint.createPodmanStage(
		t.Context(),
		"owned-volume",
		"size=4096",
	)
	if handled || err == nil {
		t.Fatalf("missing socket handled=%t, err=%v", handled, err)
	}
}

func TestKeeperStageUsesRuntimeClientWithoutNativeCreateIntent(t *testing.T) {
	runner, repo, _ := podmanFixture(t, "")
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, req *http.Request) {
			t.Errorf("keeper setup submitted native create: %s", req.URL)
			w.WriteHeader(http.StatusInternalServerError)
		},
	))
	t.Cleanup(server.Close)
	runner.engine.podmanAPI = &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(
				ctx, "tcp", server.Listener.Addr().String(),
			)
		},
	}}
	deployment := stagingDeployment(t, repo)
	stage, err := runner.createStage(
		t.Context(), deployment.ID, deploymentStageMount, true,
	)
	if err != nil || stage.keeper == "" {
		t.Fatalf("keeper staging failed: %+v (%v)", stage, err)
	}
}

func TestLivePodmanVolumeCleanupRejectsForeignOwner(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "podman.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(
		func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodGet {
				t.Errorf(
					"cleanup attempted to remove foreign volume: %s",
					req.Method,
				)
				w.WriteHeader(http.StatusNoContent)
				return
			}
			_ = json.NewEncoder(w).Encode(podmanVolume{
				Name: "stage",
				Labels: map[string]string{
					"io.durpdeploy.namespace": "podman:other",
					"io.durpdeploy.artifact":  "true",
				},
			})
		},
	)}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	endpoint := containerEndpoint{
		kind: "podman", namespace: "owned", url: "unix://" + socketPath,
		podmanAPI: newPodmanAPIClient(socketPath),
	}
	if err := endpoint.removeStageVolume(t.Context(), "stage"); err == nil {
		t.Fatal("cleanup accepted a foreign staging volume")
	}
}

func TestNativeVolumeRejectionNeedsExactSettlement(t *testing.T) {
	for _, scenario := range []struct {
		name, response, inspection string
		code                       int
		handled, rejected          bool
	}{
		{"rejected and absent", `{"response":500,"cause":"driver","message":"volume rejected"}`,
			`{"response":404,"cause":"no such volume","message":"no such volume"}`, 404, false, true},
		{"rejected after partial creation", `{"response":500,"cause":"driver","message":"volume rejected"}`,
			`{"Name":"owned","Labels":{"io.durpdeploy.artifact":"true","io.durpdeploy.namespace":"podman:test"}}`, 200, true, true},
		{"lost response", `{"response":500`, `{"response":404,"cause":"no such volume"}`, 404, true, false},
		{"unknown absence", `{"response":500,"cause":"driver","message":"volume rejected"}`,
			`{}`, 404, true, false},
		{"foreign owner", `{"response":500,"cause":"driver","message":"volume rejected"}`,
			`{"Name":"owned","Labels":{"io.durpdeploy.namespace":"other"}}`, 200, true, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			srv := httptest.NewServer(
				http.HandlerFunc(
					func(w http.ResponseWriter, req *http.Request) {
						switch req.Method + " " + req.URL.Path {
						case "POST /v5.0.0/libpod/volumes/create":
							w.WriteHeader(500)
							_, _ = io.WriteString(w, scenario.response)
						case "GET /v5.0.0/libpod/volumes/owned/json":
							w.WriteHeader(scenario.code)
							_, _ = io.WriteString(w, scenario.inspection)
						default:
							t.Errorf("unexpected request %s", req.URL)
						}
					},
				),
			)
			t.Cleanup(srv.Close)
			p := containerEndpoint{
				kind:      "podman",
				namespace: "test",
				podmanAPI: &http.Client{
					Transport: &http.Transport{
						DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
							return (&net.Dialer{}).DialContext(
								ctx,
								"tcp",
								srv.Listener.Addr().String(),
							)
						},
					},
				},
			}
			handled, err := p.createPodmanStage(t.Context(), "owned", "test")
			if err == nil || handled != scenario.handled ||
				errors.Is(err, errRejectedVolumeCreate) != scenario.rejected {
				t.Fatalf("handled=%v error=%v", handled, err)
			}
		})
	}
}

func TestSocketAttemptRequiresTerminalExitReceipt(t *testing.T) {
	for _, scenario := range []struct {
		state    string
		wait     string
		succeeds bool
	}{
		{`{"Status":"exited","ExitCode":0}`, "", true},
		{`{"Status":"stopped","ExitCode":0}`, "", true},
		{`{"Status":"exited","ExitCode":17}`, "", false},
		{`{"Status":"exited"}`, "", false},
		{`{"Status":"running","ExitCode":0}`, "", false},
		{`{"Status":"running","ExitCode":0}`, "17", false},
		{`{"Status":"stopping"}`, "null", false},
		{`{"Status":"stopping"}`, "0", true},
	} {
		t.Run(scenario.state, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "podman.sock")
			listener, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			srv := &http.Server{
				Handler: http.HandlerFunc(
					func(w http.ResponseWriter, r *http.Request) {
						if r.Method == http.MethodPost && scenario.wait != "" &&
							r.URL.Path == "/v5.0.0/libpod/containers/attempt/wait" {
							_, _ = w.Write([]byte(scenario.wait))
							return
						}
						if r.Method != http.MethodGet ||
							r.URL.Path != "/v5.0.0/libpod/containers/attempt/json" {
							w.WriteHeader(http.StatusNotFound)
							return
						}
						_, _ = w.Write(
							[]byte(`{"State":` + scenario.state + `}`),
						)
					},
				),
			}
			go func() { _ = srv.Serve(listener) }()
			t.Cleanup(func() { _ = srv.Close() })
			endpoint := containerEndpoint{podmanAPI: newPodmanAPIClient(path)}
			if err := endpoint.checkPodmanExit(
				t.Context(),
				"attempt",
			); (err == nil) != scenario.succeeds {
				t.Fatalf("unexpected exit receipt result: %v", err)
			}
		})
	}
}
