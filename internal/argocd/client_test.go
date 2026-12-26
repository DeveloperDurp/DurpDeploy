package argocd

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const fixtureRevision = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func TestArgoClientPreservesRequestDeadline(t *testing.T) {
	for _, flush := range []bool{false, true} {
		t.Run(fmt.Sprint(flush), func(t *testing.T) {
			release := make(chan struct{})
			defer close(release)
			client, _ := fixtureClient(
				t,
				func(w http.ResponseWriter, _ *http.Request) {
					if flush {
						w.WriteHeader(http.StatusOK)
						_ = http.NewResponseController(w).Flush()
					}
					// Hold the response open until the client observes its timeout.
					<-release
				},
			)
			var received atomic.Bool
			ctx := httptrace.WithClientTrace(
				t.Context(),
				&httptrace.ClientTrace{
					GotFirstResponseByte: func() { received.Store(true) },
				},
			)
			client.HTTP.Timeout = 500 * time.Millisecond
			_, err := client.Get(ctx, false)
			if got := received.Load(); got != flush {
				t.Fatalf("received response bytes = %t, want %t", got, flush)
			}
			if !errors.Is(err, context.DeadlineExceeded) ||
				!errors.Is(err, ErrUnavailable) ||
				IsRejected(err) {
				t.Fatalf("expected an uncertain request timeout, got %v", err)
			}
		})
	}
}

func fixtureApplication() map[string]any {
	source := map[string]any{
		"repoURL":        "https://git.example/app.git",
		"targetRevision": "main",
		"path":           "app",
		"helm":           map[string]any{"values": "password: private-value"},
	}
	destination := map[string]any{
		"server":    "https://kubernetes.default.svc",
		"namespace": "application",
	}
	return map[string]any{
		"metadata": map[string]any{
			"name":      "example",
			"namespace": "argocd",
			"uid":       "application-uid",
		},
		"spec": map[string]any{
			"project":     "development",
			"source":      source,
			"destination": destination,
		},
		"status": map[string]any{
			"sync": map[string]any{
				"status":   "Synced",
				"revision": fixtureRevision,
				"comparedTo": map[string]any{
					"source":      source,
					"destination": destination,
				},
			},
			"health": map[string]any{
				"status":  "Progressing",
				"message": "private-value",
			},
			"reconciledAt": "2026-11-13T10:00:00Z",
			"resources": []any{
				map[string]any{
					"kind":      "Secret",
					"name":      "credentials",
					"namespace": "application",
					"status":    "Synced",
				},
				map[string]any{
					"kind":      "Deployment",
					"name":      "foreign",
					"namespace": "another-namespace",
					"status":    "Synced",
				},
			},
		},
	}
}

func fixtureClient(t *testing.T, handler http.HandlerFunc) (*Client, Config) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	u, _ := url.Parse(server.URL)
	config := Config{
		URL:          "https://example.com:" + u.Port(),
		Project:      "development",
		AppNamespace: "argocd",
		Application:  "example",
		Token:        "private-token",
		CA: string(
			pem.EncodeToMemory(
				&pem.Block{
					Type:  "CERTIFICATE",
					Bytes: server.Certificate().Raw,
				},
			),
		),
	}
	client, err := NewClient(config)
	if err != nil {
		t.Fatal(err)
	}
	transport := client.HTTP.Transport.(*http.Transport)
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, u.Host)
	}
	t.Cleanup(client.Close)
	return client, config
}

func TestCertificateFailureIsSafeAndDistinguishable(t *testing.T) {
	client, _ := fixtureClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(fixtureApplication())
	})
	client.HTTP.Transport.(*http.Transport).TLSClientConfig.RootCAs = x509.NewCertPool()
	_, err := client.Get(t.Context(), false)
	if !errors.Is(err, ErrCertificate) || !errors.Is(err, ErrUnavailable) ||
		IsRejected(err) {
		t.Fatalf(
			"certificate failure lost its safe availability classification: %v",
			err,
		)
	}
	if strings.Contains(err.Error(), "private-") ||
		strings.Contains(err.Error(), "x509:") {
		t.Fatal("certificate failure exposed upstream diagnostics")
	}
}

