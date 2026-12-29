package chart_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

type fakeClusterSecret struct {
	Name        string
	Labels      map[string]string
	Annotations map[string]string
	Data        map[string]string
}

func encodeHelmReleaseSecret(
	t *testing.T,
	name string,
	version int,
	config map[string]any,
) map[string]any {
	t.Helper()
	valsRaw, err := os.ReadFile("values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var chartValues map[string]any
	if err := yaml.Unmarshal(valsRaw, &chartValues); err != nil {
		t.Fatal(err)
	}
	verStr := strconv.Itoa(version)
	rel := map[string]any{
		"name":      name,
		"namespace": "default",
		"version":   version,
		"info":      map[string]any{"status": "deployed"},
		"chart": map[string]any{
			"metadata": map[string]any{
				"name":       "durpdeploy",
				"version":    "0.1.0",
				"apiVersion": "v2",
			},
			"values": chartValues,
		},
		"manifest": "",
	}
	if config != nil {
		rel["config"] = config
	}
	raw, err := json.Marshal(rel)
	if err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	helmData := base64.StdEncoding.EncodeToString(gz.Bytes())
	k8sData := base64.StdEncoding.EncodeToString([]byte(helmData))
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]any{
			"name":      "sh.helm.release.v1." + name + ".v" + verStr,
			"namespace": "default",
			"labels": map[string]string{
				"name":    name,
				"owner":   "helm",
				"status":  "deployed",
				"version": verStr,
			},
		},
		"type": "helm.sh/release.v1",
		"data": map[string]string{"release": k8sData},
	}
}

func newFakeKubeAPIServer(
	t *testing.T,
	secrets []fakeClusterSecret,
) *httptest.Server {
	t.Helper()
	return newFakeKubeAPIServerWithRelease(t, secrets, 1, nil)
}

func newFakeKubeAPIServerWithRelease(
	t *testing.T,
	secrets []fakeClusterSecret,
	version int,
	config map[string]any,
) *httptest.Server {
	t.Helper()
	byPath := make(map[string]fakeClusterSecret, len(secrets))
	for _, s := range secrets {
		byPath["/api/v1/namespaces/default/secrets/"+s.Name] = s
	}
	releaseSecret := encodeHelmReleaseSecret(t, "connection", version, config)
	srv := httptest.NewServer(http.HandlerFunc(func(
		w http.ResponseWriter,
		r *http.Request,
	) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/version":
			_, _ = w.Write([]byte(
				`{"major":"1","minor":"32","gitVersion":"v1.32.0"}`,
			))
		case "/api":
			_, _ = w.Write([]byte(
				`{"kind":"APIVersions","versions":["v1"]}`,
			))
		case "/api/v1":
			_, _ = w.Write([]byte(
				`{"kind":"APIResourceList","groupVersion":"v1",` +
					`"resources":[` +
					`{"name":"secrets","singularName":"secret",` +
					`"namespaced":true,"kind":"Secret",` +
					`"verbs":["get","list"]},` +
					`{"name":"services","singularName":"service",` +
					`"namespaced":true,"kind":"Service",` +
					`"verbs":["get","list"]},` +
					`{"name":"serviceaccounts",` +
					`"singularName":"serviceaccount",` +
					`"namespaced":true,"kind":"ServiceAccount",` +
					`"verbs":["get","list"]},` +
					`{"name":"persistentvolumeclaims",` +
					`"singularName":"persistentvolumeclaim",` +
					`"namespaced":true,"kind":"PersistentVolumeClaim",` +
					`"verbs":["get","list"]}]}`,
			))
		case "/apis":
			_, _ = w.Write([]byte(
				`{"kind":"APIGroupList","apiVersion":"v1","groups":[` +
					`{"name":"apps","versions":[{"groupVersion":"apps/v1",` +
					`"version":"v1"}],"preferredVersion":` +
					`{"groupVersion":"apps/v1","version":"v1"}}]}`,
			))
		case "/apis/apps/v1":
			_, _ = w.Write([]byte(
				`{"kind":"APIResourceList","groupVersion":"apps/v1",` +
					`"resources":[{"name":"deployments",` +
					`"singularName":"deployment","namespaced":true,` +
					`"kind":"Deployment","verbs":["get","list"]}]}`,
			))
		case "/api/v1/namespaces/default/secrets":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "v1",
				"kind":       "SecretList",
				"items":      []any{releaseSecret},
			})
		default:
			if sec, ok := byPath[r.URL.Path]; ok {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"apiVersion": "v1",
					"kind":       "Secret",
					"metadata": map[string]any{
						"name":        sec.Name,
						"namespace":   "default",
						"labels":      sec.Labels,
						"annotations": sec.Annotations,
					},
					"type": "Opaque",
					"data": sec.Data,
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(
				`{"kind":"Status","apiVersion":"v1","status":"Failure",` +
					`"reason":"NotFound","code":404}`,
			))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func renderChartExpectError(
	t *testing.T,
	values, wantErr string,
	extraArgs ...string,
) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("Helm is required for chart validation tests")
	}
	path := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(path, []byte(values), 0o600); err != nil {
		t.Fatal(err)
	}
	args := append(
		[]string{
			"template", "connection", ".",
			"--namespace", "default", "-f", path,
		},
		extraArgs...,
	)
	out, err := exec.Command("helm", args...).CombinedOutput()
	if err == nil {
		t.Fatalf("expected helm template failure, got:\n%s", string(out))
	}
	if !strings.Contains(string(out), wantErr) {
		t.Fatalf("helm error = %q, want %q", string(out), wantErr)
	}
}

