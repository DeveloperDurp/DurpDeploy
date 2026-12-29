package argocdtest

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// NewWorkload adds the Deployment resource and tree APIs to the fixture.
func NewWorkload(t testing.TB) *Fixture {
	t.Helper()
	f := New(t)
	f.EnableWorkload()
	return f
}

func (f *Fixture) EnableWorkload() {
	f.Edit(func(app map[string]any) {
		f.workload = true
		status := app["status"].(map[string]any)
		status["resources"] = []any{
			map[string]any{
				"group": "apps", "kind": "Deployment", "name": "application",
				"namespace": destinationNamespace, "status": "Synced",
				"health": map[string]any{"status": "Healthy"},
			},
			map[string]any{
				"kind": "Secret", "name": "credentials",
				"namespace": destinationNamespace,
			},
		}
	})
}

func (f *Fixture) OnWorkloadRecheck(change func(context.Context)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.workloadRecheck = change
}

func (f *Fixture) WorkloadReads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.workloadReads
}

// serveWorkload runs under the fixture lock. When wait is true, the caller
// releases the lock and waits for r.Context().Done().
func (f *Fixture) serveWorkload(
	w http.ResponseWriter,
	r *http.Request,
) (handled, wait bool) {
	const application = "/api/v1/applications/application"
	path := r.URL.Path
	if path != application+"/resource" && path != application+"/resource-tree" {
		return false, false
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return true, false
	}
	f.workloadReads++
	if path == application+"/resource-tree" {
		if f.workloadRecheck != nil {
			f.nextGet = f.workloadRecheck
			f.workloadRecheck = nil
		}
		switch f.mode {
		case "tree-unavailable":
			http.Error(w, PrivateValue, http.StatusServiceUnavailable)
		case "tree-timeout":
			return true, true
		case "tree-no-children":
			_, _ = w.Write(
				[]byte(
					`{"nodes":[{"group":"apps","kind":"Deployment","namespace":"application-dev","name":"application","uid":"deployment-1"}]}`,
				),
			)
		case "tree-overflow":
			_, _ = w.Write(
				[]byte(`{"nodes":[` + strings.Repeat("null,", 4096) + `null]}`),
			)
		case "tree-uid-changed":
			_, _ = w.Write([]byte(strings.Replace(workloadTree,
				`"uid":"deployment-1"`, `"uid":"replacement"`, 1)))
		case "inventory-changed":
			f.app["status"].(map[string]any)["resources"] = []any{}
			_, _ = w.Write([]byte(workloadTree))
		default:
			_, _ = w.Write([]byte(workloadTree))
		}
		return true, false
	}
	if f.mode == "resource-missing" {
		http.Error(w, PrivateValue, http.StatusBadRequest)
		return true, false
	}
	query := r.URL.Query()
	if query.Get("resourceName") != "application" ||
		query.Get("namespace") != destinationNamespace ||
		query.Get("group") != "apps" || query.Get("kind") != "Deployment" ||
		query.Get("version") != "v1" {
		w.WriteHeader(http.StatusBadRequest)
		return true, false
	}
	manifest := workloadManifest
	if f.mode == "many-ports" {
		ports := make([]map[string]int, 65)
		for i := range ports {
			ports[i] = map[string]int{"containerPort": 8080 + i}
		}
		encoded, _ := json.Marshal(ports)
		manifest = strings.Replace(manifest,
			`[{"containerPort":8080,"protocol":"TCP"}]`, string(encoded), 1)
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"manifest": manifest})
	return true, false
}

const workloadManifest = `{
  "apiVersion":"apps/v1",
  "kind":"Deployment",
  "metadata":{
    "name":"application","namespace":"application-dev","uid":"deployment-1",
    "creationTimestamp":"2026-11-29T11:59:00Z",
    "annotations":{"private-annotation":"` + PrivateValue + `"}
  },
  "spec":{
    "replicas":4,
    "strategy":{"type":"RollingUpdate"},
    "template":{"spec":{
      "initContainers":[{"name":"init-schema","image":"example.test/schema:1"}],
      "containers":[{
        "name":"web","image":"example.test/web:1.2.3",
        "ports":[{"containerPort":8080,"protocol":"TCP"}],
        "env":[{"name":"PRIVATE_DEPLOYMENT_ENV","value":"` + PrivateValue + `"}]
      }]
    }}
  },
  "status":{
    "replicas":5,"readyReplicas":3,"updatedReplicas":1,"availableReplicas":2,
    "conditions":[{
      "type":"Available","status":"True","reason":"MinimumReplicasAvailable",
      "lastTransitionTime":"2026-11-29T12:00:00Z","message":"` + PrivateValue + `"
    }]
  }
}`

const workloadTree = `{"nodes":[
  {"group":"apps","kind":"Deployment","namespace":"application-dev",
    "name":"application","uid":"deployment-1"},
  {"group":"apps","kind":"ReplicaSet","namespace":"application-dev",
    "name":"application-5bb77df99","uid":"replica-set-1",
    "parentRefs":[{"group":"apps","kind":"Deployment","namespace":"application-dev",
      "name":"application","uid":"deployment-1"}]},
  {"kind":"Pod","namespace":"application-dev","name":"application-5bb77df99-l478m",
    "uid":"pod-1","createdAt":"2026-11-29T12:02:00Z",
    "parentRefs":[{"group":"apps","kind":"ReplicaSet","namespace":"application-dev",
      "name":"application-5bb77df99","uid":"replica-set-1"}],
    "health":{"status":"Healthy","message":"` + PrivateValue + `"},
    "info":[{"name":"Status Reason","value":"Running"},
      {"name":"Containers","value":"1/1"},{"name":"Restart Count","value":"2"},
      {"name":"Unrelated detail","value":"` + PrivateValue + `"}]},
  {"group":"apps","kind":"ReplicaSet","namespace":"application-dev",
    "name":"old-replicaset","uid":"replica-set-2",
    "parentRefs":[{"group":"apps","kind":"Deployment","namespace":"application-dev",
      "name":"application","uid":"deleted-deployment"}]},
  {"kind":"Pod","namespace":"application-dev","name":"old-deployment-pod","uid":"pod-2",
    "parentRefs":[{"group":"apps","kind":"ReplicaSet","namespace":"application-dev",
      "name":"old-replicaset","uid":"replica-set-2"}]},
  {"kind":"Pod","namespace":"application-dev","name":"old-replicaset-pod","uid":"pod-3",
    "parentRefs":[{"group":"apps","kind":"ReplicaSet","namespace":"application-dev",
      "name":"application-5bb77df99","uid":"deleted-replicaset"}]},
  {"kind":"Pod","namespace":"different-namespace","name":"foreign-pod","uid":"pod-4",
    "parentRefs":[{"group":"apps","kind":"ReplicaSet","namespace":"application-dev",
      "name":"application-5bb77df99","uid":"replica-set-1"}]},
  {"kind":"Pod","namespace":"application-dev","name":"standalone-pod","uid":"pod-5"}
]}`
