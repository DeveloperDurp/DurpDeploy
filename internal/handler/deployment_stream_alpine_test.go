package handler_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/views/pages"
)

func TestDeploymentDetailsOwnsEventSourceLifecycle(t *testing.T) {
	// Given
	deployment := db.Deployment{ID: 42, Status: "running"}
	var rendered bytes.Buffer

	// When
	err := pages.DeploymentDetail(
		db.Project{Name: "stream-project"},
		db.Release{Version: "1.0.0", StepsJson: "[]"},
		db.Environment{Name: "stream-environment"},
		deployment,
		nil,
		false,
		0,
	).Render(context.Background(), &rendered)
	if err != nil {
		t.Fatalf("render deployment detail: %v", err)
	}

	// Then
	body := rendered.String()
	markers := []string{
		`x-data="deploymentStepLogs({ url: &#39;/deployments/42/logs/stream?format=structured&amp;preview=true&#39;`,
		`x-on:htmx:after-swap.camel.window="statusChanged($event)"`,
		`aria-label="Step logs"`,
		`data-step-index="-1"`,
		`id="status-badge"`,
		`hx-get="/deployments/42/status"`,
		`hx-trigger="every 3s, deployment-complete"`,
		`hx-swap="outerHTML"`,
		`hx-post="/deployments/42/cancel"`,
		`hx-target="#status-badge"`,
	}
	for _, marker := range markers {
		if !strings.Contains(body, marker) {
			t.Errorf("deployment detail missing lifecycle marker %q", marker)
		}
	}
	if got := strings.Count(body, "/deployments/42/logs/stream"); got != 1 {
		t.Errorf("deployment stream URL count = %d, want 1", got)
	}
	if strings.Contains(body, "new EventSource") ||
		strings.Contains(body, "<script") {
		t.Error(
			"deployment detail must not create an EventSource in page-local script",
		)
	}
}