func findResource(
	resources []chartResource,
	kind, name string,
) (chartResource, bool) {
	for _, r := range resources {
		if r.Kind == kind && (name == "" || r.Metadata.Name == name) {
			return r, true
		}
	}
	return chartResource{}, false
}

func TestChartDefaultsOmitEmptySecretsAndHPA(t *testing.T) {
	for _, tc := range []struct{ name, values string }{
		{"defaults", ""},
		{
			"legacy_autoscaling_ignored",
			"autoscaling:\n  enabled: true\n  minReplicas: 2\n" +
				"  maxReplicas: 5\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resources := renderChart(t, tc.values)
			if sec, ok := findResource(resources, "Secret", ""); ok {
				t.Fatalf("unexpected Secret %s", sec.Metadata.Name)
			}
			if _, ok := findResource(
				resources, "HorizontalPodAutoscaler", "",
			); ok {
				t.Fatal("HorizontalPodAutoscaler must not render")
			}
			dep, ok := findResource(resources, "Deployment", "")
			if !ok || dep.Spec.Replicas == nil || *dep.Spec.Replicas != 1 {
				t.Fatalf("Deployment replicas = %v, want 1", dep.Spec.Replicas)
			}
		})
	}
}

func TestChartSecretMatrixAndRejection(t *testing.T) {
	sampleVal := base64.StdEncoding.EncodeToString(
		[]byte("test-chart-fixture-value-123"),
	)
	t.Run("secretKey_create_with_value", func(t *testing.T) {
		values := "secretKey:\n  create: true\n  value: " + sampleVal + "\n"
		resources := renderChart(t, values)
		sec, ok := findResource(
			resources, "Secret", "connection-durpdeploy-secret-key",
		)
		if !ok || len(sec.StringData) > 0 {
			t.Fatalf("invalid Secret: ok=%v stringData=%v", ok, sec.StringData)
		}
		if sec.Metadata.Annotations["helm.sh/resource-policy"] != "keep" {
			t.Fatal("missing helm.sh/resource-policy=keep annotation")
		}
		decoded, err := base64.StdEncoding.DecodeString(sec.Data["secret-key"])
		if err != nil || string(decoded) != sampleVal {
			t.Fatalf("decoded = %q err = %v", string(decoded), err)
		}
	})

	t.Run("existingSecret_precedence", func(t *testing.T) {
		values := "secretKey:\n  create: true\n" +
			"  existingSecret: ext-secret-key\n" +
			"postgres:\n  enabled: true\n" +
			"  existingSecret: ext-postgres\n"
		resources := renderChart(t, values)
		if sec, ok := findResource(resources, "Secret", ""); ok {
			t.Fatalf("existingSecret must suppress %s", sec.Metadata.Name)
		}
		dep, _ := findResource(resources, "Deployment", "")
		var gotKey, gotPG secretReference
		for _, env := range dep.Spec.Template.Spec.Containers[0].Env {
			switch env.Name {
			case "DURPDEPLOY_SECRET_KEY":
				gotKey = env.ValueFrom.SecretKeyRef
			case "PGPASSWORD":
				gotPG = env.ValueFrom.SecretKeyRef
			}
		}
		if gotKey != (secretReference{"ext-secret-key", "secret-key"}) ||
			gotPG != (secretReference{"ext-postgres", "password"}) {
			t.Fatalf("refs = %+v %+v", gotKey, gotPG)
		}
	})

	t.Run("postgres_dsnSecret_suppresses_password_secret", func(t *testing.T) {
		values := "postgres:\n  enabled: true\n" +
			"externalPostgres:\n  dsnSecret:\n    name: full-dsn\n"
		if _, ok := findResource(
			renderChart(t, values), "Secret", "connection-durpdeploy-postgres",
		); ok {
			t.Fatal("dsnSecret must suppress postgres password Secret")
		}
	})

	for _, tc := range []struct {
		name, values, wantErr string
		extraArgs             []string
	}{
		{
			"secretKey_create_empty_install",
			"secretKey:\n  create: true\n",
			"secretKey.value must be non-empty",
			nil,
		},
		{
			"secretKey_create_empty_offline_upgrade",
			"secretKey:\n  create: true\n",
			"secretKey.value must be non-empty",
			[]string{"--is-upgrade"},
		},
		{
			"secretKey_value_without_create",
			"secretKey:\n  value: " + sampleVal + "\n",
			"secretKey.value is set, but secretKey.create is false",
			nil,
		},
		{
			"postgres_enabled_empty_install",
			"postgres:\n  enabled: true\n",
			"postgres.password must be non-empty",
			nil,
		},
		{
			"postgres_enabled_empty_offline_upgrade",
			"postgres:\n  enabled: true\n",
			"postgres.password must be non-empty",
			[]string{"--is-upgrade"},
		},
		{
			"postgres_password_without_enabled",
			"postgres:\n  password: secret-value\n",
			"postgres.password is set, but postgres.enabled is false",
			nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			renderChartExpectError(t, tc.values, tc.wantErr, tc.extraArgs...)
		})
	}
}

