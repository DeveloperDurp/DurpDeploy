package agentserver_test

import (
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/httpstream"

	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
)

func TestAgentTerminalCommitsBufferedTailAtomically(t *testing.T) {
	for _, step := range []bool{false, true} {
		for _, cancelled := range []bool{false, true} {
			t.Run(
				fmt.Sprintf("step=%t/cancelled=%t", step, cancelled),
				func(t *testing.T) {
					testAgentTerminalBufferedTail(t, step, cancelled)
				},
			)
		}
	}
}

func testAgentTerminalBufferedTail(t *testing.T, step, cancelled bool) {
	t.Helper()
	f := newAgentFixture(t)
	session := terminalStreamSession(t, f.repo)
	id := int64(1)
	claim := `{"protocol":"agent/1","claim_token":"claim-one"}`
	if step {
		id, claim = claimedRemoteStep(t, f)
	} else {
		seedAgentLifecycle(t, f.repo)
	}
	path := func(pattern string) string {
		return strings.ReplaceAll(pattern, "{id}", fmt.Sprint(id))
	}
	deployment := prepareBufferedAgentTail(t, f, id, claim, path)
	var queued db.Deployment
	if !step {
		queued = queueBehindAgentTerminalTail(t, f, deployment)
	}
	terminalPath := agentproto.ResultPath
	terminalBody := strings.TrimSuffix(
		claim,
		"}",
	) + `,"state":"succeeded","error":""}`
	expected := "started"
	if cancelled {
		terminalPath, terminalBody, expected = agentproto.CancelledPath, claim, "cancel_requested"
		requestBufferedTailCancellation(t, f, id, step)
	}
	if _, err := f.repo.DB.Exec(
		`CREATE TRIGGER reject_tail BEFORE INSERT ON deployment_logs BEGIN SELECT RAISE(ABORT,'tail write failed'); END`,
	); err != nil {
		t.Fatal(err)
	}
	stream := f.broker.Subscribe(id)
	t.Cleanup(func() { f.broker.Unsubscribe(id, stream) })
	if response := postAgent(
		t,
		f,
		path(terminalPath),
		terminalBody,
	); response.StatusCode != 500 {
		t.Fatalf("failed flush=%d", response.StatusCode)
	}
	assertNoTerminalBroadcast(t, stream)
	assertNotificationCount(t, f, 0)
	if !step {
		owner, err := f.repo.Queries.GetDeploymentSlot(
			t.Context(),
			deployment.ID,
		)
		if err != nil || owner != id {
			t.Fatalf(
				"failed flush released environment: owner=%d: %v",
				owner,
				err,
			)
		}
	}
	assertAgentTailClaimState(t, f, id, step, expected)
	if _, err := f.repo.DB.Exec(
		"DROP TRIGGER reject_tail",
	); err != nil {
		t.Fatal(err)
	}
	if response := postAgent(
		t,
		f,
		path(terminalPath),
		terminalBody,
	); response.StatusCode != 204 {
		t.Fatalf("retry=%d", response.StatusCode)
	}
	assertTerminalBroadcast(t, stream)
	assertAgentStatus(
		t,
		postAgent(t, f, path(terminalPath), terminalBody),
		http.StatusNoContent,
	)
	assertNoTerminalBroadcast(t, stream)
	if !step {
		owner, err := f.repo.Queries.GetDeploymentSlot(
			t.Context(),
			deployment.ID,
		)
		if err != nil || owner != queued.ID {
			t.Fatalf(
				"terminal did not advance queue: owner=%d, want %d: %v",
				owner,
				queued.ID,
				err,
			)
		}
	}
	if step {
		if _, err := f.repo.DB.ExecContext(
			t.Context(),
			"UPDATE deployments SET status='succeeded' WHERE id=?",
			id,
		); err != nil {
			t.Fatal(err)
		}
	}
	assertAuthenticatedAgentTailStream(t, f, id, session)
}

func assertNoTerminalBroadcast(t *testing.T, stream <-chan string) {
	t.Helper()
	select {
	case line := <-stream:
		t.Fatalf("unexpected terminal broadcast: %q", line)
	default:
	}
}

