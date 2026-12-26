package agentserver

import (
	"context"
	"fmt"
	"log/slog"

	"durpdeploy/internal/events"
)

func (s *Server) maintainHealth(ctx context.Context) error {
	if s.eventBus == nil {
		return nil
	}
	transitions, err := s.repository.AdvanceAgentHealth(ctx)
	if err != nil {
		return err
	}
	if len(transitions) == 0 {
		return nil
	}
	for _, transition := range transitions {
		var typ events.Type
		switch transition.Health {
		case "stale":
			typ = events.AgentStale
		case "offline":
			typ = events.AgentOffline
		case "healthy":
			if transition.Previous == "stale" ||
				transition.Previous == "offline" {
				typ = events.AgentRecovered
			}
		}
		if typ == "" {
			continue
		}
		s.publishHealthAlert(ctx, events.Event{
			Type: typ,
			Message: fmt.Sprintf(
				"Agent %s (%s) is %s. Inspect /admin/agents/%s",
				transition.Agent.Name, transition.Agent.ID,
				transition.Health, transition.Agent.ID,
			),
		})
	}
	return nil
}

func (s *Server) publishHealthAlert(_ context.Context, evt events.Event) {
	s.healthMu.Lock()
	if s.healthStopped {
		s.healthMu.Unlock()
		return
	}
	if !s.healthStarted {
		// ponytail: bounded, ordered best-effort delivery; a durable outbox
		// is only needed if full queues or failed deliveries must retry.
		s.healthAlerts = make(chan events.Event, 128)
		s.healthStop = make(chan struct{})
		s.healthDone = make(chan struct{})
		healthCtx, healthCancel := context.WithCancel(context.Background())
		s.healthCancel = healthCancel
		s.healthStarted = true
		alerts, stop, done := s.healthAlerts, s.healthStop, s.healthDone
		go func() {
			defer close(done)
			for {
				select {
				case <-stop:
					return
				case alert := <-alerts:
					s.eventBus.Publish(healthCtx, alert)
				}
			}
		}()
	}
	select {
	case s.healthAlerts <- evt:
	default:
		slog.Warn("Agent health alert queue full", "event_type", evt.Type)
	}
	s.healthMu.Unlock()
}

// BeginStopHealthAlerts signals the background health alert worker to stop and
// cancels any in-flight alert delivery without blocking.
func (s *Server) BeginStopHealthAlerts() (started bool, done <-chan struct{}) {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	if !s.healthStopped {
		s.healthStopped = true
		if s.healthStarted {
			s.healthCancel()
			close(s.healthStop)
		}
	}
	return s.healthStarted, s.healthDone
}

// StopHealthAlerts stops the background health alert worker and waits until
// it exits or ctx expires.
func (s *Server) StopHealthAlerts(ctx context.Context) error {
	started, done := s.BeginStopHealthAlerts()
	if !started {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
