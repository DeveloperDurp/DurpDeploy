package argocdtest

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"
)

const ComponentFixtureText = "secret-fixture-bytes"

var ComponentFixtureBinary = base64.StdEncoding.EncodeToString(
	[]byte(ComponentFixtureText),
)

type componentRef struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	UID       string `json:"uid"`
	Version   string `json:"version"`
}

type componentFixture struct {
	componentRef
	tracked          bool
	inventoryVersion string
	manifest         string
}

// NewComponents serves several resource kinds tracked by the same Application.
func NewComponents(t testing.TB) *Fixture {
	t.Helper()
	f := NewWorkload(t)
	f.Edit(func(app map[string]any) {
		f.components = true
		status := app["status"].(map[string]any)
		resources := status["resources"].([]any)[:1]
		for _, resource := range componentResources {
			if resource.tracked {
				resources = append(resources, map[string]any{
					"group": resource.Group, "kind": resource.Kind,
					"name": resource.Name, "namespace": resource.Namespace,
					"version": resource.inventoryVersion,
					"status":  "Synced", "health": map[string]string{"status": "Healthy"},
				})
			}
		}
		status["resources"] = resources
	})
	return f
}

func (f *Fixture) serveComponents(w http.ResponseWriter, r *http.Request) bool {
	const application = "/api/v1/applications/application"
	path := r.URL.Path
	if path != application+"/resource" && path != application+"/resource-tree" {
		return false
	}
	query := r.URL.Query()
	if path == application+"/resource" && query.Get("kind") == "Deployment" {
		return false
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return true
	}
	f.workloadReads++
	if path == application+"/resource-tree" {
		f.serveComponentTree(w)
		return true
	}
	for _, resource := range componentResources {
		if query.Get("resourceName") == resource.Name &&
			query.Get("namespace") == resource.Namespace &&
			query.Get("group") == resource.Group &&
			query.Get("kind") == resource.Kind &&
			query.Get("version") == resource.inventoryVersion {
			if f.mode == "manifest-create" {
				http.Error(w, PrivateValue, http.StatusNotFound)
				return true
			}
			if f.mode == "wrong-manifest-namespace" {
				resource.Namespace = "other-namespace"
			}
			encodeComponentManifest(w, resource)
			return true
		}
	}
	http.Error(w, PrivateValue, http.StatusBadRequest)
	return true
}

func encodeComponentManifest(w http.ResponseWriter, resource componentFixture) {
	manifest, err := componentManifest(resource)
	if err != nil {
		http.Error(
			w,
			"invalid fixture manifest",
			http.StatusInternalServerError,
		)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"manifest": manifest})
}

func componentManifest(resource componentFixture) (string, error) {
	version := resource.Version
	if resource.Group != "" {
		version = resource.Group + "/" + version
	}
	var manifest map[string]any
	if err := json.Unmarshal([]byte(resource.manifest), &manifest); err != nil {
		return "", err
	}
	manifest["apiVersion"] = version
	manifest["kind"] = resource.Kind
	manifest["metadata"] = map[string]any{
		"name": resource.Name, "namespace": resource.Namespace, "uid": resource.UID,
		"creationTimestamp": "2026-11-29T12:01:00Z",
		"annotations": map[string]string{
			"private-annotation": PrivateValue,
		},
	}
	encoded, err := json.Marshal(manifest)
	return string(encoded), err
}

func (f *Fixture) serveComponentTree(w http.ResponseWriter) {
	var tree struct {
		Nodes []json.RawMessage `json:"nodes"`
	}
	if f.mode == "tree-unavailable" {
		http.Error(w, PrivateValue, http.StatusServiceUnavailable)
		return
	}
	if f.mode == "tree-empty" {
		_, _ = w.Write([]byte(`{}`))
		return
	}
	_ = json.Unmarshal([]byte(workloadTree), &tree)
	for _, resource := range componentResources {
		ref := resource.componentRef
		if f.mode == "tree-root-removed" && ref.Kind == "Service" {
			continue
		}
		if f.mode == "tree-uid-changed" && ref.Kind == "Service" {
			ref.UID = "replacement-service"
		}
		encoded, _ := json.Marshal(ref)
		tree.Nodes = append(tree.Nodes, encoded)
	}
	var pods []json.RawMessage
	_ = json.Unmarshal([]byte(componentPods), &pods)
	tree.Nodes = append(tree.Nodes, pods...)
	_ = json.NewEncoder(w).Encode(tree)
}

