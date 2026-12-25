package agentserver_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
)

func TestDuplicateLifecycleDoesNotResetTimestamps(t *testing.T) {
	t.Run("Start", func(t *testing.T) {
		fixture := newAgentFixture(t)
		seedAgentLifecycle(t, fixture.repo)
		path := strings.ReplaceAll(agentproto.StartPath, "{id}", "1")
		body := `{"protocol":"agent/1","claim_token":"claim-one"}`
		first := postAgent(t, fixture, path, body)
		if first.StatusCode != http.StatusNoContent {
			t.Fatalf("first start status=%d", first.StatusCode)
		}
		before, err := fixture.repo.Queries.GetRemoteDeploymentClaim(
			t.Context(),
			1,
		)
		if err != nil {
			t.Fatal(err)
		}
		second := postAgent(t, fixture, path, body)
		if second.StatusCode != http.StatusNoContent {
			t.Fatalf("duplicate start status=%d", second.StatusCode)
		}
		after, err := fixture.repo.Queries.GetRemoteDeploymentClaim(
			t.Context(),
			1,
		)
		if err != nil || after.StartedAt != before.StartedAt ||
			after.ClaimExpiresAt != before.ClaimExpiresAt {
			t.Fatalf(
				"duplicate changed timestamps: before=%+v after=%+v err=%v",
				before,
				after,
				err,
			)
		}
	})

	t.Run("Heartbeat", verifyDuplicateHeartbeatTimestamps)
}

func verifyDuplicateHeartbeatTimestamps(t *testing.T) {
	t.Helper()
	fixture := newAgentFixture(t)
	seedAgentLifecycle(t, fixture.repo)
	startPath := strings.ReplaceAll(agentproto.StartPath, "{id}", "1")
	start := postAgent(t, fixture, startPath,
		`{"protocol":"agent/1","claim_token":"claim-one"}`)
	if start.StatusCode != http.StatusNoContent {
		t.Fatalf("start status=%d", start.StatusCode)
	}
	path := strings.ReplaceAll(agentproto.HeartbeatPath, "{id}", "1")
	body := `{"protocol":"agent/1","claim_token":"claim-one"}`
	firstHB := postAgent(t, fixture, path, body)
	if firstHB.StatusCode != http.StatusOK {
		t.Fatalf("first heartbeat status=%d", firstHB.StatusCode)
	}
	before, err := fixture.repo.Queries.GetRemoteDeploymentClaim(
		t.Context(),
		1,
	)
	if err != nil || !before.StartedAt.Valid || !before.LastHeartbeatAt.Valid {
		t.Fatalf(
			"invalid pre-duplicate claim timestamps: %+v err=%v",
			before,
			err,
		)
	}
	expectedStart := before.StartedAt.Int64 - 60
	expectedHeartbeat := before.LastHeartbeatAt.Int64 - 30
	if _, err := fixture.repo.DB.ExecContext(
		t.Context(),
		`UPDATE remote_deployment_claims SET started_at = ?, last_heartbeat_at = ? WHERE deployment_id = 1`,
		expectedStart,
		expectedHeartbeat,
	); err != nil {
		t.Fatal(err)
	}
	secondHB := postAgent(t, fixture, path, body)
	if secondHB.StatusCode != http.StatusOK {
		t.Fatalf("duplicate heartbeat status=%d", secondHB.StatusCode)
	}
	claim, err := fixture.repo.Queries.GetRemoteDeploymentClaim(
		t.Context(),
		1,
	)
	if err != nil || !claim.StartedAt.Valid || !claim.LastHeartbeatAt.Valid ||
		claim.StartedAt.Int64 != expectedStart ||
		claim.LastHeartbeatAt.Int64 <= expectedHeartbeat {
		t.Fatalf(
			"heartbeat timestamps invalid: want start=%d hb>%d, got %+v err=%v",
			expectedStart,
			expectedHeartbeat,
			claim,
			err,
		)
	}
}

func TestLifecycleRejectsWrongClaimToken(t *testing.T) {
	fixture := newAgentFixture(t)
	seedAgentLifecycle(t, fixture.repo)
	response := postAgent(t, fixture, strings.ReplaceAll(
		agentproto.StartPath, "{id}", "1",
	), `{"protocol":"agent/1","claim_token":"wrong-token"}`)
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("wrong-token status=%d", response.StatusCode)
	}
	claim, err := fixture.repo.Queries.GetRemoteDeploymentClaim(t.Context(), 1)
	if err != nil || claim.State != "claimed" || claim.StartedAt.Valid {
		t.Fatalf("wrong token changed claim=%+v error=%v", claim, err)
	}
}

func TestRemoteCancellationAcknowledgement(t *testing.T) {
	fixture := newAgentFixture(t)
	seedAgentLifecycle(t, fixture.repo)
	if _, err := fixture.repo.DB.Exec(`UPDATE remote_deployment_claims SET
		state='waiting',claim_token_hash=NULL,ciphertext=NULL,
		claim_expires_at=NULL,last_heartbeat_at=NULL,updated_at=1
		WHERE deployment_id=1`); err != nil {
		t.Fatal(err)
	}
	activateCancellationFixture(t, fixture.repo)
	heartbeatPath := strings.ReplaceAll(agentproto.HeartbeatPath, "{id}", "2")
	for range 2 {
		heartbeat := postAgent(t, fixture, heartbeatPath,
			`{"protocol":"agent/1","claim_token":"claim-two"}`)
		if heartbeat.StatusCode != http.StatusOK {
			t.Fatalf("cancellation heartbeat status=%d", heartbeat.StatusCode)
		}
		body, err := io.ReadAll(heartbeat.Body)
		if err != nil {
			t.Fatal(err)
		}
		var result agentproto.HeartbeatResponse
		if err := json.Unmarshal(body, &result); err != nil {
			t.Fatal(err)
		}
		if !result.CancelRequested || len(result.ServerPins) != 1 {
			t.Fatalf("heartbeat response=%+v", result)
		}
	}
	response := postAgent(t, fixture, strings.ReplaceAll(
		agentproto.CancelledPath, "{id}", "2",
	), `{"protocol":"agent/1","claim_token":"claim-two"}`)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("cancel acknowledgement status=%d", response.StatusCode)
	}
	claim, err := fixture.repo.Queries.GetRemoteDeploymentClaim(t.Context(), 2)
	if err != nil || claim.State != "cancelled" {
		t.Fatalf("cancelled claim=%+v error=%v", claim, err)
	}
	deployment, err := fixture.repo.Queries.GetDeployment(t.Context(), 2)
	if err != nil || deployment.Status != "cancelled" ||
		!deployment.FinishedAt.Valid {
		t.Fatalf("cancelled deployment=%+v error=%v", deployment, err)
	}
}
