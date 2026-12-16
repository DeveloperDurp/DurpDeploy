//go:build e2e

package api_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/handler"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/server"
	"github.com/robfig/cron/v3"
	"github.com/stretchr/testify/require"
)

type blockedGateNotifier struct{ release chan struct{} }

func (n blockedGateNotifier) Name() string { return "blocked-gate" }

func (n blockedGateNotifier) Notify(
	ctx context.Context,
	event events.Event,
) (bool, error) {
	if event.Type == events.ArtifactAwaitingApproval {
		select {
		case <-n.release:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return true, nil
}

func TestArtifactGateDelayedNotificationE2E(t *testing.T) {
	// Given: the previous run remains inside a synchronous gate notification.
	release := make(chan struct{})
	f, deployment, gate := newGateDeployment(t, blockedGateNotifier{release})
	defer close(release)
	// When: approval starts a new continuation before it returns.
	f.api(
		t,
		"POST",
		gateAPIPath(deployment.ID)+"/0/approve",
		map[string]any{"revision": gate.Revision, "sha256": gate.SHA256},
		200,
	)
	// Then: the continuation applies its own read-only approved context.
	f.completion(t, deployment.ID, events.DeploymentSucceeded)
}

func TestArtifactGateRestartConcurrentApprovalE2E(t *testing.T) {
	// Given: a persisted gate, with server, runner and DB connection restarted.
	f, deployment, gate := newGateDeployment(t)
	release, err := f.h.repo.Queries.GetRelease(
		t.Context(),
		deployment.ReleaseID,
	)
	if err != nil {
		t.Fatal(err)
	}
	queued := verificationDeploy(t, f, release)
	if queued.Status != "queued" {
		t.Fatalf("waiting gate did not queue later work: %+v", queued)
	}
	var filename string
	if err := f.h.repo.DB.QueryRow("SELECT file FROM pragma_database_list WHERE name = 'main'").
		Scan(&filename); err != nil {
		t.Fatal(err)
	}
	f.server.Close()
	f.h.runner.KillAll()
	if err := f.h.repo.DB.Close(); err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open(
		"sqlite",
		filename+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)",
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	repo := repository.New(conn)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)
	rnr := runner.New(repo, runner.NewLogBroker())
	t.Cleanup(rnr.KillAll)
	bus := events.NewBus(repo)
	bus.Register(artifactNotifier{f.done})
	rnr.SetEventBus(bus)
	f.h.repo, f.h.runner = repo, rnr
	f.server = httptest.NewServer(
		server.NewRouter(
			repo,
			rnr,
			cron.NewParser(cron.Minute|cron.Hour|cron.Dom|cron.Month|cron.Dow),
			handler.NewAuthHandler(repo),
		),
	)
	t.Cleanup(f.server.Close)
	f.baseURL = f.server.URL
	go rnr.ServeQueue(t.Context())
	path := gateAPIPath(deployment.ID)
	f.api(t, "GET", path, nil, 200)
	waitVerificationStatus(t, f, queued.ID, "queued")
	// When: concurrent requests approve the same stored identity.
	data, err := json.Marshal(
		map[string]any{"sha256": gate.SHA256, "revision": gate.Revision},
	)
	if err != nil {
		t.Fatal(err)
	}
	statuses := make(chan int, 4)
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			request, err := http.NewRequestWithContext(
				context.Background(),
				"POST",
				f.baseURL+path+"/0/approve",
				bytes.NewReader(data),
			)
			if err != nil {
				statuses <- 0
				return
			}
			request.Header.Set("Authorization", "Bearer "+f.token)
			request.Header.Set("Content-Type", "application/json")
			response, err := f.client.Do(request)
			if err != nil {
				statuses <- 0
				return
			}
			defer response.Body.Close()
			statuses <- response.StatusCode
		})
	}
	group.Wait()
	close(statuses)
	// Then: exactly one request starts continuation using the preserved bytes.
	accepted := 0
	for status := range statuses {
		if status == 200 {
			accepted++
		} else if status != 409 {
			t.Fatalf("status=%d", status)
		}
	}
	if accepted != 1 {
		t.Fatalf("accepted=%d", accepted)
	}
	// Both the resumed apply and the queued review launch fresh containers.
	f.completionTimeout = time.Minute
	f.completion(t, deployment.ID, events.DeploymentSucceeded)
	f.completion(t, queued.ID, events.ArtifactAwaitingApproval)
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/cancel", queued.ID),
		nil,
		200,
	)
}

