package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
)

var errRejectedVolumeCreate = errors.New(
	"container runtime rejected the volume create",
)

type podmanErrorResponse struct {
	Cause, Message string
	Response       int
}

func (p containerEndpoint) inspectClaimedVolume(
	ctx context.Context, name string,
) (podmanVolume, bool, error) {
	var volume podmanVolume
	if p.podmanAPI == nil {
		output, err := p.command(ctx, "volume", "inspect", name).Output()
		if err != nil {
			var status *exec.ExitError
			if err := p.command(ctx, "volume", "exists", name).
				Run(); errors.As(err, &status) &&
				status.ExitCode() == 1 {
				return volume, false, nil
			}
			return volume, false, err
		}
		var volumes []podmanVolume
		if json.Unmarshal(output, &volumes) != nil || len(volumes) != 1 ||
			volumes[0].Name != name {
			return volume, false, errors.New(
				"cannot confirm staging volume identity",
			)
		}
		return volumes[0], true, nil
	}
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		"http://runtime/v5.0.0/libpod/volumes/"+url.PathEscape(
			name,
		)+"/json",
		nil,
	)
	if err != nil {
		return volume, false, err
	}
	resp, err := p.podmanAPI.Do(req)
	if err != nil {
		return volume, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
		if readPodmanResponse(resp, &volume) && volume.Name == name {
			return volume, true, nil
		}
	case http.StatusNotFound:
		var missing podmanErrorResponse
		if readPodmanResponse(resp, &missing) &&
			missing.Response == http.StatusNotFound &&
			missing.Cause == "no such volume" {
			return volume, false, nil
		}
	}
	return volume, false, fmt.Errorf(
		"unconfirmed staging volume inspection (HTTP %d)",
		resp.StatusCode,
	)
}

func (p containerEndpoint) confirmedVolumeRemoval(
	ctx context.Context,
	name string,
	output []byte,
	err error,
) bool {
	if err == nil {
		return true
	}
	if p.tracksPodmanCreates() {
		_, exists, inspectErr := p.inspectClaimedVolume(ctx, name)
		return inspectErr == nil && !exists
	}
	return strings.Contains(strings.ToLower(string(output)), "no such volume")
}

func (p containerEndpoint) initWorkload(
	ctx context.Context,
	name string,
) error {
	if p.podmanAPI == nil {
		return p.command(ctx, "init", name).Run()
	}
	if !p.podmanPost(ctx, "containers/"+name+"/init", nil) {
		return errors.New("cannot confirm Podman workload initialization")
	}
	return nil
}

func (p containerEndpoint) podmanPost(
	ctx context.Context,
	path string,
	archive io.Reader,
) bool {
	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		"http://runtime/v5.0.0/libpod/"+path,
		archive,
	)
	if err != nil {
		return false
	}
	if archive != nil {
		req.Header.Set("Content-Type", "application/x-tar")
	}
	resp, err := p.podmanAPI.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode == http.StatusNoContent
}

type podmanVolume struct {
	Name, Driver    string
	Labels, Options map[string]string
}

// A lost create response could leave a volume behind. The caller retains
// ownership and may retry via the CLI only when the route is unsupported.
func (p containerEndpoint) createPodmanStage(
	ctx context.Context, name, options string,
) (bool, error) {
	if p.podmanAPI == nil {
		return false, nil
	}
	want := podmanVolume{
		Name: name, Driver: "local",
		Labels: map[string]string{
			"io.durpdeploy.artifact":  "true",
			"io.durpdeploy.namespace": p.scope(),
		},
		Options: map[string]string{
			"type":   "tmpfs",
			"device": "tmpfs",
			"o":      options,
		},
	}
	body, err := json.Marshal(want)
	if err != nil {
		return true, err
	}
	request, err := http.NewRequestWithContext(
		ctx, http.MethodPost, "http://runtime/v5.0.0/libpod/volumes/create",
		bytes.NewReader(body),
	)
	if err != nil {
		return true, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := p.podmanAPI.Do(request)
	if err != nil {
		var dial *net.OpError
		if errors.As(err, &dial) && dial.Op == "dial" {
			return false, err
		}
		return true, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode >= http.StatusBadRequest {
		var rejected podmanErrorResponse
		if readPodmanResponse(response, &rejected) &&
			rejected.Response == response.StatusCode &&
			rejected.Cause != "" &&
			rejected.Message != "" {
			current, exists, err := p.inspectClaimedVolume(ctx, name)
			if err == nil && !exists {
				return false, errRejectedVolumeCreate
			}
			if err == nil &&
				current.Labels["io.durpdeploy.artifact"] == "true" &&
				current.Labels["io.durpdeploy.namespace"] == p.scope() {
				return true, errRejectedVolumeCreate
			}
		}
	}
	var volume podmanVolume
	if response.StatusCode != http.StatusCreated ||
		!readPodmanResponse(response, &volume) ||
		!p.validPodmanStage(volume, name, options) ||
		volume.Labels["io.durpdeploy.artifact"] != "true" {
		return true, fmt.Errorf(
			"unconfirmed Podman volume create (HTTP %d)",
			response.StatusCode,
		)
	}
	return true, nil
}

func (p containerEndpoint) validPodmanStage(
	volume podmanVolume,
	name, options string,
) bool {
	return volume.Name == name && volume.Driver == "local" &&
		volume.Labels["io.durpdeploy.namespace"] == p.scope() &&
		volume.Options["type"] == "tmpfs" && volume.Options["device"] == "tmpfs" &&
		volume.Options["o"] == options
}

func (p containerEndpoint) removeStageVolume(
	ctx context.Context, name string,
) error {
	if p.tracksPodmanCreates() {
		volume, exists, err := p.inspectClaimedVolume(ctx, name)
		if err != nil || !exists {
			return err
		}
		if !volume.ownedBy(p.scope()) {
			return errors.New("cannot confirm ownership of staging volume")
		}
	}
	if p.removePodmanStage(ctx, name) {
		return nil
	}
	output, err := p.command(ctx, "volume", "rm", name).CombinedOutput()
	if p.confirmedVolumeRemoval(ctx, name, output, err) {
		return nil
	}
	return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output)))
}

func (p containerEndpoint) removePodmanStage(
	ctx context.Context,
	name string,
) bool {
	if p.podmanAPI == nil {
		return false
	}
	endpoint := "http://runtime/v5.0.0/libpod/volumes/" + url.PathEscape(name)
	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodDelete,
		endpoint,
		nil,
	)
	if err != nil {
		return false
	}
	response, err := p.podmanAPI.Do(request)
	if err != nil {
		return false
	}
	defer func() { _ = response.Body.Close() }()
	return response.StatusCode == http.StatusNoContent
}
