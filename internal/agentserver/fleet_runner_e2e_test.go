package agentserver_test

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/secret"
	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
)

func TestAgentFleetDrainPausesRunnerTimeoutE2E(t *testing.T) {
	// Give the sequence of TLS requests time to complete on a busy runner.
	const stepTimeoutSeconds = 5
	f := newAgentFixture(t)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	f.repo.SetSecretBox(box)
	if err := f.repo.Queries.AddAgentStagingCapability(t.Context(), "test-agent"); err != nil {
		t.Fatal(err)
	}
	srv := fleetAdminServer(t, f)
	project, err := f.repo.Queries.CreateProject(
		t.Context(),
		db.CreateProjectParams{Name: "drain-timeout"},
	)
	if err != nil {
		t.Fatal(err)
	}
	environment, err := f.repo.Queries.CreateEnvironment(
		t.Context(),
		db.CreateEnvironmentParams{Name: "drain-timeout"},
	)
	if err != nil {
		t.Fatal(err)
	}
	release, err := f.repo.Queries.CreateRelease(
		t.Context(),
		db.CreateReleaseParams{
			ProjectID: project.ID,
			Version:   "v1",
			StepsJson: fmt.Sprintf(`[
				{"name":"first","script_body":"echo first","execution_target":"agent","timeout_seconds":%d},
				{"name":"second","script_body":"echo second","execution_target":"agent","timeout_seconds":%d}
			]`, stepTimeoutSeconds, stepTimeoutSeconds),
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/admin/agents/test-agent"
	fleetRequest(
		t,
		srv,
		"POST",
		base+"/environments",
		"admin",
		fmt.Sprintf(`{"environment_id":%d}`, environment.ID),
		204,
	)
	fleetRequest(t, srv, "POST", base+"/drain", "admin", "", 204)
	var deployment db.Deployment
	if err := json.Unmarshal(
		fleetRequest(
			t,
			srv,
			"POST",
			fmt.Sprintf("/api/v1/projects/%d/deployments", project.ID),
			"admin",
			fmt.Sprintf(
				`{"release_id":%d,"environment_id":%d}`,
				release.ID,
				environment.ID,
			),
			201,
		),
		&deployment,
	); err != nil {
		t.Fatal(err)
	}
	statusPath := fmt.Sprintf("/api/v1/deployments/%d/status", deployment.ID)
	for step := range 2 {
		waitFleetRunnerQueued(t, srv)
		// When: maintenance lasts beyond the configured execution timeout.
		time.Sleep(stepTimeoutSeconds*time.Second + 500*time.Millisecond)
		if state := fleetAgentState(t, srv); state.Agent.Queued != 1 ||
			state.Agent.AdministrativeStatus != "drained" {
			t.Fatalf("maintenance consumed step %d timeout: %+v", step, state)
		}
		verifyFleetRunnerWaiting(t, srv, statusPath, true)
		fleetRequest(t, srv, "POST", base+"/resume", "admin", "", 204)
		poll := decodePollResponse(
			t,
			postAgentStaging(t, f, agentproto.PollPath, pollBody),
		)
		if int64(poll.DeploymentID) != deployment.ID {
			t.Fatalf("claimed deployment=%d", poll.DeploymentID)
		}
		claim := fmt.Sprintf(
			`{"protocol":"agent/1","claim_token":%q}`,
			string(poll.ClaimToken),
		)
		if response := postAgent(
			t,
			f,
			fmt.Sprintf("/agent/v1/deployments/%d/start", deployment.ID),
			claim,
		); response.StatusCode != 204 {
			t.Fatal(response.StatusCode)
		}
		// Drain again: this issued step can finish, and the next step must wait.
		fleetRequest(t, srv, "POST", base+"/drain", "admin", "", 204)
		if state := fleetAgentState(t, srv); state.Agent.AdministrativeStatus != "draining" {
			t.Fatalf("issued step %d state=%+v", step, state)
		}
		verifyFleetRunnerWaiting(t, srv, statusPath, false)
		input := stageRequest(
			t,
			f,
			deployment.ID,
			string(poll.ClaimToken),
			"download",
			nil,
			200,
		)
		stageRequest(
			t,
			f,
			deployment.ID,
			string(poll.ClaimToken),
			"upload",
			input,
			204,
		)
		result := fmt.Sprintf(
			`{"protocol":"agent/1","claim_token":%q,"state":"succeeded"}`,
			poll.ClaimToken,
		)
		if response := postAgent(
			t,
			f,
			fmt.Sprintf("/agent/v1/deployments/%d/result", deployment.ID),
			result,
		); response.StatusCode != 204 {
			t.Fatal(response.StatusCode)
		}
		if state := fleetAgentState(t, srv); state.Agent.AdministrativeStatus != "drained" {
			t.Fatalf("completed step %d state=%+v", step, state)
		}
	}
	// Then: both steps complete successfully through the public contracts.
	waitFleetRunnerSucceeded(t, srv, statusPath)
}

func verifyFleetRunnerWaiting(
	t *testing.T,
	srv *httptest.Server,
	statusPath string,
	want bool,
) {
	t.Helper()
	var status struct {
		WaitingForAgents bool `json:"waiting_for_agents"`
	}
	if err := json.Unmarshal(
		fleetRequest(t, srv, "GET", statusPath, "admin", "", 200),
		&status,
	); err != nil {
		t.Fatal(err)
	}
	if status.WaitingForAgents != want {
		t.Fatalf(
			"waiting_for_agents=%v want=%v",
			status.WaitingForAgents,
			want,
		)
	}
}

func waitFleetRunnerQueued(t *testing.T, srv *httptest.Server) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if fleetAgentState(t, srv).Agent.Queued == 1 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("runner did not queue its remote step")
}

func waitFleetRunnerSucceeded(
	t *testing.T,
	srv *httptest.Server,
	statusPath string,
) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var status struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(
			fleetRequest(t, srv, "GET", statusPath, "admin", "", 200),
			&status,
		); err != nil {
			t.Fatal(err)
		}
		if status.Status == "succeeded" {
			verifyFleetRunnerWaiting(t, srv, statusPath, false)
			return
		}
		if status.Status == "failed" {
			t.Fatal("resumed deployment failed")
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("resumed deployment did not finish")
}