func TestArtifactGateBlocksInvalidArtifactsE2E(t *testing.T) {
	for _, change := range []string{"missing", "tampered", "expired", "wrong-checksum"} {
		t.Run(change, func(t *testing.T) {
			// Given: a gate whose approval identity or retained bytes are invalid.
			f, deployment, gate := newGateDeployment(t)
			var err error
			switch change {
			case "missing":
				_, err = f.h.repo.DB.Exec(
					"DELETE FROM artifact_gate_chunks WHERE deployment_id = ?",
					deployment.ID,
				)
			case "tampered":
				_, err = f.h.repo.DB.Exec(
					"UPDATE artifact_gate_chunks SET ciphertext = 'invalid' WHERE deployment_id = ?",
					deployment.ID,
				)
			case "expired":
				_, err = f.h.repo.DB.Exec(
					"UPDATE artifact_gates SET expires_at = 0 WHERE deployment_id = ?",
					deployment.ID,
				)
			case "wrong-checksum":
				gate.SHA256 = "changed"
			}
			if err != nil {
				t.Fatal(err)
			}
			// When: approval is attempted through the API.
			if change != "wrong-checksum" {
				f.api(
					t,
					"GET",
					gateAPIPath(deployment.ID)+"/0/review",
					nil,
					409,
				)
			}
			f.api(
				t,
				"POST",
				gateAPIPath(deployment.ID)+"/0/approve",
				map[string]any{
					"sha256":   gate.SHA256,
					"revision": gate.Revision,
				},
				409,
			)
			// Then: continuation is not running or successful.
			var state db.Deployment
			if err := json.Unmarshal(
				f.api(
					t,
					"GET",
					fmt.Sprintf("/api/v1/deployments/%d", deployment.ID),
					nil,
					200,
				),
				&state,
			); err != nil {
				t.Fatal(err)
			}
			if state.Status == "running" || state.Status == "succeeded" {
				t.Fatalf("state=%s", state.Status)
			}
		})
	}
}

