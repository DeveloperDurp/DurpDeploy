package migrate

import (
	"testing"

	"durpdeploy/internal/db"
)

// TestPostgres_InterpreterDefaultsAndConstraints mirrors
// TestSQLServer_SchemaParityDefaultsAndIndexes for the interpreter columns
// added by migrations 035/036.
func TestPostgres_InterpreterDefaultsAndConstraints(t *testing.T) {
	ctx := t.Context()
	dbConn := newPostgresTestDB(t)
	queries := db.New(dbConn)

	project, err := queries.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "interpreter-project"},
	)
	requireNoError(t, err, "create project")
	step, err := queries.CreateStep(ctx, db.CreateStepParams{
		ProjectID: project.ID, Name: "interpreter-step", ScriptBody: "echo hi",
	})
	requireNoError(t, err, "create step without interpreter")
	if step.Interpreter != "bash" {
		t.Fatalf("step interpreter = %q, want bash", step.Interpreter)
	}
	if _, err := dbConn.Exec(
		"UPDATE steps SET interpreter = ? WHERE id = ?", "ruby", step.ID,
	); err == nil {
		t.Fatal("update step with invalid interpreter succeeded")
	}
	if _, err := dbConn.Exec(
		"UPDATE steps SET interpreter = ? WHERE id = ?", "pwsh", step.ID,
	); err != nil {
		t.Fatalf("update step with pwsh interpreter: %v", err)
	}

	if _, err := dbConn.Exec(
		"INSERT INTO agents(id, name, endpoint) VALUES(?, ?, ?)",
		"agent1", "Agent One", "https://agent1",
	); err != nil {
		t.Fatalf("create agent: %v", err)
	}
	if _, err := dbConn.Exec(
		"INSERT INTO agent_interpreters(agent_id, interpreter) VALUES(?, ?)",
		"agent1", "python3",
	); err != nil {
		t.Fatalf("insert supported interpreter: %v", err)
	}
	if _, err := dbConn.Exec(
		"INSERT INTO agent_interpreters(agent_id, interpreter) VALUES(?, ?)",
		"agent1", "/bin/sh",
	); err == nil {
		t.Fatal("insert arbitrary interpreter succeeded")
	}
	if _, err := dbConn.Exec(
		"INSERT INTO agent_interpreters(agent_id, interpreter) VALUES(?, ?)",
		"agent1", "python3",
	); err == nil {
		t.Fatal("insert duplicate agent interpreter succeeded")
	}
}
