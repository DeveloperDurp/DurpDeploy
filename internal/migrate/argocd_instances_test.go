package migrate

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/pressly/goose/v3"

	"durpdeploy/internal/db"
	"durpdeploy/internal/testutil"
)

func TestArgoCDInstanceMigration(t *testing.T) {
	forEachRemoteClaimDatabase(t, testArgoCDInstanceMigration)
}

func testArgoCDInstanceMigration(t *testing.T, fixture remoteClaimTestDB) {
	t.Helper()
	fixture.baselineVersion = 82
	if fixture.gooseDialect == "mssql" {
		fixture.baselineVersion = 67
	}
	conn := fixture.openBaseline(t)
	defer testutil.Close(t, conn)
	q := db.New(conn)
	ctx := t.Context()

	var projectID, otherID int64
	err := conn.QueryRowContext(
		ctx, "INSERT INTO projects(name) VALUES (?) RETURNING id", "App",
	).Scan(&projectID)
	requireNoError(t, err, "create project")
	err = conn.QueryRowContext(
		ctx, "INSERT INTO projects(name) VALUES (?) RETURNING id", "Other",
	).Scan(&otherID)
	requireNoError(t, err, "create other project")
	project := db.Project{ID: projectID, Name: "App"}
	other := db.Project{ID: otherID, Name: "Other"}
	dev, err := q.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "dev"},
	)
	requireNoError(t, err, "create dev environment")
	prod, err := q.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "prod"},
	)
	requireNoError(t, err, "create prod environment")
	legacy := db.CreateArgoConnectionParams{
		ProjectID: project.ID, EnvironmentID: dev.ID,
		ConfigCiphertext: "legacy-ciphertext", IdentityJson: `{"app":"demo"}`,
		UpdatedAt: 42,
	}
	requireNoError(t, q.CreateArgoConnection(ctx, legacy), "seed legacy target")
	before, err := q.GetArgoConnectionForEnvironment(ctx,
		db.GetArgoConnectionForEnvironmentParams{
			ProjectID: project.ID, EnvironmentID: dev.ID,
		})
	requireNoError(t, err, "read target before upgrade")
	requireNoError(t, goose.UpTo(conn, ".", fixture.baselineVersion+1),
		"apply the ArgoCD instance migration")
	unbound, err := q.ListUnboundArgoConnections(ctx)
	requireNoError(t, err, "list legacy targets")
	if len(unbound) != 1 || unbound[0] != before {
		t.Fatal("migration changed the unbound legacy target")
	}
	_, err = conn.ExecContext(ctx, `INSERT INTO argocd_instances
		(id, name, endpoint, ca) VALUES ('pre-pin', 'Existing', 'https://argocd.example.test', '')`)
	requireNoError(t, err, "seed an instance before certificate enrollment")
	requireNoError(t, goose.UpTo(conn, ".", fixture.baselineVersion+2),
		"apply the certificate pin migration")
	instance, err := q.GetArgoInstance(ctx, "pre-pin")
	requireNoError(t, err, "load the existing instance")
	if instance.CertificatePin != "" {
		t.Fatal(
			"upgrade opted an existing instance into certificate enrollment",
		)
	}

	_, err = conn.ExecContext(ctx, `UPDATE argocd_instances SET
		certificate_pin = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
		WHERE id = 'pre-pin'`)
	requireNoError(t, err, "enroll a certificate")
	if err := goose.Down(conn, "."); err == nil {
		t.Fatal("downgrade discarded an enrolled certificate")
	}
	_, err = conn.ExecContext(ctx,
		"UPDATE argocd_instances SET certificate_pin = '' WHERE id = 'pre-pin'",
	)
	requireNoError(t, err, "remove the enrolled certificate")

	grant := seedArgoInstanceGrant(t, q, project.ID, dev.ID)
	legacy.ProjectID = other.ID
	requireNoError(t, q.CreateArgoConnection(ctx, legacy), "seed other target")
	legacy.ProjectID, legacy.EnvironmentID = project.ID, prod.ID
	requireNoError(t, q.CreateArgoConnection(ctx, legacy), "seed prod target")
	checkArgoInstanceBinding(
		t,
		conn,
		q,
		grant,
		other.ID,
		prod.ID,
		fixture.baselineVersion,
	)
}

