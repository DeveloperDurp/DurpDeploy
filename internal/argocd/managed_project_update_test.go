package argocd

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestAppProjectUpdatePermissionObjects(t *testing.T) {
	const (
		first = "https://kubernetes.default.svc"
		other = "https://other.example"
		chart = "https://durpdeploy.example/argocd/sources/private"
	)
	policy := namespacePolicy{
		Destinations: []Destination{
			{Server: first, Namespace: "existing"},
			{Server: first, Namespace: "another"},
		},
	}
	for _, tc := range []struct {
		name         string
		server       string
		addNamespace bool
		wants        []string
	}{
		{name: "existing cluster", server: first},
		{name: "new cluster", server: other, wants: []string{other}},
		{
			name: "namespace rule", server: other, addNamespace: true,
			wants: []string{first, other},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			update := ManagedAppProjectUpdate{AddNamespace: tc.addNamespace}
			update.setPermissionObjects(policy, Destination{
				Server: tc.server, Namespace: "new",
			}, chart)
			if update.RepositoryURL != chart ||
				!slices.Equal(update.ClusterServers, tc.wants) {
				t.Fatalf("unexpected AppProject RBAC objects: %+v", update)
			}
		})
	}
}

func TestMissingAndExtendedNamespaceResources(t *testing.T) {
	legacy := []NamespaceResource{
		{Group: "", Kind: "ConfigMap"},
		{Group: "", Kind: "Secret"},
		{Group: "", Kind: "Service"},
		{Group: "apps", Kind: "DaemonSet"},
		{Group: "apps", Kind: "Deployment"},
		{Group: "apps", Kind: "StatefulSet"},
	}
	wantMissing := []NamespaceResource{
		{Group: "", Kind: "Endpoints"},
		{Group: "", Kind: "PersistentVolumeClaim"},
		{Group: "", Kind: "Pod"},
		{Group: "apps", Kind: "ReplicaSet"},
		{Group: "cert-manager.io", Kind: "Certificate"},
		{Group: "cert-manager.io", Kind: "CertificateRequest"},
		{Group: "discovery.k8s.io", Kind: "EndpointSlice"},
		{Group: "external-secrets.io", Kind: "ExternalSecret"},
		{Group: "networking.k8s.io", Kind: "Ingress"},
		{Group: "traefik.io", Kind: "IngressRoute"},
	}
	if got := missingNamespaceResources(legacy); !slices.Equal(
		got, wantMissing,
	) {
		t.Fatalf("missing = %+v, want %+v", got, wantMissing)
	}
	declarative := []NamespaceResource{
		{Group: "", Kind: "ConfigMap"},
		{Group: "", Kind: "PersistentVolumeClaim"},
		{Group: "", Kind: "Secret"},
		{Group: "", Kind: "Service"},
		{Group: "apps", Kind: "DaemonSet"},
		{Group: "apps", Kind: "Deployment"},
		{Group: "apps", Kind: "StatefulSet"},
		{Group: "cert-manager.io", Kind: "Certificate"},
		{Group: "external-secrets.io", Kind: "ExternalSecret"},
		{Group: "networking.k8s.io", Kind: "Ingress"},
		{Group: "traefik.io", Kind: "IngressRoute"},
	}
	wantChildKinds := []NamespaceResource{
		{Group: "", Kind: "Endpoints"},
		{Group: "", Kind: "Pod"},
		{Group: "apps", Kind: "ReplicaSet"},
		{Group: "cert-manager.io", Kind: "CertificateRequest"},
		{Group: "discovery.k8s.io", Kind: "EndpointSlice"},
	}
	for _, child := range wantChildKinds {
		if !slices.Contains(packageNamespaceResources, child) {
			t.Fatalf("packageNamespaceResources missing child %+v", child)
		}
	}
	if got := missingNamespaceResources(declarative); !slices.Equal(
		got, wantChildKinds,
	) {
		t.Fatalf(
			"declarative missing = %+v, want %+v",
			got,
			wantChildKinds,
		)
	}
	if got := missingNamespaceResources(packageNamespaceResources); len(
		got,
	) != 0 {
		t.Fatalf("full allowlist reported missing: %+v", got)
	}
	if got := missingNamespaceResources(nil); len(got) != 0 {
		t.Fatalf("empty whitelist reported missing: %+v", got)
	}
	if got := missingNamespaceResources(
		[]NamespaceResource{{Group: "*", Kind: "*"}},
	); len(got) != 0 {
		t.Fatalf("wildcard whitelist reported missing: %+v", got)
	}
	spec, _ := json.Marshal(map[string]any{
		"destinations": []Destination{
			{Server: "https://kubernetes.default.svc", Namespace: "nexus"},
		},
		"sourceRepos": []string{
			"https://durpdeploy.example/argocd/sources/nexus",
		},
		"namespaceResourceWhitelist": legacy,
		"clusterResourceWhitelist": []namedClusterResource{
			{Kind: "Namespace", Name: "nexus"},
		},
	})
	policy := namespacePolicy{
		mode: namespaceSingleTarget,
		spec: spec,
		Destinations: []Destination{
			{Server: "https://kubernetes.default.svc", Namespace: "nexus"},
		},
		Sources: []string{
			"https://durpdeploy.example/argocd/sources/nexus",
		},
		Allowed: []namedClusterResource{
			{Kind: "Namespace", Name: "nexus"},
		},
		NamespaceAllowed: slices.Clone(legacy),
	}
	next, changed, err := extendAppProjectPolicy(
		policy,
		policy.Destinations[0],
		policy.Sources[0],
		false,
		wantMissing,
	)
	if err != nil || !changed {
		t.Fatalf("extendAppProjectPolicy = (changed=%v, err=%v)", changed, err)
	}
	if len(next.NamespaceAllowed) != len(packageNamespaceResources) ||
		!slices.Equal(next.Allowed, policy.Allowed) {
		t.Fatalf("unexpected extended policy: %+v", next)
	}
	if _, changed, err := extendAppProjectPolicy(
		next,
		next.Destinations[0],
		next.Sources[0],
		false,
		wantMissing,
	); err != nil || changed {
		t.Fatalf(
			"expected idempotent re-run, got changed=%v err=%v",
			changed,
			err,
		)
	}
	for _, bad := range [][]NamespaceResource{
		{{Group: "*", Kind: "*"}},
		{{Group: "cert-manager.io", Kind: "ClusterIssuer"}},
		{{Group: "batch", Kind: "Job"}},
	} {
		if validPackageNamespaceResources(bad) {
			t.Fatalf("accepted disallowed resource %+v", bad)
		}
	}
	def := ManagedDefinition{
		NamespaceScope: "scope",
		AppProjectUpdate: &ManagedAppProjectUpdate{
			Server:                "https://kubernetes.default.svc",
			AddNamespaceResources: wantMissing,
		},
	}
	if !strings.HasPrefix(
		def.PackageConfigScope(),
		"app-project-update-v4\x00",
	) {
		t.Fatalf("unexpected scope prefix: %q", def.PackageConfigScope())
	}
	wantFormatted := []string{
		"Endpoints",
		"PersistentVolumeClaim",
		"Pod",
		"apps/ReplicaSet",
		"cert-manager.io/Certificate",
		"cert-manager.io/CertificateRequest",
		"discovery.k8s.io/EndpointSlice",
		"external-secrets.io/ExternalSecret",
		"networking.k8s.io/Ingress",
		"traefik.io/IngressRoute",
	}
	if got := def.AppProjectUpdateResourceKinds(); !slices.Equal(
		got,
		wantFormatted,
	) {
		t.Fatalf("resource kinds = %v, want %v", got, wantFormatted)
	}
	if def.AppProjectUpdateAddsTarget() {
		t.Fatal("whitelist-only update must not report target changes")
	}
	def.AppProjectUpdate.AddDestination = true
	if !def.AppProjectUpdateAddsTarget() {
		t.Fatal("destination addition must report target changes")
	}
}
