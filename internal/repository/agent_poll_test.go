package repository_test

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/window"
	"github.com/stretchr/testify/require"

	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
)

func TestAgentPollCapabilityReplacementIsTransactional(t *testing.T) {
	// Given
	repo := remoteFixture(t)
	agent, err := repo.Queries.GetAgent(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}

	// When
	_, err = repo.RecordAgentPoll(
		t.Context(),
		db.HeartbeatAgentParams{
			Now: sql.NullInt64{Int64: 200, Valid: true},
			AgentVersion: sql.NullString{
				String: "invalid-report", Valid: true,
			},
			ID: "a",
			CertificateFingerprint: sql.NullString{
				String: agent.CertificateFingerprint.String, Valid: true,
			},
		},
		agentproto.PollRequest{
			ProtocolEnvelope: agentproto.ProtocolEnvelope{
				Protocol: agentproto.AgentV2,
			},
			SupportedInterpreters: []agentproto.Interpreter{
				"python3",
				"/bin/sh",
			},
		},
	)

	// Then
	if err == nil {
		t.Fatal("invalid capability report succeeded")
	}
	interpreters, queryErr := repo.Queries.ListAgentInterpreters(
		t.Context(),
		"a",
	)
	if queryErr != nil {
		t.Fatal(queryErr)
	}
	if !slices.Equal(interpreters, []string{"bash"}) {
		t.Fatalf("capabilities changed after rollback: %v", interpreters)
	}
	updated, queryErr := repo.Queries.GetAgent(t.Context(), "a")
	if queryErr != nil {
		t.Fatal(queryErr)
	}
	if updated.LastHeartbeatAt.Int64 != agent.LastHeartbeatAt.Int64 ||
		updated.AgentVersion.Valid {
		t.Fatalf("heartbeat changed after rollback: %+v", updated)
	}
}

func TestAgentPollCapabilityRemovalFailsWaitingRuns(t *testing.T) {
	// Given
	repo := remoteFixture(t)
	ctx := context.Background()
	agent, err := repo.Queries.GetAgent(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(ctx, `
INSERT INTO agent_environment_labels(agent_id, environment_id) VALUES('a', 2);
INSERT INTO agent_interpreters(agent_id, interpreter) VALUES('a', 'python3');
UPDATE agents SET agent_protocol = 'agent/2' WHERE id = 'a';
INSERT INTO agent_labels(agent_id, label) VALUES('a', 'other');
UPDATE deployments SET status = 'running' WHERE id = 3;
UPDATE deployment_steps SET interpreter = 'python3'
WHERE deployment_id = 3 AND step_index = 0;`); err != nil {
		t.Fatal(err)
	}
	created, err := repo.QueueRemoteStepRuns(ctx, 3, 0)
	if err != nil || created != 1 {
		t.Fatalf("queue runs=%d want=1; error=%v", created, err)
	}

	// When
	changed, err := repo.RecordAgentPoll(
		ctx,
		db.HeartbeatAgentParams{
			Now:                    sql.NullInt64{Int64: 200, Valid: true},
			AgentVersion:           sql.NullString{String: "v2", Valid: true},
			ID:                     "a",
			CertificateFingerprint: agent.CertificateFingerprint,
		},
		agentproto.PollRequest{
			ProtocolEnvelope: agentproto.ProtocolEnvelope{
				Protocol: agentproto.AgentV2,
			},
			SupportedInterpreters: []agentproto.Interpreter{
				agentproto.InterpreterBash,
			},
		},
	)

	// Then
	if err != nil || changed != 1 {
		t.Fatalf("poll rows=%d want=1; error=%v", changed, err)
	}
	runs, err := repo.Queries.ListRemoteStepRuns(
		ctx,
		db.ListRemoteStepRunsParams{DeploymentID: 3, StepIndex: 0},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].State != "failed" ||
		!runs[0].FinishedAt.Valid {
		t.Fatalf("runs=%+v want one finished failed run", runs)
	}
}

func TestFailedRemoteDeploymentClearsWindowHold(t *testing.T) {
	for _, cause := range []string{"capability loss", "revocation"} {
		t.Run(cause, func(t *testing.T) {
			repo := remoteFixture(t)
			ctx := t.Context()
			day := int(time.Now().AddDate(0, 0, 2).Weekday())
			require.NoError(
				t,
				repo.SetDeploymentWindows(ctx, 1, 0, window.Policy{
					Mode: window.Custom, Windows: []window.Window{
						{Days: []int{day}, Start: "09:00", End: "10:00"},
					},
				}),
			)
			require.NoError(t, repo.ReconcileDeploymentQueues(ctx))
			held, err := repo.Queries.GetDeployment(ctx, 1)
			require.NoError(t, err)
			require.Equal(t, "queued", held.Status)
			require.Positive(t, held.WindowOpensAt)

			if cause == "revocation" {
				_, err = repo.RevokeAgent(ctx, "a")
			} else {
				agent, getErr := repo.Queries.GetAgent(ctx, "a")
				require.NoError(t, getErr)
				_, err = repo.RecordAgentPoll(ctx, db.HeartbeatAgentParams{
					ID: "a", Now: ni(200), CertificateFingerprint: agent.CertificateFingerprint,
				}, agentproto.PollRequest{
					ProtocolEnvelope:      agentproto.ProtocolEnvelope{Protocol: agentproto.AgentV2},
					SupportedInterpreters: []agentproto.Interpreter{agentproto.InterpreterPython3},
				})
			}
			require.NoError(t, err)
			failed, err := repo.Queries.GetDeployment(ctx, 1)
			require.NoError(t, err)
			require.Equal(t, "failed", failed.Status)
			require.Zero(t, failed.WindowOpensAt)
		})
	}
}
