//go:build e2e

package api_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
)

func TestArgoComponentAPIWebE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.NewComponents(t)
	saveArgoFixture(t, f, upstream)
	service := readArgoComponent(t, f, "", "Service", "application", "v1")
	if len(service.Ports) != 1 || service.Ports[0].Name != "http" ||
		service.Ports[0].Protocol != "TCP" || service.Ports[0].Port != 80 ||
		service.Ports[0].TargetPort != "web" || service.Ports[0].NodePort != 30080 {
		t.Fatalf("Service port details = %+v", service.Ports)
	}
	for _, tc := range []struct {
		kind string
		keys []string
	}{
		{"ConfigMap", []string{"application.yaml", "ca-bundle"}},
		{"Secret", []string{"client-key", "password"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			detail := readArgoComponent(t, f, "", tc.kind, "application", "v1")
			if !slices.Equal(detail.Keys, tc.keys) {
				t.Fatalf("%s did not return the expected keys", tc.kind)
			}
		})
	}
	assertArgoStatefulComponent(t, f)
	custom := readArgoComponent(
		t,
		f,
		"operator.example.test",
		"Database-Cluster",
		"database",
		"operator.example.test/v1beta1",
	)
	if len(custom.Fields) != 0 || len(custom.Keys) != 0 ||
		len(custom.Ports) != 0 || len(custom.Containers) != 0 {
		t.Fatal("custom resource exposed fields outside the common metadata")
	}
	assertArgoComponentScope(t, f, upstream)
	assertArgoComponentLiveChanges(t, f, upstream)
	if upstream.Posts() != 0 {
		t.Fatal("component observations submitted a sync")
	}
}

func assertArgoStatefulComponent(t *testing.T, f *artifactE2E) {
	t.Helper()
	detail := readArgoComponent(
		t,
		f,
		"apps",
		"StatefulSet",
		"database",
		"apps/v1",
	)
	want := map[string]string{"Desired": "2", "Ready": "1"}
	for _, field := range detail.Fields {
		if expected, ok := want[field.Name]; ok && field.Value == expected {
			delete(want, field.Name)
		}
	}
	if len(want) != 0 || len(detail.Containers) != 1 ||
		detail.Containers[0].Image != "example.test/database:16" ||
		!slices.Equal(detail.Containers[0].Ports, []int{5432}) {
		t.Fatal("StatefulSet did not return replica counts and its container")
	}
	if detail.ChildrenUnavailable || len(detail.Pods) != 1 ||
		detail.Pods[0].Name != "database-0" || detail.Pods[0].Status != "Running" ||
		detail.Pods[0].Ready != "1/1" {
		t.Fatal("StatefulSet did not return its owned Pod state")
	}
}

