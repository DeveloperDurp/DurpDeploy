package gitargocd

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestDecodeManifestValidAndDefaults(t *testing.T) {
	raw := `version: 1
workload_path: k8s/app
targets:
  dev:
    manifest_path: overlays/dev
  prod:
    manifest_path: overlays/prod
`
	m, err := DecodeManifest(raw)
	if err != nil {
		t.Fatalf("DecodeManifest failed: %v", err)
	}
	if m.Version != 1 || m.WorkloadPath != "k8s/app" || m.ManifestPath != "." {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	if got := m.EffectiveManifestPath("dev"); got != "overlays/dev" {
		t.Fatalf("dev manifest_path = %q, want overlays/dev", got)
	}
	if got := m.EffectiveManifestPath("staging"); got != "." {
		t.Fatalf("staging manifest_path = %q, want '.'", got)
	}
	encoded, err := EncodeManifestYAML(m)
	if err != nil {
		t.Fatalf("EncodeManifestYAML failed: %v", err)
	}
	roundtrip, err := DecodeManifest(string(encoded))
	if err != nil {
		t.Fatalf("roundtrip DecodeManifest failed: %v", err)
	}
	if roundtrip.WorkloadPath != m.WorkloadPath ||
		len(roundtrip.Targets) != 2 {
		t.Fatalf("roundtrip mismatch: %+v", roundtrip)
	}
}

func TestDecodeManifestRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"wrong version", "version: 2\nworkload_path: workloads\n"},
		{
			"unknown field",
			"version: 1\nworkload_path: workloads\nsecret: oops\n",
		},
		{"parent traversal", "version: 1\nworkload_path: ../etc\n"},
		{"absolute path", "version: 1\nworkload_path: /etc\n"},
		{"root workload_path", "version: 1\nworkload_path: .\n"},
		{"default folder overlap", "version: 1\nworkload_path: .durpdeploy\n"},
		{
			"nested default folder overlap",
			"version: 1\nworkload_path: .durpdeploy/workloads\n",
		},
		{
			"overlong workload_path",
			"version: 1\nworkload_path: " + strings.Repeat("a/", 513) + "w\n",
		},
		{"bad manifest_path", "version: 1\nmanifest_path: ../bad\n"},
		{
			"bad target manifest_path",
			"version: 1\ntargets:\n  dev:\n    manifest_path: ../bad\n",
		},
		{"yaml alias", "version: 1\nbase: &b .\nworkload_path: *b\n"},
		{"multi doc", "version: 1\n---\nversion: 1\n"},
		{
			"duplicate keys",
			"version: 1\nworkload_path: a\nworkload_path: b\n",
		},
		{
			"many duplicate keys",
			"version: 1\n" + strings.Repeat("workload_path: workloads\n", 1000),
		},
		{"case-variant root key", "Version: 1\nworkload_path: workloads\n"},
		{
			"case-variant target key",
			"version: 1\ntargets:\n  dev:\n    Manifest_Path: .\n",
		},
		{
			"unknown key redacted from error",
			"version: 1\nSECRET_KEY_LEAK: SECRET_VAL_LEAK\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeManifest(tc.raw)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if strings.Contains(err.Error(), "SECRET_KEY_LEAK") ||
				strings.Contains(err.Error(), "SECRET_VAL_LEAK") {
				t.Fatalf("manifest error leaked raw input: %v", err)
			}
		})
	}
	m := Manifest{Version: 1, WorkloadPath: "ops/steps/workloads"}
	if err := m.ValidateWorkloadLayout("ops/argo", "ops/steps"); err == nil {
		t.Fatal("expected overlap with configured Git Steps folder to fail")
	}
	if err := m.ValidateWorkloadLayout("ops/argo", "."); err == nil {
		t.Fatal("expected overlap with root Git Steps folder '.' to fail")
	}
	var manyTargets strings.Builder
	manyTargets.WriteString("version: 1\ntargets:\n")
	for i := range MaxTargets + 10 {
		fmt.Fprintf(&manyTargets, "  env-%d:\n    manifest_path: .\n", i)
	}
	if _, err := DecodeManifest(manyTargets.String()); err == nil {
		t.Fatal("expected >MaxTargets YAML map to fail before decoding")
	}
}

