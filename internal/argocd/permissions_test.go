package argocd

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestApplicationPermissionsRejectSignedOutToken(t *testing.T) {
	client, _ := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/settings":
			_ = json.NewEncoder(w).
				Encode(map[string]any{"url": "https://argocd.example"})
		case "/api/v1/session/userinfo":
			_ = json.NewEncoder(w).Encode(map[string]bool{"loggedIn": false})
		default:
			t.Errorf("unexpected endpoint %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	_, err := client.CheckApplicationPermissions(t.Context(), "get", "sync")
	if !errors.Is(err, ErrAuthentication) {
		t.Fatalf("got %v, want an authentication error", err)
	}
}

func TestPackageTargetUsesClusterVisibility(t *testing.T) {
	const server = "https://kubernetes.default.svc"
	client, _ := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/settings":
			_, _ = w.Write([]byte(`{"controllerNamespace":"argocd"}`))
		case r.URL.Path == "/api/v1/clusters":
			_, _ = w.Write(
				[]byte(
					`{"items":[{"name":"in-cluster","server":"` + server + `"}]}`,
				),
			)
		case strings.HasPrefix(r.URL.Path, "/api/v1/account/can-i/clusters/"):
			t.Error("a raw cluster URL would be normalized by stock can-i")
			_, _ = w.Write([]byte(`{"value":"no"}`))
		default:
			_, _ = w.Write([]byte(`{"value":"yes"}`))
		}
	})
	destination := Destination{Server: server, Namespace: "workloads"}
	warnings, err := client.CheckPackageTarget(t.Context(), destination)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("visible cluster: got %v, %v", warnings, err)
	}
	for _, object := range []string{server, "HTTPS://kubernetes.default.svc"} {
		err := client.RequirePermission(
			t.Context(),
			Permission{"clusters", "update", object},
		)
		if !errors.Is(err, ErrPermissionUnverified) {
			t.Fatalf("raw cluster update check %q: got %v", object, err)
		}
	}
}

func TestManagedRepositoryIgnoresOtherProjectWithSameURL(t *testing.T) {
	const source = "https://durpdeploy.example/argocd/sources/test"
	client, _ := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/repositories/" + source:
			w.WriteHeader(http.StatusInternalServerError)
		case "/api/v1/account/can-i/repositories/get/development/" + source:
			_, _ = w.Write([]byte(`{"value":"yes"}`))
		case "/api/v1/repositories":
			data := map[string]any{
				"items": []ManagedRepository{{URL: source, Project: "other"}},
			}
			_ = json.NewEncoder(w).Encode(data)
		default:
			t.Errorf("unexpected endpoint %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	if err := client.ReadManagedRepository(t.Context(), source, "dd-test"); !errors.Is(
		err,
		ErrMissing,
	) {
		t.Fatalf(
			"scoped repository lookup returned %v, want confirmed absence",
			err,
		)
	}
}

func TestExternalAppProjectOptionalReadRequiresAuthentication(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		loggedIn bool
		want     error
	}{
		{"scoped", http.StatusForbidden, true, nil},
		{"signed out", http.StatusUnauthorized, false, ErrAuthentication},
		{"hidden", http.StatusNotFound, false, ErrAuthentication},
		{"unavailable", http.StatusServiceUnavailable, true, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := fixtureClient(
				t,
				func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/v1/projects/development/detailed":
						w.WriteHeader(tc.status)
					case "/api/v1/session/userinfo":
						_ = json.NewEncoder(w).
							Encode(map[string]bool{"loggedIn": tc.loggedIn})
					default:
						t.Errorf("unexpected endpoint %q", r.URL.Path)
						w.WriteHeader(http.StatusNotFound)
					}
				},
			)
			warning, err := client.checkExistingPackagePolicy(
				t.Context(),
				ManagedDefinition{},
				false,
			)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if tc.want == nil &&
				!strings.Contains(warning, "could not read AppProject") {
				t.Fatalf("missing unreadable project warning: %q", warning)
			}
		})
	}
}

func TestExternalAppProjectApplicationNamespace(t *testing.T) {
	source := "https://durpdeploy.example/argocd/sources/test"
	destination := Destination{
		Server:    "https://kubernetes.default.svc",
		Namespace: "workloads",
	}
	project := map[string]any{
		"metadata": map[string]any{
			"name": "team", "namespace": "argocd",
			"annotations": map[string]string{
				managedNamespaceAnnotation: namespaceSharedTargets,
			},
		},
		"spec": map[string]any{
			"sourceNamespaces": []string{"allowed-apps"},
			"sourceRepos":      []string{source},
			"destinations":     []Destination{destination},
			"clusterResourceBlacklist": []namedClusterResource{
				{Group: "*", Kind: "*"},
			},
		},
	}
	data, err := json.Marshal(project)
	if err != nil {
		t.Fatal(err)
	}
	var declared appProjectWire
	if err := json.Unmarshal(data, &declared); err != nil {
		t.Fatal(err)
	}
	client, _ := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/projects/team/detailed" {
			t.Errorf("unexpected endpoint %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"project": project,
		})
	})
	client.config.Project = "team"
	definition := ManagedDefinition{
		RepositoryURL: source,
		Destination:   destination,
	}
	for _, namespace := range []string{"argocd", "allowed-apps", "other-apps"} {
		client.config.AppNamespace = namespace
		warning, err := client.checkExistingPackagePolicy(
			t.Context(),
			definition,
			false,
		)
		if namespace == "other-apps" {
			var field *FieldError
			if !errors.As(err, &field) ||
				field.Field != "application_namespace" {
				t.Fatalf("got %v, want Application namespace denial", err)
			}
		} else if err != nil || warning != "" {
			t.Fatalf("permitted namespace %q: %s, %v", namespace, warning, err)
		}
		review := definition
		err = client.planExistingAppProject(t.Context(), &review, declared, nil)
		if namespace == "other-apps" {
			var field *FieldError
			if !errors.As(err, &field) ||
				field.Field != "application_namespace" {
				t.Fatalf(
					"shared plan returned %v, want Application namespace denial",
					err,
				)
			}
		} else if err != nil || review.NamespaceScope == "" {
			t.Fatalf("shared plan for %q did not freeze scope: %v", namespace, err)
		}
	}
}

func TestInheritedAppProjectVerifiesRegisteredSource(t *testing.T) {
	const source = "https://durpdeploy.example/argocd/sources/test"
	for _, project := range []string{"development", "other"} {
		t.Run(project, func(t *testing.T) {
			client, _ := fixtureClient(
				t,
				func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/api/v1/projects/development/detailed" {
						t.Errorf("unexpected endpoint %q", r.URL.Path)
						w.WriteHeader(http.StatusNotFound)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"project": map[string]any{
							"metadata": map[string]string{
								"name":      "development",
								"namespace": "argocd",
							},
							"spec": map[string]any{"sourceRepos": []string{}},
						},
						"clusters": []struct{}{{}},
						"repositories": []ManagedRepository{
							{URL: source, Project: project},
						},
					})
				},
			)
			warning, err := client.checkExistingPackagePolicy(
				t.Context(),
				ManagedDefinition{
					RepositoryURL: source,
				},
				true,
			)
			if project == "development" {
				if err != nil || warning == "" {
					t.Fatalf(
						"expected a policy warning, got %q, %v",
						warning,
						err,
					)
				}
			} else if err == nil || !strings.Contains(err.Error(), "did not include the registered private chart source") {
				t.Fatalf("expected a scoped source error, got %v", err)
			}
		})
	}
}
