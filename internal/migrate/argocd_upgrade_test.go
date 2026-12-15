package migrate

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/pressly/goose/v3"

	"durpdeploy/internal/db"
	"durpdeploy/internal/testutil"
)

func TestArgoCDEnvironmentTargetUpgradePreservesPublishedPackage(t *testing.T) {
	forEachRemoteClaimDatabase(t, testArgoCDEnvironmentTargetUpgrade)
}

func testArgoCDEnvironmentTargetUpgrade(
	t *testing.T,
	fixture remoteClaimTestDB,
) {
	t.Helper()
	fixture.baselineVersion = 79
	projectWriteVersion := int64(85)
	if fixture.gooseDialect == "mssql" {
		fixture.baselineVersion = 64
		projectWriteVersion = 70
	}
	releaseID, environmentID := seedScriptDeploymentBeforeArgoCD(t, fixture)
	targetEnvironmentID := seedLegacyArgoTarget(
		t,
		fixture,
		releaseID,
		environmentID,
	)
	rollBackArgoEnvironmentTargets(t, fixture)

	connection, err := Run(fixture.dsn)
	requireNoError(t, err, "upgrade the ArgoCD target schema")
	defer testutil.Close(t, connection)
	q := db.New(connection)
	release, err := q.GetRelease(t.Context(), releaseID)
	requireNoError(t, err, "read migrated release")
	target, err := q.GetArgoConnectionForEnvironment(t.Context(),
		db.GetArgoConnectionForEnvironmentParams{
			ProjectID: release.ProjectID, EnvironmentID: targetEnvironmentID,
		})
	requireNoError(t, err, "read migrated Application credentials")
	settings, err := q.GetArgoPackageConfig(
		t.Context(),
		db.GetArgoPackageConfigParams{
			ProjectID: release.ProjectID, EnvironmentID: targetEnvironmentID,
		},
	)
	requireNoError(t, err, "read migrated configuration")
	source, err := q.GetArgoPackageSourceByKey(t.Context(), "existing-source")
	requireNoError(t, err, "read retained source")
	bundle, err := q.GetArgoPackageBundle(t.Context(), "existing-bundle")
	requireNoError(t, err, "read retained immutable bundle")
	deployment, err := q.GetLatestArgoSyncForRelease(
		t.Context(),
		db.GetLatestArgoSyncForReleaseParams{
			ProjectID: release.ProjectID,
			ReleaseID: releaseID,
		},
	)
	requireNoError(t, err, "read retained deployment")
	operation, err := q.GetArgoPackageOperation(t.Context(), deployment.ID)
	requireNoError(t, err, "read retained deployment operation")
	if target.ConfigCiphertext != "encrypted-config" || target.Revision != 7 ||
		settings.OwnerKey != "original-owner" || settings.ActiveBundleID != bundle.ID ||
		source.EnvironmentID != 0 || source.CredentialCiphertext != "encrypted-source" || source.SourceKey != bundle.SourceKey ||
		source.SourceUrl != "https://deploy.example/argocd/sources/existing-source" ||
		bundle.ChartCiphertext != "encrypted-chart" || bundle.Published != 1 ||
		operation.BundleID != bundle.ID || deployment.EnvironmentID != environmentID {
		t.Fatal(
			"migration changed published source, target, bundle, or deployment",
		)
	}
	promoted, err := q.CountSuccessfulArgoPromotions(
		t.Context(),
		db.CountSuccessfulArgoPromotionsParams{
			ReleaseID: releaseID, EnvironmentID: environmentID,
			RequirePackage: 1,
			ArtifactKey:    bundle.ArtifactKey, ArtifactSha256: bundle.ArtifactSha256,
		},
	)
	requireNoError(t, err, "match the migrated promotion generation")
	if promoted != 1 {
		t.Fatalf(
			"expected the migrated generation to satisfy promotion, got %d",
			promoted,
		)
	}
	promoted, err = q.CountSuccessfulArgoPromotions(
		t.Context(),
		db.CountSuccessfulArgoPromotionsParams{
			ReleaseID: releaseID, EnvironmentID: environmentID,
			RequirePackage: 1, ArtifactSha256: "different-package-digest",
		},
	)
	requireNoError(t, err, "compare the requested package digest")
	if promoted != 0 {
		t.Fatal(
			"an empty legacy artifact key bypassed the package digest check",
		)
	}
	testSecondArgoTarget(t, q, release.ProjectID)
	testAppProjectWriteRollback(
		t, connection, bundle, deployment.ID, projectWriteVersion,
	)
}