func TestChartUpgradeLookupPreservesLiveSecrets(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("Helm is required for lookup upgrade tests")
	}
	const liveFixture = "existing-chart-fixture"
	liveKey := base64.StdEncoding.EncodeToString([]byte(liveFixture))
	livePass := base64.StdEncoding.EncodeToString([]byte("existing-pg-pass"))
	helmLabels := map[string]string{"app.kubernetes.io/managed-by": "Helm"}
	helmAnn := map[string]string{
		"meta.helm.sh/release-name":      "connection",
		"meta.helm.sh/release-namespace": "default",
	}
	serverArgs := func(srv *httptest.Server) []string {
		return []string{
			"--is-upgrade", "--dry-run=server", "--disable-openapi-validation",
			"--kube-apiserver", srv.URL, "--kube-token", "test-token",
		}
	}
	helmSecrets := []fakeClusterSecret{
		{
			Name: "connection-durpdeploy-secret-key", Labels: helmLabels,
			Annotations: helmAnn, Data: map[string]string{"secret-key": liveKey},
		},
		{
			Name: "connection-durpdeploy-postgres", Labels: helmLabels,
			Annotations: helmAnn, Data: map[string]string{"password": livePass},
		},
	}

	t.Run("preserves_live_secrets_and_checksum_when_values_omitted", func(
		t *testing.T,
	) {
		srv := newFakeKubeAPIServer(t, helmSecrets)
		install := renderChart(
			t, "secretKey:\n  create: true\n  value: "+liveFixture+"\n",
		)
		installDep, _ := findResource(install, "Deployment", "")
		upgrade := renderChartWithArgs(
			t,
			"secretKey:\n  create: true\npostgres:\n  enabled: true\n",
			serverArgs(srv)...,
		)
		keySec, ok := findResource(
			upgrade, "Secret", "connection-durpdeploy-secret-key",
		)
		if !ok || keySec.Data["secret-key"] != liveKey {
			t.Fatalf("secret-key not preserved: ok=%v %v", ok, keySec.Data)
		}
		pgSec, ok := findResource(
			upgrade, "Secret", "connection-durpdeploy-postgres",
		)
		if !ok || pgSec.Data["password"] != livePass {
			t.Fatalf(
				"postgres password not preserved: ok=%v %v",
				ok,
				pgSec.Data,
			)
		}
		upDep, _ := findResource(upgrade, "Deployment", "")
		if upDep.Spec.Template.Metadata.Annotations["checksum/secret-key"] !=
			installDep.Spec.Template.Metadata.Annotations["checksum/secret-key"] {
			t.Fatal("checksum/secret-key changed when live key was preserved")
		}
	})

	t.Run("preserves_legacy_helm_managed_secrets_with_defaults", func(
		t *testing.T,
	) {
		srv := newFakeKubeAPIServer(t, helmSecrets)
		upgrade := renderChartWithArgs(t, "", serverArgs(srv)...)
		keySec, ok := findResource(
			upgrade, "Secret", "connection-durpdeploy-secret-key",
		)
		if !ok || keySec.Data["secret-key"] != liveKey {
			t.Fatalf("legacy secret-key lost: ok=%v %v", ok, keySec.Data)
		}
		pgSec, ok := findResource(
			upgrade, "Secret", "connection-durpdeploy-postgres",
		)
		if !ok || pgSec.Data["password"] != livePass {
			t.Fatalf("legacy postgres lost: ok=%v %v", ok, pgSec.Data)
		}
	})

	t.Run("does_not_adopt_operator_secrets_on_default_upgrade", func(
		t *testing.T,
	) {
		srv := newFakeKubeAPIServer(t, []fakeClusterSecret{
			{
				Name: "connection-durpdeploy-secret-key",
				Data: map[string]string{"secret-key": liveKey},
			},
			{
				Name: "connection-durpdeploy-postgres",
				Data: map[string]string{"password": livePass},
			},
		})
		if sec, ok := findResource(
			renderChartWithArgs(t, "", serverArgs(srv)...), "Secret", "",
		); ok {
			t.Fatalf(
				"upgrade must not adopt operator Secret %s",
				sec.Metadata.Name,
			)
		}
	})

	t.Run(
		"explicit_value_requires_matching_revision_to_replace_live_secret",
		func(t *testing.T) {
			srv := newFakeKubeAPIServer(t, helmSecrets[:1])
			const newVal = "rotated-chart-fixture"
			renderChartExpectError(
				t,
				"secretKey:\n  create: true\n  value: "+newVal+"\n",
				"secretKey.value differs from live Secret",
				serverArgs(srv)...,
			)
			upgrade := renderChartWithArgs(
				t,
				"secretKey:\n  create: true\n  value: "+newVal+"\n"+
					"  replaceOnRevision: 1\n",
				serverArgs(srv)...,
			)
			sec, ok := findResource(
				upgrade, "Secret", "connection-durpdeploy-secret-key",
			)
			want := base64.StdEncoding.EncodeToString([]byte(newVal))
			if !ok || sec.Data["secret-key"] != want {
				t.Fatalf(
					"secret-key = %q, want %q",
					sec.Data["secret-key"],
					want,
				)
			}
		},
	)

	t.Run("allows_same_name_existingSecret_with_keep_policy", func(
		t *testing.T,
	) {
		keepAnn := map[string]string{
			"meta.helm.sh/release-name":      "connection",
			"meta.helm.sh/release-namespace": "default",
			"helm.sh/resource-policy":        "keep",
		}
		srv := newFakeKubeAPIServer(t, []fakeClusterSecret{
			{
				Name: "connection-durpdeploy-secret-key", Labels: helmLabels,
				Annotations: keepAnn, Data: map[string]string{
					"secret-key": liveKey,
				},
			},
			{
				Name: "connection-durpdeploy-postgres", Labels: helmLabels,
				Annotations: keepAnn, Data: map[string]string{
					"password": livePass,
				},
			},
		})
		values := "secretKey:\n" +
			"  existingSecret: connection-durpdeploy-secret-key\n" +
			"postgres:\n" +
			"  existingSecret: connection-durpdeploy-postgres\n"
		if sec, ok := findResource(
			renderChartWithArgs(t, values, serverArgs(srv)...), "Secret", "",
		); ok {
			t.Fatalf("unexpected Secret %s", sec.Metadata.Name)
		}
		dsnValues := "secretKey:\n" +
			"  existingSecret: connection-durpdeploy-secret-key\n" +
			"externalPostgres:\n  dsnSecret:\n" +
			"    name: connection-durpdeploy-postgres\n"
		if sec, ok := findResource(
			renderChartWithArgs(t, dsnValues, serverArgs(srv)...), "Secret", "",
		); ok {
			t.Fatalf("unexpected Secret %s", sec.Metadata.Name)
		}
	})

	t.Run("allows_distinct_existingSecret_during_legacy_upgrade", func(
		t *testing.T,
	) {
		srv := newFakeKubeAPIServer(t, helmSecrets)
		values := "secretKey:\n  existingSecret: external-secret-key\n" +
			"postgres:\n  existingSecret: external-postgres\n"
		if sec, ok := findResource(
			renderChartWithArgs(t, values, serverArgs(srv)...), "Secret", "",
		); ok {
			t.Fatalf("unexpected Secret %s", sec.Metadata.Name)
		}
		dsnValues := "secretKey:\n  existingSecret: external-secret-key\n" +
			"externalPostgres:\n  dsnSecret:\n    name: external-dsn\n"
		if sec, ok := findResource(
			renderChartWithArgs(t, dsnValues, serverArgs(srv)...), "Secret", "",
		); ok {
			t.Fatalf("unexpected Secret %s", sec.Metadata.Name)
		}
	})

	t.Run("legacy_default_upgrade_notes_reflect_preserved_secrets", func(
		t *testing.T,
	) {
		srv := newFakeKubeAPIServer(t, helmSecrets)
		out, err := exec.Command(
			"helm", "upgrade", "connection", ".",
			"--namespace", "default",
			"--dry-run=server",
			"--disable-openapi-validation",
			"--kube-apiserver", srv.URL,
			"--kube-token", "test-token",
		).CombinedOutput()
		if err != nil {
			t.Fatalf("helm upgrade dry-run: %v\n%s", err, string(out))
		}
		notes := string(out)
		for _, want := range []string{
			"The chart manages Secret connection-durpdeploy-secret-key",
			"The chart manages Secret connection-durpdeploy-postgres",
			"This upgrade preserved the existing Helm-managed Secret",
		} {
			if !strings.Contains(notes, want) {
				t.Fatalf("upgrade NOTES missing %q\n%s", want, notes)
			}
		}
		for _, bad := range []string{
			"does not create an encryption key Secret",
			"does not create a Postgres password Secret",
			"kubectl create secret generic",
		} {
			if strings.Contains(notes, bad) {
				t.Fatalf("upgrade NOTES must not contain %q\n%s", bad, notes)
			}
		}
	})

	for _, tc := range []struct {
		name, values, wantErr string
		secrets               []fakeClusterSecret
	}{
		{
			"fails_when_same_name_existingSecret_targets_legacy_secret_key",
			"secretKey:\n  existingSecret: connection-durpdeploy-secret-key\n",
			"without helm.sh/resource-policy=keep; Helm would delete it",
			helmSecrets,
		},
		{
			"fails_when_same_name_existingSecret_targets_legacy_postgres",
			"postgres:\n  existingSecret: connection-durpdeploy-postgres\n",
			"without helm.sh/resource-policy=keep; Helm would delete it",
			helmSecrets,
		},
		{
			"fails_when_dsnSecret_targets_legacy_postgres_without_keep",
			"externalPostgres:\n  dsnSecret:\n" +
				"    name: connection-durpdeploy-postgres\n",
			"externalPostgres.dsnSecret.name=\"connection-durpdeploy-postgres\" " +
				"targets Secret \"connection-durpdeploy-postgres\" still owned " +
				"by this Helm release without helm.sh/resource-policy=keep",
			helmSecrets,
		},
		{
			"fails_when_live_secret_key_empty",
			"secretKey:\n  create: true\n",
			"secretKey.value must be non-empty",
			[]fakeClusterSecret{{
				Name: "connection-durpdeploy-secret-key", Labels: helmLabels,
				Annotations: helmAnn, Data: map[string]string{"secret-key": ""},
			}},
		},
		{
			"fails_when_legacy_helm_secret_key_empty",
			"",
			"managed by this Helm release and does not hold a non-empty",
			[]fakeClusterSecret{{
				Name: "connection-durpdeploy-secret-key", Labels: helmLabels,
				Annotations: helmAnn, Data: map[string]string{"secret-key": ""},
			}},
		},
		{
			"fails_when_live_postgres_password_empty",
			"postgres:\n  enabled: true\n",
			"postgres.password must be non-empty",
			[]fakeClusterSecret{{
				Name: "connection-durpdeploy-postgres", Labels: helmLabels,
				Annotations: helmAnn, Data: map[string]string{"password": ""},
			}},
		},
		{
			"fails_on_invalid_replaceOnRevision",
			"secretKey:\n  create: true\n  value: fixture-val-a\n" +
				"  replaceOnRevision: \"02\"\n",
			"secretKey.replaceOnRevision must be a positive release revision",
			helmSecrets,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newFakeKubeAPIServer(t, tc.secrets)
			renderChartExpectError(t, tc.values, tc.wantErr, serverArgs(srv)...)
		})
	}
}

