package agentserver_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"durpdeploy/internal/agentserver"
	"durpdeploy/internal/db"
	"durpdeploy/internal/dispatch"
	"durpdeploy/internal/events"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/server"

	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
	agenttls "github.com/DeveloperDurp/durpdeploy-agent/transport"
)

func TestRemoteLogsRedactSplitSecretBeforeStorageAndBroadcast(t *testing.T) {
	for _, name := range []string{"TOKEN", "DURPDEPLOY_ENVIRONMENT_NAME", "DURPDEPLOY_ENVIRONMENT_ID"} {
		t.Run(name, func(t *testing.T) {
			remoteLogsRedactSplitSecretBeforeStorageAndBroadcast(t, name)
		})
	}
}

func remoteLogsRedactSplitSecretBeforeStorageAndBroadcast(
	t *testing.T,
	name string,
) {
	t.Helper()
	fixture := newAgentFixture(t)
	seedAgentLifecycle(t, fixture.repo)
	box, err := secret.NewBox(bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	fixture.repo.SetSecretBox(box)
	snapshot, err := json.Marshal([]db.ReleaseVariable{
		{
			Name:   name,
			Value:  sql.NullString{String: "top-secret", Valid: true},
			Secret: 1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := box.Encrypt(string(snapshot))
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.repo.Queries.CreateDeploymentVariableSnapshot(
		t.Context(),
		db.CreateDeploymentVariableSnapshotParams{
			DeploymentID: 1, Value: encrypted,
		},
	); err != nil {
		t.Fatal(err)
	}
	startLifecycle(t, fixture, http.StatusNoContent)
	stream := fixture.broker.Subscribe(1)
	t.Cleanup(func() { fixture.broker.Unsubscribe(1, stream) })
	path := strings.ReplaceAll(agentproto.LogsPath, "{id}", "1")

	response := postAgent(t, fixture, path,
		`{"protocol":"agent/1","claim_token":"claim-one",`+
			`"events":[{"sequence":1,"line":"top-"}]}`)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("first log status=%d", response.StatusCode)
	}
	var buffered string
	if err := fixture.repo.DB.QueryRow(`SELECT log_buffer_ciphertext
		FROM remote_deployment_claims WHERE deployment_id=1`).Scan(&buffered); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buffered, "top-") {
		t.Fatal("durable buffer stored plaintext")
	}
	var count int
	if err := fixture.repo.DB.QueryRow(`SELECT COUNT(*) FROM deployment_log_scopes
		WHERE deployment_id=1`).Scan(&count); err != nil ||
		count != 0 {
		t.Fatalf("premature stored logs=%d error=%v", count, err)
	}
	select {
	case <-stream:
		t.Fatal("a pending secret fragment was broadcast early")
	default:
	}

	fixture = restartAgentFixture(t, fixture)
	response = postAgent(t, fixture, path,
		`{"protocol":"agent/1","claim_token":"claim-one",`+
			`"events":[{"sequence":1,"line":"top-"}]}`)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("replayed log status=%d", response.StatusCode)
	}
	response = postAgent(t, fixture, path,
		`{"protocol":"agent/1","claim_token":"claim-one",`+
			`"events":[{"sequence":2,"line":"secret appears"}]}`)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("second log status=%d", response.StatusCode)
	}

	resultPath := strings.ReplaceAll(agentproto.ResultPath, "{id}", "1")
	response = postAgent(t, fixture, resultPath,
		`{"protocol":"agent/1","claim_token":"claim-one",`+
			`"state":"succeeded","error":""}`)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("result status=%d", response.StatusCode)
	}

	logs, err := fixture.repo.Queries.ListDeploymentLogsByDeployment(
		t.Context(), 1,
	)
	if err != nil {
		t.Fatal(err)
	}
	var stored strings.Builder
	for _, log := range logs {
		if strings.HasPrefix(log.Line, "Execution agent:") {
			continue
		}
		stored.WriteString(
			strings.TrimSuffix(log.Line, ` agent_id="test-agent"`),
		)
	}
	if stored.String() != "[REDACTED] appears" {
		t.Fatal("stored logs did not match the redacted output")
	}

	var streamed strings.Builder
	for range len(logs) - 1 {
		select {
		case line := <-stream:
			streamed.WriteString(
				strings.TrimSuffix(line, ` agent_id="test-agent"`),
			)
		default:
			t.Fatal("stored log was not broadcast")
		}
	}
	if streamed.String() != "[REDACTED] appears" {
		t.Fatal("streamed logs did not match the redacted output")
	}
}

func TestRemoteLogsRedactCommonPatternSplitAcrossEvents(t *testing.T) {
	fixture := newAgentFixture(t)
	seedAgentLifecycle(t, fixture.repo)
	startLifecycle(t, fixture, http.StatusNoContent)
	stream := fixture.broker.Subscribe(1)
	t.Cleanup(func() { fixture.broker.Unsubscribe(1, stream) })
	path := strings.ReplaceAll(agentproto.LogsPath, "{id}", "1")
	for _, body := range []string{
		`{"protocol":"agent/1","claim_token":"claim-one",` +
			`"events":[{"sequence":1,"line":"AKIAABCDEFGH"}]}`,
		`{"protocol":"agent/1","claim_token":"claim-one",` +
			`"events":[{"sequence":2,"line":"IJKLMNOP"}]}`,
	} {
		response := postAgent(t, fixture, path, body)
		if response.StatusCode != http.StatusNoContent {
			t.Fatalf("log status=%d", response.StatusCode)
		}
	}
	logs, err := fixture.repo.Queries.ListDeploymentLogsByDeployment(
		t.Context(), 1,
	)
	if err != nil || len(logs) != 3 ||
		strings.TrimSuffix(logs[1].Line, ` agent_id="test-agent"`)+
			strings.TrimSuffix(
				logs[2].Line,
				` agent_id="test-agent"`,
			) != "[REDACTED]" {
		t.Fatalf("could not verify %d stored logs: %v", len(logs), err)
	}
	var streamed strings.Builder
	for range 2 {
		select {
		case line := <-stream:
			streamed.WriteString(
				strings.TrimSuffix(line, ` agent_id="test-agent"`),
			)
		default:
			t.Fatal("stored log was not broadcast")
		}
	}
	if streamed.String() != "[REDACTED]" {
		t.Fatal("streamed logs did not match the redacted credential output")
	}
}

func restartAgentFixture(t *testing.T, fixture agentFixture) agentFixture {
	t.Helper()
	fixture.server.Close()
	agents, err := agentserver.New(agentserver.Config{
		Repository: fixture.repo,
		Dispatcher: dispatch.New(fixture.repo),
		Identity:   fixture.serverIdentity,
		Broker:     fixture.broker,
		EventBus:   events.NewBus(fixture.repo),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(server.NewAgentRouter(agents))
	srv.TLS = agents.TLSConfig(context.Background())
	srv.StartTLS()
	t.Cleanup(srv.Close)
	config, err := agenttls.NewClientConfig(
		srv.URL,
		[]agenttls.Fingerprint{fixture.serverIdentity.Fingerprint},
	)
	if err != nil {
		t.Fatal(err)
	}
	config.Certificates = []tls.Certificate{fixture.identity.Certificate}
	transport := &http.Transport{TLSClientConfig: config}
	t.Cleanup(transport.CloseIdleConnections)
	fixture.agents = agents
	fixture.server = srv
	fixture.client = &http.Client{Transport: transport}
	return fixture
}
