//go:build e2e

package api_test

import (
	"archive/zip"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

func argoHelmZIP(t *testing.T) string {
	t.Helper()
	return writeArgoHelmZIP(
		t,
		"name: ${WORKLOAD_NAME}\nreplicas: ${REPLICAS}\n",
		`{{- if not (hasPrefix "dd-" .Release.Name) }}{{ fail "expected managed Helm release name" }}{{ end }}
apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .Values.name | quote }}
  namespace: {{ .Release.Namespace }}
data:
  replicas: {{ add .Values.replicas 1 | quote }}
`,
	)
}

func argoMappedHelmZIP(t *testing.T) string {
	t.Helper()
	return writeArgoHelmZIP(
		t,
		`image:
  tag: default
  repository: example.invalid/example
suffix: "${SUFFIX}"
enabled: off
releaseDate: 2024-01-02
shared: &shared reusable-value
alias: *shared
tcp: {8080: backend}
`,
		`{{- if not (kindIs "bool" .Values.enabled) }}{{ fail "enabled must be boolean" }}{{ end }}
{{- if not (kindIs "string" .Values.releaseDate) }}{{ fail "releaseDate must be a string" }}{{ end }}
{{- if not .Values.enabled }}{{ fail "enabled override was lost" }}{{ end }}
{{- if ne .Values.releaseDate "2026-11-28" }}{{ fail "releaseDate override was lost" }}{{ end }}
{{- if ne (index .Values.tcp "8080") "backend" }}{{ fail "numeric map key was lost" }}{{ end }}
apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ printf "%s-%s" .Values.image.tag .Values.suffix | quote }}
data:
  enabled: {{ .Values.enabled | quote }}
  releaseDate: {{ .Values.releaseDate | quote }}
  alias: {{ .Values.alias | quote }}
`,
	)
}

func writeArgoHelmZIP(t *testing.T, values, template string) string {
	t.Helper()
	filename := filepath.Join(t.TempDir(), "chart.zip")
	output, err := os.Create(filename)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = output.Close() })
	archive := zip.NewWriter(output)
	for name, content := range map[string]string{
		"Chart.yaml":            "apiVersion: v2\nname: example\nversion: 0.1.0\n",
		"values.yaml":           values,
		"templates/config.yaml": template,
	} {
		file, err := archive.Create("manifests/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	return "file:" + filename
}

func TestArgoHelmValueMappingsAPIE2E(t *testing.T) {
	requireArgoHelm(t)
	f, stages, _ := argoPromotionFixture(t)
	f.changePackage(argoMappedHelmZIP(t))
	dev, tst, prod := stages[0].environment, stages[1].environment, stages[2].environment
	path := addArgoHelmVariable(t, f, "image.tag", "initial-tag", 0, false)
	addArgoHelmVariable(t, f, "image.tag", "off", tst.ID, false)
	addArgoHelmVariable(t, f, "SUFFIX", "preview", 0, false)
	addArgoHelmVariable(t, f, ".enabled", "true", 0, false)
	addArgoHelmVariable(t, f, ".releaseDate", "2026-11-28", 0, false)
	f.api(t, "POST", f.base()+"/variables", map[string]any{
		"name": "image.tag", "secret": true, "value": "redacted",
		"environment_id": prod.ID,
	}, 422)
	f.api(t, "PUT", path, map[string]any{
		"name": "image.tag", "secret": true, "value": "redacted",
	}, 422)
	f.api(t, "PUT", path, map[string]string{
		"name": "image[", "value": "default-tag",
	}, 422)
	f.api(t, "PUT", path, map[string]string{
		"name": "image.tag", "value": "default-tag",
	}, 200)
	var variable struct{ Name, Value string }
	decodeLifecycleTest(t, f.api(t, "GET", path, nil, 200), &variable)
	if variable.Name != "image.tag" || variable.Value != "default-tag" {
		t.Fatalf("updated variable = %+v", variable)
	}
	release := verificationRelease(t, f, "2.1.0")
	devPlan := prepareArgoPromotion(t, f, release.ID, dev.ID)
	tstPlan := prepareArgoPromotion(t, f, release.ID, tst.ID)
	for _, scenario := range []struct {
		plan repository.ArgoPackagePlan
		name string
	}{{devPlan, "default-tag-preview"}, {tstPlan, "off-preview"}} {
		if len(scenario.plan.Resources) != 1 ||
			scenario.plan.Resources[0].Name != scenario.name {
			t.Fatalf(
				"rendered plan for %s = %#v",
				scenario.name,
				scenario.plan.Resources,
			)
		}
	}
	f.api(t, "PUT", path, map[string]string{
		"name": "IMAGE_TAG", "value": "default-tag",
	}, 200)
	unchanged := prepareArgoPromotion(t, f, release.ID, dev.ID)
	if unchanged.SourceVersion != devPlan.SourceVersion {
		t.Fatal("renaming a variable changed its release snapshot")
	}
	next := verificationRelease(t, f, "2.1.1")
	plan := prepareArgoPromotion(t, f, next.ID, dev.ID)
	if len(plan.Resources) != 1 || plan.Resources[0].Name != "default-preview" {
		t.Fatal("renaming the path did not restore the chart value")
	}
	var deployment db.Deployment
	decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
		argoPackageInput(devPlan), 201), &deployment)
	settleArgoPackage(t, f, deployment, "succeeded")
	var sync repository.ArgoSyncRecord
	path = fmt.Sprintf("%s/argocd/syncs/%d", f.base(), deployment.ID)
	decodeLifecycleTest(t, f.api(t, "GET", path, nil, 200), &sync)
	if len(sync.Snapshot.Revisions) != 1 ||
		sync.Snapshot.Revisions[0] != devPlan.SourceVersion {
		t.Fatal("renaming the path changed an already reviewed revision")
	}
}

