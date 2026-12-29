package argocdtest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"durpdeploy/internal/argocd"
)

func TestFixtureTreeTimeoutDoesNotBlockConcurrentRequests(t *testing.T) {
	f := NewWorkload(t)
	f.SetMode("tree-timeout")

	client, err := argocd.NewClient(f.Config)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close()

	treeCtx, cancelTree := context.WithCancel(t.Context())
	defer cancelTree()
	treeDone := make(chan error, 1)
	go func() {
		url := f.Config.URL + "/api/v1/applications/application/resource-tree" +
			"?project=applications&appNamespace=argocd"
		req, reqErr := http.NewRequestWithContext(
			treeCtx, http.MethodGet, url, http.NoBody,
		)
		if reqErr != nil {
			treeDone <- reqErr
			return
		}
		req.Header.Set("Authorization", "Bearer "+Token)
		resp, doErr := client.HTTP.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		treeDone <- doErr
	}()

	deadline := time.Now().Add(5 * time.Second)
	for f.WorkloadReads() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for resource-tree request")
		}
		time.Sleep(5 * time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := client.Get(ctx, false); err != nil {
		t.Fatalf("concurrent Get blocked during tree-timeout: %v", err)
	}

	cancelTree()
	select {
	case err := <-treeDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("tree-timeout err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("tree-timeout request did not exit after cancel")
	}
}

func TestManagedFixtureListApplicationsWhenPrimaryNil(t *testing.T) {
	f := NewManaged(t)
	client, err := argocd.NewClient(f.Config)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer client.Close()

	// Raw list when f.app is nil must be 200 with [] (not 404 or [null]).
	url := f.Config.URL +
		"/api/v1/applications?project=applications&appNamespace=argocd"
	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet, url, http.NoBody,
	)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+Token)
	resp, err := client.HTTP.Do(req)
	if err != nil {
		t.Fatalf("GET /api/v1/applications: %v", err)
	}
	var raw struct {
		Items []json.RawMessage `json:"items"`
	}
	decodeErr := json.NewDecoder(resp.Body).Decode(&raw)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || decodeErr != nil ||
		len(raw.Items) != 0 {
		t.Fatalf(
			"GET /api/v1/applications = (%d, %v, %s), want (200, nil, [])",
			resp.StatusCode, decodeErr, raw.Items,
		)
	}

	if apps, err := client.List(t.Context()); err != nil || len(apps) != 0 {
		t.Fatalf("List with nil primary app = (%+v, %v), want empty", apps, err)
	}
	if _, err := client.Get(t.Context(), false); !errors.Is(
		err, argocd.ErrMissing,
	) {
		t.Fatalf("Get absent primary app err = %v, want ErrMissing", err)
	}

	// Listing with f.app == nil still returns otherManagedApps without nulls.
	source := map[string]any{
		"repoURL": "https://git.example/other.git", "path": "app",
		"targetRevision": Revision,
	}
	destination := map[string]any{
		"server":    "https://kubernetes.default.svc",
		"namespace": destinationNamespace,
	}
	f.SetManagedApplication("other-app", map[string]any{
		"metadata": map[string]any{
			"name": "other-app", "namespace": "argocd",
			"uid": "fixture-other-uid",
		},
		"spec": map[string]any{
			"project": "applications", "source": source,
			"destination": destination,
		},
		"status": map[string]any{
			"sync": map[string]any{
				"status": "Synced", "revision": Revision,
				"comparedTo": map[string]any{
					"source": source, "destination": destination,
				},
			},
			"health":       map[string]any{"status": "Healthy"},
			"reconciledAt": time.Now().UTC().Format(time.RFC3339),
		},
	})
	f.SetManagedApplication("nil-app", nil)

	apps, err := client.List(t.Context())
	if err != nil || len(apps) != 1 || apps[0].Name != "other-app" {
		t.Fatalf("List = (%+v, %v), want single app other-app", apps, err)
	}
}
