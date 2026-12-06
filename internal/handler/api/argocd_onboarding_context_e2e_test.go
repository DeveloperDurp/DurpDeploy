//go:build e2e

package api_test

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
)

func TestArgoCertificateRecoveryAPIWebE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	config := upstream.Config
	config.CA = ""
	input := struct {
		argocd.Config
		EnvironmentID int64 `json:"environment_id"`
	}{config, f.environment.ID}
	body := f.api(t, "PUT", f.base()+"/argocd/connection", input, 422)
	if !strings.Contains(string(body), argocd.ErrCertificate.Error()) {
		t.Fatal("API certificate failure did not identify certificate trust")
	}
	draft := argoConnectionDraft(f, upstream)
	draft.Set("ca", "")
	web := fmt.Sprintf("/projects/%d/argocd/connection", f.project.ID)
	page := f.web(t, "POST", web, draft, 422)
	if !strings.Contains(page, argocd.ErrCertificate.Error()) ||
		strings.Contains(page, argocdtest.Token) {
		t.Fatal("web certificate failure omitted safe recovery guidance")
	}
	draft.Set("ca", upstream.Config.CA)
	f.web(t, "POST", web, draft, 303)
}

func TestArgoEnvironmentReturnAPIWebE2E(t *testing.T) {
	f := newArtifactE2E(t)
	web := fmt.Sprintf("/projects/%d/argocd", f.project.ID)
	page := f.web(
		t,
		"GET",
		"/environments/new?argocd_project_id="+fmt.Sprint(f.project.ID),
		nil,
		200,
	)
	hidden := fmt.Sprintf(`name="argocd_project_id" value="%d"`, f.project.ID)
	if !strings.Contains(page, hidden) {
		t.Fatal("environment creation lost its Application connection context")
	}
	form := url.Values{"argocd_project_id": {fmt.Sprint(f.project.ID)}}
	page = f.web(t, "POST", "/environments", form, 422)
	if !strings.Contains(page, hidden) {
		t.Fatal("environment validation discarded the return context")
	}
	form.Set("name", "Argo onboarding environment")
	location := argoOnboardingRedirect(t, f, "/environments", form)
	parsed, err := url.Parse(location)
	if err != nil || parsed.Path != web+"/edit" {
		t.Fatal(
			"environment creation did not return to its Application connection",
		)
	}
	var environment db.Environment
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"GET",
			"/api/v1/environments/"+parsed.Query().Get("environment_id"),
			nil,
			200,
		),
		&environment,
	)
	if environment.Name != form.Get("name") {
		t.Fatal("API did not expose the environment created through onboarding")
	}
	page = f.web(t, "GET", location, nil, 200)
	if !strings.Contains(
		page,
		fmt.Sprintf(`value="%d" selected`, environment.ID),
	) {
		t.Fatal(
			"returning to the connection did not select the created environment",
		)
	}
	form.Set("name", "Ordinary environment")
	form.Set("argocd_project_id", "https://outside.example.test/")
	if argoOnboardingRedirect(t, f, "/environments", form) != "/environments" {
		t.Fatal("environment return accepted an arbitrary URL")
	}
}
