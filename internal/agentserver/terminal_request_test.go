package agentserver_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"durpdeploy/internal/secret"

	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
)

func TestAgentTerminalScrubberFailureDoesNotFinish(t *testing.T) {
	for _, endpoint := range []string{
		agentproto.ResultPath, agentproto.CancelledPath,
	} {
		for _, step := range []bool{false, true} {
			t.Run(
				fmt.Sprintf("%s/step=%t", endpoint, step),
				func(t *testing.T) {
					checkTerminalScrubberFailure(t, endpoint, step)
				},
			)
		}
	}
}

func TestAgentTerminalStepErrorDoesNotFallBack(t *testing.T) {
	for _, endpoint := range []string{
		agentproto.ResultPath, agentproto.CancelledPath,
	} {
		t.Run(endpoint, func(t *testing.T) {
			f := newAgentFixture(t)
			seedAgentLifecycle(t, f.repo)
			id, body, expected := "1", `{"protocol":"agent/1","claim_token":"claim-one","state":"succeeded","error":""}`, "started"
			if endpoint == agentproto.CancelledPath {
				id, body, expected = "2", `{"protocol":"agent/1","claim_token":"claim-two"}`, "cancel_requested"
				releaseFirstClaim(t, f)
				activateCancellationFixture(t, f.repo)
			} else {
				startLifecycle(t, f, http.StatusNoContent)
			}
			// A failed step lookup must not complete a valid legacy claim.
			if _, err := f.repo.DB.Exec(
				"ALTER TABLE remote_step_runs RENAME COLUMN claim_token_hash TO unavailable_claim_token_hash",
			); err != nil {
				t.Fatal(err)
			}
			path := strings.ReplaceAll(endpoint, "{id}", id)
			if response := postAgent(t, f, path, body); response.StatusCode != http.StatusInternalServerError {
				t.Fatalf("step lookup failure=%d", response.StatusCode)
			}
			var state string
			if err := f.repo.DB.QueryRowContext(t.Context(),
				"SELECT state FROM remote_deployment_claims WHERE deployment_id=?", id).
				Scan(&state); err != nil || state != expected {
				t.Fatalf("step failure changed legacy claim=%q: %v", state, err)
			}
			assertNotificationCount(t, f, 0)
		})
	}
}

func checkTerminalScrubberFailure(t *testing.T, endpoint string, step bool) {
	t.Helper()
	f := newAgentFixture(t)
	id, claim := int64(1), `{"protocol":"agent/1","claim_token":"claim-one"}`
	if step {
		id, claim = claimedRemoteStep(t, f)
	} else {
		seedAgentLifecycle(t, f.repo)
	}
	start := strings.ReplaceAll(agentproto.StartPath, "{id}", fmt.Sprint(id))
	if response := postAgent(t, f, start, claim); response.StatusCode != 204 {
		t.Fatalf("start=%d", response.StatusCode)
	}
	if _, err := f.repo.DB.ExecContext(t.Context(),
		`INSERT INTO release_variables(release_id,name,value,secret)
		 SELECT release_id,'BROKEN','invalid-ciphertext',1
		 FROM deployments WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	f.repo.SetSecretBox(box)
	if endpoint == agentproto.ResultPath {
		claim = strings.TrimSuffix(
			claim,
			"}",
		) + `,"state":"succeeded","error":""}`
	}
	stream := f.broker.Subscribe(id)
	t.Cleanup(func() { f.broker.Unsubscribe(id, stream) })
	path := strings.ReplaceAll(endpoint, "{id}", fmt.Sprint(id))
	if response := postAgent(
		t,
		f,
		path,
		claim,
	); response.StatusCode != http.StatusInternalServerError {
		t.Fatalf("scrubber failure=%d", response.StatusCode)
	}
	table := "remote_deployment_claims"
	if step {
		table = "remote_step_runs"
	}
	var state string
	if err := f.repo.DB.QueryRowContext(t.Context(),
		"SELECT state FROM "+table+" WHERE deployment_id=?", id).
		Scan(&state); err != nil || state != "started" {
		t.Fatalf("scrubber failure changed terminal state=%q: %v", state, err)
	}
	assertNoTerminalBroadcast(t, stream)
	assertNotificationCount(t, f, 0)
}
