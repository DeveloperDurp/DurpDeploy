package dispatch

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/mssqldriver"
	"durpdeploy/internal/pgdriver"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/testutil"
	"durpdeploy/internal/testutil/dbfixture"
)

var lifecyclePostgres, lifecycleSQLServer dbfixture.Server

func TestMain(m *testing.M) {
	status := m.Run()
	for _, server := range []*dbfixture.Server{
		&lifecyclePostgres, &lifecycleSQLServer,
	} {
		if err := server.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "remove dispatch fixture server:", err)
			status = 1
		}
	}
	os.Exit(status)
}

type lifecycleEngine struct {
	name   string
	dsn    string
	driver string
}

func provisionLifecycleEngine(t *testing.T, name string) lifecycleEngine {
	t.Helper()
	switch name {
	case "SQLite":
		return lifecycleEngine{
			name: name,
			dsn: "file:" + filepath.Join(t.TempDir(), "lifecycle.db") +
				"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)" +
				"&_pragma=journal_mode(WAL)",
			driver: "sqlite",
		}
	case "PostgreSQL":
		return lifecycleEngine{
			name:   name,
			dsn:    lifecyclePostgres.MigratedDSN(t, name, migrate.Run),
			driver: pgdriver.DriverName,
		}
	case "SQLServer":
		return lifecycleEngine{
			name:   name,
			dsn:    lifecycleSQLServer.MigratedDSN(t, name, migrate.Run),
			driver: mssqldriver.DriverName,
		}
	default:
		t.Fatalf("unknown lifecycle engine %q", name)
		return lifecycleEngine{}
	}
}

func openLifecycleEngine(
	t *testing.T,
	engine lifecycleEngine,
) (*repository.Repository, *repository.Repository) {
	t.Helper()
	openConnection := func() *sql.DB {
		t.Helper()
		conn, err := sql.Open(engine.driver, engine.dsn)
		if err != nil {
			t.Fatalf("open %s connection: %v", engine.name, err)
		}
		t.Cleanup(func() { testutil.Close(t, conn) })
		if err := conn.PingContext(t.Context()); err != nil {
			t.Fatalf("ping %s connection: %v", engine.name, err)
		}
		return conn
	}
	if engine.name == "SQLite" {
		primary, err := migrate.Run(engine.dsn)
		if err != nil {
			t.Fatalf("migrate %s: %v", engine.name, err)
		}
		t.Cleanup(func() { testutil.Close(t, primary) })
		return repository.New(primary), repository.New(openConnection())
	}
	return repository.New(openConnection()), repository.New(openConnection())
}

func seedExactDeadlineClaim(t *testing.T, repo *repository.Repository) {
	t.Helper()
	ctx := t.Context()
	project, err := repo.Queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "p"},
	)
	if err != nil {
		t.Fatal(err)
	}
	environment, err := repo.Queries.CreateEnvironment(ctx,
		db.CreateEnvironmentParams{Name: "e"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: project.ID, Version: "v1", StepsJson: "[]",
	}); err != nil {
		t.Fatal(err)
	}
	pin := strings.Repeat("a", 64)
	if _, err := repo.DB.ExecContext(ctx, `INSERT INTO agents
		(id,name,endpoint,status,certificate_pem,certificate_fingerprint,
		 encrypted_identity) VALUES(?,?,?,?,?,?,?)`, "race-agent", "race-agent",
		"https://agent", "active", "cert", pin, "cipher"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(ctx, `INSERT INTO agent_pairings
		(agent_id,pairing_code_hash,agent_public_identity,agent_pin,
		 server_public_identity,server_pin,encrypted_identity,state,
		 expires_at,paired_at) VALUES(?,?,?,?,?,?,?,?,?,?)`, "race-agent",
		make([]byte, 32), "agent", pin, "server", pin, "cipher", "paired",
		int64(9_999_999_999), int64(1)); err != nil {
		t.Fatal(err)
	}
	deployment, err := repo.Queries.CreateDeployment(
		ctx,
		db.CreateDeploymentParams{
			ReleaseID: 1, EnvironmentID: environment.ID, Status: "pending",
			AssignedAgentID: sql.NullString{String: "race-agent", Valid: true},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := repo.Queries.CreateRemoteDeploymentClaim(ctx,
		deployment.ID); err != nil || changed != 1 {
		t.Fatalf("create claim rows=%d error=%v", changed, err)
	}
	now, err := repo.Queries.CurrentUnixTime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := repo.ClaimRemoteDeployment(ctx,
		db.ClaimRemoteDeploymentParams{
			ClaimTokenHash: bytes.Repeat([]byte{1}, 32),
			Ciphertext:     sql.NullString{String: "ciphertext", Valid: true},
			ClaimExpiresAt: now, Now: now,
			DeploymentID: deployment.ID, AgentID: "race-agent",
		}); err != nil || changed != 0 {
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := repo.DB.ExecContext(ctx, `UPDATE remote_deployment_claims SET
		state='claimed',claim_token_hash=?,ciphertext=?,claim_expires_at=?,
		last_heartbeat_at=?,updated_at=? WHERE deployment_id=?`,
		bytes.Repeat([]byte{1}, 32), "ciphertext", now, now, now,
		deployment.ID); err != nil {
		t.Fatal(err)
	}
}