func TestChartUpgradeRefusesStaleValueOverRotatedSecret(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("Helm is required for helm upgrade dry-run tests")
	}
	helmLabels := map[string]string{"app.kubernetes.io/managed-by": "Helm"}
	helmAnn := map[string]string{
		"meta.helm.sh/release-name":      "connection",
		"meta.helm.sh/release-namespace": "default",
		"helm.sh/resource-policy":        "keep",
	}
	runUpgrade := func(
		srv *httptest.Server,
		extra ...string,
	) (string, error) {
		args := append(
			[]string{
				"upgrade", "connection", ".",
				"--namespace", "default",
				"--dry-run=server",
				"--disable-openapi-validation",
				"--kube-apiserver", srv.URL,
				"--kube-token", "test-token",
			},
			extra...,
		)
		out, err := exec.Command("helm", args...).CombinedOutput()
		return string(out), err
	}

	const (
		savedValA = "fixture-val-a"
		liveValB  = "fixture-val-b"
		newValC   = "fixture-val-c"
		liveValD  = "fixture-val-d"
		savedPGA  = "pg-fixture-a"
		livePGB   = "pg-fixture-b"
	)
	liveB64 := base64.StdEncoding.EncodeToString([]byte(liveValB))
	livePGB64 := base64.StdEncoding.EncodeToString([]byte(livePGB))
	secretKeyLive := []fakeClusterSecret{{
		Name: "connection-durpdeploy-secret-key", Labels: helmLabels,
		Annotations: helmAnn, Data: map[string]string{"secret-key": liveB64},
	}}
	v1KeyConfig := map[string]any{
		"secretKey": map[string]any{"create": true, "value": savedValA},
	}

	t.Run("routine_upgrade_fails_closed_for_rotated_secret_key", func(
		t *testing.T,
	) {
		srv := newFakeKubeAPIServerWithRelease(t, secretKeyLive, 1, v1KeyConfig)
		out, err := runUpgrade(srv)
		if err == nil {
			t.Fatalf("expected failure on stale secretKey.value:\n%s", out)
		}
		for _, want := range []string{
			"secretKey.value differs from live Secret",
			"refusing to overwrite on revision 2",
			"secretKey.replaceOnRevision=2",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("error missing %q:\n%s", want, out)
			}
		}
		for _, leak := range []string{savedValA, liveValB} {
			if strings.Contains(out, leak) {
				t.Fatalf("error leaked secret value %q:\n%s", leak, out)
			}
		}
	})

	t.Run("routine_upgrade_fails_closed_for_rotated_postgres_password", func(
		t *testing.T,
	) {
		pgLive := []fakeClusterSecret{{
			Name: "connection-durpdeploy-postgres", Labels: helmLabels,
			Annotations: helmAnn,
			Data:        map[string]string{"password": livePGB64},
		}}
		pgConfig := map[string]any{
			"postgres": map[string]any{"enabled": true, "password": savedPGA},
		}
		srv := newFakeKubeAPIServerWithRelease(t, pgLive, 1, pgConfig)
		out, err := runUpgrade(srv)
		if err == nil {
			t.Fatalf("expected failure on stale postgres.password:\n%s", out)
		}
		for _, want := range []string{
			"postgres.password differs from live Secret",
			"refusing to overwrite on revision 2",
			"postgres.replaceOnRevision=2",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("error missing %q:\n%s", want, out)
			}
		}
		for _, leak := range []string{savedPGA, livePGB} {
			if strings.Contains(out, leak) {
				t.Fatalf("error leaked password %q:\n%s", leak, out)
			}
		}
	})

	t.Run("clearing_stale_value_preserves_rotated_live_secret", func(
		t *testing.T,
	) {
		srv := newFakeKubeAPIServerWithRelease(t, secretKeyLive, 1, v1KeyConfig)
		out, err := runUpgrade(
			srv,
			"--reuse-values",
			"--set",
			"secretKey.value=",
		)
		if err != nil {
			t.Fatalf(
				"expected upgrade to preserve live secret: %v\n%s",
				err,
				out,
			)
		}
		if !strings.Contains(out, "secret-key: \""+liveB64+"\"") {
			t.Fatalf("rendered manifest did not preserve live key:\n%s", out)
		}
	})

	t.Run("replaceOnRevision_authorizes_only_matching_revision", func(
		t *testing.T,
	) {
		srvV1 := newFakeKubeAPIServerWithRelease(
			t,
			secretKeyLive,
			1,
			v1KeyConfig,
		)
		out, err := runUpgrade(
			srvV1,
			"--set", "secretKey.create=true",
			"--set", "secretKey.value="+newValC,
			"--set", "secretKey.replaceOnRevision=2",
		)
		if err != nil {
			t.Fatalf(
				"expected revision-2 replacement to pass: %v\n%s",
				err,
				out,
			)
		}
		wantC := base64.StdEncoding.EncodeToString([]byte(newValC))
		if !strings.Contains(out, "secret-key: \""+wantC+"\"") {
			t.Fatalf("rendered manifest missing replaced key:\n%s", out)
		}

		liveDB64 := base64.StdEncoding.EncodeToString([]byte(liveValD))
		v2Live := []fakeClusterSecret{{
			Name: "connection-durpdeploy-secret-key", Labels: helmLabels,
			Annotations: helmAnn, Data: map[string]string{"secret-key": liveDB64},
		}}
		v2Config := map[string]any{
			"secretKey": map[string]any{
				"create":            true,
				"value":             newValC,
				"replaceOnRevision": 2,
			},
		}
		srvV2 := newFakeKubeAPIServerWithRelease(t, v2Live, 2, v2Config)
		out, err = runUpgrade(srvV2)
		if err == nil {
			t.Fatalf("stale replaceOnRevision=2 must fail on rev 3:\n%s", out)
		}
		if !strings.Contains(out, "refusing to overwrite on revision 3") {
			t.Fatalf("expected revision-3 refusal, got:\n%s", out)
		}
	})

	t.Run("matching_saved_and_live_value_succeeds_without_pin", func(
		t *testing.T,
	) {
		sameB64 := base64.StdEncoding.EncodeToString([]byte(savedValA))
		sameLive := []fakeClusterSecret{{
			Name: "connection-durpdeploy-secret-key", Labels: helmLabels,
			Annotations: helmAnn, Data: map[string]string{"secret-key": sameB64},
		}}
		srv := newFakeKubeAPIServerWithRelease(t, sameLive, 1, v1KeyConfig)
		out, err := runUpgrade(srv)
		if err != nil {
			t.Fatalf("matching value should succeed: %v\n%s", err, out)
		}
		if !strings.Contains(out, "secret-key: \""+sameB64+"\"") {
			t.Fatalf("rendered manifest missing matching key:\n%s", out)
		}
	})
}

