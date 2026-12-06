//go:build e2e

package api_test

import (
	"net/http"
	"strings"
	"testing"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

func TestArgoComponentManifestAPIE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.NewManifestComparison(t)
	saveArgoFixture(t, f, upstream)

	deployment := argocd.ComponentKey{
		Group: "apps", Kind: "Deployment", Name: "application",
	}
	comparison := readArgoManifest(t, f, deployment)
	assertArgoManifestContains(t, comparison.LiveYAML, "replicas: 4",
		"example.test/web:1.2.3", "dnsPolicy: ClusterFirst")
	assertArgoManifestContains(t, comparison.DesiredYAML, "replicas: 6",
		"example.test/web:1.2.4")
	assertArgoManifestOmits(t, comparison.DesiredYAML, "dnsPolicy:")
	assertArgoDiffLine(t, comparison.Diff, '-', "replicas: 4")
	assertArgoDiffLine(t, comparison.Diff, '+', "replicas: 6")
	assertArgoDiffLine(t, comparison.Diff, '-', "image: example.test/web:1.2.3")
	assertArgoDiffLine(t, comparison.Diff, '+', "image: example.test/web:1.2.4")
	assertArgoManifestOmits(t, comparison.Diff, "dnsPolicy:", "schedulerName:",
		"replicas: 3", "replicas: 9")
	if comparison.DiffUnavailable {
		t.Fatal("ArgoCD drift was marked unavailable")
	}
	assertArgoManifestDriftStates(t, f, upstream, deployment, comparison)

	service := argocd.ComponentKey{Kind: "Service", Name: "application"}
	comparison = readArgoManifest(t, f, service)
	assertArgoDiffLine(t, comparison.Diff, '-', "port: 80")
	assertArgoDiffLine(t, comparison.Diff, '+', "port: 81")
	assertArgoManifestPresenceChanges(t, f, upstream, service)
	for _, key := range []argocd.ComponentKey{
		{Kind: "Secret", Name: "application"},
		{Kind: "ConfigMap", Name: "application"},
		{Group: "operator.example.test", Kind: "Database-Cluster", Name: "database"},
	} {
		comparison = readArgoManifest(t, f, key)
		assertArgoManifestContains(t, comparison.LiveYAML, "kind: "+key.Kind)
		assertArgoManifestContains(t, comparison.DesiredYAML, "kind: "+key.Kind)
		if key.Kind == "Secret" {
			assertArgoManifestContains(
				t,
				comparison.LiveYAML,
				"client-key:",
				"[redacted]",
			)
			assertArgoManifestContains(
				t,
				comparison.DesiredYAML,
				"client-cert:",
				"[redacted]",
			)
		}
	}
	assertArgoManifestScope(t, f, upstream)
	assertArgoManifestPermissions(t, f, upstream, service)
	assertArgoManifestReconciliation(t, f, upstream, service)
	if upstream.Posts() != 0 {
		t.Fatal("manifest comparisons submitted a sync")
	}
}

func assertArgoManifestDriftStates(
	t *testing.T, f *artifactE2E, upstream *argocdtest.Fixture,
	key argocd.ComponentKey, original argocd.ComponentManifest,
) {
	t.Helper()
	t.Run("prediction unavailable", func(t *testing.T) {
		upstream.SetMode("manifest-no-prediction")
		defer upstream.SetMode("succeed")
		comparison := readArgoManifest(t, f, key)
		if comparison.Diff != "" || !comparison.DiffUnavailable {
			t.Fatal("missing prediction did not mark the diff unavailable")
		}
		if comparison.LiveYAML != original.LiveYAML ||
			comparison.DesiredYAML != original.DesiredYAML {
			t.Fatal("missing prediction changed the displayed YAML")
		}
	})
	t.Run("synced with cluster defaults", func(t *testing.T) {
		upstream.SetMode("manifest-no-drift")
		defer upstream.SetMode("succeed")
		upstream.SetManifestResourceSync(key.Kind, "Synced")
		defer upstream.SetManifestResourceSync(key.Kind, "OutOfSync")
		comparison := readArgoManifest(t, f, key)
		if comparison.Diff != "" || comparison.DiffUnavailable {
			t.Fatal("synced resource did not return an empty diff")
		}
		assertArgoManifestContains(t, comparison.LiveYAML, "replicas: 4",
			"dnsPolicy: ClusterFirst")
		assertArgoManifestContains(t, comparison.DesiredYAML, "replicas: 4")
		assertArgoManifestOmits(t, comparison.DesiredYAML, "dnsPolicy:")
	})
}

