//go:build e2e

package api_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/handler"
)

type lifecycleTargetE2EFixture struct {
	f       *artifactE2E
	dev     db.Environment
	testEnv db.Environment
	prod    db.Environment
}

func newLifecycleTargetE2EFixture(t *testing.T) lifecycleTargetE2EFixture {
	t.Helper()
	f := newProjectGroupsE2E(t)
	f.project = seedProject(t, f.h.repo)
	dev := createNamedEnv(t, f, "dev")
	testEnv := createNamedEnv(t, f, "test")
	prod := createNamedEnv(t, f, "prod")

	var lifecycle struct{ ID int64 }
	decodeLifecycleTest(
		t,
		f.api(
			t,
			http.MethodPost,
			"/api/v1/lifecycles",
			map[string]string{"name": "dev-test-prod"},
			http.StatusCreated,
		),
		&lifecycle,
	)
	stagesPath := fmt.Sprintf("/api/v1/lifecycles/%d/stages", lifecycle.ID)
	f.api(t, http.MethodPost, stagesPath, map[string]any{
		"environment_id": dev.ID,
	}, http.StatusCreated)
	f.api(t, http.MethodPost, stagesPath, map[string]any{
		"environment_id": testEnv.ID,
	}, http.StatusCreated)
	f.api(t, http.MethodPost, stagesPath, map[string]any{
		"environment_id":    prod.ID,
		"requires_approval": true,
	}, http.StatusCreated)
	f.api(t, http.MethodPut, f.base(), map[string]any{
		"name":         f.project.Name,
		"lifecycle_id": lifecycle.ID,
	}, http.StatusOK)
	return lifecycleTargetE2EFixture{
		f:       f,
		dev:     dev,
		testEnv: testEnv,
		prod:    prod,
	}
}

func (lt lifecycleTargetE2EFixture) readTargets(
	t *testing.T,
	releaseID int64,
	query string,
) handler.ReleaseDeploymentTargets {
	t.Helper()
	var out handler.ReleaseDeploymentTargets
	path := fmt.Sprintf(
		"%s/releases/%d/deployment-targets%s",
		lt.f.base(),
		releaseID,
		query,
	)
	decodeLifecycleTest(
		t,
		lt.f.api(t, http.MethodGet, path, nil, http.StatusOK),
		&out,
	)
	return out
}

func (lt lifecycleTargetE2EFixture) assertTarget(
	t *testing.T,
	releaseID int64,
	wantDefault *int64,
	wantApproval bool,
) handler.ReleaseDeploymentTargets {
	t.Helper()
	got := lt.readTargets(t, releaseID, "")
	if got.ReleaseID != releaseID || got.Operation != "script" {
		t.Fatalf("unexpected header: %+v", got)
	}
	assertLifecycleOrder(
		t,
		got.Environments,
		lt.dev.ID,
		lt.testEnv.ID,
		lt.prod.ID,
	)
	assertDefaultEnvID(t, got.DefaultEnvironmentID, wantDefault)
	lt.assertWebDeployTarget(t, releaseID, wantDefault, wantApproval)
	return got
}

func assertLifecycleOrder(
	t *testing.T,
	envs []handler.DeploymentTargetEnvironment,
	devID, testID, prodID int64,
) {
	t.Helper()
	if len(envs) != 3 ||
		envs[0].EnvironmentID != devID ||
		envs[1].EnvironmentID != testID ||
		envs[2].EnvironmentID != prodID {
		t.Fatalf("environments not in lifecycle order: %+v", envs)
	}
}

func assertDefaultEnvID(t *testing.T, got, want *int64) {
	t.Helper()
	if want == nil && got != nil {
		t.Fatalf("default_environment_id = %d, want nil", *got)
	}
	if want != nil && (got == nil || *got != *want) {
		t.Fatalf("default_environment_id = %v, want %d", got, *want)
	}
}