func testAppProjectWriteRollback(
	t *testing.T,
	conn *sql.DB,
	bundle db.ArgocdPackageBundle,
	deploymentID, projectWriteVersion int64,
) {
	t.Helper()
	ctx := t.Context()
	requireNoError(t, goose.DownToContext(ctx, conn, ".", projectWriteVersion),
		"start rollback testing at the AppProject write migration")
	const definition = `{"app_project":{"name":"application-dev"}}`
	_, err := conn.ExecContext(
		ctx,
		"UPDATE argocd_package_bundles SET settings_key = 'replay-key', definition_json = ? WHERE id = ?",
		definition,
		bundle.ID,
	)
	requireNoError(t, err, "record the approved AppProject policy")
	if err := goose.DownContext(ctx, conn, "."); err == nil {
		t.Fatal(
			"downgrade accepted a pending AppProject rollout in ready phase",
		)
	}
	version, err := goose.GetDBVersionContext(ctx, conn)
	requireNoError(t, err, "read migration version after refused rollback")
	if version != projectWriteVersion {
		t.Fatalf("migration version after rollback refusal: got %d, want %d",
			version, projectWriteVersion)
	}
	_, err = conn.ExecContext(
		ctx,
		"UPDATE deployments SET status = 'cancelled' WHERE id = ?",
		deploymentID,
	)
	requireNoError(t, err, "cancel the deployment before the worker starts")
	q := db.New(conn)
	_, err = conn.ExecContext(ctx, `INSERT INTO argocd_package_bundles
		(id, project_id, release_id, connection_revision, environment_id,
		 environment_name, config_key, settings_key, owner_key, source_key,
		 artifact_repository_id, artifact_key, artifact_url, artifact_version,
		 artifact_sha256, artifact_size, chart_name, chart_version,
		 chart_sha256, chart_ciphertext, inventory_json, before_json,
		 definition_json, fingerprint, created_at)
		VALUES ('pending-app-project-plan', ?, ?, 0, ?, '', '', '', '', ?,
		 ?, '', '', '', '', 0, '', '', '', '', '', '', ?, '', 0)`,
		bundle.ProjectID, bundle.ReleaseID, bundle.EnvironmentID,
		bundle.SourceKey, bundle.ArtifactRepositoryID, definition)
	requireNoError(t, err, "save an unsubmitted AppProject plan")
	requireNoError(t, goose.DownContext(ctx, conn, "."),
		"roll back once pending AppProject work is cancelled")
	var pendingID string
	err = conn.QueryRowContext(
		ctx,
		"SELECT id FROM argocd_package_bundles WHERE id = ?",
		"pending-app-project-plan",
	).Scan(&pendingID)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("downgrade retained the unsubmitted AppProject plan: %v", err)
	}
	_, err = q.GetArgoPackageOperation(ctx, deploymentID)
	requireNoError(t, err, "preserve cancelled deployment history on downgrade")
	var retainedSettingsKey, retainedChart string
	err = conn.QueryRowContext(
		ctx,
		`SELECT settings_key, chart_ciphertext
		 FROM argocd_package_bundles WHERE id = ?`,
		bundle.ID,
	).Scan(&retainedSettingsKey, &retainedChart)
	requireNoError(t, err, "preserve the published bundle on downgrade")
	if retainedSettingsKey != "" ||
		retainedChart != bundle.ChartCiphertext {
		t.Fatal(
			"downgrade did not invalidate the old review or changed the retained chart",
		)
	}
}

