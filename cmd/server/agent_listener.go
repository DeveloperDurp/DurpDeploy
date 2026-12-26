package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"durpdeploy/internal/agentserver"
	"durpdeploy/internal/config"
	"durpdeploy/internal/dispatch"
	"durpdeploy/internal/events"
	"durpdeploy/internal/metrics"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/server"

	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
	agenttls "github.com/DeveloperDurp/durpdeploy-agent/transport"
)

type agentListenerConfig struct {
	addr         string
	identity     agenttls.Identity
	pullEndpoint agentproto.PullEndpoint
}

func loadAgentListenerConfig() (agentListenerConfig, error) {
	return loadAgentListenerConfigWithLookup(os.LookupEnv)
}

func loadAgentListenerConfigWithLookup(
	lookup config.Lookup,
) (agentListenerConfig, error) {
	addr, _ := lookup("DURPDEPLOY_AGENT_LISTEN_ADDR")
	publicURL, _ := lookup("DURPDEPLOY_AGENT_PUBLIC_URL")
	dir, _ := lookup("DURPDEPLOY_AGENT_IDENTITY_DIR")
	defaults := config.Defaults().AgentListener
	if addr == "" {
		addr = defaults.ListenAddr
	}
	if publicURL == "" {
		publicURL = defaults.PublicURL
	}
	if dir == "" {
		dir = defaults.IdentityDir
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return agentListenerConfig{}, fmt.Errorf(
			"DURPDEPLOY_AGENT_LISTEN_ADDR: %w",
			err,
		)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 0 || portNumber > 65535 {
		return agentListenerConfig{}, errors.New(
			"DURPDEPLOY_AGENT_LISTEN_ADDR requires a numeric port from 0 to 65535",
		)
	}
	u, err := url.Parse(publicURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" ||
		u.User != nil ||
		u.RawQuery != "" ||
		u.ForceQuery ||
		u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") {
		return agentListenerConfig{}, errors.New(
			"DURPDEPLOY_AGENT_PUBLIC_URL must be an HTTPS origin",
		)
	}
	if u.Port() != "" {
		publicPort, err := strconv.Atoi(u.Port())
		if err != nil || publicPort < 1 || publicPort > 65535 {
			return agentListenerConfig{}, errors.New(
				"DURPDEPLOY_AGENT_PUBLIC_URL requires a port from 1 to 65535",
			)
		}
	}
	identity, err := agenttls.LoadOrCreate(dir, publicURL)
	if err != nil {
		return agentListenerConfig{}, fmt.Errorf(
			"DURPDEPLOY_AGENT_IDENTITY_DIR: load or create identity.crt and identity.key: %w",
			err,
		)
	}
	cert, err := x509.ParseCertificate(identity.Certificate.Certificate[0])
	if err != nil {
		return agentListenerConfig{}, err
	}
	if err := cert.VerifyHostname(u.Hostname()); err != nil {
		return agentListenerConfig{}, fmt.Errorf(
			"agent public URL identity mismatch: %w",
			err,
		)
	}
	pullEndpoint, err := agentproto.ParsePullEndpoint(publicURL)
	if err != nil {
		return agentListenerConfig{}, fmt.Errorf(
			"DURPDEPLOY_AGENT_PUBLIC_URL: %w",
			err,
		)
	}
	return agentListenerConfig{
		addr: addr, identity: identity, pullEndpoint: pullEndpoint,
	}, nil
}

type agentListenerDependencies struct {
	repo       *repository.Repository
	dispatcher *dispatch.Dispatcher
	broker     *runner.LogBroker
	eventBus   *events.Bus
	metrics    *metrics.Metrics
}

type agentListener struct {
	server   *http.Server
	agents   *agentserver.Server
	listener net.Listener
	done     chan error
	maintain chan struct{}
	cancel   context.CancelFunc
}

func startAgentListener(
	ctx context.Context,
	config agentListenerConfig,
	deps agentListenerDependencies,
) (*agentListener, error) {
	agents, err := agentserver.New(agentserver.Config{
		Repository: deps.repo,
		Dispatcher: deps.dispatcher,
		Identity:   config.identity,
		Broker:     deps.broker,
		EventBus:   deps.eventBus,
	})
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", config.addr)
	if err != nil {
		return nil, fmt.Errorf("DURPDEPLOY_AGENT_LISTEN_ADDR: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	srv := newConfiguredHTTPServer(config.addr,
		server.NewAgentRouterWithMetrics(agents, deps.metrics),
		deps.repo.ResourceLimits().HTTP)
	srv.BaseContext = func(net.Listener) context.Context { return ctx }
	result := &agentListener{
		server:   srv,
		agents:   agents,
		listener: ln, done: make(chan error, 1),
		maintain: make(chan struct{}), cancel: cancel,
	}
	go func() {
		result.done <- result.server.Serve(tls.NewListener(ln, agents.TLSConfig(ctx)))
		close(result.done)
	}()
	go func() {
		defer close(result.maintain)
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			if err := agents.Maintain(ctx); err != nil && ctx.Err() == nil {
				slog.Error("agent maintenance failed", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return result, nil
}

func (l *agentListener) shutdown(ctx context.Context) error {
	l.cancel()
	l.agents.BeginStopHealthAlerts()
	err := l.server.Shutdown(ctx)
	if err != nil {
		err = errors.Join(err, l.server.Close())
	}
	select {
	case <-l.maintain:
	case <-ctx.Done():
		return errors.Join(err, ctx.Err())
	}
	err = errors.Join(err, l.agents.StopHealthAlerts(ctx))
	serveErr := <-l.done
	if !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, serveErr)
	}
	return err
}
