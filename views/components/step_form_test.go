package components

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
)

func TestStepEditRowGatesAgentLabelOnExecutionTarget(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/projects/1/steps/42/edit", nil)
	req = auth.SetUser(req, &db.User{Role: "admin"})
	step := db.Step{
		ID:              42,
		Name:            "Deploy",
		ExecutionTarget: "local",
		ContainerImage:  "alpine:3.20",
	}

	var buf bytes.Buffer
	err := StepEditRow(
		step,
		1,
		[]string{"prod-eu"},
		"prod-eu",
		"",
	).Render(req.Context(), &buf)
	if err != nil {
		t.Fatal(err)
	}
	html := buf.String()

	wantLabel := `for="step-42-agent-label" x-cloak ` +
		`x-show="executionTarget === 'agent'"`
	if !strings.Contains(html, wantLabel) {
		t.Fatalf("StepEditRow missing gated Agent label %q in: %s",
			wantLabel, html)
	}
	wantPreview := `x-show="executionTarget === 'agent' && agentLabel"`
	if !strings.Contains(html, wantPreview) {
		t.Fatalf("StepEditRow missing gated Agent label preview %q in: %s",
			wantPreview, html)
	}
}
