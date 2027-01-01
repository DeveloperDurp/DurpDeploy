package argocd

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestMissingWorkloadYAMLOffersPackageFolders(t *testing.T) {
	filename := manifestZIP(t, map[string]string{
		"app.yaml":            "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: root}",
		"a/service.yaml":      "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: first}",
		"a/settings.yml":      "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: settings}",
		"b/nested/app.yaml":   "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: nested}",
		"ignored/README.txt":  "not YAML",
		"wrong/empty.yaml":    "# no documents",
		"wrong/sub/empty.yml": "# no documents",
	})
	_, err := ReadManifestZIP(t.Context(), filename, "wrong", "dev")
	var missing *ManifestFolderError
	if !errors.Is(err, ErrManifests) || !errors.Is(err, ErrNoWorkloadYAML) ||
		!errors.As(err, &missing) {
		t.Fatalf("missing YAML error = %v", err)
	}
	if !slices.Equal(missing.Folders, []string{".", "a", "b/nested"}) {
		t.Fatalf("folder options = %q", missing.Folders)
	}
}

func TestMixedPackageRootOffersAlternateFolders(t *testing.T) {
	filename := manifestZIP(t, map[string]string{
		"deploy/app.yaml":    "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: app}",
		"config/values.yaml": "retries: 3",
	})
	_, err := ReadManifestZIP(t.Context(), filename, ".", "dev")
	var folderError *ManifestFolderError
	if !errors.Is(err, ErrManifests) || !errors.As(err, &folderError) ||
		!slices.Equal(folderError.Folders, []string{"deploy"}) {
		t.Fatalf("mixed root validation error = %#v", err)
	}
	if _, err := ReadManifestZIP(t.Context(), filename, "deploy", "dev"); err != nil {
		t.Fatalf("alternate workload folder: %v", err)
	}
}

func manifestZIPBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	for name, body := range files {
		file, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func manifestZIP(t *testing.T, files map[string]string) string {
	t.Helper()
	filename := filepath.Join(t.TempDir(), "package.zip")
	if err := os.WriteFile(filename, manifestZIPBytes(t, files), 0600); err != nil {
		t.Fatal(err)
	}
	return filename
}

func TestWorkloadBundleAndDeterministicChart(t *testing.T) {
	filename := manifestZIP(t, map[string]string{
		"ignored.yaml":     "not a manifest",
		"manifests/b.yaml": "apiVersion: v1\nkind: Secret\nmetadata:\n  name: credentials\nstringData:\n  password: secret-test-value\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: settings\ndata:\n  literal: '{{ this.must.not.execute }}'\n",
		"manifests/a.yml":  "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: app\nspec: {}\n",
	})
	bundle, err := ReadManifestZIP(t.Context(), filename, "manifests", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Inventory) != 3 || bundle.Inventory[0].Kind != "Deployment" ||
		!bytes.Contains(bundle.Content, []byte("{{ this.must.not.execute }}")) {
		t.Fatal("lost deterministic manifest content")
	}
	preview, _ := json.Marshal(bundle.Inventory)
	if bytes.Contains(preview, []byte("secret-test-value")) {
		t.Fatal("inventory exposed secret content")
	}
	version, chart, err := BuildManifestChart("example", bundle)
	if err != nil {
		t.Fatal(err)
	}
	version2, chart2, err := BuildManifestChart("example", bundle)
	if err != nil || version != version2 || !bytes.Equal(chart, chart2) {
		t.Fatal("chart bytes are not immutable")
	}
	if len(version) != 73 {
		t.Fatal("invalid source version")
	}
}

func TestWorkloadResourceNames(t *testing.T) {
	for _, test := range []struct {
		kind, name string
		valid      bool
	}{
		{"Service", "web-frontend", true},
		{"Service", strings.Repeat("a", 63), true},
		{"Service", "web.frontend", false},
		{"Service", strings.Repeat("a", 64), false},
		{"Service", "1frontend", false},
		{"Service", "", false},
		{"ConfigMap", "web.frontend", true},
	} {
		t.Run(test.kind+"/"+test.name, func(t *testing.T) {
			filename := manifestZIP(t, map[string]string{
				"app.yaml": fmt.Sprintf(
					"apiVersion: v1\nkind: %s\nmetadata:\n  name: '%s'\n",
					test.kind,
					test.name,
				),
			})
			_, err := ReadManifestZIP(t.Context(), filename, ".", "dev")
			if (err == nil) != test.valid {
				t.Fatalf("valid=%t, error=%v", test.valid, err)
			}
		})
	}
}

func TestWorkloadBundleRejectsUnsafeDocuments(t *testing.T) {
	base := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\n"
	var many strings.Builder
	for i := range MaxManifestResources + 1 {
		fmt.Fprintf(
			&many,
			"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app-%d\n---\n",
			i,
		)
	}
	cases := map[string]string{
		"empty":              "",
		"comment-only":       "# no rendered resources\n",
		"malformed":          "apiVersion: [\n",
		"duplicate-key":      base + "data:\n  key: one\n  key: two\n",
		"alias":              base + "data:\n  first: &value secret\n  second: *value\n",
		"namespace":          base + "  namespace: prod\n",
		"duplicate-resource": base + "---\n" + base,
		"invalid group":      "apiVersion: /v1\nkind: Job\nmetadata: {name: app}\n",
		"invalid version":    "apiVersion: a/b/c\nkind: Job\nmetadata: {name: app}\n",
		"invalid kind":       "apiVersion: v1\nkind: '../Job'\nmetadata: {name: app}\n",
		"missing version":    "kind: Job\nmetadata: {name: app}\n",
		"missing kind":       "apiVersion: v1\nmetadata: {name: app}\n",
		"hook":               base + "  annotations:\n    helm.sh/hook: pre-install\n",
		"force":              base + "  annotations:\n    argocd.argoproj.io/sync-options: Force=true\n",
		"crd-force":          "apiVersion: cert-manager.io/v1\nkind: Certificate\nmetadata:\n  name: tls\n  annotations:\n    argocd.argoproj.io/sync-options: Force=true\n",
		"crd-hook":           "apiVersion: traefik.io/v1alpha1\nkind: IngressRoute\nmetadata:\n  name: web\n  annotations:\n    helm.sh/hook: post-install\n",
		"server-metadata":    base + "  resourceVersion: '1'\n",
		"too-many":           many.String(),
		"oversize": base + "data:\n  value: " + strings.Repeat(
			"x",
			MaxManifestBytes,
		),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			filename := manifestZIP(t, map[string]string{"manifest.yaml": body})
			if _, err := ReadManifestZIP(t.Context(), filename, ".", "dev"); err == nil {
				t.Fatal("accepted unsafe workload bundle")
			}
		})
	}
	for _, directory := range []string{"../escape", "/absolute", "manifests/../other", "a\\b"} {
		if _, err := ManifestDirectory(directory); err == nil {
			t.Fatal("accepted invalid manifest directory")
		}
	}
}

