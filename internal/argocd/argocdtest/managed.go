package argocdtest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func (f *Fixture) PauseNextAppProjectUpdate(
	t testing.TB,
) (<-chan struct{}, func()) {
	t.Helper()
	started, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	f.mu.Lock()
	f.nextProjectUpdate = func(ctx context.Context) {
		close(started)
		select {
		case <-resume:
		case <-ctx.Done():
		}
	}
	f.mu.Unlock()
	t.Cleanup(release)
	return started, release
}

func NewManaged(t testing.TB) *Fixture {
	t.Helper()
	f := New(t)
	f.managed = true
	f.controllerNS = "argocd"
	f.version = "v3.4.4+test"
	f.app = nil
	f.otherManagedApps = map[string]map[string]any{}
	f.repositories = map[string]map[string]any{}
	return f
}

func NewManagedCollision(t testing.TB) *Fixture {
	t.Helper()
	f := New(t)
	f.managed = true
	f.controllerNS = "argocd"
	f.otherManagedApps = map[string]map[string]any{}
	f.repositories = map[string]map[string]any{}
	return f
}

func (f *Fixture) ManagedWrites() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.repositoryWrites, f.applicationWrites
}

func (f *Fixture) RemoveAppProject() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.missingAppProject = true
	f.appProject = nil
}

func (f *Fixture) SetAppProject(project map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.appProject, _ = json.Marshal(project)
	f.missingAppProject = false
}

func (f *Fixture) RemoveWorkloadNamespace() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.namespaceMissing = true
}

func (f *Fixture) WorkloadNamespaceExists() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.namespaceMissing
}

func (f *Fixture) SetApplication(app map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.app = app
}

func (f *Fixture) SetLateApplication(app map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lateApplication = app
}

func (f *Fixture) AppProjectWrites() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.appProjectWrites
}

func (f *Fixture) AppProject() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return bytes.Clone(f.appProject)
}

func (f *Fixture) SetControllerNamespace(namespace string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.controllerNS = namespace
}

func (f *Fixture) serveAppProject(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+Token {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.Method == http.MethodGet &&
		f.permissionDenied("projects", "get", f.Config.Project) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/"+f.Config.Project+"/detailed":
		if f.mode == "project-details-forbidden" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if f.appProject == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		reply := map[string]any{"project": f.appProject}
		var repositories []map[string]any
		for _, repo := range f.repositories {
			if repo["project"] == f.Config.Project {
				repositories = append(repositories, f.sanitizedRepository(repo))
			}
		}
		reply["repositories"] = repositories
		if f.staleProject != nil {
			reply["project"] = f.staleProject
			f.staleProject = nil
		}
		if f.mode == "stale-appproject-mode" {
			var stale struct {
				Metadata map[string]any  `json:"metadata"`
				Spec     json.RawMessage `json:"spec"`
			}
			_ = json.Unmarshal(f.appProject, &stale)
			stale.Metadata["annotations"] = map[string]string{
				"durpdeploy.io/create-workload-namespace": "true",
			}
			reply["project"] = stale
		}
		if f.mode == "expanded-project-scope" {
			reply["globalProjects"] = []map[string]any{
				{"metadata": map[string]string{"name": "global"}},
			}
		}
		_ = json.NewEncoder(w).Encode(reply)
		return
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/"+f.Config.Project:
		if f.missingAppProject && f.mode != "project-present" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects":
		f.appProjectWrites++
		if f.mode == "reject-project" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if !f.missingAppProject {
			w.WriteHeader(http.StatusConflict)
			return
		}
		var payload struct {
			Project map[string]any
			Upsert  bool
		}
		if json.NewDecoder(r.Body).Decode(&payload) != nil ||
			len(payload.Project) == 0 || payload.Upsert {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		metadata, ok := payload.Project["metadata"].(map[string]any)
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		metadata["uid"] = "fixture-app-project-uid"
		metadata["resourceVersion"] = "1"
		f.appProject, _ = json.Marshal(payload.Project)
		f.missingAppProject = false
		if f.mode == "drop-project" {
			f.drop(w)
			return
		}
	case r.Method == http.MethodPut && r.URL.Path == "/api/v1/projects/"+f.Config.Project:
		if !f.updateAppProject(w, r) {
			return
		}
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if f.appProject != nil {
		_ = json.NewEncoder(w).Encode(f.appProject)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"metadata": map[string]string{"name": f.Config.Project},
	})
}

func (f *Fixture) updateAppProject(
	w http.ResponseWriter,
	r *http.Request,
) bool {
	f.appProjectWrites++
	var previous struct {
		Metadata map[string]any
	}
	if json.Unmarshal(f.appProject, &previous) != nil || f.missingAppProject {
		w.WriteHeader(http.StatusNotFound)
		return false
	}
	var payload struct {
		Project map[string]any
	}
	if json.NewDecoder(r.Body).Decode(&payload) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return false
	}
	metadata, ok := payload.Project["metadata"].(map[string]any)
	version, _ := metadata["resourceVersion"].(string)
	if !ok || metadata["uid"] != previous.Metadata["uid"] ||
		version == "" || version != previous.Metadata["resourceVersion"] ||
		f.mode == "conflict-project-update" {
		w.WriteHeader(http.StatusConflict)
		return false
	}
	metadata["resourceVersion"] = "updated-" + version
	spec, _ := payload.Project["spec"].(map[string]any)
	destinations, _ := spec["destinations"].([]any)
	for _, entry := range destinations {
		destination, _ := entry.(map[string]any)
		if destination["name"] == "" {
			delete(destination, "name")
		}
	}
	if f.mode == "stale-project-update-details" {
		f.staleProject = f.appProject
	}
	f.appProject, _ = json.Marshal(payload.Project)
	if f.mode == "drop-project-update" {
		f.drop(w)
		return false
	}
	return true
}

