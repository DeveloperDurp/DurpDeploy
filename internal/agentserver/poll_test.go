package agentserver_test

import (
	"bytes"
	"crypto/sha256"
	"durpdeploy/internal/testutil"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/dispatch"
	"durpdeploy/internal/repository"

	agentpayload "github.com/DeveloperDurp/durpdeploy-agent/payload"
	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
)

func TestPollPayloadRoundTrip(t *testing.T) {
	fixture := newAgentFixture(t)
	deploymentID := seedPollPayload(t, fixture, "pending", "test-agent")

	before, err := fixture.repo.Queries.CurrentUnixTime(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	response := postAgent(t, fixture, agentproto.PollPath, pollBody)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status=%d want=%d", response.StatusCode, http.StatusOK)
	}
	poll := decodePollResponse(t, response)
	agent, err := fixture.repo.Queries.GetAgent(t.Context(), "test-agent")
	if err != nil {
		t.Fatal(err)
	}
	after, err := fixture.repo.Queries.CurrentUnixTime(t.Context())
	if err != nil || !agent.LastHeartbeatAt.Valid ||
		agent.LastHeartbeatAt.Int64 < before || agent.LastHeartbeatAt.Int64 > after {
		t.Fatalf(
			"poll heartbeat=%v database interval=[%d,%d] err=%v",
			agent.LastHeartbeatAt,
			before,
			after,
			err,
		)
	}
	if int64(poll.DeploymentID) != deploymentID {
		t.Fatalf("deployment=%d want=%d", poll.DeploymentID, deploymentID)
	}
	rawToken, err := base64.RawURLEncoding.DecodeString(string(poll.ClaimToken))
	if err != nil || len(rawToken) != 32 {
		t.Fatalf("claim token is not 32-byte base64url: %v", err)
	}
	plaintext, err := agentpayload.Open(
		fixture.identity,
		deploymentID,
		[]byte(poll.Payload),
	)
	if err != nil {
		t.Fatal(err)
	}
	var payload dispatch.Payload
	if err := json.Unmarshal(plaintext, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Release.Version != "poll-v1" ||
		len(payload.Release.Steps) != 2 ||
		payload.Release.Steps[0].Name != "first" ||
		payload.Release.Steps[0].SortOrder != 1 ||
		payload.Release.Steps[1].Name != "second" ||
		payload.Release.Steps[1].SortOrder != 2 ||
		len(payload.Variables) != 4 ||
		payload.Variables[0].Value != "override" ||
		payload.Variables[1].Value != "top-secret" ||
		!payload.Variables[1].Secret ||
		payload.Variables[2].Name != "DURPDEPLOY_ENVIRONMENT_NAME" ||
		payload.Variables[2].Value != payload.Environment.Name ||
		payload.Variables[2].Secret ||
		payload.Variables[3].Name != "DURPDEPLOY_ENVIRONMENT_ID" ||
		payload.Variables[3].Secret {
		t.Fatalf("payload=%+v", payload)
	}
	claim, err := fixture.repo.Queries.GetRemoteDeploymentClaim(
		response.Request.Context(),
		deploymentID,
	)
	if err != nil {
		t.Fatal(err)
	}
	wantHash := sha256.Sum256([]byte(poll.ClaimToken))
	if !bytes.Equal(claim.ClaimTokenHash, wantHash[:]) ||
		claim.Ciphertext.String != poll.Payload ||
		strings.Contains(claim.Ciphertext.String, "top-secret") ||
		strings.Contains(claim.Ciphertext.String, string(poll.ClaimToken)) ||
		claim.ClaimExpiresAt.Int64-claim.LastHeartbeatAt.Int64 != 60 {
		t.Fatalf("persisted claim violates sealed one-time-token contract")
	}
}

func TestPollReplacesInterpreterCapabilitiesByProtocol(t *testing.T) {
	// Given
	fixture := newAgentFixture(t)
	id := seedPollPayload(t, fixture, "pending", "test-agent")

	// When
	response := postAgent(
		t,
		fixture,
		agentproto.PollPath,
		`{"protocol":"agent/2","agent_version":"test-v2",`+
			`"supported_interpreters":["bash","python3"]}`,
	)
	response.Body.Close()

	// Then
	if response.StatusCode != http.StatusOK {
		t.Fatalf("v2 poll status=%d", response.StatusCode)
	}
	assertAgentInterpreters(t, fixture, []string{"bash", "python3"})

	if _, err := fixture.repo.Queries.ExpireRemoteClaim(
		t.Context(),
		db.ExpireRemoteClaimParams{
			Now: 1 << 62, DeploymentID: id, AgentID: "test-agent",
		},
	); err != nil {
		t.Fatal(err)
	}
	response = postAgent(t, fixture, agentproto.PollPath, pollBody)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("v1 poll status=%d", response.StatusCode)
	}
	assertAgentInterpreters(t, fixture, []string{"bash"})
}

