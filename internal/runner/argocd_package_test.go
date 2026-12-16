package runner

import (
	"context"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/testutil"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestRunner_CanResumeArgoObservationAfterReadErrors(t *testing.T) {
	r, repo, _ := podmanFixture(t, "")
	dep := stagingDeployment(t, repo)
	ctx := t.Context()
	require.NoError(t, repo.Queries.SetArgoDeploymentOperation(ctx, dep.ID))
	require.NoError(t, repo.Queries.CreateArgoSyncRequest(ctx,
		db.CreateArgoSyncRequestParams{
			DeploymentID: dep.ID, OperationKey: "resume-test", SnapshotJson: "{}",
		}))
	started, err := repo.StartLocalDeployment(ctx, dep.ID)
	require.NoError(t, err)
	require.True(t, started)
	_, err = repo.Queries.UpdateArgoSyncObservation(ctx,
		db.UpdateArgoSyncObservationParams{
			DeploymentID: dep.ID, State: "observing", Phase: "Running",
		})
	require.NoError(t, err)
	repo.Queries = db.New(&deploymentReadFault{DBTX: repo.DB, firstFailure: 3})

	r.Run(ctx, dep.ID, dep.ReleaseID, dep.EnvironmentID)
	require.Empty(t, r.cancels)
	require.Empty(t, r.completionCancels)
	r.Run(ctx, dep.ID, dep.ReleaseID, dep.EnvironmentID)
	r.Run(ctx, dep.ID, dep.ReleaseID, dep.EnvironmentID)

	observed, err := repo.Queries.GetArgoSyncRequest(ctx, dep.ID)
	require.NoError(t, err)
	require.Equal(t, "uncertain", observed.State)
	require.Equal(t, "Unavailable", observed.Phase)
}

func argoWaitDatabaseDSN(t *testing.T, engine string) string {
	t.Helper()
	if engine == "SQLite" {
		return ":memory:?_pragma=foreign_keys(1)"
	}
	if engine == "SQLServer" {
		return testutil.SQLServerDSN(t)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	container, err := postgres.Run(ctx,
		"harbor.durp.info/dockerhub/library/postgres:16-alpine",
		postgres.WithDatabase("argo_wait"),
		postgres.WithUsername("fixture"),
		postgres.WithPassword(rand.Text()),
		testutil.PostgresStorage(),
		postgres.BasicWaitStrategies(),
	)
	testutil.CleanupContainer(t, container)
	require.NoError(t, err)
	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	return dsn
}

func TestArgoPackageWaitAcrossDatabases(t *testing.T) {
	for _, engine := range []string{"SQLite", "PostgreSQL", "SQLServer"} {
		t.Run(engine, func(t *testing.T) {
			connection, err := migrate.Run(argoWaitDatabaseDSN(t, engine))
			require.NoError(t, err)
			t.Cleanup(func() { testutil.Close(t, connection) })
			connection.SetMaxOpenConns(1)
			repo := repository.New(connection)
			project, err := repo.Queries.CreateProject(t.Context(),
				db.CreateProjectParams{Name: "argo-wait"})
			require.NoError(t, err)
			environment, err := repo.Queries.CreateEnvironment(t.Context(),
				db.CreateEnvironmentParams{Name: "dev"})
			require.NoError(t, err)
			release, err := repo.Queries.CreateRelease(t.Context(),
				db.CreateReleaseParams{
					ProjectID: project.ID, Version: "1.0.0", StepsJson: "[]",
				})
			require.NoError(t, err)
			deployment, err := repo.Queries.CreateDeployment(t.Context(),
				db.CreateDeploymentParams{
					ReleaseID: release.ID, EnvironmentID: environment.ID,
					Status: "running",
				})
			require.NoError(t, err)
			_, err = repo.DB.ExecContext(
				t.Context(),
				"INSERT INTO deployment_step_sources(deployment_id, steps_json) VALUES(?, '[]')",
				deployment.ID,
			)
			require.NoError(t, err)
			err = repo.Queries.CreateArgoSyncRequest(t.Context(),
				db.CreateArgoSyncRequestParams{
					DeploymentID: deployment.ID, OperationKey: "wait-test",
					ConfigCiphertext: "unused", ConfigKey: "unused",
					SnapshotJson: "{}",
				})
			require.NoError(t, err)
			request, err := repo.Queries.GetArgoSyncRequest(
				t.Context(), deployment.ID)
			require.NoError(t, err)
			runner := &DeploymentRunner{repo: repo, broker: NewLogBroker()}
			const message = "Source registration is unconfirmed. DurpDeploy will inspect it without repeating the write."
			runner.argoPackageWait(t.Context(), request, "uncertain",
				"Checking source registration", message)
			stored, err := repo.Queries.GetArgoSyncRequest(
				t.Context(), deployment.ID)
			require.NoError(t, err)
			require.Equal(t, "uncertain", stored.State)
			require.Equal(t, "Checking source registration", stored.Phase)
			require.Positive(t, stored.LastCheckedAt)
			runner.argoPackageWait(t.Context(), stored, "uncertain",
				"Checking source registration", message)
			logs, err := repo.Queries.ListDeploymentLogsByDeployment(
				t.Context(), deployment.ID)
			require.NoError(t, err)
			require.Len(t, logs, 1)
			require.Equal(t, message, strings.TrimSpace(logs[0].Line))
		})
	}
}
