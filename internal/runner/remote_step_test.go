package runner_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"durpdeploy/internal/testutil"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

// seedAgentWithInterpreter inserts an active, paired agent with the given
// label and interpreter capability, matched to the environment.
func seedAgentWithInterpreter(
	t *testing.T,
	repo *repository.Repository,
	environmentID int64,
	agentID, interpreter string,
) {
	t.Helper()
	ctx := t.Context()
	fingerprint := strings.Repeat(agentID[len(agentID)-1:], 64)
	if _, err := repo.DB.ExecContext(ctx, `INSERT INTO agents(
		id,name,endpoint,status,certificate_pem,certificate_fingerprint,
		encrypted_identity,agent_protocol)
		VALUES(?,?,?,'active','certificate',?,'identity','agent/2')`,
		agentID, agentID, "https://agent.invalid", fingerprint,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(ctx, `INSERT INTO agent_pairings(
		agent_id,pairing_code_hash,agent_public_identity,agent_pin,
		server_public_identity,server_pin,encrypted_identity,state,
		expires_at,paired_at)
		VALUES(?,?,'public',?,'server-public',?,'identity','paired',
		9999999999,1)`, agentID,
		bytes.Repeat([]byte(agentID[len(agentID)-1:]), 32),
		fingerprint, fingerprint,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(
		ctx,
		"INSERT INTO agent_labels(agent_id,label) VALUES(?,'linux')",
		agentID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(ctx,
		`INSERT INTO agent_environment_labels(agent_id,environment_id)
		 VALUES(?,?)`, agentID, environmentID,
	); err != nil {
		t.Fatal(err)
	}
	addAgentInterpreter(t, repo, agentID, interpreter)
}

func TestRunnerMixedLocalAndAgentStepsSucceedInOrder(t *testing.T) {
	for _, state := range []string{"succeeded", "cleanup_unconfirmed"} {
		t.Run(state, func(t *testing.T) {
			testRunnerMixedLocalAndAgentSteps(t, state, false)
		})
	}
}

func TestRunnerQueuesRemoteAfterDiagnosticWriteFailure(t *testing.T) {
	testRunnerMixedLocalAndAgentSteps(t, "succeeded", true)
}

func watchTestRemoteWork(
	t *testing.T, repo *repository.Repository, agentID string,
) <-chan struct{} {
	t.Helper()
	wake, stopWatching := repo.WatchRemoteWork(agentID)
	t.Cleanup(stopWatching)
	return wake
}

func testRunnerMixedLocalAndAgentSteps(
	t *testing.T, terminalState string, rejectAnnouncement bool,
) {
	ctx := context.Background()
	repo, rnr, _ := setupRunnerHarness(t)
	repo.DB.SetMaxOpenConns(1)
	project, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "mixed-interpreters"},
	)
	if err != nil {
		t.Fatal(err)
	}
	environment, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "production"},
	)
	if err != nil {
		t.Fatal(err)
	}
	seedAgentWithInterpreter(t, repo, environment.ID, "agent-a", "bash")
	marker := filepath.Join(t.TempDir(), "order.txt")
	t.Setenv("PODMAN_MARKER", marker)
	steps, err := json.Marshal([]map[string]any{
		{
			"name": "local", "script_body": "print(1)",
			"interpreter":      "python3",
			"execution_target": "local",
			"container_image":  "example.com/worker:1",
			"sort_order":       1, "timeout_seconds": 5,
		},
		{
			"name": "remote", "script_body": "echo agent-ok",
			"interpreter":      "bash",
			"execution_target": "agent",
			"agent_selectors":  []string{"linux"},
			"sort_order":       2, "timeout_seconds": 86400,
			"max_retries": 10,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	release, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: project.ID, Version: "v1", StepsJson: string(steps),
	})
	if err != nil {
		t.Fatal(err)
	}
	created, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: release.ID, EnvironmentID: environment.ID, Status: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rejectAnnouncement {
		_, err := repo.DB.ExecContext(ctx, `
CREATE TRIGGER reject_queue_diagnostic BEFORE INSERT ON deployment_logs
WHEN NEW.line = 'step "remote": queued for 1 matching agent(s)'
BEGIN SELECT RAISE(ABORT, 'test diagnostic write failure'); END`)
		if err != nil {
			t.Fatal(err)
		}
	}
	wake := watchTestRemoteWork(t, repo, "agent-a")
	done := make(chan struct{})
	go func() {
		defer close(done)
		rnr.Run(ctx, created.Deployment.ID, release.ID, environment.ID)
	}()

	select {
	case <-wake:
	case <-time.After(5 * time.Second):
		t.Fatal("remote step was not queued after the local step")
	}
	// Both records must be durable when the agent wakes to claim its work.
	logs, err := repo.Queries.ListDeploymentLogsByDeployment(
		ctx,
		created.Deployment.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, log := range logs {
		if log.StepIndex.Valid && log.StepIndex.Int64 == 1 {
			lines = append(lines, log.Line)
		}
	}
	want := "Step waiting."
	if !rejectAnnouncement {
		want = `step "remote": queued for 1 matching agent(s)` + "\n" + want
	}
	if strings.Join(lines, "\n") != want {
		t.Fatalf("remote queue logs at claim time = %q, want %q", lines, want)
	}
	contents, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "local-python\n" {
		t.Fatalf(
			"local python3 step did not run before the agent step: %q",
			contents,
		)
	}
	if terminalState == "succeeded" {
		// The simulated agent publishes its unchanged workspace before success.
		input, err := repo.LoadStaging(
			ctx,
			db.GetStagingSnapshotParams{
				DeploymentID: created.Deployment.ID,
				StepIndex:    1,
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.SaveStaging(ctx, repository.StagingWrite{
			Key: db.GetStagingSnapshotParams{
				DeploymentID: created.Deployment.ID,
				StepIndex:    1,
				Producer:     "agent-a",
			},
			Source: input,
		}); err != nil {
			testutil.Close(t, input)
			t.Fatal(err)
		}
		if err := input.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repo.DB.ExecContext(ctx, `
UPDATE remote_step_runs SET state=?, started_at=unixepoch(),
finished_at=unixepoch() WHERE deployment_id=? AND step_index=1`,
		terminalState,
		created.Deployment.ID,
	); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deployment did not finish after the agent step succeeded")
	}
	deployment, err := repo.Queries.GetDeployment(ctx, created.Deployment.ID)
	if err != nil || deployment.Status != terminalState {
		t.Fatalf("deployment = %+v, error = %v", deployment, err)
	}
	runs, err := repo.Queries.ListRemoteStepRuns(
		ctx,
		db.ListRemoteStepRunsParams{
			DeploymentID: created.Deployment.ID, StepIndex: 1,
		},
	)
	if err != nil || len(runs) != 1 || runs[0].State != terminalState {
		t.Fatalf("remote runs = %+v, error = %v", runs, err)
	}
	assertMixedStepLifecycleLog(
		t,
		ctx,
		repo,
		created.Deployment.ID,
		terminalState,
	)
	if terminalState == "cleanup_unconfirmed" {
		if deployment.ContainerNamespace.Valid {
			t.Fatal("successful local cleanup left a namespace blocker")
		}
		if err := repo.Queries.ConfirmRemoteStepCleanup(
			ctx,
			db.ConfirmRemoteStepCleanupParams{
				AgentID: "agent-a",
				Now:     sql.NullInt64{Int64: time.Now().Unix(), Valid: true},
			},
		); err != nil {
			t.Fatal(err)
		}
		blocked, err := repo.Queries.HasUnconfirmedContainerCleanup(
			ctx,
			deployment.ID,
		)
		if err != nil || blocked != 0 {
			t.Fatalf(
				"reconciled cleanup remains blocked=%d error=%v",
				blocked,
				err,
			)
		}
	}
	contents, err = os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "local-python\n" {
		t.Fatalf("local step ran again after the agent step: %q", contents)
	}
}

func assertMixedStepLifecycleLog(
	t *testing.T,
	ctx context.Context,
	repo *repository.Repository,
	deploymentID int64,
	terminalState string,
) {
	t.Helper()
	logs, err := repo.Queries.ListDeploymentLogsByDeployment(
		ctx,
		deploymentID,
	)
	if err != nil {
		t.Fatal(err)
	}
	states := make(map[int64][]string)
	for _, log := range logs {
		if log.StepState.Valid {
			if !log.StepIndex.Valid {
				t.Fatal("step lifecycle event has no release step index")
			}
			states[log.StepIndex.Int64] = append(
				states[log.StepIndex.Int64],
				log.StepState.String,
			)
		}
	}
	// The query returns newest rows first.
	remoteState := "succeeded"
	if terminalState == "cleanup_unconfirmed" {
		remoteState = "failed"
	}
	if strings.Join(states[0], ",") != "succeeded,running" ||
		strings.Join(states[1], ",") != remoteState+",running,waiting" {
		t.Fatalf("local/agent lifecycle states=%v", states)
	}
}

func TestRunnerWaitsForEveryRemoteAgentBeforeContinuing(t *testing.T) {
	ctx := context.Background()
	repo, rnr, _ := setupRunnerHarness(t)
	repo.DB.SetMaxOpenConns(1)
	project, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "mixed"},
	)
	if err != nil {
		t.Fatal(err)
	}
	environment, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "production"},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, agentID := range []string{"agent-a", "agent-b"} {
		fingerprint := strings.Repeat(string(agentID[len(agentID)-1]), 64)
		if _, err := repo.DB.ExecContext(ctx, `
INSERT INTO agents(
    id,name,endpoint,status,certificate_pem,certificate_fingerprint,
    encrypted_identity
) VALUES(?,?,?,'active','certificate',?,'identity')`,
			agentID, agentID, "https://agent.invalid", fingerprint,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.DB.ExecContext(ctx, `
INSERT INTO agent_pairings(
    agent_id,pairing_code_hash,agent_public_identity,agent_pin,
    server_public_identity,server_pin,encrypted_identity,state,expires_at,paired_at
) VALUES(?,?,'public',?,'server-public',?,'identity',
    'paired',9999999999,1)`,
			agentID, bytes.Repeat([]byte(agentID[len(agentID)-1:]), 32),
			fingerprint, fingerprint,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.DB.ExecContext(
			ctx,
			"INSERT INTO agent_labels(agent_id,label) VALUES(?,'linux')",
			agentID,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.DB.ExecContext(ctx, `
INSERT INTO agent_environment_labels(agent_id,environment_id) VALUES(?,?)`,
			agentID, environment.ID,
		); err != nil {
			t.Fatal(err)
		}
		addAgentInterpreter(t, repo, agentID, "bash")
	}
	marker := filepath.Join(t.TempDir(), "order.txt")
	t.Setenv("PODMAN_MARKER", marker)
	steps, err := json.Marshal([]map[string]any{
		{
			"name": "before", "script_body": "echo before >> " + marker,
			"execution_target": "local",
			"container_image":  "example.com/worker:1",
		},
		{
			"name": "remote", "script_body": "echo remote",
			"execution_target": "agent", "agent_selectors": []string{"linux"},
			"timeout_seconds": 10,
		},
		{
			"name": "after", "script_body": "echo after >> " + marker,
			"execution_target": "local",
			"container_image":  "example.com/worker:1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	release, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: project.ID, Version: "v1", StepsJson: string(steps),
	})
	if err != nil {
		t.Fatal(err)
	}
	created, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: release.ID, EnvironmentID: environment.ID, Status: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	wake := watchTestRemoteWork(t, repo, "agent-a")
	done := make(chan struct{})
	go func() {
		defer close(done)
		rnr.Run(ctx, created.Deployment.ID, release.ID, environment.ID)
	}()

	select {
	case <-wake:
	case <-time.After(5 * time.Second):
		t.Fatal("remote step was not queued")
	}
	contents, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "before\n" {
		t.Fatalf("local order before remote completion = %q", contents)
	}
	runs, err := repo.Queries.ListRemoteStepRuns(
		ctx,
		db.ListRemoteStepRunsParams{
			DeploymentID: created.Deployment.ID, StepIndex: 1,
		},
	)
	if err != nil || len(runs) != 2 {
		t.Fatalf("remote runs = %+v, error = %v", runs, err)
	}
	base, err := repo.LoadStaging(
		ctx,
		db.GetStagingSnapshotParams{
			DeploymentID: created.Deployment.ID,
			StepIndex:    1,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Close(t, base)
	for _, run := range runs {
		if err := repo.SaveStaging(
			ctx,
			repository.StagingWrite{
				Key: db.GetStagingSnapshotParams{
					DeploymentID: created.Deployment.ID,
					StepIndex:    1,
					Producer:     run.AgentID,
				},
				Source: base,
			},
		); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repo.DB.ExecContext(ctx, `
UPDATE remote_step_runs SET state='succeeded', started_at=unixepoch(),
finished_at=unixepoch() WHERE deployment_id=? AND step_index=1`,
		created.Deployment.ID,
	); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deployment did not continue after every agent succeeded")
	}
	contents, err = os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "before\nafter\n" {
		t.Fatalf("final local order = %q", contents)
	}
	deployment, err := repo.Queries.GetDeployment(ctx, created.Deployment.ID)
	if err != nil || deployment.Status != "succeeded" ||
		!deployment.FinishedAt.Valid {
		t.Fatalf("deployment = %+v, error = %v", deployment, err)
	}
}

func TestRunnerRequestsCancellationBeforeTimeoutFailure(t *testing.T) {
	ctx := t.Context()
	repo, rnr, _ := setupRunnerHarness(t)
	repo.DB.SetMaxOpenConns(1)
	project, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "p"},
	)
	if err != nil {
		t.Fatal(err)
	}
	environment, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "e"},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, agentID := range []string{"a", "b"} {
		fingerprint := strings.Repeat(agentID[len(agentID)-1:], 64)
		if _, err := repo.DB.ExecContext(ctx, `INSERT INTO agents(
			id,name,endpoint,status,certificate_pem,certificate_fingerprint,
			encrypted_identity)
			VALUES(?,?,?,'active','certificate',?,'identity')`,
			agentID, agentID, "https://agent.invalid", fingerprint,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.DB.ExecContext(ctx, `INSERT INTO agent_pairings(
			agent_id,pairing_code_hash,agent_public_identity,agent_pin,
			server_public_identity,server_pin,encrypted_identity,state,
			expires_at,paired_at)
			VALUES(?,?,'public',?,'server-public',?,'identity','paired',
			9999999999,1)`, agentID, bytes.Repeat([]byte(agentID), 32),
			fingerprint, fingerprint,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.DB.ExecContext(
			ctx,
			"INSERT INTO agent_labels(agent_id,label) VALUES(?,'linux')",
			agentID,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := repo.DB.ExecContext(ctx,
			`INSERT INTO agent_environment_labels(agent_id,environment_id)
			 VALUES(?,?)`, agentID, environment.ID,
		); err != nil {
			t.Fatal(err)
		}
		addAgentInterpreter(t, repo, agentID, "bash")
	}
	steps, err := json.Marshal([]map[string]any{{
		"name": "remote", "script_body": "echo remote",
		"execution_target": "agent", "agent_selectors": []string{"linux"},
		"timeout_seconds": 1,
	}})
	if err != nil {
		t.Fatal(err)
	}
	release, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: project.ID, Version: "v1", StepsJson: string(steps),
	})
	if err != nil {
		t.Fatal(err)
	}
	created, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: release.ID, EnvironmentID: environment.ID, Status: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	wake := watchTestRemoteWork(t, repo, "a")
	done := make(chan struct{})
	go func() {
		defer close(done)
		rnr.Run(ctx, created.Deployment.ID, release.ID, environment.ID)
	}()
	select {
	case <-wake:
	case <-time.After(5 * time.Second):
		t.Fatal("remote step was not queued")
	}
	claimHash := sha256.Sum256([]byte("claim"))
	if _, err := repo.DB.ExecContext(ctx, `UPDATE remote_step_runs SET
		state='started', claim_token_hash=?, ciphertext='payload',
		claim_expires_at=unixepoch()+60, last_heartbeat_at=unixepoch(),
		started_at=unixepoch() WHERE deployment_id=? AND step_index=0
		AND agent_id='a'`,
		claimHash[:], created.Deployment.ID,
	); err != nil {
		t.Fatal(err)
	}
	// Issued work still times out when its waiting sibling is in maintenance.
	for _, agentID := range []string{"a", "b"} {
		if _, err := repo.SetAgentDraining(ctx, agentID, true); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		runs, err := repo.Queries.ListRemoteStepRuns(ctx,
			db.ListRemoteStepRunsParams{
				DeploymentID: created.Deployment.ID,
				StepIndex:    0,
			})
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) == 2 && runs[0].State == "cancel_requested" &&
			runs[1].State == "cancelled" {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("timeout did not request remote cancellation")
		case <-ticker.C:
		}
	}
	deployment, err := repo.Queries.GetDeployment(ctx, created.Deployment.ID)
	if err != nil || deployment.Status != "running" {
		t.Fatalf(
			"deployment before cancellation acknowledgement=%+v error=%v",
			deployment,
			err,
		)
	}
	select {
	case <-done:
		t.Fatal("deployment finished while an agent still owned active work")
	case <-time.After(500 * time.Millisecond):
	}
	changed, handled, err := repo.AcknowledgeRemoteStepCancellation(
		ctx,
		repository.RemoteLifecycleClaim{
			DeploymentID:   created.Deployment.ID,
			AgentID:        "a",
			ClaimTokenHash: claimHash[:],
		},
	)
	if err != nil || !changed || !handled {
		t.Fatalf(
			"acknowledge cancellation changed=%v handled=%v error=%v",
			changed,
			handled,
			err,
		)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal(
			"deployment did not finish after cancellation acknowledgement",
		)
	}
	runs, err := repo.Queries.ListRemoteStepRuns(ctx,
		db.ListRemoteStepRunsParams{
			DeploymentID: created.Deployment.ID,
			StepIndex:    0,
		})
	if err != nil || len(runs) != 2 || runs[0].State != "cancelled" ||
		runs[1].State != "cancelled" {
		t.Fatalf("remote runs=%+v error=%v", runs, err)
	}
	deployment, err = repo.Queries.GetDeployment(ctx, created.Deployment.ID)
	if err != nil || deployment.Status != "failed" {
		t.Fatalf(
			"deployment after cancellation acknowledgement=%+v error=%v",
			deployment,
			err,
		)
	}
}

// TestRunnerRequestsCancellationBeforeTimeoutFailurePython3 mirrors the
// bash cancellation test with a python3 agent-backed step: the step timeout
// must request remote cancellation instead of failing outright, and the
// deployment only finishes after the agent acknowledges.
func TestRunnerRequestsCancellationBeforeTimeoutFailurePython3(
	t *testing.T,
) {
	ctx := t.Context()
	repo, rnr, _ := setupRunnerHarness(t)
	repo.DB.SetMaxOpenConns(1)
	project, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "p"},
	)
	if err != nil {
		t.Fatal(err)
	}
	environment, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "e"},
	)
	if err != nil {
		t.Fatal(err)
	}
	seedAgentWithInterpreter(t, repo, environment.ID, "a", "python3")
	seedAgentWithInterpreter(t, repo, environment.ID, "b", "python3")
	steps, err := json.Marshal([]map[string]any{{
		"name": "remote", "script_body": "print('remote')",
		"interpreter":      "python3",
		"execution_target": "agent", "agent_selectors": []string{"linux"},
		"timeout_seconds": 1,
	}})
	if err != nil {
		t.Fatal(err)
	}
	release, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: project.ID, Version: "v1", StepsJson: string(steps),
	})
	if err != nil {
		t.Fatal(err)
	}
	created, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: release.ID, EnvironmentID: environment.ID, Status: "pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	wake := watchTestRemoteWork(t, repo, "a")
	done := make(chan struct{})
	go func() {
		defer close(done)
		rnr.Run(ctx, created.Deployment.ID, release.ID, environment.ID)
	}()
	select {
	case <-wake:
	case <-time.After(5 * time.Second):
		t.Fatal("remote step was not queued")
	}
	claimHash := sha256.Sum256([]byte("claim"))
	if _, err := repo.DB.ExecContext(ctx, `UPDATE remote_step_runs SET
		state='started', claim_token_hash=?, ciphertext='payload',
		claim_expires_at=unixepoch()+60, last_heartbeat_at=unixepoch(),
		started_at=unixepoch() WHERE deployment_id=? AND step_index=0
		AND agent_id='a'`,
		claimHash[:], created.Deployment.ID,
	); err != nil {
		t.Fatal(err)
	}
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		runs, err := repo.Queries.ListRemoteStepRuns(ctx,
			db.ListRemoteStepRunsParams{
				DeploymentID: created.Deployment.ID,
				StepIndex:    0,
			})
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) == 2 && runs[0].State == "cancel_requested" &&
			runs[1].State == "cancelled" {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("timeout did not request remote cancellation")
		case <-ticker.C:
		}
	}
	deployment, err := repo.Queries.GetDeployment(ctx, created.Deployment.ID)
	if err != nil || deployment.Status != "running" {
		t.Fatalf(
			"deployment before cancellation acknowledgement=%+v error=%v",
			deployment,
			err,
		)
	}
	select {
	case <-done:
		t.Fatal("deployment finished while an agent still owned active work")
	case <-time.After(500 * time.Millisecond):
	}
	changed, handled, err := repo.AcknowledgeRemoteStepCancellation(
		ctx,
		repository.RemoteLifecycleClaim{
			DeploymentID:   created.Deployment.ID,
			AgentID:        "a",
			ClaimTokenHash: claimHash[:],
		},
	)
	if err != nil || !changed || !handled {
		t.Fatalf(
			"acknowledge cancellation changed=%v handled=%v error=%v",
			changed,
			handled,
			err,
		)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal(
			"deployment did not finish after cancellation acknowledgement",
		)
	}
	runs, err := repo.Queries.ListRemoteStepRuns(ctx,
		db.ListRemoteStepRunsParams{
			DeploymentID: created.Deployment.ID,
			StepIndex:    0,
		})
	if err != nil || len(runs) != 2 || runs[0].State != "cancelled" ||
		runs[1].State != "cancelled" {
		t.Fatalf("remote runs=%+v error=%v", runs, err)
	}
	deployment, err = repo.Queries.GetDeployment(ctx, created.Deployment.ID)
	if err != nil || deployment.Status != "failed" {
		t.Fatalf(
			"deployment after cancellation acknowledgement=%+v error=%v",
			deployment,
			err,
		)
	}
}