func (lt lifecycleTargetE2EFixture) assertWebDeployTarget(
	t *testing.T,
	releaseID int64,
	wantDefault *int64,
	wantApproval bool,
) {
	t.Helper()
	body := string(
		lt.f.web(
			t,
			http.MethodGet,
			fmt.Sprintf(
				"/projects/%d/deploy?release_id=%d",
				lt.f.project.ID,
				releaseID,
			),
			nil,
			http.StatusOK,
		),
	)
	if wantDefault == nil {
		if strings.Contains(body, `data-environment-id="`) {
			t.Fatalf("web form unexpectedly preselected an environment")
		}
	} else {
		wantAttr := fmt.Sprintf(`data-environment-id="%d"`, *wantDefault)
		wantOpt := fmt.Sprintf(`<option value="%d" selected`, *wantDefault)
		if !strings.Contains(body, wantAttr) ||
			!strings.Contains(body, wantOpt) {
			t.Fatalf("web form did not preselect env %d", *wantDefault)
		}
	}
	wantButton := ">Deploy</button>"
	if wantApproval {
		wantButton = ">Request Approval</button>"
	}
	if !strings.Contains(body, wantButton) {
		t.Fatalf("web form missing expected button %s", wantButton)
	}
}

func (lt lifecycleTargetE2EFixture) assertForcedStageTarget(t *testing.T) {
	t.Helper()
	v3 := seedRelease(t, lt.f.h.repo, lt.f.project.ID)
	seedDeployment(t, lt.f.h.repo, v3.ID, lt.testEnv.ID, "succeeded")
	forced := lt.readTargets(t, v3.ID, "")
	assertDefaultEnvID(t, forced.DefaultEnvironmentID, &lt.dev.ID)
	if forced.Environments[1].Deployable ||
		!forced.Environments[1].Bypassable ||
		!forced.Environments[1].AlreadyDeployed {
		t.Fatalf(
			"force-deployed stage metadata = %+v, want deployable=false bypassable=true already_deployed=true",
			forced.Environments[1],
		)
	}
	forcedWeb := string(
		lt.f.web(
			t,
			http.MethodGet,
			fmt.Sprintf(
				"/projects/%d/deploy?release_id=%d",
				lt.f.project.ID,
				v3.ID,
			),
			nil,
			http.StatusOK,
		),
	)
	envSelect := extractEnvSelectHTML(t, forcedWeb)
	envOpt := fmt.Sprintf(`<option value="%d"`, lt.testEnv.ID)
	if strings.Count(envSelect, envOpt) != 1 {
		t.Fatalf(
			"expected exactly one option for force-deployed env %d, got %d: %s",
			lt.testEnv.ID,
			strings.Count(envSelect, envOpt),
			envSelect,
		)
	}
}

func extractEnvSelectHTML(t *testing.T, body string) string {
	t.Helper()
	envStart := strings.Index(body, `name="environment_id"`)
	if envStart < 0 {
		t.Fatalf("missing environment select in web deploy form")
	}
	envEnd := strings.Index(body[envStart:], `</select>`)
	if envEnd < 0 {
		t.Fatalf("unterminated environment select in web deploy form")
	}
	return body[envStart : envStart+envEnd]
}

func (lt lifecycleTargetE2EFixture) assertOperationErrors(
	t *testing.T,
	releaseID int64,
) {
	t.Helper()
	lt.readTargets(t, releaseID, "?operation=script")
	lt.f.api(
		t,
		http.MethodGet,
		fmt.Sprintf(
			"%s/releases/%d/deployment-targets?operation=argocd",
			lt.f.base(),
			releaseID,
		),
		nil,
		http.StatusConflict,
	)
	lt.f.api(
		t,
		http.MethodGet,
		fmt.Sprintf(
			"%s/releases/%d/deployment-targets?operation=invalid",
			lt.f.base(),
			releaseID,
		),
		nil,
		http.StatusBadRequest,
	)
	lt.f.api(
		t,
		http.MethodGet,
		fmt.Sprintf("%s/releases/999999/deployment-targets", lt.f.base()),
		nil,
		http.StatusNotFound,
	)
}