func (f *Fixture) drop(w http.ResponseWriter) {
	connection, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		_ = connection.Close()
	}
}

func (f *Fixture) serveManagedRepository(
	w http.ResponseWriter,
	r *http.Request,
) {
	if r.Header.Get("Authorization") != "Bearer "+Token ||
		r.URL.Query().Get("appProject") != "applications" {
		w.WriteHeader(403)
		return
	}
	if r.Method == http.MethodGet && f.managed &&
		f.mode == "expand-project-during-repository-read" {
		f.mode = "expanded-project-scope"
	}
	if r.Method == http.MethodGet && r.URL.Path == "/api/v1/repositories" {
		if f.mode == "repository-list-unavailable" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		items := []map[string]any{}
		for url, repo := range f.repositories {
			project, _ := repo["project"].(string)
			if !f.permissionDenied("repositories", "get", project+"/"+url) {
				items = append(items, f.sanitizedRepository(repo))
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		return
	}
	source := strings.TrimPrefix(r.URL.Path, "/api/v1/repositories/")
	if url, charts := strings.CutSuffix(source, "/helmcharts"); charts &&
		r.Method == http.MethodGet {
		switch {
		case f.repositories[url] == nil,
			f.permissionDenied("repositories", "get", f.Config.Project+"/"+url):
			w.WriteHeader(http.StatusForbidden)
		case f.mode == "helm-index-unreachable":
			w.WriteHeader(http.StatusBadRequest)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		}
		return
	}
	if r.Method == http.MethodPost {
		f.repositoryWrites++
		if f.mode == "reject-repository" {
			w.WriteHeader(403)
			return
		}
		var repository map[string]any
		if json.NewDecoder(r.Body).Decode(&repository) != nil {
			w.WriteHeader(400)
			return
		}
		source, _ = repository["repo"].(string)
		if f.permissionDenied(
			"repositories",
			"create",
			f.Config.Project+"/"+source,
		) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if f.repositories[source] != nil {
			w.WriteHeader(409)
			return
		}
		f.repositories[source] = repository
		if f.mode == "drop-repository" {
			f.drop(w)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"repo": repository["repo"], "type": repository["type"], "name": repository["name"],
		})
		return
	}
	repository := f.repositories[source]
	if repository == nil ||
		r.Method == http.MethodGet &&
			f.permissionDenied(
				"repositories",
				"get",
				f.Config.Project+"/"+source,
			) {
		// ArgoCD's item GET returns PermissionDenied for an absent repository.
		w.WriteHeader(http.StatusForbidden)
		return
	}
	_ = json.NewEncoder(w).Encode(f.sanitizedRepository(repository))
}

func (f *Fixture) sanitizedRepository(
	repository map[string]any,
) map[string]any {
	redacted := map[string]any{}
	for key, value := range repository {
		if key != "password" &&
			(key != "username" || !strings.HasPrefix(f.version, "v3.4.")) {
			redacted[key] = value
		}
	}
	return redacted
}

// Keep the primary Application in the same slot used by the fixture's helpers.
// Additional package targets select their own slot while the fixture lock is held.
func (f *Fixture) selectManagedApplication(name string) func() {
	if name == f.Config.Application {
		return func() {}
	}
	primary := f.app
	f.app = f.otherManagedApps[name]
	return func() {
		if f.app != nil {
			f.otherManagedApps[name] = f.app
		}
		f.app = primary
	}
}

func (f *Fixture) serveManagedApplicationRequest(
	w http.ResponseWriter,
	r *http.Request,
) bool {
	if r.Method == http.MethodGet && f.mode == "application-get-forbidden" {
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	if r.Method == http.MethodGet && f.repositoryWrites != 0 &&
		f.mode == "expand-project-during-application-read" {
		f.mode = "expanded-project-scope"
	}
	if r.Method == http.MethodGet && r.URL.Query().Get("refresh") == "hard" &&
		f.mode == "expand-project-during-refresh" {
		f.mode = "expanded-project-scope"
	}
	if (r.Method == http.MethodPost || r.Method == http.MethodPut) &&
		!strings.HasSuffix(r.URL.Path, "/sync") {
		f.serveManagedApplication(w, r)
		return true
	}
	if f.app == nil && r.URL.Path != "/api/v1/applications" {
		w.WriteHeader(404)
		return true
	}
	if f.missingAppProject {
		w.WriteHeader(http.StatusBadRequest)
		return true
	}
	return false
}

func (f *Fixture) serveManagedApplication(
	w http.ResponseWriter,
	r *http.Request,
) {
	f.applicationWrites++
	if r.Method == http.MethodPost && f.lateApplication != nil {
		f.app = f.lateApplication
		f.lateApplication = nil
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if f.missingAppProject {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if f.mode == "reject-config" {
		w.WriteHeader(403)
		return
	}
	if f.mode == "drop-config-unwritten" {
		f.drop(w)
		return
	}
	var app map[string]any
	if json.NewDecoder(r.Body).Decode(&app) != nil {
		w.WriteHeader(400)
		return
	}
	metadata, ok := app["metadata"].(map[string]any)
	if !ok {
		w.WriteHeader(400)
		return
	}
	if r.Method == http.MethodPost {
		name, _ := metadata["name"].(string)
		restore := f.selectManagedApplication(name)
		defer restore()
		if f.app != nil {
			w.WriteHeader(409)
			return
		}
		metadata["uid"] = fmt.Sprintf(
			"fixture-uid-%s-%d",
			name,
			f.applicationWrites,
		)
		metadata["resourceVersion"] = "1"
	} else {
		if f.app == nil {
			w.WriteHeader(404)
			return
		}
		old := f.app["metadata"].(map[string]any)
		if f.mode == "conflict-config" {
			old["resourceVersion"] = "external-update"
			spec := f.app["spec"].(map[string]any)
			destination := maps.Clone(spec["destination"].(map[string]any))
			destination["namespace"] = "external-namespace"
			spec["destination"] = destination
		}
		if metadata["resourceVersion"] != old["resourceVersion"] || metadata["uid"] != old["uid"] {
			w.WriteHeader(409)
			return
		}
		metadata["resourceVersion"] = "updated-" + metadata["resourceVersion"].(string)
	}
	spec := app["spec"].(map[string]any)
	source := spec["source"].(map[string]any)
	app["status"] = map[string]any{
		"sync": map[string]any{
			"status":   "Synced",
			"revision": source["targetRevision"],
			"comparedTo": map[string]any{
				"source":      source,
				"destination": spec["destination"],
			},
		},
		"health": map[string]any{
			"status": "Healthy",
		}, "resources": []any{}, "reconciledAt": time.Now().UTC().Format(time.RFC3339),
	}
	f.app = app
	if strings.HasPrefix(f.mode, "drop-config") {
		f.drop(w)
		return
	}
	_ = json.NewEncoder(w).Encode(app)
}
