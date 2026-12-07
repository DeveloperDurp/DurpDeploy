package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"durpdeploy/internal/db"

	"github.com/stretchr/testify/require"
)

func TestSocketWorkloadCreateAcknowledgement(t *testing.T) {
	for _, outcome := range []string{"created", "lost", "rejected", "never submitted", "dial failed"} {
		t.Run(outcome, func(t *testing.T) {
			r, repo, _ := podmanFixture(t, `
if [ "$3" = create ]; then
  [ "$CREATE_OUTCOME" != 'never submitted' ] || exit 125
  curl --silent --fail --unix-socket "${2#--url=unix://}" \
    -X POST http://runtime/v5.0.0/libpod/containers/create || exit 125
fi`)
			t.Setenv("CREATE_OUTCOME", outcome)
			deployment := stagingDeployment(t, repo)
			name := fmt.Sprintf("durpdeploy-%d-1-test", deployment.ID)
			stage := artifactStage{
				volume: fmt.Sprintf(
					"durpdeploy-artifact-%d-test",
					deployment.ID,
				),
			}
			r.staging[deployment.ID] = []artifactStage{stage}
			limits := repo.ResourceLimits().Staging
			receipt := podmanVolume{
				Name:   stage.volume,
				Driver: "local",
				Labels: map[string]string{
					"io.durpdeploy.namespace": r.engine.scope(),
				},
				Options: map[string]string{
					"type":   "tmpfs",
					"device": "tmpfs",
					"o": boundedStageTmpfs(
						deploymentStageCapacity(limits),
						limits.Entries,
					),
				},
			}
			path := filepath.Join(t.TempDir(), "podman.sock")
			listener, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			srv := &http.Server{
				Handler: http.HandlerFunc(
					func(w http.ResponseWriter, req *http.Request) {
						if req.URL.Path == "/v5.0.0/libpod/containers/create" {
							if outcome == "rejected" {
								w.WriteHeader(http.StatusBadRequest)
								_, _ = w.Write(
									[]byte(
										`{"response":400,"cause":"invalid argument","message":"rejected"}`,
									),
								)
								return
							}
							w.WriteHeader(http.StatusCreated)
							if outcome == "created" {
								_, _ = w.Write([]byte(strings.Repeat("a", 64)))
							}
							return
						}
						if req.URL.Path != "/v5.0.0/libpod/volumes/"+stage.volume+"/json" {
							w.WriteHeader(http.StatusNotFound)
							return
						}
						_ = json.NewEncoder(w).Encode(receipt)
					},
				),
			}
			go func() { _ = srv.Serve(listener) }()
			t.Cleanup(func() { _ = srv.Close() })
			r.engine.podmanAPI = newPodmanAPIClient(path)
			if outcome == "dial failed" {
				r.engine.podmanAPI = newPodmanAPIClient(path + ".missing")
			}
			if outcome == "created" {
				longDir := filepath.Join(t.TempDir(), strings.Repeat("d", 90))
				if err := os.Mkdir(longDir, 0700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("TMPDIR", longDir)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			err = r.prepareSingleUseAttempt(
				ctx,
				localStepAttempt{deploymentID: deployment.ID, handoff: stage},
				name,
				[]string{"create"},
				nil,
			)
			if (err == nil) != (outcome == "created") ||
				errors.Is(err, errPendingSocketCreate) != (outcome == "lost") {
				t.Fatalf("unexpected create result: %v", err)
			}
			pending, err := repo.Queries.ListContainerCreateIntents(
				t.Context(),
				r.engine.scope(),
			)
			if err != nil || (len(pending) > 0) != (outcome == "lost") {
				t.Fatalf("unexpected pending intents: %v, %v", pending, err)
			}
		})
	}
}

func TestSocketCreateRemainsProtectedAcrossRestart(t *testing.T) {
	r, repo, trace := podmanFixture(t, `
case "$3:$4" in
volume:ls) printf '%s\n' "$OWNED_STAGE" ;;
volume:rm) printf '%s\n' "$5" >> "$PODMAN_TRACE" ;;
esac`)
	deployment := stagingDeployment(t, repo)
	if err := os.WriteFile(trace, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := repo.DB.ExecContext(
		t.Context(),
		"UPDATE deployments SET status='cleanup_unconfirmed', container_namespace=? WHERE id=?",
		r.engine.scope(),
		deployment.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	volume := fmt.Sprintf("durpdeploy-artifact-%d-test", deployment.ID)
	t.Setenv("OWNED_STAGE", volume)
	path := filepath.Join(t.TempDir(), "podman.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	var published atomic.Bool
	srv := &http.Server{
		Handler: http.HandlerFunc(
			func(w http.ResponseWriter, req *http.Request) {
				if !published.Load() ||
					req.URL.Path != "/v5.0.0/libpod/volumes/"+volume+"/json" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_, _ = fmt.Fprintf(
					w,
					`{"Name":%q,"Labels":{"io.durpdeploy.artifact":"true","io.durpdeploy.namespace":%q}}`,
					volume,
					r.engine.scope(),
				)
			},
		),
	}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })
	r.engine.podmanAPI = newPodmanAPIClient(path)
	if _, err := r.beginSocketCreate(
		t.Context(),
		deployment.ID,
		"volume",
		volume,
	); err != nil {
		t.Fatal(err)
	}
	restarted := &DeploymentRunner{repo: repo, engine: r.engine}
	if err := restarted.reconcileAttempts(); err != nil {
		t.Fatal(err)
	}
	stored, err := repo.Queries.GetDeployment(t.Context(), deployment.ID)
	if err != nil || stored.Status != "cleanup_unconfirmed" {
		t.Fatalf(
			"lost create response cleared cleanup: %s, %v",
			stored.Status,
			err,
		)
	}
	raw, err := os.ReadFile(trace)
	if err != nil || strings.Contains(string(raw), volume) {
		t.Fatalf("uncertain volume swept: %q, %v", raw, err)
	}
	published.Store(true)
	if err := restarted.reconcileAttempts(); err != nil {
		t.Fatal(err)
	}
	stored, err = repo.Queries.GetDeployment(t.Context(), deployment.ID)
	if err != nil || stored.Status != "failed" {
		t.Fatalf(
			"confirmed create did not reconcile: %s, %v",
			stored.Status,
			err,
		)
	}
	raw, err = os.ReadFile(trace)
	if err != nil || !strings.Contains(string(raw), volume) {
		t.Fatalf("confirmed volume not swept: %q, %v", raw, err)
	}
}

func TestRecoveryRemovesExactImplicitStageAfterWorkloadCreate(t *testing.T) {
	for _, scenario := range []string{"confirmed", "lost", "pre-upgrade"} {
		t.Run(scenario, func(t *testing.T) {
			r, repo, trace := podmanFixture(t, `
case "$3:$4" in
volume:rm) printf '%s\n' "$5" >> "$PODMAN_TRACE" ;;
esac`)
			deployment := stagingDeployment(t, repo)
			name := fmt.Sprintf("durpdeploy-%d-1-test", deployment.ID)
			prefix := fmt.Sprintf("durpdeploy-artifact-%d-", deployment.ID)
			stage := prefix + strings.Repeat("a", 24)
			private := prefix + strings.Repeat("b", 24)
			var visible atomic.Bool
			path := filepath.Join(t.TempDir(), "api.sock")
			listener, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			srv := &http.Server{
				Handler: http.HandlerFunc(
					func(w http.ResponseWriter, req *http.Request) {
						switch req.URL.Path {
						case "/v5.0.0/libpod/containers/" + name + "/json":
							if visible.Load() {
								_, _ = fmt.Fprintf(
									w,
									`{"Name":%q,"Config":{"Labels":{"io.durpdeploy.attempt":%q,"io.durpdeploy.namespace":%q}},"Mounts":[{"Type":"volume","Name":%q,"Destination":"/stage"},{"Type":"volume","Name":%q,"Destination":"/ansible"}]}`,
									name,
									name,
									r.engine.scope(),
									stage,
									private,
								)
								return
							}
						case "/v5.0.0/libpod/volumes/" + stage + "/json",
							"/v5.0.0/libpod/volumes/" + private + "/json":
							volume := strings.TrimSuffix(
								strings.TrimPrefix(
									req.URL.Path,
									"/v5.0.0/libpod/volumes/",
								),
								"/json",
							)
							_, _ = fmt.Fprintf(
								w,
								`{"Name":%q,"Driver":"local"}`,
								volume,
							)
							return
						}
						w.WriteHeader(http.StatusNotFound)
					},
				),
			}
			go func() { _ = srv.Serve(listener) }()
			t.Cleanup(func() { _ = srv.Close() })
			r.engine.podmanAPI = newPodmanAPIClient(path)
			intent, err := r.beginWorkloadCreate(t.Context(), localStepAttempt{
				deploymentID: deployment.ID,
				handoff:      artifactStage{volume: stage},
				ansible: ansibleAttempt{
					stage: artifactStage{volume: private},
				},
			}, name)
			if err != nil {
				t.Fatal(err)
			}
			restarted := &DeploymentRunner{repo: repo, engine: r.engine}
			if scenario == "pre-upgrade" {
				// Schema 082 recorded a pending create without the mount names.
				if _, err := repo.DB.ExecContext(
					t.Context(),
					"DELETE FROM container_stage_claims",
				); err != nil {
					t.Fatal(err)
				}
			}
			if scenario != "confirmed" {
				if err := restarted.reconcileAttempts(); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(trace); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("swept unresolved mounts: %v", err)
				}
				visible.Store(true)
			} else if err := r.settleSocketCreate(t.Context(), intent); err != nil {
				t.Fatal(err)
			}
			if err := restarted.reconcileAttempts(); err != nil {
				t.Fatal(err)
			}
			removed, err := os.ReadFile(trace)
			if err != nil || !strings.Contains(string(removed), stage+"\n") ||
				!strings.Contains(string(removed), private+"\n") {
				t.Fatalf("unlabelled mounts survived: %q, %v", removed, err)
			}
			claims, err := repo.Queries.ListContainerStageClaims(
				t.Context(),
				r.engine.scope(),
			)
			if err != nil || len(claims) != 0 {
				t.Fatalf("outstanding claims: %v, %v", claims, err)
			}
		})
	}
}

func TestLiveStageClaimsWaitForMatchingCreateReceipt(t *testing.T) {
	r, repo, _ := podmanFixture(t, "")
	r.engine.localPodman = true
	r.engine.url = ""
	ctx := t.Context()
	deployment := stagingDeployment(t, repo)
	const volume = "durpdeploy-artifact-attempt-stage"
	const workload = "durpdeploy-stage-attempt"
	intent, err := r.beginWorkloadCreate(ctx, localStepAttempt{
		deploymentID: deployment.ID,
		handoff:      artifactStage{volume: volume},
	}, workload)
	require.NoError(t, err)

	wrong := intent
	wrong.ObjectName += "-different"
	require.ErrorIs(t, r.settleSocketCreate(ctx, wrong), errContainerCleanup)
	require.ErrorIs(
		t, r.releaseLiveStageClaims(ctx, deployment.ID), errContainerCleanup,
	)
	claims, err := repo.Queries.ListContainerStageClaims(ctx, r.engine.scope())
	require.NoError(t, err)
	require.Equal(t, []db.ContainerStageClaim{{
		DeploymentID: deployment.ID, Namespace: r.engine.scope(), VolumeName: volume,
	}}, claims)
	require.True(t, r.stageClaims[deployment.ID])

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	require.NoError(t, r.settleSocketCreate(cancelled, intent))
	require.NoError(t, r.releaseLiveStageClaims(ctx, deployment.ID))
	claims, err = repo.Queries.ListContainerStageClaims(ctx, r.engine.scope())
	require.NoError(t, err)
	require.Empty(t, claims)
	require.NotContains(t, r.stageClaims, deployment.ID)
}

func TestRestartStageCleanupRetainsClaimsUntilBusyVolumeCanBeRemoved(
	t *testing.T,
) {
	r, repo, _ := podmanFixture(t, `
case "$3:$4" in
volume:rm)
  test "$#" = 5 && test "$5" != "$BUSY_STAGE" || exit 125
  rm "$(dirname "$0")/$5.json";;
volume:exists) test -f "$(dirname "$0")/$5.json";;
esac`)
	ctx := t.Context()
	deployment := stagingDeployment(t, repo)
	const free = "durpdeploy-artifact-free"
	const busy = "durpdeploy-artifact-busy"
	for _, volume := range []string{free, busy} {
		require.NoError(
			t,
			r.engine.command(ctx, "volume", "create", volume).Run(),
		)
		require.NoError(t, repo.Queries.RecordContainerStageClaim(ctx,
			db.RecordContainerStageClaimParams{
				DeploymentID: deployment.ID,
				Namespace:    r.engine.scope(),
				VolumeName:   volume,
			},
		))
	}
	t.Setenv("BUSY_STAGE", busy)
	pending := make(map[int64]bool)
	require.NoError(t, r.reconcileStageClaims(ctx, pending))
	require.Equal(t, map[int64]bool{deployment.ID: true}, pending)
	claims, err := repo.Queries.ListContainerStageClaims(ctx, r.engine.scope())
	require.NoError(t, err)
	require.Len(t, claims, 2)
	_, exists, err := r.engine.inspectClaimedVolume(ctx, busy)
	require.NoError(t, err)
	require.True(t, exists)

	t.Setenv("BUSY_STAGE", "")
	clear(pending)
	require.NoError(t, r.reconcileStageClaims(ctx, pending))
	require.Empty(t, pending)
	claims, err = repo.Queries.ListContainerStageClaims(ctx, r.engine.scope())
	require.NoError(t, err)
	require.Empty(t, claims)
	for _, volume := range []string{free, busy} {
		_, exists, err := r.engine.inspectClaimedVolume(ctx, volume)
		require.NoError(t, err)
		require.False(t, exists, "staging volume %s survived cleanup", volume)
	}
}