type argoComponentResponse struct {
	Resource   argocd.Resource `json:"resource"`
	APIVersion string          `json:"api_version"`
	CreatedAt  time.Time       `json:"created_at"`
	Fields     []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"fields"`
	Ports []struct {
		Name       string `json:"name"`
		Protocol   string `json:"protocol"`
		TargetPort string `json:"target_port"`
		Port       int    `json:"port"`
		NodePort   int    `json:"node_port"`
	} `json:"ports"`
	Keys                []string                     `json:"keys"`
	Containers          []argocd.DeploymentContainer `json:"containers"`
	Pods                []argocd.DeploymentPod       `json:"pods"`
	ChildrenUnavailable bool                         `json:"children_unavailable"`
}

func readArgoComponent(
	t *testing.T, f *artifactE2E, group, kind, name, version string,
) argoComponentResponse {
	t.Helper()
	path := argoComponentPath(f.project.ID, f.environment.ID, group, kind, name)
	body := f.api(t, http.MethodGet, "/api/v1"+path, nil, http.StatusOK)
	assertArgoComponentRedacted(t, string(body))
	var response struct {
		EnvironmentID   int64                 `json:"environment_id"`
		EnvironmentName string                `json:"environment_name"`
		Application     string                `json:"application"`
		ReconciledAt    time.Time             `json:"reconciled_at"`
		Component       argoComponentResponse `json:"component"`
	}
	decodeLifecycleTest(t, body, &response)
	if response.EnvironmentID != f.environment.ID ||
		response.EnvironmentName != f.environment.Name ||
		response.Application != "application" || response.ReconciledAt.IsZero() {
		t.Fatalf("%s observations lost the connected target", kind)
	}
	result := response.Component
	if result.Resource.Group != group || result.Resource.Kind != kind ||
		result.Resource.Name != name || result.Resource.Namespace != "application-dev" ||
		result.Resource.Sync != "Synced" || result.Resource.Health != "Healthy" ||
		result.APIVersion != version ||
		result.CreatedAt.Format(time.RFC3339) != "2026-11-29T12:01:00Z" {
		t.Fatalf("%s observations returned the wrong resource identity", kind)
	}
	return result
}

func assertArgoComponentScope(
	t *testing.T, f *artifactE2E, upstream *argocdtest.Fixture,
) {
	t.Helper()
	reads := upstream.WorkloadReads()
	wrongEnvironment := seedEnv(t, f.h.repo)
	wrongProject := seedProject(t, f.h.repo)
	for _, path := range []string{
		argoComponentPath(f.project.ID, f.environment.ID, "", "Service", "untracked-service"),
		argoComponentPath(f.project.ID, f.environment.ID, "", "Service", "foreign-service"),
		argoComponentPath(f.project.ID, f.environment.ID, "apps", "Service", "application"),
		argoComponentPath(f.project.ID, wrongEnvironment.ID, "", "Service", "application"),
		argoComponentPath(wrongProject.ID, f.environment.ID, "", "Service", "application"),
	} {
		body := f.api(
			t,
			http.MethodGet,
			"/api/v1"+path,
			nil,
			http.StatusNotFound,
		)
		assertArgoComponentRedacted(t, string(body))
		page := f.web(t, http.MethodGet, path, nil, http.StatusNotFound)
		assertArgoComponentRedacted(t, page)
	}
	outsider := *f
	user := seedAPIUser(
		t,
		f.h.repo,
		"component-outsider@example.test",
		"viewer",
	)
	_, outsider.token = seedAPIToken(t, f.h.repo, user.ID)
	outsider.session = memberRoleSession(t, f.h, user.ID)
	path := argoComponentPath(
		f.project.ID,
		f.environment.ID,
		"",
		"Service",
		"application",
	)
	outsider.api(t, http.MethodGet, "/api/v1"+path, nil, http.StatusForbidden)
	outsider.web(t, http.MethodGet, path, nil, http.StatusForbidden)
	if upstream.WorkloadReads() != reads {
		t.Fatal("out-of-scope observations accessed upstream component details")
	}
}

func assertArgoComponentLiveChanges(
	t *testing.T, f *artifactE2E, upstream *argocdtest.Fixture,
) {
	t.Helper()
	upstream.SetMode("tree-unavailable")
	partial := readArgoComponent(
		t,
		f,
		"apps",
		"StatefulSet",
		"database",
		"apps/v1",
	)
	if !partial.ChildrenUnavailable || len(partial.Pods) != 0 ||
		len(partial.Containers) != 1 {
		t.Fatal("missing resource tree obscured the StatefulSet details")
	}
	path := argoComponentPath(
		f.project.ID,
		f.environment.ID,
		"",
		"Service",
		"application",
	)
	for _, mode := range []string{"tree-uid-changed", "tree-root-removed", "tree-empty"} {
		upstream.SetMode(mode)
		body := f.api(
			t,
			http.MethodGet,
			"/api/v1"+path,
			nil,
			http.StatusConflict,
		)
		assertArgoComponentRedacted(t, string(body))
	}
	upstream.SetMode("wrong-manifest-namespace")
	body := f.api(
		t,
		http.MethodGet,
		"/api/v1"+path,
		nil,
		http.StatusServiceUnavailable,
	)
	assertArgoComponentRedacted(t, string(body))
}

func argoComponentPath(
	project, environment int64,
	group, kind, name string,
) string {
	return fmt.Sprintf(
		"/projects/%d/argocd/resources?environment_id=%d&group=%s&kind=%s&name=%s",
		project,
		environment,
		url.QueryEscape(group),
		url.QueryEscape(kind),
		url.QueryEscape(name),
	)
}

func assertArgoComponentRedacted(t *testing.T, body string) {
	t.Helper()
	for _, value := range []string{
		argocdtest.Token, argocdtest.PrivateValue, argocdtest.ComponentFixtureBinary,
		argocdtest.ComponentFixtureText, "BEGIN CERTIFICATE", "private-annotation",
		"private-write-only-key", "private-label", "PRIVATE_DATABASE_ENV",
		"old-database-0", "standalone-pod",
	} {
		if strings.Contains(body, value) {
			t.Fatal(
				"component observations disclosed private or unrelated data",
			)
		}
	}
}
