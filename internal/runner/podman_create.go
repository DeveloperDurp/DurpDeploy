package runner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// The CLI builds the workload spec. Observe its create exchange so a rejected
// or unsent request can release the queue. A lost response stays pending.
func (p containerEndpoint) runSocketCreate(
	ctx context.Context, args, env []string, stdout, stderr io.Writer,
) (uncertain bool, result error) {
	if p.podmanAPI == nil || p.podmanAPI.Transport == nil {
		return false, errors.New("configured Podman transport is unavailable")
	}
	base, err := filepath.Abs(os.TempDir())
	if err != nil {
		return false, err
	}
	// The Unix socket pathname, including its terminator, must fit sun_path.
	// Long TMPDIR values are common in nested demo and worktree directories.
	if len(filepath.Join(base, "dd-create-4294967295", "engine.sock")) >= 104 {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, "dd-create-")
	if err != nil {
		return false, err
	}
	defer func() { result = errors.Join(result, os.RemoveAll(dir)) }()
	path := filepath.Join(dir, "engine.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		return false, err
	}
	exchange := &podmanCreateExchange{
		ctx: ctx, transport: p.podmanAPI.Transport,
	}
	server := &http.Server{
		Handler:           exchange,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = server.Serve(listener) }()
	p.url = (&url.URL{Scheme: "unix", Path: path}).String()
	command := p.command(ctx, args...)
	command.Env = append(command.Env, env...)
	command.WaitDelay = 2 * time.Second
	command.Stdout, command.Stderr = stdout, stderr
	err = command.Run()
	// Seal admission, then drain any already-forwarded request even if the
	// CLI disconnected before reading the response.
	neverSubmitted := exchange.submitted.CompareAndSwap(false, true)
	if stopErr := server.Shutdown(ctx); stopErr != nil {
		_ = server.Close()
		return !neverSubmitted, errors.Join(err, stopErr)
	}
	if neverSubmitted && err == nil {
		return false, errors.New("container create was not submitted")
	}
	return exchange.uncertain.Load(), err
}

type podmanCreateExchange struct {
	ctx                  context.Context
	transport            http.RoundTripper
	submitted, uncertain atomic.Bool
}

func (e *podmanCreateExchange) ServeHTTP(
	w http.ResponseWriter,
	req *http.Request,
) {
	create := req.Method == http.MethodPost &&
		strings.HasSuffix(req.URL.Path, "/libpod/containers/create")
	switch {
	case create:
		if !e.submitted.CompareAndSwap(false, true) {
			http.Error(w, "duplicate create", http.StatusConflict)
			return
		}
		e.uncertain.Store(true)
	case req.Method == http.MethodGet || req.Method == http.MethodHead:
	case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/libpod/images/pull") &&
		req.URL.Query().Get("policy") == "never":
		// Podman resolves the existing local image ID through this route.
	default:
		http.Error(
			w,
			"unsupported create preparation",
			http.StatusMethodNotAllowed,
		)
		return
	}

	// Build a fresh request for the configured Unix-socket transport. Incoming
	// authority and opaque URL components cannot select an upstream.
	upstream, err := http.NewRequestWithContext(
		e.ctx, req.Method, "http://runtime", req.Body,
	)
	if err != nil {
		http.Error(w, "invalid Podman request", http.StatusBadRequest)
		return
	}
	upstream.URL.Path = req.URL.Path
	upstream.URL.RawPath = req.URL.RawPath
	upstream.URL.RawQuery = req.URL.RawQuery
	upstream.URL.ForceQuery = req.URL.ForceQuery
	upstream.Header = req.Header.Clone()
	upstream.ContentLength = req.ContentLength
	// Use one round trip through the Unix transport. A redirect response must
	// never start another upstream request.
	resp, err := e.transport.RoundTrip(upstream)
	if err != nil {
		var dial *net.OpError
		if create && errors.As(err, &dial) && dial.Op == "dial" {
			e.uncertain.Store(false)
		}
		http.Error(
			w,
			"cannot contact configured Podman engine",
			http.StatusBadGateway,
		)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	for key, values := range resp.Header {
		w.Header()[key] = values
	}
	w.WriteHeader(resp.StatusCode)
	if create && resp.StatusCode >= 400 {
		// The engine returned from its synchronous handler. Exact-name
		// cleanup still checks for a partially created workload and mounts.
		const maxError = 1 << 20
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxError+1))
		var rejection podmanErrorResponse
		if err == nil && len(raw) <= maxError &&
			json.Unmarshal(raw, &rejection) == nil &&
			rejection.Response == resp.StatusCode &&
			rejection.Cause != "" &&
			rejection.Message != "" {
			e.uncertain.Store(false)
		}
		_, _ = w.Write(raw)
		return
	}
	_, _ = io.Copy(w, resp.Body)
}
