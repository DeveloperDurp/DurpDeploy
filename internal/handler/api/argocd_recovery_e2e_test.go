//go:build e2e

package api_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/argocd/argocdtest"
	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/runner"
)

type argoCompletionReadFault struct {
	*sql.DB
	failNext atomic.Bool
	failed   chan struct{}
	query    string
}

func (d *argoCompletionReadFault) ExecContext(
	ctx context.Context, query string, args ...any,
) (sql.Result, error) {
	result, err := d.DB.ExecContext(ctx, query, args...)
	if err == nil &&
		strings.Contains(query, "-- name: UpdateArgoSyncObservation :") &&
		len(args) > 0 &&
		args[0] == "finished" {
		d.failNext.Store(true)
	}
	return result, err
}

func (d *argoCompletionReadFault) QueryRowContext(
	ctx context.Context, query string, args ...any,
) *sql.Row {
	if d.query != "" && strings.Contains(query, "-- name: "+d.query+" :") &&
		d.failNext.CompareAndSwap(true, false) {
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		close(d.failed)
		return d.DB.QueryRowContext(cancelled, query, args...)
	}
	return d.DB.QueryRowContext(ctx, query, args...)
}

func TestArgoCompletionReadFailureRecoversAPIE2E(t *testing.T) {
	for _, query := range []string{"GetArgoSyncRequest", "GetDeploymentVariableSnapshot", ""} {
		for _, cancelled := range []bool{false, true} {
			t.Run(
				fmt.Sprintf("query=%s/cancel=%t", query, cancelled),
				func(t *testing.T) {
					testArgoCompletionReadFailure(t, query, cancelled)
				},
			)
		}
	}
}

func testArgoCompletionReadFailure(t *testing.T, query string, cancelled bool) {
	t.Helper()
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	release := argoRelease(t, f)
	fault := &argoCompletionReadFault{
		DB:     f.h.repo.DB,
		failed: make(chan struct{}),
		query:  query,
	}
	f.h.repo.Queries = db.New(fault)
	blockArgoTerminalWrites(t, f)
	first, next := queuedArgoPair(t, f, upstream, release)
	firstPath := fmt.Sprintf("/api/v1/deployments/%d", first.ID)
	if query != "" {
		select {
		case <-fault.failed:
		case <-time.After(10 * time.Second):
			t.Fatal("completion did not encounter the injected read failure")
		}
	}
	waitArgoState(t, f, first.ID, "finished")
	var current db.Deployment
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"GET",
			firstPath,
			nil,
			200,
		),
		&current,
	)
	if current.Status != "running" || upstream.Posts() != 1 {
		t.Fatal("failed terminal persistence lost its running blocker")
	}
	want := "failed"
	if query == "" {
		want = "succeeded"
	}
	if cancelled {
		f.api(
			t,
			"POST",
			firstPath+"/cancel",
			nil,
			200,
		)
		want = "cancelled"
	}
	if _, err := f.h.repo.DB.ExecContext(t.Context(), "DROP TRIGGER reject_argo_terminal"); err != nil {
		t.Fatal(err)
	}
	waitVerificationStatus(t, f, first.ID, want)
	assertTerminalRetryStatus(
		t,
		f,
		firstPath,
		want,
	)
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"GET",
			fmt.Sprintf("/api/v1/deployments/%d", next.ID),
			nil,
			200,
		),
		&current,
	)
	if current.Status != "pending" || upstream.Posts() != 1 {
		t.Fatal(
			"completion did not advance the queue without replaying the ArgoCD request",
		)
	}
}

