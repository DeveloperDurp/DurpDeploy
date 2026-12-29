// Package argocdtest provides a private HTTPS Application API for integration tests.
package argocdtest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/artifact"
)

const Revision = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
const Token = "argocd-fixture-private-token"
const PrivateValue = "argocd-fixture-private-value"
const ClusterName = "in-cluster"
const destinationNamespace = "application-dev"

type Fixture struct {
	Config            argocd.Config
	ReplacementToken  string
	mu                sync.Mutex
	app               map[string]any
	clusterServers    []string
	extraClusters     []argocd.Destination
	clusterNamespaces []string
	mode              string
	posts             int
	managed           bool
	missingAppProject bool
	controllerNS      string
	version           string
	appProject        json.RawMessage
	staleProject      json.RawMessage
	appProjectWrites  int
	otherManagedApps  map[string]map[string]any
	repositories      map[string]map[string]any
	repositoryWrites  int
	applicationWrites int
	workload          bool
	components        bool
	workloadReads     int
	requestReads      int
	deniedPermissions map[argocd.Permission]bool
	manifestReads     int
	namespaceMissing  bool
	server            *httptest.Server
	nextGetPrefix     string
	nextGet           func(context.Context)
	nextCreate        func(context.Context)
	nextProjectUpdate func(context.Context)
	lateApplication   map[string]any
	workloadRecheck   func(context.Context)
}

func New(t testing.TB) *Fixture {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	var ip net.IP
	for _, address := range addresses {
		candidate, _, err := net.ParseCIDR(address.String())
		if err == nil && candidate.To4() != nil &&
			artifact.AllowedDestinationIP(candidate) {
			ip = candidate
			break
		}
	}
	if ip == nil {
		t.Fatal("ArgoCD tests require a private unicast interface")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	certificate := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter: time.Now().
			Add(time.Hour),
		IPAddresses:           []net.IP{ip},
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(
		rand.Reader,
		certificate,
		certificate,
		&key.PublicKey,
		key,
	)
	if err != nil {
		t.Fatal(err)
	}
	source := map[string]any{
		"repoURL":        "https://git.example/application.git",
		"path":           "app",
		"targetRevision": Revision,
		"helm":           map[string]any{"values": "password: " + PrivateValue},
	}
	destination := map[string]any{
		"server":    "https://kubernetes.default.svc",
		"namespace": destinationNamespace,
	}
	f := &Fixture{mode: "succeed", app: map[string]any{
		"metadata": map[string]any{
			"name":      "application",
			"namespace": "argocd",
			"uid":       "fixture-application-uid",
		},
		"spec": map[string]any{
			"project":     "applications",
			"source":      source,
			"destination": destination,
		},
		"status": map[string]any{
			"sync": map[string]any{"status": "Synced", "revision": Revision,
				"comparedTo": map[string]any{
					"source":      source,
					"destination": destination,
				}},
			"health": map[string]any{
				"status":  "Healthy",
				"message": PrivateValue,
			},
			"reconciledAt": time.Now().UTC().Format(time.RFC3339),
			"resources": []any{
				map[string]any{
					"kind":      "Deployment",
					"name":      "application",
					"namespace": destinationNamespace,
					"status":    "Synced",
					"health": map[string]any{
						"status":  "Healthy",
						"message": PrivateValue,
					},
				},
				map[string]any{
					"kind":      "Secret",
					"name":      "credentials",
					"namespace": destinationNamespace,
					"status":    "Synced",
				},
			},
		},
	}}
	f.clusterServers = []string{"https://kubernetes.default.svc"}
	f.ReplacementToken = rand.Text()
	server := httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	if err := server.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	server.Listener, err = net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
	if err != nil {
		t.Fatal(err)
	}
	server.TLS = &tls.Config{
		MinVersion: tls.VersionTLS12,
		Certificates: []tls.Certificate{
			{Certificate: [][]byte{der}, PrivateKey: key},
		},
	}
	server.StartTLS()
	f.server = server
	t.Cleanup(server.Close)
	f.Config = argocd.Config{
		URL:          server.URL,
		Project:      "applications",
		AppNamespace: "argocd",
		Application:  "application",
		Token:        Token,
		CA: string(
			pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		),
	}
	return f
}

func (f *Fixture) Edit(
	change func(map[string]any),
) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f.app)
}

func (f *Fixture) SetMode(
	mode string,
) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode = mode
}

func (f *Fixture) Posts() int { f.mu.Lock(); defer f.mu.Unlock(); return f.posts }

func (f *Fixture) SetClusterServers(servers ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clusterServers = servers
}

