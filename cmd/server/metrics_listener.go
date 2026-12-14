package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"

	"durpdeploy/internal/config"
	"durpdeploy/internal/metrics"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/server"
)

type metricsListener struct {
	server   *http.Server
	listener net.Listener
	done     chan error
}

// startMetricsListener starts the opt-in dedicated Prometheus metrics HTTP
// server when DURPDEPLOY_METRICS_LISTEN_ADDR is set. When empty, it returns
// (nil, nil) so stock deployments open no extra listener.
func startMetricsListener(
	ctx context.Context,
	cfg config.Config,
	repo *repository.Repository,
	prom *metrics.Metrics,
) (*metricsListener, error) {
	if err := cfg.Metrics.Validate(); err != nil {
		return nil, err
	}
	addr := strings.TrimSpace(cfg.Metrics.ListenAddr)
	if addr == "" {
		return nil, nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("DURPDEPLOY_METRICS_LISTEN_ADDR: %w", err)
	}
	srv := newConfiguredHTTPServer(
		addr,
		server.NewMetricsRouter(repo, prom),
		cfg.Limits.HTTP,
	)
	srv.BaseContext = func(net.Listener) context.Context { return ctx }
	ml := &metricsListener{
		server:   srv,
		listener: ln,
		done:     make(chan error, 1),
	}
	go func() {
		ml.done <- ml.server.Serve(ln)
		close(ml.done)
	}()
	return ml, nil
}

func (l *metricsListener) shutdown(ctx context.Context) error {
	if l == nil {
		return nil
	}
	err := l.server.Shutdown(ctx)
	if err != nil {
		err = errors.Join(err, l.server.Close())
	}
	serveErr := <-l.done
	if !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, serveErr)
	}
	return err
}