func blockArgoTerminalWrites(t *testing.T, f *artifactE2E) {
	t.Helper()
	if _, err := f.h.repo.DB.ExecContext(t.Context(), `
CREATE TRIGGER reject_argo_terminal BEFORE UPDATE OF status ON deployments
WHEN NEW.operation='argocd_sync' AND NEW.status IN ('succeeded','failed','cancelled')
BEGIN SELECT RAISE(FAIL, 'terminal write unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := f.h.repo.DB.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS reject_argo_terminal"); err != nil {
			t.Error(err)
		}
	})
}

func queuedArgoPair(
	t *testing.T,
	f *artifactE2E,
	upstream *argocdtest.Fixture,
	release db.Release,
) (db.Deployment, db.Deployment) {
	t.Helper()
	input := argoInput(t, f, release)
	started, resume := upstream.PauseNextGet(t)
	defer resume()
	var first, next db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", input, 201),
		&first,
	)
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("worker preflight did not pause")
	}
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", input, 201),
		&next,
	)
	if next.Status != "queued" {
		t.Fatal("second synchronization did not wait for the first")
	}
	return first, next
}

func waitArgoState(t *testing.T, f *artifactE2E, id int64, state string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		row, err := f.h.repo.Queries.GetArgoSyncRequest(t.Context(), id)
		if err == nil && row.State == state &&
			!f.h.runner.Broker().DeploymentActive(id) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("ArgoCD runner did not reach the expected persisted state")
}

func pollArgoNow(
	t *testing.T,
	f *artifactE2E,
	deployment db.Deployment,
	rnr *runner.DeploymentRunner,
) {
	t.Helper()
	row, err := f.h.repo.Queries.GetArgoSyncRequest(t.Context(), deployment.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.repo.Queries.UpdateArgoSyncObservation(t.Context(), db.UpdateArgoSyncObservationParams{
		DeploymentID: deployment.ID, State: row.State, Phase: row.Phase, LastCheckedAt: 0, ExpectedState: row.State,
	}); err != nil {
		t.Fatal(err)
	}
	rnr.Run(
		context.Background(),
		deployment.ID,
		deployment.ReleaseID,
		deployment.EnvironmentID,
	)
}

func TestArgoCancellationAndRecoveryAPIE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	release := argoRelease(t, f)
	input := argoInput(t, f, release)
	upstream.SetMode("running")
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", input, 201),
		&deployment,
	)
	waitArgoState(t, f, deployment.ID, "observing")
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/cancel", deployment.ID),
		nil,
		200,
	)
	current, err := f.h.repo.Queries.GetDeployment(t.Context(), deployment.ID)
	if err != nil || current.Status != "running" {
		t.Fatal(
			"cancellation claimed that an active external operation stopped",
		)
	}
	unsettled, err := f.h.repo.Queries.HasUnconfirmedContainerCleanup(
		t.Context(),
		deployment.ID,
	)
	if err != nil || unsettled != 1 {
		t.Fatal("external operation no longer blocks queue recovery")
	}
	upstream.Complete("Succeeded")
	pollArgoNow(t, f, deployment, f.h.runner)
	current, err = f.h.repo.Queries.GetDeployment(t.Context(), deployment.ID)
	if err != nil || current.Status != "cancelled" {
		t.Fatal("acknowledged external completion did not finish cancellation")
	}
	if upstream.Posts() != 1 {
		t.Fatal("cancellation resubmitted or terminated another operation")
	}
	testArgoResponseLossRecovery(t, f, upstream, release)
}

func testArgoResponseLossRecovery(
	t *testing.T,
	f *artifactE2E,
	upstream *argocdtest.Fixture,
	release db.Release,
) {
	t.Helper()
	var deployment db.Deployment
	// A lost response can hide an accepted and completed operation.
	upstream.SetMode("drop")
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/argocd/sync",
			argoInput(t, f, release),
			201,
		),
		&deployment,
	)
	waitArgoState(t, f, deployment.ID, "uncertain")
	upstream.Edit(func(app map[string]any) {
		status := app["status"].(map[string]any)
		status["resources"] = append(
			status["resources"].([]any),
			map[string]any{
				"group": "rbac.authorization.k8s.io", "kind": "Role",
				"name": "app:observer", "namespace": "application-dev", "status": "Synced",
			},
		)
	})
	failed, err := f.h.repo.Queries.FailOrphanedDeployments(
		t.Context(),
		sql.NullInt64{Int64: time.Now().Unix(), Valid: true},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range failed {
		if row.ID == deployment.ID {
			t.Fatal("startup recovery failed an unconfirmed ArgoCD operation")
		}
	}
	resumed := runner.New(f.h.repo, runner.NewLogBroker())
	t.Cleanup(resumed.KillAll)
	pending, err := f.h.repo.Queries.ListPendingDeployments(t.Context())
	if err != nil || len(pending) != 0 {
		t.Fatalf(
			"expected no pending deployments before recovery: %v (%v)",
			pending,
			err,
		)
	}
	queueCtx, stopQueue := context.WithCancel(t.Context())
	defer stopQueue()
	go resumed.ServeQueue(queueCtx)
	waitVerificationStatus(t, f, deployment.ID, "succeeded")
	stopQueue()
	current, err := f.h.repo.Queries.GetDeployment(t.Context(), deployment.ID)
	if err != nil || current.Status != "succeeded" || upstream.Posts() != 2 {
		t.Fatal("restart did not recover the accepted operation without replay")
	}

	// A response loss without a matching acknowledgement must remain blocked.
	upstream.SetMode("unconfirmed")
	decodeLifecycleTest(
		t,
		f.api(
			t,
			"POST",
			f.base()+"/argocd/sync",
			argoInput(t, f, release),
			201,
		),
		&deployment,
	)
	waitArgoState(t, f, deployment.ID, "uncertain")
	f.api(
		t,
		"POST",
		fmt.Sprintf("/api/v1/deployments/%d/cancel", deployment.ID),
		nil,
		200,
	)
	for i := 0; i < 2; i++ {
		pollArgoNow(t, f, deployment, f.h.runner)
	}
	current, err = f.h.repo.Queries.GetDeployment(t.Context(), deployment.ID)
	if err != nil || current.Status != "running" || upstream.Posts() != 3 {
		t.Fatal("uncertain operation was replayed or prematurely finalized")
	}
	unsettled, err := f.h.repo.Queries.HasUnconfirmedContainerCleanup(
		t.Context(),
		deployment.ID,
	)
	if err != nil || unsettled != 1 {
		t.Fatal("uncertain cancellation released the queue")
	}
}

func TestArgoStalePreflightCannotFinishSubmittedOperationAPIE2E(t *testing.T) {
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	release := argoRelease(t, f)
	input := argoInput(t, f, release)
	started, resume := upstream.PauseNextGet(t)
	upstream.SetMode("running")
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", input, 201),
		&deployment,
	)
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("worker preflight did not pause")
	}
	other := runner.New(f.h.repo, runner.NewLogBroker())
	t.Cleanup(other.KillAll)
	other.Run(
		context.Background(),
		deployment.ID,
		deployment.ReleaseID,
		deployment.EnvironmentID,
	)
	resume()
	waitArgoState(t, f, deployment.ID, "observing")
	current, err := f.h.repo.Queries.GetDeployment(t.Context(), deployment.ID)
	if err != nil || current.Status != "running" || upstream.Posts() != 1 {
		t.Fatal(
			"stale preflight finalized or replayed an active external operation",
		)
	}
	upstream.Complete("Succeeded")
	pollArgoNow(t, f, deployment, f.h.runner)
	current, err = f.h.repo.Queries.GetDeployment(t.Context(), deployment.ID)
	if err != nil || current.Status != "succeeded" || upstream.Posts() != 1 {
		t.Fatal("matching terminal acknowledgement did not finish once")
	}
}

func TestArgoConnectionChangeDuringPreflightAPIE2E(t *testing.T) {
	for _, change := range []string{"binding", "endpoint", "unlink"} {
		t.Run(change, func(t *testing.T) {
			testArgoConnectionChangeDuringPreflight(t, change)
		})
	}
}

func testArgoConnectionChangeDuringPreflight(t *testing.T, change string) {
	t.Helper()
	f := newArtifactE2E(t)
	upstream := argocdtest.New(t)
	saveArgoFixture(t, f, upstream)
	release := argoRelease(t, f)
	input := argoInput(t, f, release)
	started, resume := upstream.PauseNextGet(t)
	var replacement *argocdtest.Fixture
	var deployment db.Deployment
	decodeLifecycleTest(
		t,
		f.api(t, "POST", f.base()+"/argocd/sync", input, 201),
		&deployment,
	)
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("worker preflight did not pause")
	}
	if change == "unlink" {
		f.api(
			t,
			"DELETE",
			f.base()+"/argocd/connection?revision=1",
			nil,
			204,
		)
	} else {
		config, environmentID := upstream.Config, f.environment.ID
		revision := int64(1)
		if change == "binding" {
			var environment db.Environment
			decodeLifecycleTest(t, f.api(t, "POST", "/api/v1/environments", map[string]string{"name": "new-approval-binding"}, 201), &environment)
			environmentID = environment.ID
			revision = 0
			f.api(t, "DELETE", f.base()+"/argocd/connection?revision=1", nil, 204)
		} else {
			replacement = argocdtest.New(t)
			config = replacement.Config
		}
		settings := struct {
			argocd.Config
			EnvironmentID int64 `json:"environment_id"`
			Revision      int64 `json:"revision"`
		}{config, environmentID, revision}
		f.api(t, "PUT", f.base()+"/argocd/connection", settings, 200)
	}
	resume()
	f.completion(t, deployment.ID, events.DeploymentFailed)
	if upstream.Posts() != 0 {
		t.Fatal(
			"cached connection submitted after a committed connection change",
		)
	}
	if replacement != nil && replacement.Posts() != 0 {
		t.Fatal("pending request moved to a replacement endpoint")
	}
}
