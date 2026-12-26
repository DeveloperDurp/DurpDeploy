package agentserver

import (
	"context"
	"testing"
	"time"

	"durpdeploy/internal/events"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/testutil/sqlitefixture"
)

type captureNotifier struct {
	ch chan events.Event
}

func (n *captureNotifier) Name() string { return "capture" }

func (n *captureNotifier) Notify(
	_ context.Context, evt events.Event,
) (bool, error) {
	n.ch <- evt
	return false, nil
}

func TestPublishHealthAlertSurvivesFirstCallerCancel(t *testing.T) {
	conn := sqlitefixture.Memory(t)
	repo := repository.New(conn)
	notifier := &captureNotifier{ch: make(chan events.Event, 4)}
	bus := events.NewBus(repo)
	bus.Register(notifier)
	srv := &Server{eventBus: bus}

	firstCtx, cancelFirst := context.WithCancel(t.Context())
	srv.publishHealthAlert(firstCtx, events.Event{
		Type:    events.AgentStale,
		Message: "first",
	})
	select {
	case got := <-notifier.ch:
		if got.Message != "first" {
			t.Fatalf("first event = %q, want first", got.Message)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first health alert")
	}

	cancelFirst()
	time.Sleep(20 * time.Millisecond)

	srv.publishHealthAlert(t.Context(), events.Event{
		Type:    events.AgentRecovered,
		Message: "second",
	})
	select {
	case got := <-notifier.ch:
		if got.Message != "second" {
			t.Fatalf("second event = %q, want second", got.Message)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("health alert worker exited after first caller cancelled")
	}
	if err := srv.StopHealthAlerts(t.Context()); err != nil {
		t.Fatalf("StopHealthAlerts: %v", err)
	}
}