func rollBackArgoEnvironmentTargets(t *testing.T, fixture remoteClaimTestDB) {
	t.Helper()
	connection, err := sql.Open(fixture.driverName, fixture.dsn)
	requireNoError(t, err, "open the legacy database for rollback testing")
	defer testutil.Close(t, connection)
	requireNoError(
		t,
		goose.UpToContext(
			t.Context(),
			connection,
			".",
			fixture.baselineVersion+1,
		),
		"apply the ArgoCD environment target migration",
	)
	requireNoError(t, goose.DownContext(t.Context(), connection, "."),
		"roll back the single ArgoCD target")
}

func testSecondArgoTarget(t *testing.T, q *db.Queries, projectID int64) {
	t.Helper()
	ctx := t.Context()
	environment, err := q.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "tst"},
	)
	requireNoError(t, err, "create a second environment")
	err = q.CreateArgoConnection(ctx, db.CreateArgoConnectionParams{
		ProjectID: projectID, EnvironmentID: environment.ID,
		ConfigCiphertext: "second-encrypted-config", IdentityJson: "{}",
	})
	requireNoError(t, err, "attach a second target to the project")
	targets, err := q.ListArgoConnections(ctx, projectID)
	requireNoError(t, err, "list both migrated and added targets")
	if len(targets) != 2 || targets[1].EnvironmentID != environment.ID {
		t.Fatalf("expected two targets and tst last, got %d", len(targets))
	}
}

func seedLegacyArgoTarget(
	t *testing.T, fixture remoteClaimTestDB, releaseID, environmentID int64,
) int64 {
	t.Helper()
	conn, err := sql.Open(fixture.driverName, fixture.dsn)
	requireNoError(t, err, "open legacy database")
	defer testutil.Close(t, conn)
	q := db.New(conn)
	ctx := t.Context()
	release, err := q.GetRelease(ctx, releaseID)
	requireNoError(t, err, "read existing release")
	prod, err := q.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{Name: "prod"},
	)
	requireNoError(t, err, "create the rebound production environment")
	seedLegacyArgoConfiguration(t, conn, release.ProjectID, prod.ID)
	repo, err := q.CreatePackageRepository(
		ctx,
		db.CreatePackageRepositoryParams{
			ProjectID: release.ProjectID, Name: "Packages",
			UrlTemplate: "https://packages.example/{version}.zip", AuthType: "noauth",
		},
	)
	requireNoError(t, err, "create legacy package repository")
	_, err = conn.ExecContext(ctx, `INSERT INTO argocd_package_bundles
		(id, project_id, release_id, connection_revision, environment_id,
		 environment_name, config_key, settings_key, owner_key, source_key,
		 artifact_repository_id, artifact_key, artifact_url, artifact_version,
		 artifact_sha256, artifact_size, chart_name, chart_version,
		 chart_sha256, chart_ciphertext, inventory_json, before_json,
		 definition_json, fingerprint, created_at)
		VALUES ('existing-bundle', ?, ?, 0, ?, 'dev', '', '', 'original-owner',
		 'existing-source', ?, '', '', '', 'legacy-package-digest', 0, '', '',
		 '', 'encrypted-chart', '', '', '', '', 0)`,
		release.ProjectID, releaseID, environmentID, repo.ID)
	requireNoError(t, err, "create legacy bundle")
	_, err = q.PublishArgoPackageBundle(ctx, "existing-bundle")
	requireNoError(t, err, "publish legacy bundle")
	var deploymentID int64
	err = conn.QueryRowContext(ctx, "SELECT id FROM deployments WHERE release_id = ?", releaseID).
		Scan(&deploymentID)
	requireNoError(t, err, "read legacy deployment")
	requireNoError(
		t,
		q.SetArgoDeploymentOperation(ctx, deploymentID),
		"set ArgoCD operation",
	)
	err = q.CreateArgoSyncRequest(ctx, db.CreateArgoSyncRequestParams{
		DeploymentID: deploymentID, OperationKey: "existing-operation",
	})
	requireNoError(t, err, "create legacy sync request")
	err = q.CreateArgoPackageOperation(ctx, db.CreateArgoPackageOperationParams{
		DeploymentID: deploymentID, BundleID: "existing-bundle",
	})
	requireNoError(t, err, "create legacy package operation")
	return prod.ID
}