func TestWorkloadBundleAllowsExtraNamespacedKinds(t *testing.T) {
	filename := manifestZIP(t, map[string]string{
		"manifests/app.yaml": strings.Join([]string{
			"apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: app\n",
			"apiVersion: apps/v1\nkind: StatefulSet\nmetadata:\n  name: db\n",
			"apiVersion: apps/v1\nkind: DaemonSet\nmetadata:\n  name: agent\n",
			"apiVersion: v1\nkind: Service\nmetadata:\n  name: web\n",
			"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cfg\n",
			"apiVersion: v1\nkind: Secret\nmetadata:\n  name: creds\n",
			"apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata:\n  name: data\n",
			"apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata:\n  name: web\n",
			"apiVersion: cert-manager.io/v1\nkind: Certificate\nmetadata:\n  name: tls\n",
			"apiVersion: traefik.io/v1alpha1\nkind: IngressRoute\nmetadata:\n  name: route\n",
			"apiVersion: external-secrets.io/v1\nkind: ExternalSecret\nmetadata:\n  name: ext\n",
		}, "---\n"),
	})
	bundle, err := ReadManifestZIP(t.Context(), filename, "manifests", "nexus")
	if err != nil {
		t.Fatalf("expected all 11 original kinds to pass: %v", err)
	}
	want := []Resource{
		{Group: "apps", Kind: "Deployment", Namespace: "nexus", Name: "app"},
		{Group: "apps", Kind: "StatefulSet", Namespace: "nexus", Name: "db"},
		{Group: "apps", Kind: "DaemonSet", Namespace: "nexus", Name: "agent"},
		{Group: "", Kind: "Service", Namespace: "nexus", Name: "web"},
		{Group: "", Kind: "ConfigMap", Namespace: "nexus", Name: "cfg"},
		{Group: "", Kind: "Secret", Namespace: "nexus", Name: "creds"},
		{
			Group:     "",
			Kind:      "PersistentVolumeClaim",
			Namespace: "nexus",
			Name:      "data",
		},
		{
			Group:     "networking.k8s.io",
			Kind:      "Ingress",
			Namespace: "nexus",
			Name:      "web",
		},
		{
			Group:     "cert-manager.io",
			Kind:      "Certificate",
			Namespace: "nexus",
			Name:      "tls",
		},
		{
			Group:     "traefik.io",
			Kind:      "IngressRoute",
			Namespace: "nexus",
			Name:      "route",
		},
		{
			Group:     "external-secrets.io",
			Kind:      "ExternalSecret",
			Namespace: "nexus",
			Name:      "ext",
		},
	}
	if !reflect.DeepEqual(bundle.Inventory, want) {
		t.Fatalf("inventory = %+v, want %+v", bundle.Inventory, want)
	}
}

