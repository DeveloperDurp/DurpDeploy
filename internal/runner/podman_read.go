package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (p containerEndpoint) checkPodmanExit(
	ctx context.Context,
	name string,
) error {
	var inspected struct {
		State struct {
			Status   string
			ExitCode *int
		}
	}
	path := "containers/" + name
	if !p.podmanResult(ctx, http.MethodGet, path+"/json", &inspected) {
		return errors.New("cannot confirm Podman workload exit")
	}
	code := inspected.State.ExitCode
	switch inspected.State.Status {
	case "exited", "stopped":
	case "running", "stopping":
		// Conmon can close stdout before libpod records the exit. Wait
		// for its actual exit code instead of accepting a running state.
		code = nil
		if !p.podmanResult(ctx, http.MethodPost, path+"/wait", &code) {
			return errors.New("cannot confirm Podman workload exit")
		}
	default:
		return errors.New("cannot confirm Podman workload exit")
	}
	if code == nil {
		return errors.New("cannot confirm Podman workload exit")
	}
	if *code != 0 {
		return fmt.Errorf("container exited with status %d", *code)
	}
	return nil
}

func newPodmanAPIClient(socketPath string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "unix", socketPath)
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func supportsNativePodmanAPI(client *http.Client) bool {
	ctx, cancel := context.WithTimeout(
		context.Background(),
		500*time.Millisecond,
	)
	defer cancel()
	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodHead,
		"http://runtime/_ping",
		nil,
	)
	if err != nil {
		return false
	}
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	defer func() { _ = response.Body.Close() }()
	version, _, found := strings.Cut(
		response.Header.Get("Libpod-API-Version"),
		".",
	)
	major, err := strconv.Atoi(version)
	return response.StatusCode == http.StatusOK && found && err == nil &&
		major >= 5
}

// Use only the configured Unix socket. An unavailable native endpoint leaves
// the existing CLI check in charge.
func (p containerEndpoint) podmanRead(
	ctx context.Context, path string, result any,
) bool {
	probe, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	return p.podmanResult(probe, http.MethodGet, path, result)
}

func (p containerEndpoint) podmanResult(
	ctx context.Context, method, path string, result any,
) bool {
	if p.podmanAPI == nil {
		return false
	}
	request, err := http.NewRequestWithContext(
		ctx, method, "http://runtime/v5.0.0/libpod/"+path, nil,
	)
	if err != nil {
		return false
	}
	response, err := p.podmanAPI.Do(request)
	if err != nil {
		return false
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return false
	}
	return readPodmanResponse(response, result)
}

func readPodmanResponse(response *http.Response, result any) bool {
	const maxResponse = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	return err == nil && len(raw) <= maxResponse &&
		json.Unmarshal(raw, result) == nil
}