func assertTerminalBroadcast(t *testing.T, stream <-chan string) {
	t.Helper()
	select {
	case line := <-stream:
		if !strings.Contains(line, "tail-") {
			t.Fatalf("terminal tail broadcast=%q", line)
		}
	default:
		t.Fatal("committed terminal tail was not broadcast")
	}
	// A step can also commit a terminal state log.
	for len(stream) > 0 {
		<-stream
	}
}

func prepareBufferedAgentTail(
	t *testing.T,
	f agentFixture,
	id int64,
	claim string,
	path func(string) string,
) db.Deployment {
	t.Helper()
	if response := postAgent(
		t,
		f,
		path(agentproto.StartPath),
		claim,
	); response.StatusCode != 204 {
		t.Fatalf("start=%d", response.StatusCode)
	}
	deployment, err := f.repo.Queries.GetDeployment(
		t.Context(),
		id,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.DB.ExecContext(
		t.Context(),
		`INSERT INTO release_variables(release_id,name,value,secret) VALUES(?,'TAIL','tail-secret',1)`,
		deployment.ReleaseID,
	); err != nil {
		t.Fatal(err)
	}
	body := strings.TrimSuffix(
		claim,
		"}",
	) + `,"events":[{"sequence":1,"line":"tail-"}]}`
	if response := postAgent(
		t,
		f,
		path(agentproto.LogsPath),
		body,
	); response.StatusCode != 204 {
		t.Fatalf("logs=%d", response.StatusCode)
	}
	return deployment
}

func queueBehindAgentTerminalTail(
	t *testing.T,
	f agentFixture,
	deployment db.Deployment,
) db.Deployment {
	t.Helper()
	next, err := f.repo.CreateDeployment(
		t.Context(),
		db.CreateDeploymentParams{
			ReleaseID:     deployment.ReleaseID,
			EnvironmentID: deployment.EnvironmentID,
			Status:        "pending",
		},
	)
	if err != nil || next.Deployment.Status != "queued" {
		t.Fatalf("queue admission=%+v: %v", next, err)
	}
	return next.Deployment
}

func requestBufferedTailCancellation(
	t *testing.T,
	f agentFixture,
	id int64,
	step bool,
) {
	t.Helper()
	var err error
	if step {
		_, err = f.repo.Queries.RequestRemoteStepCancellation(
			t.Context(),
			db.RequestRemoteStepCancellationParams{
				DeploymentID: id,
				Now: sql.NullInt64{
					Int64: 1,
					Valid: true,
				},
			},
		)
	} else {
		_, err = f.repo.DB.ExecContext(
			t.Context(),
			"UPDATE remote_deployment_claims SET state='cancel_requested',cancel_requested_at=unixepoch() WHERE deployment_id=?",
			id,
		)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func assertAgentTailClaimState(
	t *testing.T,
	f agentFixture,
	id int64,
	step bool,
	expected string,
) {
	t.Helper()
	table := "remote_deployment_claims"
	if step {
		table = "remote_step_runs"
	}
	var state string
	if err := f.repo.DB.QueryRowContext(t.Context(), "SELECT state FROM "+table+" WHERE deployment_id=?", id).
		Scan(&state); err != nil ||
		state != expected {
		t.Fatalf(
			"terminal escaped failed flush: state=%s err=%v",
			state,
			err,
		)
	}
}

func assertAuthenticatedAgentTailStream(
	t *testing.T,
	f agentFixture,
	id int64,
	session string,
) {
	t.Helper()
	server := httptest.NewServer(auth.AuthMiddleware(f.repo)(
		http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) { httpstream.StreamStepLogs(w, r, f.repo, f.broker, id) },
		),
	))
	defer server.Close()
	request, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.AddCookie(
		&http.Cookie{Name: "session", Value: session},
	)
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf(
			"authenticated log stream status=%d",
			response.StatusCode,
		)
	}
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	tail, complete := strings.Index(
		text,
		"tail-",
	), strings.Index(
		text,
		"event: complete",
	)
	if tail < 0 || complete <= tail {
		t.Fatalf("tail missing before completion: %s", text)
	}
}
