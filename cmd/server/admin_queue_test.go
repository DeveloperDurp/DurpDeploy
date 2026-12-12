package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
	"github.com/stretchr/testify/require"
)

type failingCLIWriter struct{}

func (failingCLIWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}

func TestQueueRecoveryCLI(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cli-queue.db")
	dsn := dbPath + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	t.Setenv("DURPDEPLOY_DB", dsn)

	conn, err := migrate.Run(dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	repo := repository.New(conn)
	ctx := t.Context()

	_, err = repo.Queries.CreateUser(ctx, db.CreateUserParams{
		Email: "admin@example.test", PasswordHash: "hash",
		Name: "Admin", Role: "admin",
	})
	require.NoError(t, err)
	_, err = repo.Queries.CreateUser(ctx, db.CreateUserParams{
		Email: "deployer@example.test", PasswordHash: "hash",
		Name: "Deployer", Role: "deployer",
	})
	require.NoError(t, err)
	project, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "cli-proj"},
	)
	require.NoError(t, err)
	env, err := repo.Queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "cli-env"},
	)
	require.NoError(t, err)
	rel, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: project.ID, Version: "v1", StepsJson: "[]",
	})
	require.NoError(t, err)
	_, err = repo.Queries.CreateAgent(ctx, db.CreateAgentParams{
		ID: "cli-agent", Name: "CLI Agent", Endpoint: "https://cli.invalid",
	})
	require.NoError(t, err)
	_, err = conn.ExecContext(
		ctx,
		"UPDATE agents SET status='active', certificate_pem='pem', certificate_fingerprint='0000000000000000000000000000000000000000000000000000000000000001', encrypted_identity='id' WHERE id='cli-agent'",
	)
	require.NoError(t, err)
	owner, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: rel.ID, EnvironmentID: env.ID, Status: "pending",
	})
	require.NoError(t, err)
	_, err = conn.ExecContext(
		ctx,
		"UPDATE deployments SET status='running', assigned_agent_id='cli-agent' WHERE id=?",
		owner.Deployment.ID,
	)
	require.NoError(t, err)
	_, err = conn.ExecContext(ctx, `INSERT INTO remote_deployment_claims
(deployment_id,agent_id,state,claim_token_hash,ciphertext,claim_expires_at,last_heartbeat_at,started_at)
VALUES(?,'cli-agent','started',zeroblob(32),'fixture',9999999999,1,1)`,
		owner.Deployment.ID)
	require.NoError(t, err)
	next, err := repo.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID: rel.ID, EnvironmentID: env.ID, Status: "pending",
	})
	require.NoError(t, err)

	var out, errBuf bytes.Buffer
	// Missing acknowledgment fails.
	code := runAdminQueueIO([]string{
		"resolve", "1", "--actor", "admin@example.test",
		"--reason", "host destroyed",
	}, &out, &errBuf)
	require.Equal(t, 1, code)
	require.Contains(t, errBuf.String(), "acknowledge-unconfirmed-cleanup")

	// Non-admin actor fails.
	out.Reset()
	errBuf.Reset()
	code = runAdminQueueIO([]string{
		"resolve", "1", "--actor", "deployer@example.test",
		"--acknowledge-unconfirmed-cleanup", "--reason", "host destroyed",
	}, &out, &errBuf)
	require.Equal(t, 1, code)
	require.Contains(t, errBuf.String(), "global admin role")

	// Active agent fails closed.
	out.Reset()
	errBuf.Reset()
	code = runAdminQueueIO([]string{
		"resolve", "1", "--actor", "admin@example.test",
		"--acknowledge-unconfirmed-cleanup", "--reason", "host destroyed",
	}, &out, &errBuf)
	require.Equal(t, 1, code)

	// Revoke agent mid-run, list diagnostics, then resolve.
	_, err = repo.RevokeAgent(ctx, "cli-agent")
	require.NoError(t, err)

	out.Reset()
	errBuf.Reset()
	code = runAdminQueueIO([]string{"list"}, &out, &errBuf)
	require.Equal(t, 0, code, errBuf.String())
	var diag struct {
		Status string                     `json:"status"`
		Slots  []repository.QueueRecovery `json:"slots"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &diag))
	require.Equal(t, "ok", diag.Status)
	require.Len(t, diag.Slots, 1)
	require.True(t, diag.Slots[0].CanResolveOrphaned)

	out.Reset()
	errBuf.Reset()
	code = runAdminQueueIO([]string{
		"resolve", "1", "--actor", "admin@example.test",
		"--acknowledge-unconfirmed-cleanup", "--reason", "CLI verified host terminated",
	}, &out, &errBuf)
	require.Equal(t, 0, code, errBuf.String())
	var res repository.QueueResolutionResult
	require.NoError(t, json.Unmarshal(out.Bytes(), &res))
	require.True(t, res.Changed)
	require.True(t, res.SlotReleased)
	require.EqualValues(t, 1, res.OverriddenRuns)
	require.Equal(t, []string{"cli-agent"}, res.OverriddenAgentIDs)

	promoted, err := repo.Queries.GetDeployment(ctx, next.Deployment.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", promoted.Status)

	var details string
	require.NoError(t, conn.QueryRowContext(
		ctx,
		`SELECT details FROM audit_log WHERE action='resolve_queue_slot' AND entity_id=?`,
		owner.Deployment.ID,
	).Scan(&details))
	require.Contains(t, details, `"source":"cli"`)
	require.Contains(t, details, "CLI verified host terminated")
}

func TestQueueRecoveryCLIValidationAndErrors(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cli-queue-errors.db")
	dsn := dbPath + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	t.Setenv("DURPDEPLOY_DB", dsn)

	conn, err := migrate.Run(dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	repo := repository.New(conn)
	_, err = repo.Queries.CreateUser(t.Context(), db.CreateUserParams{
		Email: "admin@example.test", PasswordHash: "hash",
		Name: "Admin", Role: "admin",
	})
	require.NoError(t, err)

	// Empty / unknown subcommand and runAdminQueue wrapper.
	require.Equal(t, 1, runAdminQueue(nil))
	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "missing subcommand",
			args:    nil,
			wantErr: "Usage: durpdeploy admin queue",
		},
		{
			name:    "unknown subcommand",
			args:    []string{"bogus"},
			wantErr: "unknown admin queue subcommand",
		},
		{
			name:    "list bad flag",
			args:    []string{"list", "--no-such-flag"},
			wantErr: "flag provided but not defined",
		},
		{
			name:    "list extra positional arg",
			args:    []string{"list", "extra"},
			wantErr: "Usage: durpdeploy admin queue list",
		},
		{
			name:    "resolve bad flag",
			args:    []string{"resolve", "--no-such-flag"},
			wantErr: "flag provided but not defined",
		},
		{
			name:    "resolve both positional and flag ID",
			args:    []string{"resolve", "1", "--deployment-id", "2"},
			wantErr: "either positionally or with --deployment-id",
		},
		{
			name:    "resolve too many positional args",
			args:    []string{"resolve", "1", "2"},
			wantErr: "Usage: durpdeploy admin queue resolve",
		},
		{
			name:    "resolve invalid ID",
			args:    []string{"resolve", "abc"},
			wantErr: "invalid deployment ID",
		},
		{
			name:    "resolve missing ID",
			args:    []string{"resolve", "--acknowledge-unconfirmed-cleanup"},
			wantErr: "positive deployment ID is required",
		},
		{
			name: "resolve invalid reason",
			args: []string{
				"resolve", "--actor", "admin@example.test",
				"--acknowledge-unconfirmed-cleanup", "--reason", "bad\nline",
				"1",
			},
			wantErr: "control characters",
		},
		{
			name: "resolve missing actor",
			args: []string{
				"resolve", "--deployment-id", "1",
				"--acknowledge-unconfirmed-cleanup", "--reason", "ok",
			},
			wantErr: "--actor <admin-email> is required",
		},
		{
			name: "resolve unknown actor",
			args: []string{
				"resolve", "1", "--actor", "nobody@example.test",
				"--acknowledge-unconfirmed-cleanup", "--reason", "ok",
			},
			wantErr: "admin user not found",
		},
		{
			name: "resolve unknown deployment",
			args: []string{
				"resolve", "99999", "--actor", "admin@example.test",
				"--acknowledge-unconfirmed-cleanup", "--reason", "ok",
			},
			wantErr: "deployment 99999 not found",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := runAdminQueueIO(tc.args, &out, &errBuf)
			require.Equal(t, 1, code)
			require.Contains(t, errBuf.String(), tc.wantErr)
		})
	}

	t.Run("list encode failure", func(t *testing.T) {
		var errBuf bytes.Buffer
		code := runAdminQueueIO([]string{"list"}, failingCLIWriter{}, &errBuf)
		require.Equal(t, 1, code)
		require.Contains(t, errBuf.String(), "encode diagnostics")
	})

	t.Run("resolve encode failure", func(t *testing.T) {
		project, err := repo.Queries.CreateProject(
			t.Context(),
			db.CreateProjectParams{Name: "enc-proj"},
		)
		require.NoError(t, err)
		env, err := repo.Queries.CreateEnvironment(
			t.Context(),
			db.CreateEnvironmentParams{Name: "enc-env"},
		)
		require.NoError(t, err)
		rel, err := repo.Queries.CreateRelease(
			t.Context(),
			db.CreateReleaseParams{
				ProjectID: project.ID, Version: "v1", StepsJson: "[]",
			},
		)
		require.NoError(t, err)
		dep, err := repo.CreateDeployment(
			t.Context(),
			db.CreateDeploymentParams{
				ReleaseID: rel.ID, EnvironmentID: env.ID, Status: "pending",
			},
		)
		require.NoError(t, err)
		require.NoError(t, repo.Queries.DeleteDeploymentSlot(
			t.Context(),
			dep.Deployment.ID,
		))
		require.NoError(t, repo.Queries.UpdateDeploymentStatus(
			t.Context(),
			db.UpdateDeploymentStatusParams{
				ID: dep.Deployment.ID, Status: "failed",
			},
		))
		var errBuf bytes.Buffer
		code := runAdminQueueIO([]string{
			"resolve", "--deployment-id", "1",
			"--actor", "admin@example.test",
			"--acknowledge-unconfirmed-cleanup", "--reason", "encode check",
		}, failingCLIWriter{}, &errBuf)
		require.Equal(t, 1, code)
		require.Contains(t, errBuf.String(), "encode result")
	})

	t.Run("bad database DSN fails list and resolve", func(t *testing.T) {
		t.Setenv(
			"DURPDEPLOY_DB",
			filepath.Join(t.TempDir(), "missing-dir", "sub", "db.sqlite"),
		)
		var out, errBuf bytes.Buffer
		require.Equal(t, 1, runAdminQueueIO([]string{"list"}, &out, &errBuf))
		require.Contains(t, errBuf.String(), "open database")

		errBuf.Reset()
		code := runAdminQueueIO([]string{
			"resolve", "1", "--actor", "admin@example.test",
			"--acknowledge-unconfirmed-cleanup", "--reason", "bad db",
		}, &out, &errBuf)
		require.Equal(t, 1, code)
		require.Contains(t, errBuf.String(), "open database")
	})
}