func seedLegacyArgoConfiguration(
	t *testing.T,
	conn *sql.DB,
	projectID, environmentID int64,
) {
	t.Helper()
	ctx := t.Context()
	_, err := conn.ExecContext(ctx, `INSERT INTO argocd_connections
		(project_id, environment_id, config_ciphertext, identity_json, revision, updated_at)
		VALUES (?, ?, 'encrypted-config', '{}', 7, 1)`, projectID, environmentID)
	requireNoError(t, err, "create the legacy connection")
	_, err = conn.ExecContext(ctx, `INSERT INTO argocd_package_sources
		(project_id, source_key, source_url, credential_ciphertext, credential_hash)
		VALUES (?, 'existing-source', 'https://deploy.example/argocd/sources/existing-source',
		'encrypted-source', 'original-hash')`, projectID)
	requireNoError(t, err, "create the legacy source")
	_, err = conn.ExecContext(ctx, `INSERT INTO argocd_package_configs
		(project_id, manifest_path, owner_key, active_bundle_id)
		VALUES (?, 'manifests', 'original-owner', 'existing-bundle')`, projectID)
	requireNoError(t, err, "create the legacy package settings")
}

func TestArgoCDUpgradeAfterUnstartedClaimExpirations(t *testing.T) {
	forEachRemoteClaimDatabase(t, testArgoCDUpgradeAfterUnstartedClaims)
}

func testArgoCDUpgradeAfterUnstartedClaims(
	t *testing.T,
	fixture remoteClaimTestDB,
) {
	t.Helper()
	fixture.baselineVersion = 77
	if fixture.gooseDialect == "mssql" {
		fixture.baselineVersion = 62
	}
	releaseID, environmentID := seedScriptDeploymentBeforeArgoCD(t, fixture)
	conn, err := Run(fixture.dsn)
	requireNoError(t, err, "apply ArgoCD migrations")
	defer testutil.Close(t, conn)
	ctx := t.Context()
	var operation string
	err = conn.QueryRowContext(ctx, `SELECT operation FROM deployments
		WHERE release_id = ? AND environment_id = ?`, releaseID, environmentID).
		Scan(&operation)
	requireNoError(t, err, "read existing deployment after upgrade")
	if operation != "script" {
		t.Fatalf(
			"existing deployment operation: got %q, want script",
			operation,
		)
	}
	var count int
	for _, query := range []string{
		"SELECT COUNT(expired_claims) FROM remote_deployment_claims",
		"SELECT COUNT(*) FROM argocd_connections",
		"SELECT COUNT(*) FROM argocd_package_bundles",
	} {
		err = conn.QueryRowContext(ctx, query).Scan(&count)
		requireNoError(t, err, query)
	}
}

func seedScriptDeploymentBeforeArgoCD(
	t *testing.T,
	fixture remoteClaimTestDB,
) (releaseID, environmentID int64) {
	t.Helper()
	conn := fixture.openBaseline(t)
	defer testutil.Close(t, conn)
	ctx := t.Context()
	queries := db.New(conn)
	// The baseline predates the project repository default column.
	var projectID int64
	err := conn.QueryRowContext(ctx,
		"INSERT INTO projects(name) VALUES (?) RETURNING id",
		"Existing script project",
	).Scan(&projectID)
	requireNoError(t, err, "create baseline project")
	environment, err := queries.CreateEnvironment(
		ctx,
		db.CreateEnvironmentParams{
			Name: "dev",
		},
	)
	requireNoError(t, err, "create baseline environment")
	release, err := queries.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: projectID, Version: "v1", StepsJson: "[]",
	})
	requireNoError(t, err, "create baseline release")
	_, err = conn.ExecContext(ctx, `INSERT INTO deployments
		(release_id, environment_id, status) VALUES (?, ?, 'succeeded')`,
		release.ID, environment.ID,
	)
	requireNoError(t, err, "create existing script deployment")
	return release.ID, environment.ID
}