func TestBuildWorkloadZIPAndDiffRedactsSecrets(t *testing.T) {
	beforeFiles := map[string][]byte{
		"deploy.yaml": []byte(
			"apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n",
		),
		"secret.yaml": []byte(
			"apiVersion: v1\nkind: Secret\nmetadata:\n  name: app-secret\nstringData:\n  token: old-secret-value\n",
		),
	}
	afterFiles := map[string][]byte{
		"deploy.yaml": []byte(
			"apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\nspec:\n  replicas: 2\n",
		),
		"secret.yaml": []byte(
			"apiVersion: v1\nkind: Secret\nmetadata:\n  name: app-secret\nstringData:\n  token: new-secret-value\n",
		),
		"bin.dat": {0x00, 0x01, 0x02},
	}
	zipA, shaA, err := BuildWorkloadZIP(beforeFiles)
	if err != nil {
		t.Fatalf("BuildWorkloadZIP before: %v", err)
	}
	zipA2, shaA2, err := BuildWorkloadZIP(beforeFiles)
	if err != nil || shaA != shaA2 || !bytes.Equal(zipA, zipA2) {
		t.Fatalf("BuildWorkloadZIP is not deterministic: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipA), int64(len(zipA)))
	if err != nil || len(zr.File) != 2 {
		t.Fatalf("unexpected zip entries: %v (%d)", err, len(zr.File))
	}

	zipB, shaB, err := BuildWorkloadZIP(afterFiles)
	if err != nil {
		t.Fatalf("BuildWorkloadZIP after: %v", err)
	}
	applied := &Snapshot{
		Manifest: Manifest{
			Version:      1,
			WorkloadPath: "workloads",
			ManifestPath: ".",
		},
		Files:         beforeFiles,
		ArchiveSHA256: shaA,
		ArchiveSize:   int64(len(zipA)),
	}
	desired := Snapshot{
		Manifest: Manifest{
			Version:      1,
			WorkloadPath: "workloads",
			ManifestPath: ".",
			Targets: map[string]TargetConfig{
				"dev": {ManifestPath: "overlays/dev"},
			},
		},
		Files:         afterFiles,
		ArchiveSHA256: shaB,
		ArchiveSize:   int64(len(zipB)),
	}
	diff := ComputeDiff(map[string]string{"dev": "."}, applied, desired)
	if !diff.RequiresConfirmation {
		t.Fatal("expected RequiresConfirmation=true")
	}
	if len(diff.TargetChanges) != 1 ||
		diff.TargetChanges[0].AfterManifestPath != "overlays/dev" {
		t.Fatalf("unexpected target changes: %+v", diff.TargetChanges)
	}
	var sawSecret, sawBinary, sawDeploy bool
	for _, fc := range diff.FileChanges {
		if fc.Path == "secret.yaml" {
			sawSecret = true
			if strings.Contains(fc.Diff, "old-secret-value") ||
				strings.Contains(fc.Diff, "new-secret-value") {
				t.Fatalf("secret diff leaked secret values: %s", fc.Diff)
			}
			if fc.Diff != diffRedactedK8sManifest {
				t.Fatalf("expected secret redaction notice, got %q", fc.Diff)
			}
		}
		if fc.Path == "bin.dat" {
			sawBinary = true
			if fc.Diff != diffOmittedBinary {
				t.Fatalf("expected binary omission notice, got %q", fc.Diff)
			}
		}
		if fc.Path == "deploy.yaml" {
			sawDeploy = true
			if !strings.Contains(fc.Diff, "+  replicas: 2") {
				t.Fatalf(
					"expected unified diff for deploy.yaml, got %q",
					fc.Diff,
				)
			}
		}
	}
	if !sawSecret || !sawBinary || !sawDeploy {
		t.Fatalf("missing expected file changes: %+v", diff.FileChanges)
	}
}

func TestComputeDiffRedactsAllSecretVariants(t *testing.T) {
	baseManifest := Manifest{
		Version:      1,
		WorkloadPath: "workloads",
		Targets:      map[string]TargetConfig{"dev": {ManifestPath: "."}},
	}
	aliasBomb := "a: &a [\"x\",\"x\",\"x\",\"x\"]\n" +
		"b: &b [*a,*a,*a,*a]\n" +
		"c: &c [*b,*b,*b,*b]\n" +
		"kind: *a\n"
	oversized := strings.Repeat("# padding\n", 8000) +
		"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: big\n"
	desired := Snapshot{
		Manifest: baseManifest,
		Files: map[string][]byte{
			"multi.yaml": []byte(
				"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n---\n" +
					"apiVersion: v1\nkind: Secret\nstringData:\n  k: multi-leak\n",
			),
			"list.yaml": []byte(
				"apiVersion: v1\nkind: List\nitems:\n" +
					"  - apiVersion: v1\n    kind: Secret\n    stringData:\n" +
					"      k: list-leak\n",
			),
			"secretlist.yaml": []byte(
				"apiVersion: v1\nkind: SecretList\nitems: []\n" +
					"# secretlist-leak\n",
			),
			"templates/secret.yaml": []byte(
				"apiVersion: v1\nkind:   secret\nmetadata:\n  name: {{ .Release.Name }}\n" +
					"stringData:\n  k: helm-leak\n",
			),
			"templates/indented.yaml": []byte(
				"{{- if .Values.enabled }}\n  apiVersion: v1\n  kind: Secret\n" +
					"  stringData:\n    k: indented-leak\n{{- end }}\n",
			),
			"templates/list-helm.yaml": []byte(
				"apiVersion: v1\nkind: List\nitems:\n" +
					"  - apiVersion: v1\n    kind: Secret\n    metadata:\n" +
					"      name: {{ .Release.Name }}-sec\n    stringData:\n" +
					"      k: list-helm-leak\n",
			),
			"templates/trailing.yaml": []byte(
				"apiVersion: v1\nkind: Secret {{- /* comment */ }}\n" +
					"metadata:\n  name: {{ .Release.Name }}\n" +
					"stringData:\n  k: trailing-leak\n",
			),
			"templates/helper.tpl": []byte(
				"{{- define \"sec\" -}}\n\tkind:\t\"Secret\"\n" +
					"stringData:\n  k: tpl-leak\n{{- end -}}\n",
			),
			"templates/secret": []byte(
				"apiVersion: v1\nkind: Secret\nstringData:\n  k: noext-leak\n",
			),
			"templates/secret.tmpl": []byte(
				"apiVersion: v1\nkind: Secret\nstringData:\n  k: tmpl-leak\n",
			),
			"templates/dynamic.yaml": []byte(
				"apiVersion: v1\nkind: {{ .Values.kind }}\nstringData:\n  k: dynamic-leak\n",
			),
			"broken.yaml": []byte(
				":::not-valid-yaml\nstringData:\n  k: broken-leak\n",
			),
			"secret.json": []byte(
				`{"apiVersion":"v1","kind":"Secret","stringData":{"k":"json-leak"}}`,
			),
			"alias.yaml": []byte(aliasBomb),
			"alias-key.yaml": []byte(
				"x-k: &k kind\napiVersion: v1\n*k: Secret\n" +
					"stringData:\n  k: alias-key-leak\n",
			),
			"huge.yaml": []byte(oversized),
		},
	}
	diff := ComputeDiff(
		map[string]string{"dev": "."},
		nil,
		desired,
	)
	got := map[string]string{}
	for _, fc := range diff.FileChanges {
		got[fc.Path] = fc.Diff
	}
	for _, secretPath := range []string{
		"multi.yaml",
		"list.yaml",
		"secretlist.yaml",
		"templates/secret.yaml",
		"templates/indented.yaml",
		"templates/list-helm.yaml",
		"templates/trailing.yaml",
		"templates/helper.tpl",
		"templates/secret",
		"templates/secret.tmpl",
		"secret.json",
		"alias.yaml",
		"alias-key.yaml",
	} {
		if got[secretPath] != diffRedactedK8sManifest {
			t.Fatalf(
				"%s: got %q, want %q",
				secretPath,
				got[secretPath],
				diffRedactedK8sManifest,
			)
		}
	}
	for _, omittedPath := range []string{
		"templates/dynamic.yaml",
		"broken.yaml",
	} {
		if got[omittedPath] != diffOmittedTemplate {
			t.Fatalf(
				"%s: got %q, want %q",
				omittedPath,
				got[omittedPath],
				diffOmittedTemplate,
			)
		}
		if strings.Contains(got[omittedPath], "leak") {
			t.Fatalf("%s leaked content: %q", omittedPath, got[omittedPath])
		}
	}
	if got["huge.yaml"] != diffOmittedLimit {
		t.Fatalf(
			"huge.yaml: got %q, want %q",
			got["huge.yaml"],
			diffOmittedLimit,
		)
	}
}

func TestComputeDiffSuppressesHelmChartValuesDiff(t *testing.T) {
	applied := &Snapshot{
		Manifest: Manifest{
			Version:      1,
			WorkloadPath: "workloads",
			ManifestPath: "chart",
		},
		Files: map[string][]byte{
			"chart/Chart.yaml": []byte(
				"apiVersion: v2\nname: demo\nversion: 1.0.0\n",
			),
			"chart/values.yaml": []byte("dbPassword: old-secret-password\n"),
			"chart/templates/secret.yaml": []byte(
				"apiVersion: v1\nkind: Secret\nmetadata:\n  name: app\nstringData:\n  pw: {{ .Values.dbPassword }}\n",
			),
			"plain/cm.yaml": []byte(
				"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: plain\ndata:\n  k: v1\n",
			),
		},
	}
	desired := Snapshot{
		Manifest: Manifest{
			Version:      1,
			WorkloadPath: "workloads",
			ManifestPath: "chart",
		},
		Files: map[string][]byte{
			"chart/Chart.yaml": []byte(
				"apiVersion: v2\nname: demo\nversion: 1.1.0\n",
			),
			"chart/values.yaml": []byte("dbPassword: new-secret-password\n"),
			"chart/templates/secret.yaml": []byte(
				"apiVersion: v1\nkind: Secret\nmetadata:\n  name: app\nstringData:\n  pw: {{ .Values.dbPassword }}\n",
			),
			"plain/cm.yaml": []byte(
				"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: plain\ndata:\n  k: v2\n",
			),
		},
	}
	diff := ComputeDiff(map[string]string{"dev": "chart"}, applied, desired)
	got := map[string]FileChange{}
	for _, fc := range diff.FileChanges {
		got[fc.Path] = fc
	}
	valuesChange, ok := got["chart/values.yaml"]
	if !ok || valuesChange.Action != "modified" {
		t.Fatalf("missing chart/values.yaml FileChange: %+v", diff.FileChanges)
	}
	if valuesChange.Diff != diffOmittedHelmChart ||
		strings.Contains(valuesChange.Diff, "secret-password") {
		t.Fatalf(
			"chart/values.yaml diff leaked or mismatched: %q",
			valuesChange.Diff,
		)
	}
	if got["chart/Chart.yaml"].Diff != diffOmittedHelmChart ||
		strings.Contains(got["chart/Chart.yaml"].Diff, "1.1.0") {
		t.Fatalf(
			"chart/Chart.yaml body diff must be suppressed: %q",
			got["chart/Chart.yaml"].Diff,
		)
	}
	if !strings.Contains(got["plain/cm.yaml"].Diff, "+  k: v2") {
		t.Fatalf("plain/cm.yaml diff missing: %q", got["plain/cm.yaml"].Diff)
	}
}