func TestPinnedCertificateRestrictsCredentialDelivery(t *testing.T) {
	var requests atomic.Int32
	fixture, config := fixtureClient(
		t,
		func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if r.Header.Get("Authorization") != "Bearer private-token" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(fixtureApplication())
		},
	)
	block, _ := pem.Decode([]byte(config.CA))
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	config.CA = ""
	for _, pin := range []string{strings.Repeat("0", 64), certificatePin(leaf)} {
		config.CertificatePin = pin
		client, err := NewClient(config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Close)
		client.HTTP.Transport.(*http.Transport).DialContext =
			fixture.HTTP.Transport.(*http.Transport).DialContext
		_, err = client.Get(t.Context(), false)
		if pin == certificatePin(leaf) {
			if err != nil || requests.Load() != 1 {
				t.Fatalf("enrolled certificate was rejected: %v", err)
			}
		} else if !errors.Is(err, ErrCertificate) || requests.Load() != 0 {
			t.Fatalf("wrong certificate reached the HTTP handler: %v", err)
		}
	}
}

func TestApplicationProjectionAndSync(t *testing.T) {
	var posts atomic.Int64
	client, _ := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		projectionSyncHandler(t, &posts, w, r)
	})
	app, err := client.Get(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if app.Destination.Namespace != "application" ||
		app.Namespace != "argocd" ||
		app.Sync != "Synced" ||
		app.Health != "Progressing" ||
		len(app.Resources) != 1 {
		t.Fatalf("incorrect projected Application: %+v", app)
	}
	encoded, _ := json.Marshal(app)
	for _, private := range []string{"private-token", "private-value", "values", "another-namespace"} {
		if strings.Contains(string(encoded), private) {
			t.Fatal("Application projection disclosed private data")
		}
	}
	snapshot, err := app.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.Sync(t.Context(), snapshot, "operation-1")
	if err != nil || result.ActiveOperation != "operation-1" ||
		posts.Load() != 1 {
		t.Fatalf("sync result correlation failed: %v", err)
	}
}

func projectionSyncHandler(
	t *testing.T,
	posts *atomic.Int64,
	w http.ResponseWriter,
	r *http.Request,
) {
	t.Helper()
	if r.Header.Get("Authorization") != "Bearer private-token" ||
		r.URL.Query().
			Get("project") !=
			"development" || r.URL.Query().Get("appNamespace") != "argocd" {
		t.Error("request lost scoped authentication")
	}
	app := fixtureApplication()
	if r.Method == http.MethodPost {
		posts.Add(1)
		if r.URL.Path != "/api/v1/applications/example/sync" {
			t.Error("unexpected sync path")
		}
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if request["revision"] != fixtureRevision ||
			request["prune"] != false ||
			request["manifests"] != nil {
			t.Error(
				"sync did not use the pinned Application source without pruning",
			)
		}
		app["operation"] = map[string]any{"info": request["infos"]}
	}
	if err := json.NewEncoder(w).Encode(app); err != nil {
		t.Error(err)
	}
}

func TestSyncRejectsChangedOrBusyApplication(t *testing.T) {
	for _, scenario := range []string{"uid", "destination", "source", "busy", "automated", "comparison", "numeric"} {
		t.Run(scenario, func(t *testing.T) {
			testSyncRejectsChangedOrBusyApplication(t, scenario)
		})
	}
}

