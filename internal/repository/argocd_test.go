package repository

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/secret"
)

func TestArgoConnectionsAcrossDatabases(t *testing.T) {
	forEachDeploymentCreationEngine(t, testArgoConnections)
}

func testArgoConnections(t *testing.T, name string) {
	repo, _ := openDeploymentCreationEngine(
		t,
		newDeploymentCreationEngine(t, name),
	)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)
	fixture := argocdtest.New(t)
	connection, err := repo.SaveArgoConnection(
		t.Context(),
		1,
		0,
		1,
		fixture.Config,
	)
	if err != nil {
		t.Fatal(err)
	}
	if connection.Application.Namespace != "argocd" ||
		connection.Application.Destination.Namespace != "application-dev" {
		t.Fatal("connection did not derive the Application destination")
	}
	encoded, _ := json.Marshal(connection)
	if strings.Contains(string(encoded), argocdtest.Token) {
		t.Fatal("public connection contains a credential")
	}
	row, err := repo.Queries.GetArgoConnection(t.Context(), 1)
	if err != nil ||
		strings.Contains(row.ConfigCiphertext, argocdtest.Token) {
		t.Fatal("configuration is not encrypted")
	}
	config := fixture.Config
	config.Token = ""
	updated, err := repo.SaveArgoConnection(
		t.Context(),
		1,
		connection.Revision,
		1,
		config,
	)
	if err != nil || updated.Revision != 2 {
		t.Fatal("blank credential did not remain with the same endpoint")
	}
	if _, err := repo.SaveArgoConnection(t.Context(), 1, connection.Revision, 1, fixture.Config); !errors.Is(
		err,
		argocd.ErrChanged,
	) {
		t.Fatal("stale update overwrote the connection")
	}
	config.CA = ""
	if _, err := repo.SaveArgoConnection(t.Context(), 1, updated.Revision, 1, config); !errors.Is(
		err,
		argocd.ErrInvalid,
	) {
		t.Fatal("blank credential followed changed trust")
	}
	fixture.Edit(func(app map[string]any) {
		app["spec"].(map[string]any)["destination"].(map[string]any)["namespace"] = "other"
	})
	if _, err := repo.ReadArgoApplication(t.Context(), 1, false); !errors.Is(
		err,
		argocd.ErrChanged,
	) {
		t.Fatal("accepted a changed destination without confirmation")
	}
	if err := repo.RemoveArgoConnection(t.Context(), 1, updated.Revision); err != nil {
		t.Fatal(err)
	}
	if fixture.Posts() != 0 {
		t.Fatal("connection management synchronized workloads")
	}
}

func TestArgoConnectionInvalidationAcrossDatabases(t *testing.T) {
	forEachDeploymentCreationEngine(t, testArgoConnectionInvalidation)
}

