package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testPodmanAttachTimeout = 5 * time.Second

func serveTestPodmanSocket(
	t *testing.T,
	handler http.Handler,
) containerEndpoint {
	t.Helper()
	path := filepath.Join(t.TempDir(), "podman.sock")
	listener, err := net.Listen("unix", path)
	require.NoError(t, err)
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { assert.NoError(t, server.Close()) })
	return containerEndpoint{
		kind: "podman", namespace: "test", url: "unix://" + path,
		podmanAPI: newPodmanAPIClient(path),
	}
}

func serveTestPodmanAttach(
	t *testing.T, w http.ResponseWriter, r *http.Request,
	attached func(*net.UnixConn, *bufio.ReadWriter),
) {
	t.Helper()
	assert.Equal(t, "Upgrade", r.Header.Get("Connection"))
	assert.Equal(t, "tcp", r.Header.Get("Upgrade"))
	for _, flag := range []string{"stream", "stdin", "stdout", "stderr"} {
		assert.Equal(t, "true", r.URL.Query().Get(flag), flag)
	}
	assert.True(t, r.URL.Query().Has("detachKeys"))
	assert.Empty(t, r.URL.Query().Get("detachKeys"))
	conn, stream, err := http.NewResponseController(w).Hijack()
	if !assert.NoError(t, err) {
		return
	}
	defer func() { _ = conn.Close() }()
	socket, ok := conn.(*net.UnixConn)
	if !assert.True(t, ok, "attach used a Unix socket") {
		return
	}
	if !assert.NoError(
		t,
		socket.SetDeadline(time.Now().Add(testPodmanAttachTimeout)),
	) {
		return
	}
	_, err = stream.WriteString(
		"HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n",
	)
	if !assert.NoError(t, err) || !assert.NoError(t, stream.Flush()) {
		return
	}
	attached(socket, stream)
}

func TestNativePodmanAttachSendsScriptAndReadsBothStreams(t *testing.T) {
	const script = "printf 'normal output\\n'\n"
	ctx, cancel := context.WithTimeout(t.Context(), testPodmanAttachTimeout)
	defer cancel()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v5.0.0/libpod/containers/attempt/attach", func(
		w http.ResponseWriter, r *http.Request,
	) {
		serveTestPodmanAttach(
			t,
			w,
			r,
			func(_ *net.UnixConn, stream *bufio.ReadWriter) {
				input, err := io.ReadAll(stream)
				assert.NoError(t, err)
				assert.Equal(t, script, string(input))
				_, err = stream.Write(podmanTestFrame(1, "normal output\n"))
				assert.NoError(t, err)
				_, err = stream.Write(podmanTestFrame(2, "diagnostic\n"))
				assert.NoError(t, err)
				assert.NoError(t, stream.Flush())
			},
		)
	})
	mux.HandleFunc("POST /v5.0.0/libpod/containers/attempt/start", func(
		w http.ResponseWriter, _ *http.Request,
	) {
		w.WriteHeader(http.StatusNoContent)
	})
	endpoint := serveTestPodmanSocket(t, mux)
	var output bytes.Buffer
	require.NoError(t, endpoint.startAttached(ctx, "attempt", script, &output))
	require.Equal(t, "normal output\ndiagnostic\n", output.String())
}

func TestNativePodmanAttachStopsOnRejectedStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), testPodmanAttachTimeout)
	defer cancel()
	input := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v5.0.0/libpod/containers/attempt/attach", func(
		w http.ResponseWriter, r *http.Request,
	) {
		serveTestPodmanAttach(
			t,
			w,
			r,
			func(_ *net.UnixConn, stream *bufio.ReadWriter) {
				body, err := io.ReadAll(stream)
				assert.NoError(t, err)
				input <- string(body)
			},
		)
	})
	mux.HandleFunc("POST /v5.0.0/libpod/containers/attempt/start", func(
		w http.ResponseWriter, _ *http.Request,
	) {
		w.WriteHeader(http.StatusConflict)
	})
	endpoint := serveTestPodmanSocket(t, mux)
	err := endpoint.startAttached(ctx, "attempt", "echo ready\n", io.Discard)
	require.ErrorContains(t, err, "cannot confirm Podman workload start")
	select {
	case body := <-input:
		require.Empty(t, body, "a rejected start must keep the script unsent")
	case <-ctx.Done():
		t.Fatal("attach stream remained open after start was rejected")
	}
}

