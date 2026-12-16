package testutil

import (
	"context"
	"testing"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

func TestDisposableDatabaseStorage(t *testing.T) {
	for _, tc := range []struct {
		ci, runtime, profile string
		tmpfs                bool
	}{
		{"true", "docker", "", true},
		{"true", "docker", "controlled", false},
		{"true", "podman", "", false},
		{"", "docker", "", false},
	} {
		t.Run(tc.ci+"/"+tc.runtime+"/"+tc.profile, func(t *testing.T) {
			t.Setenv("GITLAB_CI", tc.ci)
			t.Setenv("DURPDEPLOY_CONTAINER_RUNTIME", tc.runtime)
			t.Setenv("DURPDEPLOY_RESILIENCE_PROFILE", tc.profile)
			var request testcontainers.GenericContainerRequest
			require.NoError(t, PostgresStorage().Customize(&request))
			_, postgresMount := request.Tmpfs["/var/lib/postgresql/data"]
			_, sqlServerMount := SQLServerTmpfs()["/var/opt/mssql/data"]
			require.Equal(t, tc.tmpfs, postgresMount)
			require.Equal(t, tc.tmpfs, sqlServerMount)
		})
	}
}

func TestCleanupContainerRemovesFailedStartup(t *testing.T) {
	testcontainers.SkipIfProviderIsNotHealthy(t)
	// Given: a database that starts but fails its readiness check.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var container *postgres.PostgresContainer
	t.Cleanup(func() { CleanupContainer(t, container) })

	// When: setup skips the test after a startup error.
	t.Run("startup failure", func(t *testing.T) {
		var err error
		container, err = postgres.Run(
			ctx,
			"harbor.durp.info/dockerhub/library/postgres:16-alpine",
			postgres.WithPassword("fixture-only"),
			PostgresStorage(),
			testcontainers.WithWaitStrategy(wait.ForLog(
				"deliberately absent readiness marker",
			).WithStartupTimeout(time.Second)),
		)
		CleanupContainer(t, container)
		require.NotNil(t, container)
		require.Error(t, err)
		if err != nil {
			t.Skip("expected startup failure")
		}
	})

	// Then: the partially started container is removed by the subtest.
	api, err := testcontainers.NewDockerClientWithOpts(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, api.Close()) })
	_, err = api.ContainerInspect(ctx, container.GetContainerID(),
		client.ContainerInspectOptions{})
	require.True(t, errdefs.IsNotFound(err),
		"container survived failed setup: %v", err)
}

func TestCleanupContainerRemovesContainerAfterContextCancellation(
	t *testing.T,
) {
	testcontainers.SkipIfProviderIsNotHealthy(t)
	// Given: a started database and a context canceled before teardown.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	container, err := postgres.Run(
		ctx,
		"harbor.durp.info/dockerhub/library/postgres:16-alpine",
		postgres.WithPassword("fixture-only"),
		PostgresStorage(),
		postgres.BasicWaitStrategies(),
	)
	CleanupContainer(t, container)
	require.NoError(t, err)

	// When: test-scoped cleanup runs after the startup context is canceled.
	t.Run("canceled context", func(t *testing.T) {
		CleanupContainer(t, container)
		cancel()
	})

	// Then: cleanup uses an independent context and removes the database.
	api, err := testcontainers.NewDockerClientWithOpts(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, api.Close()) })
	_, err = api.ContainerInspect(t.Context(), container.GetContainerID(),
		client.ContainerInspectOptions{})
	require.True(t, errdefs.IsNotFound(err),
		"container survived canceled context: %v", err)
}

func TestCleanupContainerAcceptsNilHandles(t *testing.T) {
	// Given: failures before a container handle can be returned.
	var container *postgres.PostgresContainer
	// When: cleanup is registered before checking the setup error.
	CleanupContainer(t, nil)
	CleanupContainer(t, container)
	// Then: cleanup completes without dereferencing either nil handle.
}

func TestSQLServerStartupFailureRegistersOwnership(t *testing.T) {
	testcontainers.SkipIfProviderIsNotHealthy(t)
	var owned testcontainers.Container
	registered := false
	t.Run("failed startup", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		// Bash exits without SQL Server readiness, after a container exists.
		container, _, err := StartSQLServer(ctx,
			"harbor.durp.info/dockerhub/library/bash:5.2",
			nil,
			func(c testcontainers.Container) {
				CleanupContainer(t, c)
				owned, registered = c, true
			},
		)
		require.Error(t, err)
		require.True(t, registered)
		require.NotNil(t, owned, "create startup failure fixture: %v", err)
		require.Equal(t, owned, container)
	})
	// Failed readiness still leaves cleanup responsible for the real handle.
	require.True(t, registered)
	require.NotNil(t, owned)
	api, err := testcontainers.NewDockerClientWithOpts(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, api.Close()) })
	_, err = api.ContainerInspect(t.Context(), owned.GetContainerID(),
		client.ContainerInspectOptions{})
	require.True(t, errdefs.IsNotFound(err),
		"container survived failed setup: %v", err)
}

func TestCleanupContainerDiscardsFixtureWithoutShutdownGrace(t *testing.T) {
	testcontainers.SkipIfProviderIsNotHealthy(t)
	// Given: an owned fixture that ignores graceful termination.
	container, err := testcontainers.GenericContainer(t.Context(),
		testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image: "harbor.durp.info/dockerhub/library/bash:5.2",
				Cmd: []string{"bash", "-c",
					"trap '' TERM; echo fixture-ready; exec sleep 300"},
				WaitingFor: wait.ForLog("fixture-ready"),
			},
			Started: true,
		})
	CleanupContainer(t, container)
	require.NoError(t, err)

	// When: assertions finish and cleanup discards the fixture.
	started := time.Now()
	t.Run("disposable fixture", func(t *testing.T) {
		CleanupContainer(t, container)
	})
	// Then: removal does not consume the default ten-second grace period.
	require.Less(t, time.Since(started), 8*time.Second)
	api, err := testcontainers.NewDockerClientWithOpts(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, api.Close()) })
	_, err = api.ContainerInspect(t.Context(), container.GetContainerID(),
		client.ContainerInspectOptions{})
	require.True(t, errdefs.IsNotFound(err),
		"disposable fixture survived cleanup: %v", err)
}