func testArgoConnectionInvalidation(t *testing.T, name string) {
	repo, _ := openDeploymentCreationEngine(
		t,
		newDeploymentCreationEngine(t, name),
	)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)
	fixture := argocdtest.New(t)
	if _, err := repo.SaveArgoConnection(t.Context(), 1, 0, 1, fixture.Config); err != nil {
		t.Fatal(err)
	}
	release, err := repo.Queries.CreateRelease(
		t.Context(),
		db.CreateReleaseParams{
			ProjectID: 1,
			Version:   "invalidation",
			StepsJson: "[]",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	oldPlan, err := repo.ArgoSyncPlan(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.RemoveArgoConnection(t.Context(), 1, oldPlan.ConnectionRevision); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.SaveArgoConnection(t.Context(), 1, 0, 1, fixture.Config); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateArgoSync(t.Context(), 1, ArgoSyncInput{
		ReleaseID: release.ID, EnvironmentID: 1, ActorID: 1,
		ConnectionRevision: oldPlan.ConnectionRevision,
		Fingerprint:        oldPlan.Fingerprint, Revisions: oldPlan.Snapshot.Revisions,
	}, IdempotencyRequest{}); !errors.Is(err, argocd.ErrChanged) {
		t.Fatal(
			"recreated connection accepted a previous incarnation's plan",
		)
	}
	other, err := repo.Queries.CreateEnvironment(
		t.Context(),
		db.CreateEnvironmentParams{Name: "temporary-binding"},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"credential", "binding", "unlink"} {
		testArgoReadyInvalidation(t, repo, fixture, release, other.ID, change)
	}
	if fixture.Posts() != 0 {
		t.Fatal("connection changes submitted a sync")
	}
}

func testArgoReadyInvalidation(
	t *testing.T,
	repo *Repository,
	fixture *argocdtest.Fixture,
	release db.Release,
	otherID int64,
	change string,
) {
	t.Helper()
	plan, err := repo.ArgoSyncPlan(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	result, err := repo.CreateArgoSync(t.Context(), 1, ArgoSyncInput{
		ReleaseID: release.ID, EnvironmentID: 1, ActorID: 1,
		ConnectionRevision: plan.ConnectionRevision,
		Fingerprint:        plan.Fingerprint, Revisions: plan.Snapshot.Revisions,
	}, IdempotencyRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := changeArgoTestConnection(t, repo, fixture, plan, otherID, change); err != nil {
		t.Fatal(err)
	}
	request, err := repo.Queries.GetArgoSyncRequest(
		t.Context(),
		result.Deployment.ID,
	)
	if err != nil || request.State != "ready" {
		t.Fatal("invalidation bypassed worker completion")
	}
	client, _, err := repo.ArgoSyncClient(
		t.Context(),
		result.Deployment,
		request,
	)
	if change == "credential" {
		if err != nil || request.ConfigKey == "" {
			t.Fatal("credential edit invalidated an unchanged binding")
		}
		client.Close()
	} else if !errors.Is(err, argocd.ErrChanged) || request.ConfigKey != "" {
		t.Fatal("restored connection revived an invalidated request")
	}
}

func changeArgoTestConnection(
	t *testing.T,
	repo *Repository,
	fixture *argocdtest.Fixture,
	plan ArgoSyncPlan,
	otherID int64,
	change string,
) error {
	t.Helper()
	config := fixture.Config
	config.Token = ""
	var err error
	switch change {
	case "credential":
		_, err = repo.SaveArgoConnection(
			t.Context(),
			1,
			plan.ConnectionRevision,
			1,
			config,
		)
	case "binding":
		if err = repo.RemoveArgoConnection(t.Context(), 1, plan.ConnectionRevision, 1); err != nil {
			return err
		}
		if _, err = repo.SaveArgoConnection(t.Context(), 1, 0, otherID, fixture.Config); err != nil {
			return err
		}
		if err = repo.RemoveArgoConnection(t.Context(), 1, 1, otherID); err != nil {
			return err
		}
		_, err = repo.SaveArgoConnection(t.Context(), 1, 0, 1, fixture.Config)
	case "unlink":
		err = repo.RemoveArgoConnection(
			t.Context(),
			1,
			plan.ConnectionRevision,
		)
		if err == nil {
			_, err = repo.SaveArgoConnection(
				t.Context(),
				1,
				0,
				1,
				fixture.Config,
			)
		}
	}
	return err
}

func TestArgoSyncAdmissionAcrossDatabases(t *testing.T) {
	forEachDeploymentCreationEngine(t, testArgoSyncAdmission)
}

func testArgoSyncAdmission(t *testing.T, name string) {
	repo, _ := openDeploymentCreationEngine(
		t,
		newDeploymentCreationEngine(t, name),
	)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)
	fixture := argocdtest.New(t)
	if _, err := repo.SaveArgoConnection(t.Context(), 1, 0, 1, fixture.Config); err != nil {
		t.Fatal(err)
	}
	release, err := repo.Queries.CreateRelease(
		t.Context(),
		db.CreateReleaseParams{
			ProjectID: 1,
			Version:   "argo-1",
			StepsJson: `[{"name":"do-not-run","script_body":"exit 97"}]`,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := repo.ArgoSyncPlan(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	input := ArgoSyncInput{
		ReleaseID:          release.ID,
		EnvironmentID:      1,
		ActorID:            1,
		ConnectionRevision: plan.ConnectionRevision,
		Fingerprint:        plan.Fingerprint,
		Revisions:          plan.Snapshot.Revisions,
	}
	result, err := repo.CreateArgoSync(
		t.Context(),
		1,
		input,
		IdempotencyRequest{},
	)
	if err != nil {
		t.Fatal(err)
	}
	if result.Deployment.Operation != ArgoSyncOperation {
		t.Fatal("deployment lost its operation")
	}
	assertArgoHistoryLabels(t, repo, release, result.Deployment.ID)
	source, err := repo.Queries.GetDeploymentStepSource(
		t.Context(),
		result.Deployment.ID,
	)
	if err != nil || source.StepsJson != "[]" {
		t.Fatal("ArgoCD deployment captured executable release steps")
	}
	request, err := repo.Queries.GetArgoSyncRequest(
		t.Context(),
		result.Deployment.ID,
	)
	if err != nil || request.State != "ready" ||
		strings.Contains(request.ConfigCiphertext, argocdtest.Token) {
		t.Fatal("sync admission lost its encrypted immutable inputs")
	}
	if _, err := repo.CreateDeploymentFromDeployment(t.Context(), db.CreateDeploymentParams{ReleaseID: release.ID, EnvironmentID: 1, Status: "pending"}, result.Deployment.ID); !errors.Is(
		err,
		ErrArgoOperation,
	) {
		t.Fatal("generic retry accepted an ArgoCD sync")
	}
	input.Revisions = []string{strings.Repeat("c", 40)}
	if _, err := repo.CreateArgoSync(t.Context(), 1, input, IdempotencyRequest{}); !errors.Is(
		err,
		argocd.ErrChanged,
	) {
		t.Fatal("accepted an unconfirmed source revision")
	}
	if fixture.Posts() != 0 {
		t.Fatal("admission wrote to ArgoCD before runner execution")
	}
	assertArgoSubmissionClaim(t, repo, fixture, plan, input, result.Deployment)
}

func assertArgoHistoryLabels(
	t *testing.T, repo *Repository, release db.Release, deploymentID int64,
) {
	t.Helper()
	latest, err := repo.Queries.GetLatestArgoSyncForRelease(
		t.Context(),
		db.GetLatestArgoSyncForReleaseParams{
			ProjectID: 1,
			ReleaseID: release.ID,
		},
	)
	if err != nil || latest.ID != deploymentID {
		t.Fatal("release history did not select its latest Application sync")
	}
	_, err = repo.Queries.GetLatestArgoSyncForRelease(
		t.Context(),
		db.GetLatestArgoSyncForReleaseParams{
			ProjectID: 2,
			ReleaseID: release.ID,
		},
	)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("release history crossed the project boundary")
	}
	dashboard, err := repo.ArgoDashboard(t.Context(), 1)
	if err != nil || len(dashboard.History) != 1 ||
		dashboard.History[0].ReleaseVersion != release.Version ||
		dashboard.History[0].EnvironmentName == "" {
		t.Fatal("Application history lost its release or environment label")
	}
}

func assertArgoSubmissionClaim(
	t *testing.T,
	repo *Repository,
	fixture *argocdtest.Fixture,
	plan ArgoSyncPlan,
	input ArgoSyncInput,
	deployment db.Deployment,
) {
	t.Helper()
	other, err := repo.Queries.CreateEnvironment(
		t.Context(),
		db.CreateEnvironmentParams{Name: "another-environment"},
	)
	if err != nil {
		t.Fatal(err)
	}
	input.EnvironmentID = other.ID
	input.Revisions = plan.Snapshot.Revisions
	if _, err := repo.CreateArgoSync(t.Context(), 1, input, IdempotencyRequest{}); !errors.Is(
		err,
		ErrArgoEnvironment,
	) {
		t.Fatal(
			"another environment bypassed the fixed destination binding",
		)
	}
	started, err := repo.StartLocalDeployment(
		t.Context(),
		deployment.ID,
	)
	if err != nil || !started {
		t.Fatalf("start sync: %v", err)
	}
	if claimed, err := repo.ClaimArgoSyncSubmission(t.Context(), deployment.ID); err != nil ||
		!claimed {
		t.Fatalf("mark submission: %v", err)
	}
	if claimed, err := repo.ClaimArgoSyncSubmission(t.Context(), deployment.ID); err != nil ||
		claimed {
		t.Fatalf("duplicate submission claim: %v", err)
	}
	if changed, err := repo.Queries.UpdateArgoSyncObservation(t.Context(), db.UpdateArgoSyncObservationParams{
		DeploymentID: deployment.ID, State: "ready", Phase: "Unavailable", ExpectedState: "ready",
	}); err != nil ||
		changed != 0 {
		t.Fatalf("stale observer cleared submission: %v", err)
	}
	if _, err := repo.SaveArgoConnection(t.Context(), 1, plan.ConnectionRevision, other.ID, fixture.Config); !errors.Is(
		err,
		argocd.ErrChanged,
	) {
		t.Fatal("an unsettled destination changed its approval environment")
	}
	// Only one observer can claim terminal verification for this request.
	for _, expected := range []int64{1, 0} {
		changed, err := repo.Queries.UpdateArgoSyncObservation(
			t.Context(),
			db.UpdateArgoSyncObservationParams{
				DeploymentID: deployment.ID, State: "finished", Phase: "Succeeded", LastCheckedAt: 100,
			},
		)
		if err != nil || changed != expected {
			t.Fatalf(
				"terminal observation claim = %d, want %d: %v",
				changed,
				expected,
				err,
			)
		}
	}
}

func TestArgoDestinationConflict(t *testing.T) {
	const (
		inCluster      = "https://kubernetes.default.svc"
		inClusterLocal = "https://kubernetes.default.svc.cluster.local"
		dmzCluster     = "https://dmz.k8s.example:6443"
		coreCluster    = "https://core.k8s.example:6443"
	)
	for _, tc := range []struct {
		name             string
		candidate        argocd.Destination
		peer             argocd.Destination
		candidateServers []string
		peerServers      []string
		sameController   bool
		want             bool
	}{
		{
			name: "different namespaces",
			candidate: argocd.Destination{
				Server: inCluster, Namespace: "authentik",
			},
			peer: argocd.Destination{
				Server: inCluster, Namespace: "authentik-outpost",
			},
			sameController: true,
			want:           false,
		},
		{
			name:      "empty namespace",
			candidate: argocd.Destination{Server: inCluster},
			peer: argocd.Destination{
				Server: inCluster, Namespace: "authentik",
			},
			sameController: true,
			want:           false,
		},
		{
			name: "same controller in-cluster and remote cluster",
			candidate: argocd.Destination{
				Server: inCluster, Namespace: "authentik",
			},
			peer: argocd.Destination{
				Server: dmzCluster, Namespace: "authentik",
			},
			sameController: true,
			want:           false,
		},
		{
			name: "different controllers in-cluster and remote cluster",
			candidate: argocd.Destination{
				Server: inCluster, Namespace: "authentik",
			},
			peer: argocd.Destination{
				Server: dmzCluster, Namespace: "authentik",
			},
			sameController: false,
			want:           false,
		},
		{
			name: "same controller both in-cluster",
			candidate: argocd.Destination{
				Server: inCluster, Namespace: "authentik",
			},
			peer: argocd.Destination{
				Server: inCluster + ":443/", Namespace: "authentik",
			},
			sameController: true,
			want:           true,
		},
		{
			name: "same controller in-cluster cluster.local alias",
			candidate: argocd.Destination{
				Server: inCluster, Namespace: "authentik",
			},
			peer: argocd.Destination{
				Server: inClusterLocal, Namespace: "authentik",
			},
			sameController: true,
			want:           true,
		},
		{
			name: "different controllers both in-cluster",
			candidate: argocd.Destination{
				Server: inCluster, Namespace: "authentik",
			},
			peer: argocd.Destination{
				Server: inCluster, Namespace: "authentik",
			},
			sameController: false,
			want:           false,
		},
		{
			name: "same external server different spelling",
			candidate: argocd.Destination{
				Server: "https://k8s.example", Namespace: "authentik",
			},
			peer: argocd.Destination{
				Server: "https://K8S.example:443/", Namespace: "authentik",
			},
			sameController: false,
			want:           true,
		},
		{
			name: "different external servers",
			candidate: argocd.Destination{
				Server: coreCluster, Namespace: "authentik",
			},
			peer: argocd.Destination{
				Server: dmzCluster, Namespace: "authentik",
			},
			sameController: true,
			want:           false,
		},
		{
			name: "same controller distinct cluster names",
			candidate: argocd.Destination{
				Name: "in-cluster", Namespace: "authentik",
			},
			peer: argocd.Destination{
				Name: "dmz", Namespace: "authentik",
			},
			sameController: true,
			want:           false,
		},
		{
			name: "same controller distinct cluster names with active recorded server",
			candidate: argocd.Destination{
				Name: "in-cluster", Namespace: "authentik",
			},
			peer: argocd.Destination{
				Name: "dmz", Namespace: "authentik",
			},
			peerServers:    []string{dmzCluster},
			sameController: true,
			want:           false,
		},
		{
			name: "same controller identical cluster name",
			candidate: argocd.Destination{
				Name: "dmz", Namespace: "authentik",
			},
			peer: argocd.Destination{
				Name: "dmz", Namespace: "authentik",
			},
			sameController: true,
			want:           true,
		},
		{
			name: "same controller unresolved name and server",
			candidate: argocd.Destination{
				Server: inCluster, Namespace: "authentik",
			},
			peer: argocd.Destination{
				Name: "in-cluster", Namespace: "authentik",
			},
			sameController: true,
			want:           true,
		},
		{
			name: "same controller server candidate and named peer with recorded server",
			candidate: argocd.Destination{
				Server: dmzCluster, Namespace: "authentik",
			},
			peer: argocd.Destination{
				Name: "dmz", Namespace: "authentik",
			},
			peerServers:    []string{dmzCluster},
			sameController: true,
			want:           true,
		},
		{
			name: "different controllers unresolved named candidate against recorded server",
			candidate: argocd.Destination{
				Name: "dmz-alias", Namespace: "authentik",
			},
			peer: argocd.Destination{
				Name: "dmz", Namespace: "authentik",
			},
			peerServers:    []string{dmzCluster},
			sameController: false,
			want:           true,
		},
		{
			name: "different controllers unresolved named candidate against server",
			candidate: argocd.Destination{
				Name: "registered", Namespace: "authentik",
			},
			peer: argocd.Destination{
				Server: coreCluster, Namespace: "authentik",
			},
			sameController: false,
			want:           true,
		},
		{
			name: "different controllers server candidate against unresolved peer without recorded server",
			candidate: argocd.Destination{
				Server: coreCluster, Namespace: "authentik",
			},
			peer: argocd.Destination{
				Name: "dmz", Namespace: "authentik",
			},
			sameController: false,
			want:           true,
		},
		{
			name: "different controllers matching server candidate against active recorded server",
			candidate: argocd.Destination{
				Server: dmzCluster + "/", Namespace: "authentik",
			},
			peer: argocd.Destination{
				Name: "dmz", Namespace: "authentik",
			},
			peerServers:    []string{dmzCluster},
			sameController: false,
			want:           true,
		},
		{
			name: "different controllers distinct server candidate against active recorded server",
			candidate: argocd.Destination{
				Server: coreCluster, Namespace: "authentik",
			},
			peer: argocd.Destination{
				Name: "dmz", Namespace: "authentik",
			},
			peerServers:    []string{dmzCluster},
			sameController: false,
			want:           false,
		},
		{
			name: "different controllers in-cluster candidate against active in-cluster recorded server",
			candidate: argocd.Destination{
				Server: inCluster, Namespace: "authentik",
			},
			peer: argocd.Destination{
				Name: "in-cluster", Namespace: "authentik",
			},
			peerServers:    []string{inCluster},
			sameController: false,
			want:           false,
		},
		{
			name: "different controllers active named candidate against distinct server peer",
			candidate: argocd.Destination{
				Name: "dmz", Namespace: "authentik",
			},
			peer: argocd.Destination{
				Server: coreCluster, Namespace: "authentik",
			},
			candidateServers: []string{dmzCluster},
			sameController:   false,
			want:             false,
		},
		{
			name: "different controllers active named candidate against matching server peer",
			candidate: argocd.Destination{
				Name: "dmz", Namespace: "authentik",
			},
			peer: argocd.Destination{
				Server: dmzCluster + "/", Namespace: "authentik",
			},
			candidateServers: []string{dmzCluster},
			sameController:   false,
			want:             true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := argoDestinationConflict(
				tc.candidate,
				tc.peer,
				tc.candidateServers,
				tc.peerServers,
				tc.sameController,
			); got != tc.want {
				t.Fatalf(
					"argoDestinationConflict(%+v, %+v, %v, %v, %v) = %v, want %v",
					tc.candidate,
					tc.peer,
					tc.candidateServers,
					tc.peerServers,
					tc.sameController,
					got,
					tc.want,
				)
			}
			if got := argoDestinationConflict(
				tc.peer,
				tc.candidate,
				tc.peerServers,
				tc.candidateServers,
				tc.sameController,
			); got != tc.want {
				t.Fatalf(
					"symmetric argoDestinationConflict(%+v, %+v, %v, %v, %v) = %v, want %v",
					tc.peer,
					tc.candidate,
					tc.peerServers,
					tc.candidateServers,
					tc.sameController,
					got,
					tc.want,
				)
			}
		})
	}
}

func TestArgoDefinitionRecordedServers(t *testing.T) {
	const (
		first  = "https://dmz.k8s.example:6443"
		second = "https://other.k8s.example:6443"
	)
	got := argoDefinitionRecordedServers(argocd.ManagedDefinition{
		NamespaceServer: first,
		AppProject:      &argocd.ManagedAppProject{Server: first},
		AppProjectUpdate: &argocd.ManagedAppProjectUpdate{
			Server: second,
		},
	})
	if len(got) != 2 || got[0] != first || got[1] != second {
		t.Fatalf("argoDefinitionRecordedServers() = %v, want [%s %s]",
			got, first, second)
	}
}