func assertAgentInterpreters(
	t *testing.T,
	fixture agentFixture,
	want []string,
) {
	t.Helper()
	rows, err := fixture.repo.DB.QueryContext(
		t.Context(),
		"SELECT interpreter FROM agent_interpreters "+
			"WHERE agent_id = ? ORDER BY interpreter",
		"test-agent",
	)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Close(t, rows)
	got := make([]string, 0, len(want))
	for rows.Next() {
		var interpreter string
		if err := rows.Scan(&interpreter); err != nil {
			t.Fatal(err)
		}
		got = append(got, interpreter)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("agent interpreters=%v want=%v", got, want)
	}
}

func TestRemoteStepPayloadStartsSortOrderAtOne(t *testing.T) {
	fixture := newAgentFixture(t)
	deploymentID := seedPollPayload(t, fixture, "pending", "test-agent")
	deployment, err := fixture.repo.Queries.GetDeployment(
		t.Context(),
		deploymentID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repo.DB.ExecContext(t.Context(), `
DELETE FROM remote_deployment_claims WHERE deployment_id = ?;
UPDATE deployments SET status = 'running', assigned_agent_id = NULL WHERE id = ?;
INSERT INTO agent_labels(agent_id,label) VALUES('test-agent','test');
INSERT INTO agent_environment_labels(agent_id,environment_id) VALUES('test-agent',?);
INSERT INTO deployment_step_selectors(deployment_id,step_index,label)
VALUES(?,1,'test')`, deploymentID, deploymentID, deployment.EnvironmentID,
		deploymentID); err != nil {
		t.Fatal(err)
	}
	created, err := fixture.repo.QueueRemoteStepRuns(
		t.Context(), deploymentID, 1,
	)
	if err != nil || created != 1 {
		t.Fatalf("queue remote step rows=%d error=%v", created, err)
	}

	response := postAgent(t, fixture, agentproto.PollPath, pollBody)
	poll := decodePollResponse(t, response)
	plaintext, err := agentpayload.Open(
		fixture.identity,
		deploymentID,
		[]byte(poll.Payload),
	)
	if err != nil {
		t.Fatal(err)
	}
	var payload dispatch.Payload
	if err := json.Unmarshal(plaintext, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Release.Steps) != 1 ||
		payload.Release.Steps[0].SortOrder != 1 {
		t.Fatalf("remote step payload=%+v", payload.Release.Steps)
	}
}

func TestRemoteStepPayloadIncludesNonBashInterpreter(t *testing.T) {
	// Given
	fixture := newAgentFixture(t)
	deploymentID := seedPollPayload(t, fixture, "pending", "test-agent")
	deployment, err := fixture.repo.Queries.GetDeployment(
		t.Context(),
		deploymentID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.repo.DB.ExecContext(t.Context(), `
DELETE FROM remote_deployment_claims WHERE deployment_id = ?;
UPDATE deployments SET status = 'running', assigned_agent_id = NULL WHERE id = ?;
UPDATE deployment_steps SET interpreter = 'python3'
WHERE deployment_id = ? AND step_index = 1;
INSERT INTO agent_environment_labels(agent_id,environment_id)
VALUES('test-agent',?);
INSERT INTO agent_interpreters(agent_id,interpreter)
VALUES('test-agent','python3');
UPDATE agents SET agent_protocol = 'agent/2' WHERE id = 'test-agent';`, deploymentID, deploymentID, deploymentID,
		deployment.EnvironmentID); err != nil {
		t.Fatal(err)
	}
	created, err := fixture.repo.QueueRemoteStepRuns(
		t.Context(), deploymentID, 1,
	)
	if err != nil || created != 1 {
		t.Fatalf("queue remote step rows=%d error=%v", created, err)
	}

	// When
	response := postAgent(
		t,
		fixture,
		agentproto.PollPath,
		`{"protocol":"agent/2","agent_version":"test-v2",`+
			`"supported_interpreters":["python3"]}`,
	)
	poll := decodePollResponse(t, response)
	plaintext, err := agentpayload.Open(
		fixture.identity,
		deploymentID,
		[]byte(poll.Payload),
	)
	if err != nil {
		t.Fatal(err)
	}

	// Then
	if !strings.Contains(string(plaintext), `"interpreter":"python3"`) {
		t.Fatalf("non-Bash payload omitted interpreter: %s", plaintext)
	}
}

func TestLostPollResponseBlocksUntilExpiry(t *testing.T) {
	fixture := newAgentFixtureWithPollInterval(t, shortPollInterval)
	firstID := seedPollPayload(t, fixture, "pending", "test-agent")
	secondID := seedPollPayload(t, fixture, "pending", "test-agent")

	first := postAgent(t, fixture, agentproto.PollPath, pollBody)
	if first.StatusCode != http.StatusOK {
		t.Fatalf("first status=%d", first.StatusCode)
	}
	first.Body.Close()
	second := postAgent(t, fixture, agentproto.PollPath, pollBody)
	if second.StatusCode != http.StatusNoContent {
		t.Fatalf("second status=%d want=204", second.StatusCode)
	}
	claim, err := fixture.repo.Queries.GetRemoteDeploymentClaim(
		second.Request.Context(),
		firstID,
	)
	if err != nil {
		t.Fatal(err)
	}
	if claim.State != "claimed" || claim.ClaimExpiresAt.Int64-
		claim.LastHeartbeatAt.Int64 != 60 {
		t.Fatalf("lost response claim=%+v", claim)
	}
	if _, err := fixture.repo.Queries.ExpireRemoteClaim(
		second.Request.Context(),
		db.ExpireRemoteClaimParams{
			Now: claim.ClaimExpiresAt.Int64, DeploymentID: firstID,
			AgentID: "test-agent",
		},
	); err != nil {
		t.Fatal(err)
	}
	third := postAgent(t, fixture, agentproto.PollPath, pollBody)
	poll := decodePollResponse(t, third)
	if int64(poll.DeploymentID) != firstID &&
		int64(poll.DeploymentID) != secondID {
		t.Fatalf("unexpected deployment after expiry: %d", poll.DeploymentID)
	}
}

func TestPollRejectsPendingApproval(t *testing.T) {
	fixture := newAgentFixture(t)
	wake, stopWatching := fixture.repo.WatchRemoteWork("test-agent")
	defer stopWatching()
	deploymentID := seedPollPayload(
		t,
		fixture,
		"pending_approval",
		"test-agent",
	)
	select {
	case <-wake:
		t.Fatal("pending approval emitted remote-work notification")
	default:
	}

	_, claimed, err := fixture.repo.ClaimRemoteDeploymentPayload(
		t.Context(),
		"test-agent",
		func(repository.RemotePayloadSnapshot) (repository.RemotePreparedClaim, error) {
			t.Fatal("pending approval reached payload preparation")
			return repository.RemotePreparedClaim{}, nil
		},
	)
	if err != nil || claimed {
		t.Fatalf("pre-approval claim succeeded=%v error=%v", claimed, err)
	}
	claim, err := fixture.repo.Queries.GetRemoteDeploymentClaim(
		t.Context(),
		deploymentID,
	)
	if err != nil || claim.State != "waiting" {
		t.Fatalf("pre-approval claim=%+v error=%v", claim, err)
	}
	if _, err := fixture.repo.ApproveDeployment(
		t.Context(),
		db.CreateApprovalParams{
			DeploymentID:         deploymentID,
			ApprovedBy:           "operator",
			RequiredApproverRole: "admin",
		},
	); err != nil {
		t.Fatal(err)
	}
	response := postAgent(t, fixture, agentproto.PollPath, pollBody)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("post-approval status=%d", response.StatusCode)
	}
}

func TestPollNoWorkReturnsWithinDeadline(t *testing.T) {
	fixture := newAgentFixture(t)
	fixture.client.Timeout = 27 * time.Second
	started := time.Now()
	response := postAgent(t, fixture, agentproto.PollPath, pollBody)
	elapsed := time.Since(started)
	if response.StatusCode != http.StatusNoContent ||
		elapsed < agentproto.PollInterval || elapsed > 26*time.Second {
		t.Fatalf("status=%d elapsed=%s", response.StatusCode, elapsed)
	}
}