func assertArgoManifestReconciliation(
	t *testing.T, f *artifactE2E, upstream *argocdtest.Fixture,
	key argocd.ComponentKey,
) {
	t.Helper()
	path := argoManifestPath(
		f.project.ID, f.environment.ID, key.Group, key.Kind, key.Name,
	)
	t.Run("previous destination", func(t *testing.T) {
		var comparedTo any
		upstream.Edit(func(app map[string]any) {
			sync := app["status"].(map[string]any)["sync"].(map[string]any)
			comparedTo = sync["comparedTo"]
			sync["comparedTo"] = map[string]any{
				"source": app["spec"].(map[string]any)["source"],
				"destination": map[string]any{
					"server":    "https://previous.cluster.test",
					"namespace": "application-dev",
				},
			}
		})
		defer upstream.Edit(func(app map[string]any) {
			sync := app["status"].(map[string]any)["sync"].(map[string]any)
			sync["comparedTo"] = comparedTo
		})
		_, reads := upstream.ComparisonReads()
		assertArgoManifestRejected(t, f, path, http.StatusConflict)
		if _, after := upstream.ComparisonReads(); after != reads {
			t.Fatal("comparison queried ArgoCD before the target reconciled")
		}
	})
	t.Run("reconciled during comparison", func(t *testing.T) {
		upstream.SetMode("manifest-reconcile")
		defer upstream.SetMode("succeed")
		assertArgoManifestRejected(t, f, path, http.StatusConflict)
	})
	t.Run("changed ignore rules", func(t *testing.T) {
		upstream.Edit(func(app map[string]any) {
			spec := app["spec"].(map[string]any)
			spec["ignoreDifferences"] = []map[string]any{
				{
					"kind":         "Deployment",
					"jsonPointers": []string{"/spec/replicas"},
				},
			}
		})
		defer upstream.Edit(func(app map[string]any) {
			delete(app["spec"].(map[string]any), "ignoreDifferences")
		})
		_, reads := upstream.ComparisonReads()
		assertArgoManifestRejected(t, f, path, http.StatusConflict)
		if _, after := upstream.ComparisonReads(); after != reads {
			t.Fatal("comparison queried ArgoCD before ignore rules reconciled")
		}
	})
	for _, mode := range []string{"manifest-reconcile-once", "manifest-sync-once"} {
		t.Run("retry "+mode, func(t *testing.T) {
			upstream.SetMode(mode)
			defer upstream.SetMode("succeed")
			_, reads := upstream.ComparisonReads()
			readArgoManifest(t, f, key)
			if _, after := upstream.ComparisonReads(); after != reads+2 {
				t.Fatal("comparison did not retry once after reconciliation")
			}
		})
	}
	t.Run("unknown sync", func(t *testing.T) {
		upstream.SetMode("manifest-create")
		defer upstream.SetMode("succeed")
		upstream.Edit(func(app map[string]any) {
			app["status"].(map[string]any)["sync"].(map[string]any)["status"] = "Unknown"
		})
		_, reads := upstream.ComparisonReads()
		assertArgoManifestRejected(t, f, path, http.StatusConflict)
		if _, after := upstream.ComparisonReads(); after != reads {
			t.Fatal("unknown state queried comparison data")
		}
	})
}

func assertArgoManifestPresenceChanges(
	t *testing.T, f *artifactE2E, upstream *argocdtest.Fixture,
	key argocd.ComponentKey,
) {
	t.Helper()
	defer upstream.SetMode("succeed")
	upstream.SetMode("manifest-create")
	comparison := readArgoManifest(t, f, key)
	if comparison.LiveYAML != "" || comparison.DesiredYAML == "" {
		t.Fatal("creation comparison lost the missing live side")
	}
	assertArgoDiffLine(t, comparison.Diff, '+', "kind: Service")

	upstream.SetMode("manifest-delete")
	comparison = readArgoManifest(t, f, key)
	if comparison.LiveYAML == "" || comparison.DesiredYAML != "" {
		t.Fatal("deletion comparison lost the missing desired side")
	}
	assertArgoDiffLine(t, comparison.Diff, '-', "kind: Service")
}

func assertArgoManifestScope(
	t *testing.T, f *artifactE2E, upstream *argocdtest.Fixture,
) {
	t.Helper()
	_, reads := upstream.ComparisonReads()
	projectID, environmentID := f.project.ID, f.environment.ID
	otherProject := seedProject(t, f.h.repo)
	otherEnvironment := seedEnv(t, f.h.repo)
	for _, path := range []string{
		argoManifestPath(projectID, environmentID, "apps", "Service", "application"),
		argoManifestPath(projectID, environmentID, "", "service", "application"),
		argoManifestPath(projectID, environmentID, "", "Service", "untracked-service"),
		argoManifestPath(projectID, environmentID, "", "Service", "foreign-service"),
		argoManifestPath(otherProject.ID, environmentID, "", "Service", "application"),
		argoManifestPath(projectID, otherEnvironment.ID, "", "Service", "application"),
	} {
		assertArgoManifestRejected(t, f, path, http.StatusNotFound)
	}
	if _, count := upstream.ComparisonReads(); count != reads {
		t.Fatal("out-of-scope requests queried managed resources")
	}
	upstream.SetMode("manifest-wrong-item")
	defer upstream.SetMode("succeed")
	path := argoManifestPath(
		projectID,
		environmentID,
		"",
		"Service",
		"application",
	)
	assertArgoManifestRejected(t, f, path, http.StatusNotFound)
}