func TestInspectWorkloadZIPBytesAcceptsUmbrellaHelmChart(t *testing.T) {
	raw := manifestZIPBytes(t, map[string]string{
		"umbrella/Chart.yaml":                     "apiVersion: v2\nname: umbrella\nversion: 1.2.3\n",
		"umbrella/values.yaml":                    "child:\n  enabled: true\n",
		"umbrella/charts/child/Chart.yaml":        "apiVersion: v2\nname: child\nversion: 0.1.0\n",
		"umbrella/charts/child/templates/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: child-cm\n",
	})
	info, err := InspectWorkloadZIPBytes(t.Context(), raw, "umbrella", "dev")
	if err != nil {
		t.Fatalf("umbrella Helm chart rejected: %v", err)
	}
	if info.Mode != "helm" || info.ChartName != "umbrella" ||
		info.ChartVersion != "1.2.3" {
		t.Fatalf("unexpected umbrella inspection: %+v", info)
	}

	badRaw := manifestZIPBytes(t, map[string]string{
		"chart/Chart.yaml":        "apiVersion: v2\nname: demo\nversion: latest\n",
		"chart/templates/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n",
	})
	if _, err := InspectWorkloadZIPBytes(
		t.Context(), badRaw, "chart", "dev",
	); err == nil {
		t.Fatal("expected non-SemVer Chart.yaml version 'latest' to fail")
	}

	coercedRaw := manifestZIPBytes(t, map[string]string{
		"chart/Chart.yaml":                        "apiVersion: v2\nname: demo\nversion: 1.2\n",
		"chart/charts/child/Chart.yaml":           "apiVersion: v2\nname: child\nversion: v1.2\n",
		"chart/charts/child/templates/Chart.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}\n",
	})
	if got, err := InspectWorkloadZIPBytes(
		t.Context(), coercedRaw, "chart", "dev",
	); err != nil || got.ChartVersion != "1.2" {
		t.Fatalf(
			"expected unquoted 1.2 + subchart template Chart.yaml to pass: %+v, %v",
			got,
			err,
		)
	}

	badSubRaw := manifestZIPBytes(t, map[string]string{
		"umbrella/Chart.yaml":                     "apiVersion: v2\nname: umbrella\nversion: 1.2.3\n",
		"umbrella/charts/child/Chart.yaml":        "apiVersion: v2\nname: child\nversion: latest\n",
		"umbrella/charts/child/templates/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: child-cm\n",
	})
	if _, err := InspectWorkloadZIPBytes(
		t.Context(), badSubRaw, "umbrella", "dev",
	); err == nil {
		t.Fatal("expected invalid subchart Chart.yaml version 'latest' to fail")
	}
}

