//go:build e2e

package api_test

import (
	"fmt"
	"strings"
	"testing"

	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

type argoPromotionStage struct {
	environment db.Environment
	upstream    *argocdtest.Fixture
	settings    repository.ArgoPackageSettings
}

func argoPromotionFixture(
	t *testing.T,
) (*artifactE2E, []argoPromotionStage, db.Release) {
	t.Helper()
	t.Setenv("DURPDEPLOY_URL", "https://durpdeploy.example")
	f := newArtifactE2E(t)
	f.changePackage("file:" + argoWorkloadZIP(t, "promotion-test-value"))
	f.api(t, "PUT", f.base()+"/package-repository", map[string]string{
		"url_template": f.upstream + "/{version}.zip",
		"auth_type":    "bearer", "credential": "artifact-secret",
	}, 200)
	var lifecycle struct {
		ID int64 `json:"id"`
	}
	decodeLifecycleTest(t, f.api(t, "POST", "/api/v1/lifecycles",
		map[string]string{"name": "ArgoCD promotion"}, 201), &lifecycle)
	f.api(t, "PUT", f.base(), map[string]any{
		"name": f.project.Name, "lifecycle_id": lifecycle.ID,
	}, 200)
	stages := make([]argoPromotionStage, 0, 3)
	for _, name := range []string{"dev", "tst", "prod"} {
		var created struct {
			ID int64 `json:"id"`
		}
		decodeLifecycleTest(t, f.api(t, "POST", "/api/v1/environments",
			map[string]string{"name": name}, 201), &created)
		env := db.Environment{ID: created.ID, Name: name}
		f.api(
			t,
			"POST",
			fmt.Sprintf("/api/v1/lifecycles/%d/stages", lifecycle.ID),
			map[string]any{
				"environment_id":    env.ID,
				"requires_approval": name == "prod",
			},
			201,
		)
		upstream := argocdtest.NewManaged(t)
		instance, credential := registerTestArgoInstance(
			t, f, upstream.Config, name+" ArgoCD",
		)
		grant := grantTestArgoInstance(
			t,
			f,
			instance,
			credential,
			f.project.ID,
			env.ID,
			testArgoInstanceIdentity(upstream.Config, "application-"+name),
		)
		input := repository.ArgoPackageInput{
			GrantID: grant.ID, EnvironmentID: env.ID, ManifestPath: "manifests",
		}
		var settings repository.ArgoPackageSettings
		decodeLifecycleTest(
			t,
			f.api(t, "PUT", f.base()+"/argocd/application", input, 200),
			&settings,
		)
		stages = append(stages, argoPromotionStage{env, upstream, settings})
	}
	return f, stages, verificationRelease(t, f, "1.2.3")
}

func prepareArgoPromotion(
	t *testing.T,
	f *artifactE2E,
	releaseID, environmentID int64,
) repository.ArgoPackagePlan {
	t.Helper()
	var plan repository.ArgoPackagePlan
	decodeLifecycleTest(t, f.api(
		t,
		"POST",
		f.base()+"/argocd/application-plan",
		map[string]int64{
			"release_id":     releaseID,
			"environment_id": environmentID,
		},
		200,
	), &plan)
	return plan
}

func TestArgoEnvironmentPromotionAPIWebE2E(t *testing.T) {
	f, stages, release := argoPromotionFixture(t)
	f.api(t, "GET", f.base()+"/argocd/connection", nil, 409)
	f.api(t, "POST", f.base()+"/argocd/application-plan",
		map[string]int64{"release_id": release.ID}, 409)

	dev := prepareArgoPromotion(t, f, release.ID, stages[0].environment.ID)
	prod := prepareArgoPromotion(t, f, release.ID, stages[2].environment.ID)
	_, err := f.h.repo.Queries.CreateDeployment(
		t.Context(),
		db.CreateDeploymentParams{
			ReleaseID: release.ID, EnvironmentID: stages[1].environment.ID, Status: "succeeded",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	wrongEnvironment := argoPackageInput(dev)
	wrongEnvironment.EnvironmentID = stages[1].environment.ID
	f.api(t, "POST", f.base()+"/argocd/sync", wrongEnvironment, 409)
	blocked := f.api(
		t,
		"POST",
		f.base()+"/argocd/sync",
		argoPackageInput(prod),
		409,
	)
	if !strings.Contains(string(blocked), "tst") ||
		stages[2].upstream.Posts() != 0 {
		t.Fatal("a script deployment must not unlock the prod ArgoCD target")
	}

	chooser := fmt.Sprintf(
		"/projects/%d/argocd/sync?release_id=%d",
		f.project.ID,
		release.ID,
	)
	page := f.web(t, "GET", chooser, nil, 200)
	if !strings.Contains(page, "Select dev") ||
		strings.Contains(page, "Select prod") {
		t.Fatal("initial environment chooser exposed a blocked stage")
	}
	for _, stage := range stages {
		deployArgoPromotionStage(t, f, release.ID, dev.PackageSHA256, stage)
	}
	checkArgoPromotionSourceIsolation(t, f, stages)
	f.changePackage("file:" + argoWorkloadZIP(t, "new-promotion-test-value"))
	f.api(
		t,
		"POST",
		fmt.Sprintf("%s/releases/%d/refresh", f.base(), release.ID),
		nil,
		200,
	)
	refreshed := prepareArgoPromotion(
		t,
		f,
		release.ID,
		stages[2].environment.ID,
	)
	if refreshed.PackageSHA256 == dev.PackageSHA256 {
		t.Fatal("refresh did not resolve different package bytes")
	}
	f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(refreshed), 409)
	checkArgoProjectTargetOutsideLifecycle(t, f, stages[2].environment)
}

func checkArgoProjectTargetOutsideLifecycle(
	t *testing.T,
	f *artifactE2E,
	prod db.Environment,
) {
	t.Helper()
	var project struct {
		LifecycleID int64 `json:"lifecycle_id"`
	}
	decodeLifecycleTest(t, f.api(t, "GET", f.base(), nil, 200), &project)
	path := fmt.Sprintf("/api/v1/lifecycles/%d", project.LifecycleID)
	var lifecycle struct{ Stages []db.LifecycleStage }
	decodeLifecycleTest(
		t, f.api(t, "GET", path, nil, 200), &lifecycle,
	)
	if len(lifecycle.Stages) != 3 ||
		lifecycle.Stages[2].EnvironmentID != prod.ID {
		t.Fatal("production stage missing from fixture")
	}
	f.api(t, "POST", fmt.Sprintf("%s/stages/%d/delete",
		path, lifecycle.Stages[2].ID), nil, 204)
	f.api(t, "GET", fmt.Sprintf("%s/argocd/application?environment_id=%d",
		f.base(), prod.ID), nil, 200)

	page := f.web(t, "GET", fmt.Sprintf("/projects/%d", f.project.ID), nil, 200)
	row := projectPanelEnvironmentRow(t, page, prod.Name)
	namespace := dashboardElements(row, "data-project-argocd-namespace", "")
	if len(namespace) != 1 ||
		dashboardText(namespace[0]) != "application-prod" ||
		!strings.Contains(dashboardText(row), "Outside lifecycle") ||
		len(dashboardElements(row, "class", "badge-success")) != 1 {
		t.Fatal("removed lifecycle stage lost its configured target or status")
	}
	var detail struct {
		Availability repository.ProjectReleaseAvailability `json:"release_availability"`
	}
	decodeLifecycleTest(t, f.api(t, "GET", f.base(), nil, 200), &detail)
	var apiProd *repository.EnvironmentReleaseAvailability
	for i := range detail.Availability.Environments {
		if detail.Availability.Environments[i].EnvironmentID == prod.ID {
			apiProd = &detail.Availability.Environments[i]
			break
		}
	}
	if apiProd == nil || apiProd.LastDeployment == nil ||
		apiProd.LastDeployment.Status != "succeeded" ||
		apiProd.UpdateAvailable || apiProd.ReadyToDeploy {
		t.Fatalf(
			"project API omitted or misclassified out-of-lifecycle ArgoCD target: %+v",
			apiProd,
		)
	}
}

func deployArgoPromotionStage(
	t *testing.T,
	f *artifactE2E,
	releaseID int64,
	packageSHA256 string,
	stage argoPromotionStage,
) {
	t.Helper()
	plan := prepareArgoPromotion(t, f, releaseID, stage.environment.ID)
	if plan.PackageSHA256 != packageSHA256 ||
		plan.Destination.Namespace != "application-"+stage.environment.Name {
		t.Fatalf(
			"incorrect release or destination for %s",
			stage.environment.Name,
		)
	}
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", argoPackageInput(plan), 201),
		&deployment,
	)
	if stage.environment.Name == "prod" {
		if deployment.Status != "pending_approval" ||
			stage.upstream.Posts() != 0 {
			t.Fatal("prod did not wait for approval")
		}
		f.api(
			t,
			"POST",
			fmt.Sprintf("/api/v1/deployments/%d/approve", deployment.ID),
			nil,
			200,
		)
	}
	settleArgoPackage(t, f, deployment, "succeeded")
	checkArgoPromotionOverviewStatus(t, f, stage.environment.ID)
	detail := f.web(
		t,
		"GET",
		fmt.Sprintf("/deployments/%d", deployment.ID),
		nil,
		200,
	)
	fallback := dashboardElements(
		dashboardDocument(t, detail),
		"id",
		"argocd-operation",
	)
	targetLink := fmt.Sprintf("/projects/%d/argocd?environment_id=%d",
		f.project.ID, stage.environment.ID)
	if len(fallback) != 1 ||
		len(dashboardElements(fallback[0], "href", targetLink)) != 1 {
		t.Fatal(
			"deployment loading link does not point to its ArgoCD environment",
		)
	}
	repositoryWrites, applicationWrites := stage.upstream.ManagedWrites()
	if repositoryWrites != 1 || applicationWrites != 1 ||
		stage.upstream.Posts() != 1 {
		t.Fatalf("unexpected writes for %s: repo=%d app=%d",
			stage.environment.Name, repositoryWrites, applicationWrites)
	}
	if deployment.EnvironmentID != stage.environment.ID ||
		deployment.ReleaseID != releaseID {
		t.Fatalf("deployment escaped its release or stage: %+v", deployment)
	}
}

func checkArgoPromotionOverviewStatus(
	t *testing.T, f *artifactE2E, environmentID int64,
) {
	t.Helper()
	var dashboard repository.ArgoDashboard
	path := fmt.Sprintf("/argocd?environment_id=%d", environmentID)
	decodeLifecycleTest(t,
		f.api(t, "GET", f.base()+path, nil, 200), &dashboard,
	)
	if dashboard.Application == nil ||
		dashboard.Application.Health != "Healthy" ||
		dashboard.Application.Sync != "Synced" {
		t.Fatal("ArgoCD API did not report a healthy synchronized Application")
	}
	fragment := f.web(t, "GET",
		fmt.Sprintf("/projects/%d%s&summary=1", f.project.ID, path), nil, 200,
	)
	doc := dashboardDocument(t, fragment)
	health := dashboardElements(doc, "data-argo-health", "Healthy")
	sync := dashboardElements(doc, "data-argo-sync", "Synced")
	if len(health) != 1 || len(sync) != 1 ||
		dashboardText(
			health[0],
		) != "Healthy" || dashboardText(sync[0]) != "Up to date" {
		t.Fatal("environment summary did not match the selected ArgoCD target")
	}
}

func checkArgoPromotionSourceIsolation(
	t *testing.T,
	f *artifactE2E,
	stages []argoPromotionStage,
) {
	t.Helper()
	var sources []db.ArgocdPackageSource
	for _, stage := range stages {
		source, err := f.h.repo.Queries.GetArgoPackageSourceForEnvironment(
			t.Context(),
			db.GetArgoPackageSourceForEnvironmentParams{
				ProjectID: f.project.ID, EnvironmentID: stage.environment.ID,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if source.SourceUrl != stage.settings.SourceURL {
			t.Fatal(
				"configuration and deployment selected different chart sources",
			)
		}
		sources = append(sources, source)
	}
	password, err := f.h.repo.ArgoSourcePassword(sources[0])
	if err != nil {
		t.Fatal(err)
	}
	argoSourceRequest(t, f, sources[0], "/index.yaml", password, 200)
	argoSourceRequest(t, f, sources[1], "/index.yaml", password, 401)
	argoSourceRequest(t, f, sources[2], "/index.yaml", password, 401)
}