func testSyncRejectsChangedOrBusyApplication(t *testing.T, scenario string) {
	t.Helper()
	changed := false
	client, _ := fixtureClient(
		t,
		func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Error("unsafe sync request reached ArgoCD")
			}
			app := changedFixtureApplication(scenario, changed)
			if err := json.NewEncoder(w).Encode(app); err != nil {
				t.Error(err)
			}
		},
	)
	app, err := client.Get(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := app.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	changed = true
	if scenario == "comparison" {
		app, err = client.Get(t.Context(), false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := app.Snapshot(); !errors.Is(err, ErrChanged) {
			t.Fatal("accepted an unresolved source comparison")
		}
		return
	}
	if _, err := client.Sync(t.Context(), snapshot, "operation-1"); err == nil {
		t.Fatal("accepted a changed or active Application")
	}
}

func changedFixtureApplication(scenario string, changed bool) map[string]any {
	app := fixtureApplication()
	spec := app["spec"].(map[string]any)
	if scenario == "numeric" {
		value := "9007199254740992"
		if changed {
			value = "9007199254740993"
		}
		source := spec["source"].(map[string]any)
		source["helm"].(map[string]any)["valuesObject"] = map[string]any{
			"count": json.Number(value),
		}
	}
	if !changed {
		return app
	}
	switch scenario {
	case "uid":
		app["metadata"].(map[string]any)["uid"] = "replacement"
	case "destination":
		spec["destination"].(map[string]any)["namespace"] = "another-namespace"
	case "source":
		spec["source"].(map[string]any)["path"] = "other"
	case "busy":
		app["operation"] = map[string]any{}
	case "automated":
		spec["syncPolicy"] = map[string]any{"automated": map[string]any{}}
	case "comparison":
		app["status"].(map[string]any)["sync"].(map[string]any)["comparedTo"] = map[string]any{}
	}
	return app
}

func TestClientNetworkAndResponseBoundaries(t *testing.T) {
	for _, scenario := range []string{"redirect", "denied", "body", "large", "unknown-status"} {
		t.Run(scenario, func(t *testing.T) {
			client, _ := fixtureClient(
				t,
				func(w http.ResponseWriter, r *http.Request) {
					switch scenario {
					case "redirect":
						w.Header().
							Set("Location", "https://metadata.invalid/private-token")
						w.WriteHeader(302)
					case "denied":
						w.WriteHeader(403)
						_, _ = fmt.Fprint(w, "private-token private-value")
					case "body":
						_, _ = fmt.Fprint(w, "private-token private-value")
					case "large":
						_, _ = fmt.Fprint(w, strings.Repeat("x", maxResponse+1))
					case "unknown-status":
						app := fixtureApplication()
						app["status"].(map[string]any)["sync"].(map[string]any)["status"] = "private-value"
						_ = json.NewEncoder(w).Encode(app)
					}
				},
			)
			app, err := client.Get(t.Context(), false)
			if scenario == "unknown-status" {
				if err != nil || app.Sync != "Unknown" {
					t.Fatal("untrusted status was not normalized")
				}
			} else if err == nil || strings.Contains(err.Error(), "private-") {
				t.Fatal("unsafe response handling")
			}
		})
	}
}

func TestResourceNamesPermitRBACNamesAndRejectUnsafeText(t *testing.T) {
	for _, name := range []string{
		"app:reader", "APP_reader", "role\nname", "role\x1bname",
		"..", "role/name", "role%name", strings.Repeat("r", 1025),
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := fixtureClient(
				t,
				func(w http.ResponseWriter, _ *http.Request) {
					app := fixtureApplication()
					app["status"].(map[string]any)["resources"] = []any{
						map[string]any{
							"group": "rbac.authorization.k8s.io", "kind": "Role",
							"namespace": "application", "name": name, "status": "Synced",
						},
					}
					_ = json.NewEncoder(w).Encode(app)
				},
			)
			app, err := client.Get(t.Context(), false)
			if name == "app:reader" || name == "APP_reader" {
				if err != nil || len(app.Resources) != 1 ||
					app.Resources[0].Name != name {
					t.Fatal("valid RBAC name made the Application unavailable")
				}
			} else if !errors.Is(err, ErrUnavailable) {
				t.Fatal("unsafe resource display name was accepted")
			}
		})
	}
}

func TestCustomCARejectsPrivateKeyMaterial(t *testing.T) {
	_, config := fixtureClient(
		t,
		func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) },
	)
	config.CA += string(
		pem.EncodeToMemory(
			&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("private-key")},
		),
	)
	if _, err := NewClient(config); !errors.Is(err, ErrInvalid) {
		t.Fatal("custom CA accepted private key material")
	}
}