func TestWorkloadBundleAcceptsArbitraryResourceTypes(t *testing.T) {
	for name, body := range map[string]string{
		"cluster-scope":          "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: prod\n",
		"cluster-issuer":         "apiVersion: cert-manager.io/v1\nkind: ClusterIssuer\nmetadata:\n  name: letsencrypt\n",
		"cluster-external":       "apiVersion: external-secrets.io/v1\nkind: ClusterExternalSecret\nmetadata:\n  name: shared\n",
		"job":                    "apiVersion: batch/v1\nkind: Job\nmetadata:\n  name: migrate\n",
		"pod":                    "apiVersion: v1\nkind: Pod\nmetadata:\n  name: web\n",
		"replicaset":             "apiVersion: apps/v1\nkind: ReplicaSet\nmetadata:\n  name: web\n",
		"endpoints":              "apiVersion: v1\nkind: Endpoints\nmetadata:\n  name: web\n",
		"endpointslice":          "apiVersion: discovery.k8s.io/v1\nkind: EndpointSlice\nmetadata:\n  name: web\n",
		"certificaterequest":     "apiVersion: cert-manager.io/v1\nkind: CertificateRequest\nmetadata:\n  name: tls\n",
		"role":                   "apiVersion: rbac.authorization.k8s.io/v1\nkind: Role\nmetadata:\n  name: reader\n",
		"middleware":             "apiVersion: traefik.io/v1alpha1\nkind: Middleware\nmetadata:\n  name: headers\n",
		"old-ingress-version":    "apiVersion: extensions/v1beta1\nkind: Ingress\nmetadata:\n  name: web\n",
		"old-cert-version":       "apiVersion: cert-manager.io/v1beta1\nkind: Certificate\nmetadata:\n  name: tls\n",
		"old-traefik-group":      "apiVersion: traefik.containo.us/v1alpha1\nkind: IngressRoute\nmetadata:\n  name: web\n",
		"old-ext-secret-version": "apiVersion: external-secrets.io/v1beta1\nkind: ExternalSecret\nmetadata:\n  name: creds\n",
		"application":            "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  name: child\n",
		"future":                 "apiVersion: example.test/v42\nkind: NewThing\nmetadata: {name: example}\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := manifestZIP(t, map[string]string{"app.yaml": body})
			bundle, err := ReadManifestZIP(t.Context(), path, ".", "dev")
			if err != nil || len(bundle.Inventory) != 1 ||
				bytes.Contains(bundle.Content, []byte(`"namespace"`)) {
				t.Fatalf("unexpected bundle: %s, %v", bundle.Content, err)
			}
		})
	}
}

func TestMiddlewareRouteBundle(t *testing.T) {
	const body = `apiVersion: traefik.io/v1alpha1
kind: IngressRoute
metadata: {name: speed, namespace: dev}
spec: {routes: [{middlewares: [{name: limit-buffering}]}]}
---
apiVersion: traefik.io/v1alpha1
kind: Middleware
metadata: {name: limit-buffering}
spec: {buffering: {maxRequestBodyBytes: 10000000000}}
`
	path := manifestZIP(t, map[string]string{"app.yaml": body})
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := ReadManifestZIPBytes(t.Context(), data, ".", "dev")
	if err != nil || len(bundle.Inventory) != 2 ||
		!bytes.Contains(
			bundle.Content,
			[]byte(`"middlewares":[{"name":"limit-buffering"}]`),
		) ||
		!bytes.Contains(
			bundle.Content,
			[]byte(`"maxRequestBodyBytes":10000000000`),
		) ||
		!bytes.Contains(bundle.Content, []byte(`"namespace":"dev"`)) {
		t.Fatalf("route or middleware changed: %s, %v", bundle.Content, err)
	}
}

func TestManifestListItems(t *testing.T) {
	const wrapper = "apiVersion: v1\nkind: List\nmetadata: {name: bundle}\nitems:\n"
	const item = "- {apiVersion: v1, kind: ConfigMap, metadata: {name: app}}\n"
	const nested = "- apiVersion: v1\n  kind: ConfigMapList\n  items:\n  " + item
	var bundle ManifestBundle
	err := appendManifestDocuments(
		&bundle,
		[]byte(wrapper+nested),
		"dev",
		map[string]bool{},
	)
	if err != nil || len(bundle.Inventory) != 1 ||
		bundle.Inventory[0].Name != "app" ||
		bytes.Contains(bundle.Content, []byte("List")) {
		t.Fatalf("expected only the nested resource: %+v, %v", bundle, err)
	}
	var many strings.Builder
	for i := 0; i <= MaxManifestResources; i++ {
		fmt.Fprintf(
			&many,
			"- {apiVersion: v1, kind: Secret, metadata: {name: x-%d}}\n",
			i,
		)
	}
	for name, body := range map[string]string{
		"duplicate":        wrapper + nested + item,
		"across documents": wrapper + item + "---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: app}\n",
		"namespace":        wrapper + strings.Replace(item, "name: app", "name: app, namespace: other", 1),
		"annotation":       wrapper + strings.Replace(item, "name: app", "name: app, annotations: {helm.sh/hook: test}", 1),
		"other kind":       strings.Replace(wrapper, "kind: List", "kind: Custom", 1) + "- invalid\n",
		"limit":            wrapper + many.String(),
		"null":             strings.TrimSuffix(wrapper, "\n") + " null\n",
	} {
		t.Run(name, func(t *testing.T) {
			err := appendManifestDocuments(
				&ManifestBundle{},
				[]byte(body),
				"dev",
				map[string]bool{},
			)
			if !errors.Is(err, ErrManifests) {
				t.Fatalf("expected invalid list, got %v", err)
			}
		})
	}
}