func seedArgoInstanceGrant(
	t *testing.T, q *db.Queries, projectID, environmentID int64,
) db.CreateArgoInstanceGrantParams {
	t.Helper()
	ctx := t.Context()
	instance := db.CreateArgoInstanceParams{
		ID: "9edffea8-5016-4c52-9555-935ee8c71300", Name: "Shared",
		Endpoint: "https://argocd.example.test", Ca: "ca",
	}
	requireNoError(t, q.CreateArgoInstance(ctx, instance), "create instance")
	credential := db.CreateArgoInstanceCredentialParams{
		ID: "9edffea8-5016-4c52-9555-935ee8c71301", InstanceID: instance.ID,
		Name: "App", TokenCiphertext: "token-ciphertext",
	}
	requireNoError(t, q.CreateArgoInstanceCredential(ctx, credential),
		"create credential")
	grant := db.CreateArgoInstanceGrantParams{
		ID: "9edffea8-5016-4c52-9555-935ee8c71302", ProjectID: projectID,
		EnvironmentID: environmentID, CredentialID: credential.ID,
		IdentityJson: "{}",
	}
	requireNoError(t, q.CreateArgoInstanceGrant(ctx, grant), "create grant")
	row, err := q.GetArgoInstanceGrant(ctx, grant.ID)
	requireNoError(t, err, "read the grant and its catalog names")
	if row.InstanceID != instance.ID || row.InstanceName != instance.Name ||
		row.CredentialName != credential.Name || row.ProjectName != "App" ||
		row.EnvironmentName != "dev" {
		t.Fatal("grant did not resolve the expected instance and scope")
	}
	if err := q.DeleteArgoInstanceCredentials(ctx, instance.ID); err == nil {
		t.Fatal("deleted a credential with a retained grant")
	}
	return grant
}

func checkArgoInstanceBinding(
	t *testing.T,
	conn *sql.DB,
	q *db.Queries,
	grant db.CreateArgoInstanceGrantParams,
	otherProject, otherEnvironment, baselineVersion int64,
) {
	t.Helper()
	ctx := t.Context()
	for _, binding := range []db.CreateArgoInstanceBindingParams{
		{ProjectID: otherProject, EnvironmentID: grant.EnvironmentID, GrantID: grant.ID},
		{ProjectID: grant.ProjectID, EnvironmentID: otherEnvironment, GrantID: grant.ID},
	} {
		if err := q.CreateArgoInstanceBinding(ctx, binding); err == nil {
			t.Fatal("bound a grant outside its project and environment")
		}
	}
	binding := db.CreateArgoInstanceBindingParams{
		ProjectID: grant.ProjectID, EnvironmentID: grant.EnvironmentID,
		GrantID: grant.ID,
	}
	requireNoError(t, q.CreateArgoInstanceBinding(ctx, binding), "bind target")
	if _, err := q.DeleteArgoInstanceGrant(ctx, grant.ID); err == nil {
		t.Fatal("deleted a bound grant")
	}
	if err := goose.DownToContext(ctx, conn, ".", baselineVersion); err == nil {
		t.Fatal("rolled back the schema with an active binding")
	}
	row, err := q.GetArgoInstanceBinding(ctx, db.GetArgoInstanceBindingParams{
		ProjectID: grant.ProjectID, EnvironmentID: grant.EnvironmentID,
	})
	requireNoError(t, err, "read binding after rollback refusal")
	if row.GrantID != grant.ID {
		t.Fatal("rollback refusal changed the binding")
	}
	requireNoError(
		t,
		q.DeleteProject(ctx, grant.ProjectID),
		"delete bound project",
	)
	if _, err := q.GetArgoInstanceGrant(ctx, grant.ID); !errors.Is(
		err,
		sql.ErrNoRows,
	) {
		t.Fatalf("project deletion did not remove its grant: %v", err)
	}
	requireNoError(
		t,
		goose.DownContext(ctx, conn, "."),
		"roll back without bindings",
	)
}