func TestMultipleSourceSyncPinsEveryPosition(t *testing.T) {
	for _, count := range []int{1, 2} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			client, _ := fixtureClient(
				t,
				func(w http.ResponseWriter, r *http.Request) {
					app, revisions := multipleSourceFixture(count)
					if r.Method == http.MethodPost {
						app["operation"] = map[string]any{
							"info": checkMultipleSourceRequest(t, r, revisions),
						}
					}
					_ = json.NewEncoder(w).Encode(app)
				},
			)
			app, err := client.Get(t.Context(), false)
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err := app.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Sync(t.Context(), snapshot, "multiple-source-operation"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func multipleSourceFixture(count int) (map[string]any, []string) {
	app := fixtureApplication()
	spec := app["spec"].(map[string]any)
	sources := []any{spec["source"]}
	revisions := []string{fixtureRevision}
	if count == 2 {
		sources = append(sources, map[string]any{
			"repoURL": "https://charts.example", "chart": "app",
			"targetRevision": "1.2.3",
		})
		revisions = append(revisions, "1.2.3")
	}
	delete(spec, "source")
	spec["sources"] = sources
	status := app["status"].(map[string]any)["sync"].(map[string]any)
	status["comparedTo"] = map[string]any{
		"source": map[string]any{"repoURL": ""}, "sources": sources,
		"destination": spec["destination"],
	}
	status["revisions"] = revisions
	return app, revisions
}

func checkMultipleSourceRequest(
	t *testing.T,
	r *http.Request,
	revisions []string,
) []Info {
	t.Helper()
	var request struct {
		Revision  string   `json:"revision"`
		Revisions []string `json:"revisions"`
		Positions []int    `json:"sourcePositions"`
		Infos     []Info   `json:"infos"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		t.Error(err)
		return nil
	}
	if request.Revision != "" || len(request.Revisions) != len(revisions) ||
		len(request.Positions) != len(revisions) {
		t.Error("lost multiple-source revision positions")
		return nil
	}
	for i, revision := range revisions {
		if request.Revisions[i] != revision || request.Positions[i] != i+1 {
			t.Error("source position was not pinned")
		}
	}
	return request.Infos
}

func TestConfigRejectsUnsafeSettings(t *testing.T) {
	base := Config{
		URL:          "https://argo.example/base",
		Project:      "development",
		AppNamespace: "argocd",
		Application:  "example",
		Token:        "token",
	}
	for _, address := range []string{"http://argo.example", "https://localhost", "https://127.0.0.1", "https://169.254.169.254", "https://100.100.100.200", "https://[fd00:ec2::254]", "https://user:token@argo.example", "https://argo.example/?token=x", "https://argo.example/#x", "https://argo.example/a/../b", "https://argo.example/%2e%2e", "https://argo.example:70000"} {
		config := base
		config.URL = address
		if _, err := NewClient(config); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted unsafe endpoint %s", address)
		}
	}
	config := base
	config.Token = "token\r\nHeader: value"
	if _, err := NewClient(config); !errors.Is(err, ErrInvalid) {
		t.Fatal("accepted header injection")
	}
	config = base
	config.CA = "not a CA"
	if _, err := NewClient(config); !errors.Is(err, ErrInvalid) {
		t.Fatal("accepted invalid custom CA")
	}
	config = base
	config.Token = "replacement"
	if config.Key() != base.Key() {
		t.Fatal("token rotation changed endpoint identity")
	}
	config.CA = "new trust root"
	if config.Key() == base.Key() {
		t.Fatal("trust replacement preserved endpoint identity")
	}
}

func TestProjectOperationFinishedAtAndPruneOnlyOutOfSync(t *testing.T) {
	finishedAt := time.Date(2026, 12, 26, 12, 0, 5, 0, time.UTC)
	cases := []struct {
		name      string
		sync      string
		resources []any
		wantPrune bool
	}{
		{
			name: "synced",
			sync: "Synced",
			resources: []any{
				map[string]any{
					"kind": "ConfigMap", "name": "old",
					"namespace": "dev", "status": "Synced",
					"requiresPruning": true,
				},
			},
			wantPrune: false,
		},
		{
			name: "prune only",
			sync: "OutOfSync",
			resources: []any{
				map[string]any{
					"kind": "ConfigMap", "name": "old",
					"namespace": "dev", "status": "OutOfSync",
					"requiresPruning": true,
				},
				map[string]any{
					"kind": "Deployment", "name": "app",
					"namespace": "dev", "status": "Synced",
				},
			},
			wantPrune: true,
		},
		{
			name: "mixed active drift",
			sync: "OutOfSync",
			resources: []any{
				map[string]any{
					"kind": "ConfigMap", "name": "old",
					"namespace": "dev", "status": "OutOfSync",
					"requiresPruning": true,
				},
				map[string]any{
					"kind": "Deployment", "name": "app",
					"namespace": "dev", "status": "OutOfSync",
				},
			},
			wantPrune: false,
		},
		{
			name: "out of sync without prune markers",
			sync: "OutOfSync",
			resources: []any{
				map[string]any{
					"kind": "Deployment", "name": "app",
					"namespace": "dev", "status": "Synced",
				},
			},
			wantPrune: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := fixtureClient(
				t,
				func(w http.ResponseWriter, _ *http.Request) {
					app := fixtureApplication()
					status := app["status"].(map[string]any)
					status["sync"].(map[string]any)["status"] = tc.sync
					status["resources"] = tc.resources
					status["operationState"] = map[string]any{
						"phase": "Succeeded",
						"operation": map[string]any{
							"info": []Info{{
								Name:  "durpdeploy.operation",
								Value: "op-1",
							}},
						},
						"finishedAt": finishedAt.Format(time.RFC3339),
					}
					_ = json.NewEncoder(w).Encode(app)
				},
			)
			app, err := client.Get(t.Context(), false)
			if err != nil {
				t.Fatal(err)
			}
			if !app.OperationFinishedAt.Equal(finishedAt) {
				t.Fatalf(
					"got OperationFinishedAt %v, want %v",
					app.OperationFinishedAt,
					finishedAt,
				)
			}
			if app.PruneOnlyOutOfSync != tc.wantPrune {
				t.Fatalf(
					"got PruneOnlyOutOfSync %v, want %v",
					app.PruneOnlyOutOfSync,
					tc.wantPrune,
				)
			}
		})
	}
}