func (lt lifecycleTargetE2EFixture) assertFreeFloatingTargets(t *testing.T) {
	t.Helper()
	freeProject := seedProject(t, lt.f.h.repo)
	freeRelease := seedRelease(t, lt.f.h.repo, freeProject.ID)
	seedDeployment(t, lt.f.h.repo, freeRelease.ID, lt.dev.ID, "succeeded")
	var freeTargets handler.ReleaseDeploymentTargets
	decodeLifecycleTest(
		t,
		lt.f.api(
			t,
			http.MethodGet,
			fmt.Sprintf(
				"/api/v1/projects/%d/releases/%d/deployment-targets",
				freeProject.ID,
				freeRelease.ID,
			),
			nil,
			http.StatusOK,
		),
		&freeTargets,
	)
	assertDefaultEnvID(t, freeTargets.DefaultEnvironmentID, nil)
	assertFreeFloatingHistory(
		t,
		freeTargets.Environments,
		lt.dev.ID,
		lt.testEnv.ID,
	)
	// Cross-project release ID returns 404.
	lt.f.api(
		t,
		http.MethodGet,
		fmt.Sprintf(
			"%s/releases/%d/deployment-targets",
			lt.f.base(),
			freeRelease.ID,
		),
		nil,
		http.StatusNotFound,
	)
}

func assertFreeFloatingHistory(
	t *testing.T,
	envs []handler.DeploymentTargetEnvironment,
	deployedID, undeployedID int64,
) {
	t.Helper()
	var sawDeployed, sawUndeployed bool
	for _, env := range envs {
		if env.EnvironmentID == deployedID && env.AlreadyDeployed &&
			env.Deployable {
			sawDeployed = true
		}
		if env.EnvironmentID == undeployedID && !env.AlreadyDeployed &&
			env.Deployable {
			sawUndeployed = true
		}
	}
	if !sawDeployed || !sawUndeployed {
		t.Fatalf("free-floating already_deployed mismatch: %+v", envs)
	}
}

func (lt lifecycleTargetE2EFixture) assertViewerAuthorization(
	t *testing.T,
	releaseID int64,
) {
	t.Helper()
	viewer := seedAPIUser(
		t,
		lt.f.h.repo,
		"targets-viewer@test.local",
		"viewer",
	)
	_, viewerToken := seedAPIToken(t, lt.f.h.repo, viewer.ID)
	origToken := lt.f.token
	defer func() { lt.f.token = origToken }()

	lt.f.token = viewerToken
	lt.f.api(
		t,
		http.MethodGet,
		fmt.Sprintf(
			"%s/releases/%d/deployment-targets",
			lt.f.base(),
			releaseID,
		),
		nil,
		http.StatusForbidden,
	)
	if err := lt.f.h.repo.Queries.AddProjectMember(
		t.Context(),
		db.AddProjectMemberParams{
			ProjectID: lt.f.project.ID,
			UserID:    viewer.ID,
			Role:      "viewer",
		},
	); err != nil {
		t.Fatal(err)
	}
	got := lt.readTargets(t, releaseID, "")
	assertDefaultEnvID(t, got.DefaultEnvironmentID, &lt.dev.ID)
}