func TestArtifactGateCancellationAndAccessE2E(t *testing.T) {
	// Given: a pending gate and maintainers with matching roles in two projects.
	fixture := newArtifactE2E(t)
	fixture.omitFailurePayloads = true
	repo := fixture.h.repo
	other := fixture.project
	fixture.project = seedProject(t, repo)
	f, deployment, gate := createGateDeployment(t, fixture)
	foreign, _ := gateProjectActor(
		t,
		f,
		"foreign",
		"maintainer",
		"maintainer",
		other.ID,
	)
	owner, ownerID := gateProjectActor(
		t,
		f,
		"own",
		"maintainer",
		"maintainer",
		f.project.ID,
	)
	require.NotEqual(t, deployment.ID, f.project.ID)
	require.NotEqual(t, ownerID, f.project.ID)
	viewer, _ := gateProjectActor(
		t,
		f,
		"own",
		"viewer",
		"maintainer",
		f.project.ID,
	)
	foreignAdmin := *f
	foreignAdmin.token = mintProjectToken(t, f, "admin", other.ID).ID
	foreignAdmin.api(
		t,
		"GET",
		fmt.Sprintf("/api/v1/projects/%d", other.ID),
		nil,
		200,
	)
	apiPath := gateAPIPath(deployment.ID) + "/0"
	webPath := strings.TrimPrefix(apiPath, "/api/v1")
	apiCancel := fmt.Sprintf("/api/v1/deployments/%d/cancel", deployment.ID)
	webCancel := strings.TrimPrefix(apiCancel, "/api/v1")
	require.Equal(t, gateBytes,
		string(owner.api(t, "GET", apiPath+"/artifact", nil, 200)))
	require.Equal(t, gateBytes,
		owner.web(t, "GET", webPath+"/artifact", nil, 200))
	owner.api(t, "GET", apiPath+"/review", nil, 200)
	owner.web(t, "GET", webPath+"/review", nil, 200)
	key := db.GetArtifactGateParams{DeploymentID: deployment.ID, StepIndex: 0}
	before, err := repo.Queries.GetArtifactGate(t.Context(), key)
	require.NoError(t, err)
	deploymentBefore, err := repo.Queries.GetDeployment(
		t.Context(),
		deployment.ID,
	)
	require.NoError(t, err)
	approval := map[string]any{"sha256": gate.SHA256, "revision": gate.Revision}
	for _, actor := range []*artifactE2E{foreign, viewer} {
		apiBody := actor.api(t, "GET", apiPath+"/artifact", nil, 403)
		webBody := actor.web(t, "GET", webPath+"/artifact", nil, 403)
		require.False(t, bytes.Contains(apiBody, []byte(gateBytes)))
		require.False(t, strings.Contains(webBody, gateBytes))
		actor.api(t, "GET", apiPath+"/review", nil, 403)
		actor.web(t, "GET", webPath+"/review", nil, 403)
		actor.api(t, "POST", apiPath+"/approve", approval, 403)
		actor.web(t, "POST", webPath+"/approve", url.Values{
			"sha256": {gate.SHA256}, "revision": {fmt.Sprint(gate.Revision)},
		}, 403)
	}
	foreignAdmin.api(t, "POST", apiPath+"/approve", approval, 403)
	foreign.api(t, "POST", apiCancel, nil, 403)
	foreign.web(t, "POST", webCancel, nil, 403)
	after, err := repo.Queries.GetArtifactGate(t.Context(), key)
	require.NoError(t, err)
	require.Equal(t, before, after)
	deploymentAfter, err := repo.Queries.GetDeployment(
		t.Context(),
		deployment.ID,
	)
	require.NoError(t, err)
	require.Equal(t, deploymentBefore, deploymentAfter)
	var writes int
	require.NoError(t, repo.DB.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM audit_log
		WHERE action IN ('approve_artifact', 'reject_artifact', 'cancel_deployment')`,
	).Scan(&writes))
	require.Zero(t, writes)
	// The owning maintainer can cancel the same live deployment.
	body := owner.api(t, "POST", apiCancel, nil, 200)
	require.JSONEq(t, `{"status":"cancelled"}`, string(body))
	cancelled, err := repo.Queries.GetDeployment(t.Context(), deployment.ID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", cancelled.Status)
	cancellations, err := repo.Queries.ListAuditLogsFiltered(t.Context(),
		db.ListAuditLogsFilteredParams{
			FAction:   sql.NullString{String: "cancel_deployment", Valid: true},
			PageLimit: 2,
		})
	require.NoError(t, err)
	require.Len(t, cancellations, 1)
	event := cancellations[0]
	require.Equal(t, sql.NullInt64{Int64: ownerID, Valid: true}, event.UserID)
	require.Equal(t, "deployment", event.EntityType)
	require.Equal(
		t,
		sql.NullInt64{Int64: deployment.ID, Valid: true},
		event.EntityID,
	)
	var details struct {
		ProjectID int64 `json:"project_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(event.Details.String), &details))
	require.Equal(t, f.project.ID, details.ProjectID)
	f.api(t, "POST", apiPath+"/approve", approval, 409)
}

func gateProjectActor(
	t *testing.T,
	f *artifactE2E,
	name, role, memberRole string,
	projectID int64,
) (*artifactE2E, int64) {
	t.Helper()
	actor := *f
	repo := f.h.repo
	user := seedAPIUser(t, repo, name+"-"+role+"@gate.example", role)
	require.NoError(t, repo.Queries.AddProjectMember(t.Context(),
		db.AddProjectMemberParams{
			ProjectID: projectID, UserID: user.ID, Role: memberRole,
		}))
	_, actor.token = seedAPIToken(t, repo, user.ID)
	actor.session = memberRoleSession(t, f.h, user.ID)
	actor.csrf = "member-role-csrf"
	return &actor, user.ID
}
