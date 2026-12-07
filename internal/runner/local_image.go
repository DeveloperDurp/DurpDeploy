package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"durpdeploy/internal/repository"
)

func (p containerEndpoint) hasImage(ctx context.Context, image string) bool {
	if p.podmanAPI != nil {
		path := "http://runtime/v5.0.0/libpod/images/" +
			url.PathEscape(image) + "/exists"
		request, err := http.NewRequestWithContext(
			ctx,
			http.MethodGet,
			path,
			nil,
		)
		if err == nil {
			response, err := p.podmanAPI.Do(request)
			if err == nil {
				_ = response.Body.Close()
				if response.StatusCode == http.StatusNoContent {
					return true
				}
			}
		}
	}
	return p.command(ctx, "image", "exists", image).Run() == nil
}

func (request localStepAttempt) hasImage(
	ctx context.Context, engine containerEndpoint,
) bool {
	if request.imagePresent == nil {
		return engine.hasImage(ctx, request.step.ContainerImage)
	}
	select {
	case ok := <-request.imagePresent:
		return ok
	case <-ctx.Done():
		return false
	}
}

func (step deploymentStep) validateLocalContainerImage() error {
	if step.ContainerImage == "" {
		return fmt.Errorf(
			"step %q has no container image (legacy local steps cannot run on the host)",
			step.Name,
		)
	}
	if strings.HasPrefix(step.ContainerImage, "-") ||
		strings.ContainsAny(step.ContainerImage, " \t\r\n\x00") {
		return fmt.Errorf("step %q has an invalid container image", step.Name)
	}
	return nil
}

func (r *DeploymentRunner) rejectDockerImageVolumes(
	ctx context.Context,
	image string,
) error {
	inspect := func() ([]byte, error) {
		return r.engine.command(
			ctx,
			"image", "inspect", "--format={{json .Config.Volumes}}", image,
		).CombinedOutput()
	}
	output, err := inspect()
	if err != nil {
		pullOutput, pullErr := r.engine.command(
			ctx, "pull", "--quiet", image,
		).CombinedOutput()
		if pullErr != nil {
			return fmt.Errorf(
				"pull container image: %w: %s",
				pullErr, strings.TrimSpace(string(pullOutput)),
			)
		}
		output, err = inspect()
		if err != nil {
			return fmt.Errorf(
				"inspect container image: %w: %s",
				err, strings.TrimSpace(string(output)),
			)
		}
	}
	var volumes map[string]json.RawMessage
	if err := json.Unmarshal(output, &volumes); err != nil {
		return fmt.Errorf("inspect container image volume metadata: %w", err)
	}
	if len(volumes) != 0 {
		return errors.New(
			"container image declares writable volumes, which Docker cannot disable",
		)
	}
	return nil
}

func (r *DeploymentRunner) artifactGateImageID(
	ctx context.Context,
	image string,
) (string, error) {
	inspect := func() ([]byte, error) {
		return r.engine.command(ctx, "image", "inspect", "--format={{.Id}}", image).
			Output()
	}
	output, err := inspect()
	if err != nil {
		if _, err := r.engine.command(ctx, "pull", "--quiet", image).
			Output(); err != nil {
			return "", repository.ErrArtifactGate
		}
		output, err = inspect()
		if err != nil {
			return "", repository.ErrArtifactGate
		}
	}
	id := strings.TrimSpace(string(output))
	if id == "" {
		return "", repository.ErrArtifactGate
	}
	return id, nil
}
