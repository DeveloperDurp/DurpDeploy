package runner

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/config"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/staging"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKeeperTarExportFailures(t *testing.T) {
	for _, approval := range []bool{false, true} {
		path := "remote staging"
		if approval {
			path = "artifact approval"
		}
		t.Run(path, func(t *testing.T) {
			checkKeeperTarExportFailures(t, approval)
		})
	}
}

func checkKeeperTarExportFailures(t *testing.T, approval bool) {
	t.Helper()
	r, repo, trace := podmanFixture(t, `
shift 2
case "$1" in info|ps|volume) exit 0;; esac
if [ "$1:$2:$3" = exec:keeper:sh ]; then
  if [ "$KEEPER_EXPORT_CASE" = startup ]; then rm -- "$0"; fi
  exit 0
fi
[ "$*" = 'exec keeper tar -cf - -C /stage .' ] || exit 97
case "$KEEPER_EXPORT_CASE" in
  consumer) exec cat /dev/zero;;
  exit) tar -b 1 -cf - -C "$(dirname "$PODMAN_TRACE")" plan review || exit 98
        exit 7;;
  cancel) printf started > "$PODMAN_TRACE"; exec sleep 30;;
esac
exit 99
`)
	dir := filepath.Dir(trace)
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "plan"), []byte("plan"), 0o600,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "review"), []byte(`{"create":1}`), 0o600,
	))
	settings := config.Defaults()
	settings.Limits.Staging.ArchiveBytes = 32 * 1024
	repo = repository.NewConfigured(repo.DB, settings)
	box, err := secret.NewBox(make([]byte, 32))
	require.NoError(t, err)
	repo.SetSecretBox(box)
	r.repo = repo

	dep := stagingDeployment(t, repo)
	started, err := repo.StartLocalDeployment(t.Context(), dep.ID)
	require.NoError(t, err)
	require.True(t, started)
	key := db.GetStagingSnapshotParams{DeploymentID: dep.ID}
	gateKey := db.GetArtifactGateParams{DeploymentID: dep.ID}
	stage := artifactStage{volume: "stage", keeper: "keeper"}
	export := func(ctx context.Context) error {
		if approval {
			_, err := r.captureArtifactGate(ctx, dep.ID, 0, deploymentStep{
				ApprovalArtifactPath: "plan",
				ApprovalReviewPath:   "review",
				ApprovalReviewFormat: "summary",
			}, stage)
			return err
		}
		return r.prepareRemoteStaging(ctx, remoteStagingInput{
			key: key, volume: stage,
		})
	}
	// Startup failure removes the fake runtime, so run that case last.
	for _, scenario := range []string{"consumer", "exit", "cancel", "startup"} {
		t.Run(scenario, func(t *testing.T) {
			t.Setenv("KEEPER_EXPORT_CASE", scenario)
			if scenario == "startup" && !approval {
				require.NoError(t, os.Remove(r.engine.binary))
			}
			err := runKeeperTarExport(t, scenario, trace, export)
			assertKeeperTarExportFailure(t, scenario, approval, err)
			_, err = repo.Queries.GetStagingSnapshot(t.Context(), key)
			require.ErrorIs(t, err, sql.ErrNoRows)
			_, err = repo.Queries.GetArtifactGate(t.Context(), gateKey)
			require.ErrorIs(t, err, sql.ErrNoRows)
		})
	}
}

func runKeeperTarExport(
	t *testing.T, scenario, trace string, export func(context.Context) error,
) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if scenario == "cancel" {
		done := make(chan error, 1)
		go func() { done <- export(ctx) }()
		started := func() bool {
			_, err := os.Stat(trace)
			return err == nil
		}
		assert.Eventually(t, started, 3*time.Second, time.Millisecond)
		cancel()
		err := <-done
		require.ErrorIs(t, ctx.Err(), context.Canceled)
		return err
	}
	err := export(ctx)
	require.NoError(t, ctx.Err())
	return err
}

func assertKeeperTarExportFailure(
	t *testing.T, scenario string, approval bool, err error,
) {
	t.Helper()
	if approval && scenario != "startup" {
		require.ErrorIs(t, err, repository.ErrArtifactGate)
	} else {
		require.NotErrorIs(t, err, repository.ErrArtifactGate)
	}
	if scenario == "startup" {
		require.ErrorIs(t, err, os.ErrNotExist)
	} else {
		// An ExitError proves that Wait reaped the child. The consumer case
		// also requires stdout to close before Wait can finish naturally.
		var exitErr *exec.ExitError
		require.ErrorAs(t, err, &exitErr)
		switch scenario {
		case "consumer":
			if approval {
				require.ErrorIs(t, err, artifact.ErrInvalid)
			} else {
				require.ErrorIs(t, err, staging.ErrInvalid)
			}
		case "exit":
			require.Equal(t, 7, exitErr.ExitCode())
			require.NotErrorIs(t, err, staging.ErrInvalid)
			require.NotErrorIs(t, err, artifact.ErrInvalid)
		}
	}
}
