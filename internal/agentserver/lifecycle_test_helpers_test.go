package agentserver_test

import (
	"crypto/sha256"
	"database/sql"
	"net/http"
	"strings"
	"testing"

	"durpdeploy/internal/repository"

	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
)

func lifecycleDeploymentID(path string) string {
	if path == agentproto.CancelledPath {
		return "2"
	}
	return "1"
}

func seedAgentLifecycle(t *testing.T, repo *repository.Repository) {
	t.Helper()
	expiresAt := int64(2_000_000_000)
	lastHeartbeat := int64(1)
	firstHash := sha256.Sum256([]byte("claim-one"))
	statements := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO projects (id,name) VALUES (1,'agent-boundary')`, nil},
		{`INSERT INTO environments (id,name) VALUES (1,'agent-boundary')`, nil},
		{`INSERT INTO environments (id,name)
			VALUES (2,'agent-cancellation'), (3,'agent-waiting')`, nil},
		{`INSERT INTO releases (id,project_id,version,steps_json)
			VALUES (1,1,'agent-boundary','[]')`, nil},
		{`INSERT INTO deployments
			(id,release_id,environment_id,status,assigned_agent_id,environment_name_snapshot)
			VALUES (1,1,1,'pending','test-agent','agent-boundary'),
			       (2,1,2,'running','test-agent','agent-cancellation'),
			       (3,1,3,'pending','test-agent','agent-waiting')`, nil},
		{`INSERT INTO environment_deployment_slots
			(environment_id,project_id,deployment_id)
			VALUES (1,1,1),(2,1,2),(3,1,3)`, nil},
		{`INSERT INTO remote_deployment_claims
			(deployment_id,agent_id,state,claim_token_hash,ciphertext,
			 claim_expires_at,last_heartbeat_at,started_at,
			 cancel_requested_at,updated_at)
			VALUES (1,'test-agent','claimed',?,'ciphertext',?,?,NULL,NULL,?),
			       (2,'test-agent','waiting',NULL,NULL,NULL,NULL,NULL,NULL,?),
			       (3,'test-agent','waiting',NULL,NULL,NULL,NULL,NULL,NULL,?)`,
			[]any{
				firstHash[:], expiresAt, lastHeartbeat, lastHeartbeat,
				lastHeartbeat, lastHeartbeat,
			}},
		{`INSERT INTO deployment_step_sources(deployment_id,steps_json)
			SELECT id,'[]' FROM deployments`, nil},
	}
	for _, statement := range statements {
		if _, err := repo.DB.Exec(
			statement.query,
			statement.args...); err != nil {
			t.Fatal(err)
		}
	}
}

func activateCancellationFixture(t *testing.T, repo *repository.Repository) {
	t.Helper()
	expiresAt := int64(2_000_000_000)
	lastHeartbeat := int64(1)
	hash := sha256.Sum256([]byte("claim-two"))
	_, err := repo.DB.Exec(`UPDATE remote_deployment_claims
		SET state='cancel_requested', claim_token_hash=?, ciphertext='ciphertext',
			claim_expires_at=?, last_heartbeat_at=?, started_at=?,
			cancel_requested_at=?, updated_at=?
		WHERE deployment_id=2`, hash[:], expiresAt, lastHeartbeat,
		lastHeartbeat, lastHeartbeat, lastHeartbeat)
	if err != nil {
		t.Fatal(err)
	}
}

func agentState(
	t *testing.T,
	repo *repository.Repository,
) (sql.NullInt64, sql.NullString) {
	t.Helper()
	var heartbeat sql.NullInt64
	var version sql.NullString
	if err := repo.DB.QueryRow(
		"SELECT last_heartbeat_at, agent_version FROM agents WHERE id='test-agent'",
	).Scan(&heartbeat, &version); err != nil {
		t.Fatal(err)
	}
	return heartbeat, version
}

func postAgent(
	t *testing.T,
	fixture agentFixture,
	path, body string,
	headers ...http.Header,
) *http.Response {
	t.Helper()
	request, err := http.NewRequest(
		http.MethodPost,
		fixture.server.URL+path,
		strings.NewReader(body),
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	for _, header := range headers {
		for name, values := range header {
			for _, value := range values {
				request.Header.Add(name, value)
			}
		}
	}
	response, err := fixture.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.Header.Get("Cache-Control") != "no-store" {
		response.Body.Close()
		t.Fatalf("POST %s response is cacheable", path)
	}
	t.Cleanup(func() { response.Body.Close() })
	return response
}

func releaseFirstClaim(t *testing.T, fixture agentFixture) {
	t.Helper()
	_, err := fixture.repo.DB.Exec(`UPDATE remote_deployment_claims SET
		state='waiting',claim_token_hash=NULL,ciphertext=NULL,
		claim_expires_at=NULL,last_heartbeat_at=NULL,updated_at=1
		WHERE deployment_id=1`)
	if err != nil {
		t.Fatal(err)
	}
}