func (f *Fixture) AddCluster(name, server string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.extraClusters = append(f.extraClusters, argocd.Destination{
		Name: name, Server: server,
	})
}

func (f *Fixture) SetClusterNamespaces(namespaces ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clusterNamespaces = namespaces
}

func (f *Fixture) SetManagedApplication(name string, app map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if name == f.Config.Application {
		f.app = app
	} else {
		f.otherManagedApps[name] = app
	}
}

// PauseNextGet pauses the worker preflight without blocking connection writes.
func (f *Fixture) PauseNextGet(t testing.TB) (<-chan struct{}, func()) {
	t.Helper()
	return f.pauseNextGet(t, "/api/v1/applications/")
}

// PauseNextClusterGet holds the next named cluster lookup during credential rotation.
func (f *Fixture) PauseNextClusterGet(t testing.TB) (<-chan struct{}, func()) {
	t.Helper()
	return f.pauseNextGet(t, "/api/v1/clusters")
}

func (f *Fixture) pauseNextGet(
	t testing.TB,
	prefix string,
) (<-chan struct{}, func()) {
	t.Helper()
	started, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	f.mu.Lock()
	f.nextGetPrefix = prefix
	f.nextGet = func(ctx context.Context) {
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

func (f *Fixture) HoldNextApplicationCreate(
	t testing.TB,
) (<-chan struct{}, <-chan struct{}) {
	t.Helper()
	started, interrupted := make(chan struct{}), make(chan struct{})
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextCreate = func(ctx context.Context) {
		close(started)
		select {
		case <-ctx.Done():
			close(interrupted)
		case <-t.Context().Done():
		}
	}
	return started, interrupted
}

func (f *Fixture) Complete(phase string) {
	f.Edit(func(app map[string]any) {
		operation, ok := app["operation"]
		if !ok {
			return
		}
		delete(app, "operation")
		app["status"].(map[string]any)["operationState"] = map[string]any{
			"operation": operation,
			"phase":     phase,
		}
	})
}

func (f *Fixture) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/api/v1/session/userinfo" {
		// ArgoCD returns a signed-out session even for an invalid bearer token.
		token := r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(struct {
			LoggedIn bool `json:"loggedIn"`
		}{token == "Bearer "+Token || token == "Bearer "+f.ReplacementToken})
		return
	}
	f.mu.Lock()
	if path, ok := strings.CutPrefix(r.URL.Path, "/api/v1/account/can-i/"); ok {
		defer f.mu.Unlock()
		f.servePermission(w, r, path)
		return
	}
	if f.nextProjectUpdate != nil && r.Method == http.MethodPut &&
		r.URL.Path == "/api/v1/projects/"+f.Config.Project {
		pause := f.nextProjectUpdate
		f.nextProjectUpdate = nil
		f.mu.Unlock()
		pause(r.Context())
		if r.Context().Err() != nil {
			return
		}
		f.mu.Lock()
	}
	if f.nextCreate != nil && r.Method == http.MethodPost &&
		r.URL.Path == "/api/v1/applications" {
		hold := f.nextCreate
		f.nextCreate = nil
		f.mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		hold(r.Context())
		return
	}
	if f.nextGet != nil && r.Method == http.MethodGet &&
		strings.HasPrefix(r.URL.Path, f.nextGetPrefix) &&
		r.URL.Query().Get("refresh") == "" {
		pause := f.nextGet
		f.nextGet = nil
		f.mu.Unlock()
		pause(r.Context())
		f.mu.Lock()
	}
	defer f.mu.Unlock()
	if r.Method == http.MethodGet && r.URL.Path == "/api/v1/clusters" {
		if r.Header.Get("Authorization") != "Bearer "+Token {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		items := []map[string]any{}
		name := r.URL.Query().Get("name")
		appendCluster := func(clusterName, server string) {
			// ArgoCD's name filter returns the first registration.
			if name != "" && (name != clusterName || len(items) != 0) {
				return
			}
			item := map[string]any{
				"name": clusterName, "server": server,
			}
			if f.mode == "namespace-scoped-cluster" {
				item["namespaces"] = []string{destinationNamespace}
			}
			if f.mode == "namespace-scoped-cluster-resources" {
				item["namespaces"] = []string{destinationNamespace}
				item["clusterResources"] = true
			}
			if len(f.clusterNamespaces) > 0 {
				item["namespaces"] = f.clusterNamespaces
			}
			items = append(items, item)
		}
		for _, server := range f.clusterServers {
			appendCluster(ClusterName, server)
		}
		for _, extra := range f.extraClusters {
			appendCluster(extra.Name, extra.Server)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		return
	}
	if f.managed && strings.HasPrefix(r.URL.Path, "/api/v1/repositories") {
		f.serveManagedRepository(w, r)
		return
	}
	if f.managed && strings.HasPrefix(r.URL.Path, "/api/v1/projects") {
		f.serveAppProject(w, r)
		return
	}
	if f.managed && r.Method == http.MethodGet &&
		r.URL.Path == "/api/version" {
		version := f.version
		if f.mode == "unsupported-named-resources" {
			version = "v3.2.0"
		}
		if f.mode == "namespace-scoped-cluster-resources" {
			version = "v3.6.1"
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"Version": version})
		return
	}
	if r.Method == http.MethodGet &&
		r.URL.Path == "/api/v1/settings" {
		if r.Header.Get("Authorization") != "Bearer "+Token {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		namespace := f.controllerNS
		if namespace == "" {
			namespace = "argocd"
		}
		_ = json.NewEncoder(w).
			Encode(map[string]string{"controllerNamespace": namespace})
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+Token ||
		r.URL.Query().
			Get("project") !=
			"applications" || r.URL.Query().Get("appNamespace") != "argocd" {
		w.WriteHeader(403)
		return
	}
	if r.Method == http.MethodGet {
		f.requestReads++
	}
	if f.mode == "unavailable" {
		w.WriteHeader(503)
		return
	}
	name := f.Config.Application
	restore := func() {}
	if path, ok := strings.CutPrefix(r.URL.Path, "/api/v1/applications/"); f.managed &&
		ok {
		name, _, _ = strings.Cut(path, "/")
		restore = sync.OnceFunc(f.selectManagedApplication(name))
		defer restore()
	}
	if f.managed && f.serveManagedApplicationRequest(w, r) {
		return
	}
	if f.components &&
		(f.serveManifestComparison(w, r) || f.serveComponents(w, r)) {
		return
	}
	if f.workload {
		if handled, wait := f.serveWorkload(w, r); handled {
			if wait {
				restore()
				f.mu.Unlock()
				<-r.Context().Done()
				f.mu.Lock()
			}
			return
		}
	}
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sync") &&
		f.serveSync(w, r) {
		return
	}
	if r.URL.Path == "/api/v1/applications" {
		items := []any{}
		if f.app != nil {
			items = append(items, f.app)
		}
		for _, app := range f.otherManagedApps {
			if app != nil {
				items = append(items, app)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		return
	}
	itemPath := "/api/v1/applications/" + name
	if r.URL.Path != itemPath && r.URL.Path != itemPath+"/sync" {
		w.WriteHeader(404)
		return
	}
	_ = json.NewEncoder(w).Encode(f.app)
}

// serveSync runs under the fixture lock and reports whether it sent a response.
func (f *Fixture) serveSync(w http.ResponseWriter, r *http.Request) bool {
	f.posts++
	if f.mode == "reject" {
		w.WriteHeader(400)
		return true
	}
	var request map[string]any
	if json.NewDecoder(r.Body).Decode(&request) != nil {
		w.WriteHeader(400)
		return true
	}
	if request["manifests"] != nil || request["prune"] != false {
		w.WriteHeader(400)
		return true
	}
	if f.namespaceMissing {
		want := map[string]any{
			"items": []any{"FailOnSharedResource=true", "CreateNamespace=true"},
		}
		if !reflect.DeepEqual(request["syncOptions"], want) {
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		f.namespaceMissing = false
	}
	if !f.managed && request["syncOptions"] != nil {
		w.WriteHeader(http.StatusBadRequest)
		return true
	}
	if f.mode == "namespace-get-forbidden" && request["syncOptions"] != nil {
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	f.recordOperation(request)
	if f.mode == "drop" || f.mode == "unconfirmed" {
		connection, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = connection.Close()
		}
		return true
	}
	return false
}

func (f *Fixture) recordOperation(request map[string]any) {
	if f.mode == "unconfirmed" {
		return
	}
	operation := map[string]any{
		"info": request["infos"],
		"sync": map[string]any{
			"revision": request["revision"], "revisions": request["revisions"],
		},
	}
	phase := "Succeeded"
	if f.mode == "running" {
		f.app["operation"] = operation
		phase = "Running"
	}
	state := map[string]any{
		"operation": operation, "phase": phase,
	}
	if f.mode == "namespace-create-denied" {
		state["phase"] = "Failed"
		state["syncResult"] = map[string]any{
			"resources": []map[string]string{{
				"kind": "Namespace", "name": destinationNamespace, "status": "SyncFailed",
				"message": "resource :Namespace is not permitted: " + PrivateValue,
			}},
		}
	}
	f.app["status"].(map[string]any)["operationState"] = state
}