var componentResources = []componentFixture{
	{
		componentRef: componentRef{
			"",
			"Service",
			"application",
			destinationNamespace,
			"service-1",
			"v1",
		},
		tracked: true,
		manifest: `{"spec":{"type":"NodePort","clusterIP":"10.96.0.12",
			"selector":{"private-label":"` + PrivateValue + `"},
			"ports":[{"name":"http","protocol":"TCP","port":80,
			"targetPort":"web","nodePort":30080}]}}`,
	},
	{
		componentRef: componentRef{
			"",
			"ConfigMap",
			"application",
			destinationNamespace,
			"configmap-1",
			"v1",
		},
		tracked: true,
		manifest: `{"data":{"application.yaml":"` + PrivateValue + `"},
			"binaryData":{"ca-bundle":"` + ComponentFixtureBinary + `"}}`,
	},
	{
		componentRef: componentRef{
			"",
			"Secret",
			"application",
			destinationNamespace,
			"secret-1",
			"v1",
		},
		tracked: true,
		manifest: `{"type":"Opaque","data":{"password":"` + ComponentFixtureBinary + `",
			"client-key":"` + ComponentFixtureBinary + `"},
			"stringData":{"private-write-only-key":"` + PrivateValue + `"}}`,
	},
	{
		componentRef: componentRef{
			"apps",
			"StatefulSet",
			"database",
			destinationNamespace,
			"statefulset-1",
			"v1",
		},
		tracked:          true,
		inventoryVersion: "v1",
		manifest: `{"spec":{"replicas":2,"serviceName":"database",
			"updateStrategy":{"type":"RollingUpdate"},
			"template":{"spec":{"containers":[{
				"name":"database","image":"example.test/database:16",
				"ports":[{"containerPort":5432}],
				"env":[{"name":"PRIVATE_DATABASE_ENV","value":"` + PrivateValue + `"}]
			}]}}},"status":{"readyReplicas":1,"replicas":2,"updatedReplicas":1}}`,
	},
	{
		componentRef: componentRef{"operator.example.test", "Database-Cluster",
			"database", destinationNamespace, "custom-1", "v1beta1"},
		tracked: true,
		manifest: `{"spec":{"admin":{"password":"` + PrivateValue + `"}},
			"status":{"message":"` + PrivateValue + `"}}`,
	},
	{
		componentRef: componentRef{
			"",
			"Service",
			"foreign-service",
			"other-namespace",
			"service-2",
			"v1",
		},
		tracked:  true,
		manifest: `{}`,
	},
	{
		componentRef: componentRef{
			"",
			"Service",
			"untracked-service",
			destinationNamespace,
			"service-3",
			"v1",
		},
		manifest: `{}`,
	},
}

const componentPods = `[
  {"kind":"Pod","version":"v1","name":"database-0","uid":"stateful-pod-1",
    "namespace":"application-dev","createdAt":"2026-11-29T12:02:00Z",
    "parentRefs":[{"group":"apps","kind":"StatefulSet","name":"database",
      "namespace":"application-dev","uid":"statefulset-1"}],
    "info":[{"name":"Status Reason","value":"Running"},
      {"name":"Containers","value":"1/1"}],"health":{"status":"Healthy"}},
  {"kind":"Pod","version":"v1","name":"old-database-0","uid":"stateful-pod-2",
    "namespace":"application-dev",
    "parentRefs":[{"group":"apps","kind":"StatefulSet","name":"database",
      "namespace":"application-dev","uid":"old-statefulset"}]}
]`