func assertArgoManifestPermissions(
	t *testing.T, f *artifactE2E, upstream *argocdtest.Fixture,
	key argocd.ComponentKey,
) {
	t.Helper()
	for _, role := range []string{"viewer", "deployer", "maintainer"} {
		t.Run(role, func(t *testing.T) {
			member := *f
			user := seedAPIUser(
				t,
				f.h.repo,
				"manifest-"+role+"@roles.test",
				"maintainer",
			)
			if err := f.h.repo.Queries.AddProjectMember(t.Context(), db.AddProjectMemberParams{
				ProjectID: f.project.ID, UserID: user.ID, Role: role,
			}); err != nil {
				t.Fatal(err)
			}
			_, member.token = seedAPIToken(t, f.h.repo, user.ID)
			member.session = memberRoleSession(t, f.h, user.ID)
			detail := argoComponentPath(
				f.project.ID, f.environment.ID, key.Group, key.Kind, key.Name,
			)
			html := member.web(t, http.MethodGet, detail, nil, http.StatusOK)
			hasLink := strings.Contains(html, "data-argo-manifest-link")
			if hasLink != (role == "maintainer") {
				t.Fatalf("unexpected comparison link visibility for %s", role)
			}
			if role == "maintainer" {
				readArgoManifest(t, &member, key)
				return
			}

			path := argoManifestPath(
				f.project.ID, f.environment.ID, key.Group, key.Kind, key.Name,
			)
			reads, _ := upstream.ComparisonReads()
			assertArgoManifestRejected(t, &member, path, http.StatusForbidden)
			if count, _ := upstream.ComparisonReads(); count != reads {
				t.Fatal("rejected manifest requests accessed ArgoCD")
			}
		})
	}
}

func readArgoManifest(
	t *testing.T, f *artifactE2E, key argocd.ComponentKey,
) argocd.ComponentManifest {
	t.Helper()
	path := argoManifestPath(
		f.project.ID, f.environment.ID, key.Group, key.Kind, key.Name,
	)
	body := f.api(t, http.MethodGet, "/api/v1"+path, nil, http.StatusOK)
	assertArgoManifestRedacted(t, string(body))
	var data repository.ArgoComponentManifest
	decodeLifecycleTest(t, body, &data)
	if data.EnvironmentID != f.environment.ID ||
		data.EnvironmentName != f.environment.Name || data.Application != "application" ||
		data.Resource.Namespace != "application-dev" ||
		data.Resource.Group != key.Group || data.Resource.Kind != key.Kind ||
		data.Resource.Name != key.Name {
		t.Fatal("manifest comparison returned the wrong target or resource")
	}
	return data.Comparison
}

func argoManifestPath(
	projectID, environmentID int64,
	group, kind, name string,
) string {
	detail := argoComponentPath(projectID, environmentID, group, kind, name)
	return strings.Replace(detail, "/resources?", "/resources/manifest?", 1)
}

func assertArgoManifestRejected(
	t *testing.T, f *artifactE2E, path string, status int,
) {
	t.Helper()
	body := f.api(t, http.MethodGet, "/api/v1"+path, nil, status)
	assertArgoManifestRedacted(t, string(body))
	html := f.web(t, http.MethodGet, path, nil, status)
	assertArgoManifestRedacted(t, html)
}

func assertArgoManifestRedacted(t *testing.T, body string) {
	t.Helper()
	for _, value := range []string{
		argocdtest.Token, argocdtest.PrivateValue, argocdtest.ComponentFixtureBinary,
		argocdtest.ComponentFixtureText, "BEGIN CERTIFICATE",
	} {
		if strings.Contains(body, value) {
			t.Fatal("manifest comparison disclosed private fixture data")
		}
	}
}

func assertArgoManifestContains(t *testing.T, body string, values ...string) {
	t.Helper()
	for _, value := range values {
		if !strings.Contains(body, value) {
			t.Errorf("manifest comparison is missing %q", value)
		}
	}
}

func assertArgoManifestOmits(t *testing.T, body string, values ...string) {
	t.Helper()
	for _, value := range values {
		if strings.Contains(body, value) {
			t.Errorf("manifest comparison includes %q", value)
		}
	}
}

func assertArgoDiffLine(t *testing.T, diff string, sign byte, want string) {
	t.Helper()
	for line := range strings.SplitSeq(diff, "\n") {
		if len(line) == 0 || line[0] != sign {
			continue
		}
		field := strings.TrimPrefix(strings.TrimSpace(line[1:]), "- ")
		if field == want {
			return
		}
	}
	t.Errorf("manifest diff is missing %c %s", sign, want)
}
