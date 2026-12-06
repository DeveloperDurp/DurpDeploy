package argocdtest

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// NewManifestComparison provides resources with ArgoCD-reported drift.
func NewManifestComparison(t testing.TB) *Fixture {
	t.Helper()
	f := NewComponents(t)
	f.SetManifestResourceSync("Deployment", "OutOfSync")
	f.SetManifestResourceSync("Service", "OutOfSync")
	return f
}

func (f *Fixture) SetManifestResourceSync(kind, status string) {
	f.Edit(func(app map[string]any) {
		resources := app["status"].(map[string]any)["resources"].([]any)
		for _, entry := range resources {
			resource := entry.(map[string]any)
			if resource["kind"] == kind &&
				resource["namespace"] == destinationNamespace {
				resource["status"] = status
			}
		}
	})
}

func (f *Fixture) ComparisonReads() (requests, manifests int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requestReads, f.manifestReads
}

func (f *Fixture) serveManifestComparison(
	w http.ResponseWriter, r *http.Request,
) bool {
	if r.URL.Path != "/api/v1/applications/application/managed-resources" {
		return false
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return true
	}
	f.manifestReads++
	query := r.URL.Query()
	if query.Get("namespace") != destinationNamespace || !query.Has("group") {
		http.Error(w, PrivateValue, http.StatusBadRequest)
		return true
	}
	group, kind, name := query.Get(
		"group",
	), query.Get(
		"kind",
	), query.Get(
		"name",
	)
	item := map[string]string{
		"group": group, "kind": kind, "name": name,
		"namespace": destinationNamespace, "diff": PrivateValue,
	}
	if group == "apps" && kind == "Deployment" && name == "application" {
		item["liveState"] = workloadWithPodFields(workloadManifest,
			`"dnsPolicy":"ClusterFirst"`)
		item["targetState"] = workloadComparisonManifest("6", "1.2.4")
		item["normalizedLiveState"] = workloadWithPodFields(
			workloadComparisonManifest("3", "1.2.3"),
			`"dnsPolicy":"ClusterFirst","schedulerName":"`+PrivateValue+`-live"`,
		)
		item["predictedLiveState"] = workloadWithPodFields(
			workloadComparisonManifest("9", "1.2.4"),
			`"dnsPolicy":"ClusterFirst","schedulerName":"`+PrivateValue+`-target"`,
		)
	} else if !populateComponentComparison(item) {
		http.Error(w, PrivateValue, http.StatusBadRequest)
		return true
	}
	switch f.mode {
	case "manifest-create":
		item["liveState"] = "null"
	case "manifest-delete":
		item["targetState"] = "null"
	case "manifest-no-drift":
		item["targetState"] = workloadManifest
		item["normalizedLiveState"] = item["liveState"]
		item["predictedLiveState"] = item["liveState"]
	case "manifest-no-prediction":
		delete(item, "predictedLiveState")
	case "manifest-wrong-item":
		item["namespace"] = "other-namespace"
	case "manifest-sync-once":
		status := f.app["status"].(map[string]any)
		status["sync"].(map[string]any)["status"] = "OutOfSync"
		f.mode = "succeed"
	case "manifest-reconcile", "manifest-reconcile-once":
		status := f.app["status"].(map[string]any)
		at, _ := time.Parse(time.RFC3339, status["reconciledAt"].(string))
		status["reconciledAt"] = at.Add(time.Second).Format(time.RFC3339)
		if f.mode == "manifest-reconcile-once" {
			f.mode = "succeed"
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{item}})
	return true
}

func populateComponentComparison(item map[string]string) bool {
	for _, resource := range componentResources {
		if !resource.tracked || resource.Namespace != item["namespace"] ||
			resource.Group != item["group"] || resource.Kind != item["kind"] ||
			resource.Name != item["name"] {
			continue
		}
		manifest, err := componentManifest(resource)
		if err != nil {
			return false
		}
		item["liveState"] = manifest
		switch resource.Kind {
		case "Service":
			item["targetState"] = strings.Replace(
				manifest,
				`"port":80`,
				`"port":81`,
				1,
			)
			item["normalizedLiveState"] = manifest
			item["predictedLiveState"] = item["targetState"]
		case "Secret":
			item["targetState"] = strings.Replace(
				manifest,
				"client-key",
				"client-cert",
				1,
			)
		default:
			item["targetState"] = manifest
		}
		return true
	}
	return false
}

func workloadComparisonManifest(replicas, image string) string {
	manifest := strings.Replace(
		workloadManifest,
		`"replicas":4`,
		`"replicas":`+replicas,
		1,
	)
	return strings.Replace(
		manifest,
		"example.test/web:1.2.3",
		"example.test/web:"+image,
		1,
	)
}

func workloadWithPodFields(manifest, fields string) string {
	return strings.Replace(
		manifest,
		`"initContainers":`,
		fields+`,"initContainers":`,
		1,
	)
}