func TestChartNotesAvoidUpgradeOverwriteTrap(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("Helm is required for NOTES rendering tests")
	}
	for _, tc := range []struct {
		name     string
		args     []string
		wantText []string
	}{
		{
			name: "default_operator_managed",
			wantText: []string{
				"does not create an encryption key Secret",
				"helm upgrade` will not overwrite it",
				"does not create a Postgres password Secret",
			},
		},
		{
			name: "chart_managed_secrets",
			args: []string{
				"--set", "secretKey.create=true",
				"--set", "secretKey.value=test-key-value",
				"--set", "postgres.enabled=true",
				"--set", "postgres.password=test-pg-pass",
			},
			wantText: []string{
				"preserve an\nexisting live `secret-key`",
				"preserve an existing live `password`",
			},
		},
		{
			name: "existing_secrets",
			args: []string{
				"--set", "secretKey.existingSecret=my-key",
				"--set", "postgres.existingSecret=my-pg",
			},
			wantText: []string{
				"uses existing Secret my-key",
				"uses existing Secret my-pg",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append(
				[]string{"install", "notes-check", ".", "--dry-run=client"},
				tc.args...,
			)
			out, err := exec.Command("helm", args...).CombinedOutput()
			if err != nil {
				t.Fatalf("helm install dry-run: %v\n%s", err, string(out))
			}
			notes := string(out)
			for _, want := range tc.wantText {
				if !strings.Contains(notes, want) {
					t.Fatalf("NOTES missing %q\n%s", want, notes)
				}
			}
			if strings.Contains(notes, "kubectl apply -f -") {
				t.Fatal("NOTES must not instruct kubectl apply patching")
			}
		})
	}
}
