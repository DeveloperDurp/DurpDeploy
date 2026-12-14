package config

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// Validate checks optional Prometheus metrics listener settings.
// An empty listen address disables the dedicated metrics listener.
func (m Metrics) Validate() error {
	addr := strings.TrimSpace(m.ListenAddr)
	if addr == "" {
		return nil
	}
	if strings.ContainsAny(addr, " \t\r\n") {
		return errors.New(
			"DURPDEPLOY_METRICS_LISTEN_ADDR must not contain whitespace",
		)
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("DURPDEPLOY_METRICS_LISTEN_ADDR: %w", err)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 0 || portNumber > 65535 {
		return errors.New(
			"DURPDEPLOY_METRICS_LISTEN_ADDR requires a numeric port from 0 to 65535",
		)
	}
	return nil
}