func TestLifecycleDeploymentTargetAPIWebE2E(t *testing.T) {
	lt := newLifecycleTargetE2EFixture(t)
	v1 := seedRelease(t, lt.f.h.repo, lt.f.project.ID)
	v2 := seedRelease(t, lt.f.h.repo, lt.f.project.ID)

	// Stage 1 (dev) is selected first.
	got := lt.assertTarget(t, v1.ID, &lt.dev.ID, false)
	if !got.Environments[0].Deployable || got.Environments[0].AlreadyDeployed ||
		got.Environments[1].Deployable || !got.Environments[1].Bypassable ||
		got.Environments[2].Deployable || !got.Environments[2].RequiresApproval {
		t.Fatalf("initial stage states: %+v", got.Environments)
	}

	// Failed, cancelled, running, and check-mode deployments keep target on dev.
	for _, status := range []string{"failed", "cancelled", "running"} {
		seedDeployment(t, lt.f.h.repo, v1.ID, lt.dev.ID, status)
	}
	checkDep := seedDeployment(t, lt.f.h.repo, v1.ID, lt.dev.ID, "succeeded")
	if _, err := lt.f.h.repo.DB.Exec(
		"UPDATE deployments SET ansible_check_mode = 1 WHERE id = ?",
		checkDep.ID,
	); err != nil {
		t.Fatal(err)
	}
	lt.assertTarget(t, v1.ID, &lt.dev.ID, false)

	// Succeeding in dev advances target to test.
	seedDeployment(t, lt.f.h.repo, v1.ID, lt.dev.ID, "succeeded")
	got = lt.assertTarget(t, v1.ID, &lt.testEnv.ID, false)
	if !got.Environments[0].AlreadyDeployed ||
		!got.Environments[0].Deployable ||
		!got.Environments[1].Deployable ||
		got.Environments[1].AlreadyDeployed {
		t.Fatalf("after dev stage states: %+v", got.Environments)
	}

	// Succeeding in test advances target to prod (approval required).
	seedDeployment(t, lt.f.h.repo, v1.ID, lt.testEnv.ID, "succeeded")
	lt.assertTarget(t, v1.ID, &lt.prod.ID, true)

	// Succeeding in prod leaves default_environment_id null.
	seedDeployment(t, lt.f.h.repo, v1.ID, lt.prod.ID, "succeeded")
	got = lt.assertTarget(t, v1.ID, nil, false)
	for _, env := range got.Environments {
		if !env.AlreadyDeployed || !env.Deployable {
			t.Fatalf(
				"expected all stages already deployed: %+v",
				got.Environments,
			)
		}
	}

	// A fresh second release starts back at dev.
	lt.assertTarget(t, v2.ID, &lt.dev.ID, false)

	lt.assertForcedStageTarget(t)
	lt.assertOperationErrors(t, v2.ID)
	lt.assertFreeFloatingTargets(t)
	lt.assertViewerAuthorization(t, v2.ID)
}

func TestLifecycleDeploymentTargetArgoAPIWebE2E(t *testing.T) {
	f, stages, release := argoPromotionFixture(t)
	_ = argocdtest.Revision

	readArgoTargets := func(query string) handler.ReleaseDeploymentTargets {
		t.Helper()
		var out handler.ReleaseDeploymentTargets
		decodeLifecycleTest(
			t,
			f.api(
				t,
				http.MethodGet,
				fmt.Sprintf(
					"%s/releases/%d/deployment-targets%s",
					f.base(),
					release.ID,
					query,
				),
				nil,
				http.StatusOK,
			),
			&out,
		)
		return out
	}

	got := readArgoTargets("")
	if got.Operation != "argocd" ||
		got.DefaultEnvironmentID == nil ||
		*got.DefaultEnvironmentID != stages[0].environment.ID {
		t.Fatalf(
			"initial argo target = %+v, want dev %d",
			got,
			stages[0].environment.ID,
		)
	}
	if len(got.Environments) != 3 ||
		!got.Environments[2].RequiresApproval ||
		got.Environments[2].Deployable {
		t.Fatalf(
			"blocked prod argo stage lost requires_approval: %+v",
			got.Environments,
		)
	}
	scriptOverride := readArgoTargets("?operation=script")
	if scriptOverride.Operation != "script" ||
		scriptOverride.DefaultEnvironmentID == nil ||
		*scriptOverride.DefaultEnvironmentID != stages[0].environment.ID {
		t.Fatalf("script override = %+v", scriptOverride)
	}

	// Web ArgoCD deploy page auto-selects stage 1 (dev).
	page := string(
		f.web(
			t,
			http.MethodGet,
			fmt.Sprintf(
				"/projects/%d/deploy?operation=argocd&release_id=%d",
				f.project.ID,
				release.ID,
			),
			nil,
			http.StatusOK,
		),
	)
	wantAttr := fmt.Sprintf(
		`data-environment-id="%d"`,
		stages[0].environment.ID,
	)
	if !strings.Contains(page, wantAttr) {
		t.Fatalf("ArgoCD deploy page did not preselect stage 1 (%s)", wantAttr)
	}
}

func createNamedEnv(t *testing.T, f *artifactE2E, name string) db.Environment {
	t.Helper()
	var env db.Environment
	decodeLifecycleTest(
		t,
		f.api(
			t,
			http.MethodPost,
			"/api/v1/environments",
			map[string]string{"name": name},
			http.StatusCreated,
		),
		&env,
	)
	return env
}