func requireArgoHelm(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("DURPDEPLOY_REQUIRE_HELM") == "1" {
			t.Fatal(err)
		}
		t.Skip("Helm renderer is not installed")
	}
}

func addArgoHelmVariable(
	t *testing.T, f *artifactE2E, name, value string, environmentID int64,
	secret bool,
) string {
	t.Helper()
	input := map[string]any{"name": name, "value": value}
	if secret {
		input["secret"] = true
	}
	if environmentID != 0 {
		input["environment_id"] = environmentID
	}
	path := f.base() + "/variables"
	var variable struct {
		ID   int64
		Name string
	}
	decodeLifecycleTest(t, f.api(t, "POST", path, input, 201), &variable)
	if variable.Name != name || variable.ID == 0 {
		t.Fatalf("created variable = %+v, expected %q", variable, name)
	}
	return fmt.Sprintf("%s/%d", path, variable.ID)
}

func TestArgoHelmPackageAPIE2E(t *testing.T) {
	requireArgoHelm(t)
	f, stages, _ := argoPromotionFixture(t)
	f.changePackage(argoHelmZIP(t))
	dev, tst, prod := stages[0].environment, stages[1].environment,
		stages[2].environment
	addArgoHelmVariable(t, f, "WORKLOAD_NAME", "off", 0, false)
	addArgoHelmVariable(t, f, "WORKLOAD_NAME", "chart-dev", dev.ID, false)
	addArgoHelmVariable(t, f, "WORKLOAD_NAME", "chart-sensitive", prod.ID, true)
	release := verificationRelease(t, f, "2.0.0")
	missing := f.api(t, "POST", f.base()+"/argocd/application-plan",
		map[string]int64{"release_id": release.ID, "environment_id": dev.ID},
		422)
	if !strings.Contains(
		string(missing),
		"non-secret variable named REPLICAS",
	) {
		t.Fatal("undefined variable was not reported")
	}
	project, err := f.h.repo.Queries.GetProject(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	variablesPath := fmt.Sprintf("/api/v1/lifecycles/%d/variables",
		project.LifecycleID.Int64)
	var replicas struct{ ID int64 }
	decodeLifecycleTest(t, f.api(t, "POST", variablesPath,
		map[string]string{"name": "REPLICAS", "value": "2"}, 201), &replicas)
	devPlan := prepareArgoPromotion(t, f, release.ID, dev.ID)
	tstPlan := prepareArgoPromotion(t, f, release.ID, tst.ID)
	if len(devPlan.Resources) != 1 ||
		devPlan.Resources[0].Name != "chart-dev" ||
		len(tstPlan.Resources) != 1 ||
		tstPlan.Resources[0].Name != "off" ||
		devPlan.PackageSHA256 != tstPlan.PackageSHA256 ||
		devPlan.ManifestSHA256 == tstPlan.ManifestSHA256 {
		t.Fatalf(
			"same release did not render separately for dev and tst: %v %v",
			devPlan.Resources,
			tstPlan.Resources,
		)
	}
	body := f.api(
		t,
		"POST",
		f.base()+"/argocd/application-plan",
		map[string]int64{
			"release_id": release.ID, "environment_id": prod.ID,
		},
		422,
	)
	if !strings.Contains(
		string(body),
		"non-secret variable named WORKLOAD_NAME",
	) ||
		strings.Contains(string(body), "chart-sensitive") {
		t.Fatal("secret-scoped variable was not rejected safely")
	}
	for _, stage := range stages {
		if creates, updates := stage.upstream.ManagedWrites(); creates != 0 ||
			updates != 0 || stage.upstream.Posts() != 0 {
			t.Fatalf("Helm preparation wrote to %s", stage.environment.Name)
		}
	}
	f.api(t, "PUT", fmt.Sprintf("%s/%d", variablesPath, replicas.ID),
		map[string]string{"name": "REPLICAS", "value": "4"}, 200)
	next := prepareArgoPromotion(t, f, release.ID, dev.ID)
	if next.PackageSHA256 != devPlan.PackageSHA256 ||
		next.ManifestSHA256 == devPlan.ManifestSHA256 {
		t.Fatal("a lifecycle variable edit did not affect the next review")
	}
	for index, plan := range []repository.ArgoPackagePlan{devPlan, tstPlan} {
		var deployment db.Deployment
		decodeLifecycleTest(t, f.api(t, "POST", f.base()+"/argocd/sync",
			argoPackageInput(plan), 201), &deployment)
		stage := stages[index]
		settleArgoPackage(t, f, deployment, "succeeded")
		if stage.upstream.Posts() != 1 {
			t.Fatalf(
				"expected one Helm package sync in %s",
				stage.environment.Name,
			)
		}
		var sync repository.ArgoSyncRecord
		path := fmt.Sprintf("%s/argocd/syncs/%d", f.base(), deployment.ID)
		decodeLifecycleTest(t, f.api(t, "GET", path, nil, 200), &sync)
		if len(sync.Snapshot.Revisions) != 1 ||
			sync.Snapshot.Revisions[0] != plan.SourceVersion {
			t.Fatal("a lifecycle variable edit changed the reviewed revision")
		}
	}
}