func TestNativePodmanAttachRequiresProtocolUpgrade(t *testing.T) {
	endpoint := serveTestPodmanSocket(t, http.HandlerFunc(func(
		w http.ResponseWriter, r *http.Request,
	) {
		assert.Equal(t, "/v5.0.0/libpod/containers/attempt/attach", r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	ctx, cancel := context.WithTimeout(t.Context(), testPodmanAttachTimeout)
	defer cancel()
	err := endpoint.startAttached(ctx, "attempt", "echo ready\n", io.Discard)
	require.ErrorContains(t, err, "cannot establish Podman workload stream")
}

func TestNativePodmanAttachAllowsWorkloadToExitBeforeReadingScript(
	t *testing.T,
) {
	ctx, cancel := context.WithTimeout(t.Context(), testPodmanAttachTimeout)
	defer cancel()
	started := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v5.0.0/libpod/containers/attempt/attach", func(
		w http.ResponseWriter, r *http.Request,
	) {
		serveTestPodmanAttach(
			t,
			w,
			r,
			func(conn *net.UnixConn, _ *bufio.ReadWriter) {
				select {
				case <-started:
					// End output while the input remains unread.
					assert.NoError(t, conn.CloseWrite())
					<-ctx.Done()
				case <-ctx.Done():
				}
			},
		)
	})
	mux.HandleFunc("POST /v5.0.0/libpod/containers/attempt/start", func(
		w http.ResponseWriter, _ *http.Request,
	) {
		close(started)
		w.WriteHeader(http.StatusNoContent)
	})
	endpoint := serveTestPodmanSocket(t, mux)
	input := strings.Repeat("# unused script\n", 1<<16)
	require.NoError(
		t,
		endpoint.startAttached(ctx, "attempt", input, io.Discard),
	)
}

func TestNativePodmanAttachReportsUnavailableSocket(t *testing.T) {
	endpoint := containerEndpoint{
		podmanAPI: newPodmanAPIClient(
			filepath.Join(t.TempDir(), "missing.sock"),
		),
	}
	err := endpoint.startAttached(
		t.Context(), "attempt", "echo ready\n", io.Discard,
	)
	require.ErrorContains(t, err, "attach Podman workload")
}

func podmanTestFrame(stream byte, chunk string) []byte {
	frame := make([]byte, 8+len(chunk))
	frame[0] = stream
	binary.BigEndian.PutUint32(frame[4:], uint32(len(chunk)))
	copy(frame[8:], chunk)
	return frame
}

func TestPodmanFramesRejectTruncatedAndMalformedLogs(t *testing.T) {
	frame := podmanTestFrame(1, "tail")
	for _, raw := range [][]byte{frame[:3], frame[:len(frame)-1], podmanTestFrame(3, "daemon diagnostic"), {1, 1, 0, 0, 0, 0, 0, 0}} {
		if err := readPodmanOutput(
			bytes.NewReader(raw),
			io.Discard,
			io.Discard,
		); err == nil {
			t.Fatalf("corrupt frame accepted: %x", raw)
		}
	}
}

func TestPodmanLogFramesPreserveRedactionAcrossStreams(t *testing.T) {
	r, repo, _ := podmanFixture(t, "")
	writer := attemptLogWriter(t, r, repo, 51)
	writer.scrubber = NewScrubber([]string{"a-private-value"})
	var frames bytes.Buffer
	frames.Write(podmanTestFrame(1, "out a-private-"))
	frames.Write(podmanTestFrame(2, "value\nerr a-"))
	frames.Write(podmanTestFrame(1, "private-value\n"))
	if err := readPodmanOutput(&frames, writer, writer); err != nil {
		t.Fatal(err)
	}
	writer.Flush()
	logs, err := repo.Queries.ListDeploymentLogsByDeployment(t.Context(), 51)
	if err != nil || len(logs) != 2 {
		t.Fatalf("could not verify %d captured log rows: %v", len(logs), err)
	}
	for _, line := range logs {
		if strings.Contains(line.Line, "private") ||
			!strings.Contains(line.Line, "[REDACTED]") {
			t.Fatal("streamed output lost its redaction")
		}
	}
}
