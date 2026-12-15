package argocd

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

func manifestZIP(t *testing.T, files map[string]string) string {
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
	filename := filepath.Join(t.TempDir(), "package.zip")
	if err := os.WriteFile(filename, data.Bytes(), 0600); err != nil {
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
		"cluster-scope":      "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: prod\n",
		"application":        "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  name: child\n",
		"hook":               base + "  annotations:\n    helm.sh/hook: pre-install\n",
		"force":              base + "  annotations:\n    argocd.argoproj.io/sync-options: Force=true\n",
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

func TestInspectWorkloadZIPBytesAcceptsUmbrellaHelmChart(t *testing.T) {
	filename := manifestZIP(t, map[string]string{
		"umbrella/Chart.yaml":                     "apiVersion: v2\nname: umbrella\nversion: 1.2.3\n",
		"umbrella/values.yaml":                    "child:\n  enabled: true\n",
		"umbrella/charts/child/Chart.yaml":        "apiVersion: v2\nname: child\nversion: 0.1.0\n",
		"umbrella/charts/child/templates/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: child-cm\n",
	})
	raw, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	info, err := InspectWorkloadZIPBytes(t.Context(), raw, "umbrella", "dev")
	if err != nil {
		t.Fatalf("umbrella Helm chart rejected: %v", err)
	}
	if info.Mode != "helm" || info.ChartName != "umbrella" ||
		info.ChartVersion != "1.2.3" {
		t.Fatalf("unexpected umbrella inspection: %+v", info)
	}

	badVersion := manifestZIP(t, map[string]string{
		"chart/Chart.yaml":        "apiVersion: v2\nname: demo\nversion: latest\n",
		"chart/templates/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n",
	})
	badRaw, err := os.ReadFile(badVersion)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InspectWorkloadZIPBytes(
		t.Context(), badRaw, "chart", "dev",
	); err == nil {
		t.Fatal("expected non-SemVer Chart.yaml version 'latest' to fail")
	}

	coerced := manifestZIP(t, map[string]string{
		"chart/Chart.yaml":                        "apiVersion: v2\nname: demo\nversion: 1.2\n",
		"chart/charts/child/Chart.yaml":           "apiVersion: v2\nname: child\nversion: v1.2\n",
		"chart/charts/child/templates/Chart.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}\n",
	})
	coercedRaw, err := os.ReadFile(coerced)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := InspectWorkloadZIPBytes(
		t.Context(), coercedRaw, "chart", "dev",
	); err != nil || got.ChartVersion != "1.2" {
		t.Fatalf(
			"expected unquoted 1.2 + subchart template Chart.yaml to pass: %+v, %v",
			got,
			err,
		)
	}

	badSub := manifestZIP(t, map[string]string{
		"umbrella/Chart.yaml":                     "apiVersion: v2\nname: umbrella\nversion: 1.2.3\n",
		"umbrella/charts/child/Chart.yaml":        "apiVersion: v2\nname: child\nversion: latest\n",
		"umbrella/charts/child/templates/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: child-cm\n",
	})
	badSubRaw, err := os.ReadFile(badSub)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InspectWorkloadZIPBytes(
		t.Context(), badSubRaw, "umbrella", "dev",
	); err == nil {
		t.Fatal("expected invalid subchart Chart.yaml version 'latest' to fail")
	}
}
