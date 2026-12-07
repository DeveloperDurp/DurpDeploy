package runner

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
)

// Remove one owned attempt or keeper. The remote CLI lists all containers
// before removing a name, even when the runner already knows the exact name.
func (p containerEndpoint) removeContainer(
	ctx context.Context, name string,
) ([]byte, error) {
	if p.podmanAPI != nil && p.removePodmanContainer(ctx, name) {
		return nil, nil
	}
	output, err := p.command(ctx, p.removeArgs(name)...).CombinedOutput()
	return output, p.removalError(output, err)
}

func (p containerEndpoint) removePodmanContainer(
	ctx context.Context, name string,
) bool {
	path := "http://runtime/v5.0.0/libpod/containers/" + url.PathEscape(name)
	request, err := http.NewRequestWithContext(
		ctx, http.MethodDelete, path+"?force=true&timeout=0", nil,
	)
	if err != nil {
		return false
	}
	response, err := p.podmanAPI.Do(request)
	if err != nil {
		return false
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusNotFound {
		var missing struct {
			Cause    string
			Response int
		}
		return readPodmanResponse(response, &missing) &&
			missing.Response == http.StatusNotFound &&
			missing.Cause == "no such container"
	}
	var reports []struct {
		ID  string
		Err json.RawMessage
	}
	if response.StatusCode != http.StatusOK ||
		!readPodmanResponse(response, &reports) || len(reports) != 1 {
		return false
	}
	report := reports[0]
	_, err = hex.DecodeString(report.ID)
	return err == nil && len(report.ID) == 64 &&
		(len(report.Err) == 0 || string(report.Err) == "null")
}
