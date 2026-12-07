package runner

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"
)

func (p containerEndpoint) hostname(ctx context.Context) string {
	if p.localPodman {
		// The local client runs in the server's UTS namespace.
		if host, err := os.Hostname(); err == nil && host != "" {
			return host
		}
	}
	checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var native struct{ Host struct{ Hostname string } }
	if p.podmanRead(checkCtx, "info", &native) &&
		strings.TrimSpace(native.Host.Hostname) != "" {
		return native.Host.Hostname
	}
	raw, err := p.command(checkCtx, "info", "--format", "{{json .}}").Output()
	if err != nil {
		return "unknown"
	}
	var info struct {
		Name string
		Host struct{ Hostname string }
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return "unknown"
	}
	host := info.Name
	if p.kind == "podman" {
		host = info.Host.Hostname
	}
	if strings.TrimSpace(host) == "" {
		return "unknown"
	}
	return host
}
