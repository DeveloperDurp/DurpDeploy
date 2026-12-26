package runner

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/events"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/verification"
)

func TestShutdownDrainsTerminalRetries(t *testing.T) {
	for _, scenario := range []struct {
		name, requested, expected string
		cancelled                 bool
	}{
		{"success", "succeeded", "succeeded", false},
		{"failure", "failed", "failed", false},
		{"cancellation", "succeeded", "cancelled", true},
		{"cleanup uncertainty", "cleanup_unconfirmed", "cleanup_unconfirmed", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			r, repo, dep := terminalShutdownFixture(t)
			cancelCtx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if _, persisted := r.persistCompletion(t.Context(), cancelCtx,
				dep.ID, scenario.requested,
				scenario.requested != "cleanup_unconfirmed"); persisted {
				t.Fatal("terminal write unexpectedly succeeded")
			}
			if scenario.cancelled {
				cancel()
			}
			done := make(chan struct{})
			go func() {
				r.KillAll()
				close(done)
			}()
			select {
			case <-done:
				t.Error("shutdown returned before the terminal write persisted")
			case <-time.After(50 * time.Millisecond):
			}
			if _, err := repo.DB.ExecContext(t.Context(),
				"DROP TRIGGER reject_shutdown_terminal"); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal(
					"shutdown did not finish after database access returned",
				)
			}
			stored, err := repo.Queries.GetDeployment(t.Context(), dep.ID)
			if err != nil || stored.Status != scenario.expected ||
				!stored.FinishedAt.Valid {
				t.Fatalf("deployment after shutdown: %+v %v", stored, err)
			}
		})
	}
}

func TestShutdownTerminalRetryDeadline(t *testing.T) {
	r, repo, dep := terminalShutdownFixture(t)
	if _, persisted := r.persistCompletion(t.Context(), t.Context(),
		dep.ID, "succeeded", true); persisted {
		t.Fatal("terminal write unexpectedly succeeded")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		r.killAll(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not cancel its outstanding retry")
	}
	if ctx.Err() == nil {
		t.Fatal("shutdown returned before its retry deadline")
	}
	if _, err := repo.DB.ExecContext(t.Context(),
		"DROP TRIGGER reject_shutdown_terminal"); err != nil {
		t.Fatal(err)
	}
	// A retry must not write after shutdown has returned and DB close is safe.
	time.Sleep(1100 * time.Millisecond)
	stored, err := repo.Queries.GetDeployment(t.Context(), dep.ID)
	if err != nil || stored.Status != "running" || stored.FinishedAt.Valid {
		t.Fatalf("shutdown lost durable recovery state: %+v %v", stored, err)
	}
	if _, err := repo.Queries.FailOrphanedDeployments(t.Context(),
		sql.NullInt64{Int64: time.Now().Unix(), Valid: true}); err != nil {
		t.Fatal(err)
	}
	stored, err = repo.Queries.GetDeployment(t.Context(), dep.ID)
	if err != nil || stored.Status != "failed" || !stored.FinishedAt.Valid {
		t.Fatalf("startup recovery failed: %+v %v", stored, err)
	}
}

func TestShutdownClosesTerminalRetryAdmission(t *testing.T) {
	r, repo, dep := terminalShutdownFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var work sync.WaitGroup
	work.Go(func() {
		r.persistCompletion(ctx, ctx, dep.ID, "succeeded", true)
	})
	work.Go(func() { r.killAll(ctx) })
	work.Wait()
	// A delayed Run failure after shutdown cannot launch another worker.
	r.persistCompletion(ctx, ctx, dep.ID, "failed", true)
	r.mu.Lock()
	remaining := len(r.completionCancels)
	r.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("shutdown left %d retry workers registered", remaining)
	}
	if _, err := repo.DB.ExecContext(t.Context(),
		"DROP TRIGGER reject_shutdown_terminal"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	stored, err := repo.Queries.GetDeployment(t.Context(), dep.ID)
	if err != nil || stored.Status != "running" || stored.FinishedAt.Valid {
		t.Fatalf("late completion changed recovery state: %+v %v", stored, err)
	}
}

func terminalShutdownFixture(t *testing.T) (
	*DeploymentRunner, *repository.Repository, db.Deployment,
) {
	t.Helper()
	r, repo, _ := podmanFixture(t, "")
	dep := stagingDeployment(t, repo)
	if err := repo.Queries.UpdateDeploymentStatus(t.Context(), db.UpdateDeploymentStatusParams{
		ID: dep.ID, Status: "running",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(t.Context(), `
CREATE TRIGGER reject_shutdown_terminal BEFORE UPDATE OF status ON deployments
WHEN NEW.status IN ('succeeded','failed','cancelled','cleanup_unconfirmed')
BEGIN SELECT RAISE(FAIL, 'terminal write unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	return r, repo, dep
}

func TestUnregisterCancelIfTokenPreservesSuccessor(t *testing.T) {
	r := &DeploymentRunner{
		cancels:      make(map[int64]context.CancelFunc),
		cancelTokens: make(map[int64]uint64),
	}
	cancelled := false
	r.cancels[7] = func() { cancelled = true }
	r.cancelTokens[7] = 2

	// Exiting older invocation (token 1) must not remove successor (token 2).
	r.unregisterCancelIfToken(7, 1)
	if _, ok := r.cancels[7]; !ok {
		t.Fatal("stale token deleted successor cancel handler")
	}
	if err := r.Cancel(7); err != nil || !cancelled {
		t.Fatalf("successor cancel failed: cancelled=%v err=%v", cancelled, err)
	}
	r.unregisterCancelIfToken(7, 2)
	if _, ok := r.cancels[7]; ok {
		t.Fatal("matching token failed to remove cancel handler")
	}
}

func TestTerminalRetryKeepsCancelHandlerReachable(t *testing.T) {
	r, repo, dep := terminalShutdownFixture(t)
	runCtx, cancel := context.WithCancel(t.Context())
	r.mu.Lock()
	r.nextCancelToken++
	token := r.nextCancelToken
	runCtx = withCancelToken(runCtx, token)
	r.cancelTokens = map[int64]uint64{dep.ID: token}
	r.cancels[dep.ID] = cancel
	r.mu.Unlock()

	if _, persisted := r.persistCompletion(
		t.Context(), runCtx, dep.ID, "succeeded", true,
	); persisted {
		t.Fatal("terminal write unexpectedly succeeded")
	}
	if err := r.Cancel(dep.ID); err != nil {
		t.Fatalf("cancel rejected during terminal retry: %v", err)
	}
	if _, err := repo.DB.ExecContext(
		t.Context(), "DROP TRIGGER reject_shutdown_terminal",
	); err != nil {
		t.Fatal(err)
	}
	r.KillAll()
	stored, err := repo.Queries.GetDeployment(t.Context(), dep.ID)
	if err != nil || stored.Status != "cancelled" {
		t.Fatalf("deployment after retry cancel = %+v %v", stored, err)
	}
	r.mu.Lock()
	_, stillRegistered := r.cancels[dep.ID]
	r.mu.Unlock()
	if stillRegistered {
		t.Fatal("cancel handler remained registered after retry finished")
	}
}

func TestShutdownPreservesCompletedDeploymentRetryOutcome(t *testing.T) {
	r, repo, _ := podmanFixture(t, "")
	dep := stagingDeployment(t, repo)
	if _, err := repo.DB.ExecContext(t.Context(), `
CREATE TRIGGER reject_shutdown_run_terminal BEFORE UPDATE OF status ON deployments
WHEN NEW.status IN ('succeeded', 'failed')
BEGIN SELECT RAISE(FAIL, 'terminal write unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	r.Run(t.Context(), dep.ID, dep.ReleaseID, dep.EnvironmentID)
	done := make(chan struct{})
	go func() {
		r.KillAll()
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	if _, err := repo.DB.ExecContext(
		t.Context(), "DROP TRIGGER reject_shutdown_run_terminal",
	); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown timed out waiting for terminal retry")
	}
	stored, err := repo.Queries.GetDeployment(t.Context(), dep.ID)
	if err != nil || stored.Status != "succeeded" {
		t.Fatalf("shutdown overwrote completed retry outcome: %+v %v",
			stored, err)
	}
}

func TestQueueShutdownPreservesCompletedDeploymentRetryOutcome(t *testing.T) {
	r, repo, _ := podmanFixture(t, "")
	dep := stagingDeployment(t, repo)
	if _, err := repo.DB.ExecContext(t.Context(), `
CREATE TRIGGER reject_queue_shutdown_terminal BEFORE UPDATE OF status ON deployments
WHEN NEW.status IN ('succeeded', 'failed')
BEGIN SELECT RAISE(FAIL, 'terminal write unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	queueCtx, stopQueue := context.WithCancel(t.Context())
	defer stopQueue()
	go r.ServeQueue(queueCtx)

	deadline := time.Now().Add(5 * time.Second)
	for {
		r.mu.Lock()
		_, retrying := r.completionCancels[dep.ID]
		r.mu.Unlock()
		if retrying {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("queue-launched deployment did not enter terminal retry")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Mirror main.go shutdown order: cancel queue context before KillAll.
	stopQueue()
	done := make(chan struct{})
	go func() {
		r.KillAll()
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	if _, err := repo.DB.ExecContext(
		t.Context(), "DROP TRIGGER reject_queue_shutdown_terminal",
	); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown timed out waiting for terminal retry")
	}
	stored, err := repo.Queries.GetDeployment(t.Context(), dep.ID)
	if err != nil || stored.Status != "succeeded" {
		t.Fatalf("queue shutdown overwrote completed retry outcome: %+v %v",
			stored, err)
	}
}

func TestArgoPendingRetiresCompletionWithoutBlockingSuccessor(t *testing.T) {
	r, repo, dep := terminalShutdownFixture(t)
	if _, err := repo.DB.ExecContext(t.Context(),
		"DROP TRIGGER reject_shutdown_terminal"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(t.Context(),
		"UPDATE deployments SET operation='argocd_sync' WHERE id=?",
		dep.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.DB.ExecContext(t.Context(), `
INSERT INTO argocd_sync_requests(
	deployment_id, config_ciphertext, config_key, snapshot_json,
	operation_key, actor_id, state, created_at
) VALUES (?, 'cipher', 'cfg', '{}', 'op-1', 1, 'observing', 1)`,
		dep.ID); err != nil {
		t.Fatal(err)
	}

	// Initial ErrArgoPending must release only its own token, never a newer run.
	_, oldCancel := context.WithCancel(t.Context())
	defer oldCancel()
	r.mu.Lock()
	r.nextCancelToken++
	oldToken := r.nextCancelToken
	r.cancelTokens = map[int64]uint64{dep.ID: oldToken}
	r.cancels[dep.ID] = oldCancel
	r.argoRuns = map[int64]bool{dep.ID: true}
	r.mu.Unlock()
	// Unowned pre-claim context must not delete the active observer's handler.
	if _, persisted := r.persistCompletion(
		t.Context(), t.Context(), dep.ID, "failed", false,
	); persisted {
		t.Fatal("unowned completion unexpectedly persisted while argo pending")
	}
	r.mu.Lock()
	_, stillOwned := r.cancels[dep.ID]
	r.mu.Unlock()
	if !stillOwned {
		t.Fatal("unowned ErrArgoPending removed active observer cancel handler")
	}

	oldCtx := withCancelToken(t.Context(), oldToken)
	if _, persisted := r.persistCompletion(
		t.Context(), oldCtx, dep.ID, "succeeded", false,
	); persisted {
		t.Fatal("initial completion unexpectedly persisted while argo pending")
	}
	r.mu.Lock()
	_, hasRetry := r.completionCancels[dep.ID]
	_, hasCancel := r.cancels[dep.ID]
	r.mu.Unlock()
	if hasRetry || hasCancel {
		t.Fatalf("initial ErrArgoPending left retry=%v cancel=%v",
			hasRetry, hasCancel)
	}

	// Start a real background retry via transient read failure, then restore
	// the observing ArgoCD request so the retry hits ErrArgoPending and exits
	// well before the 30-second deadline.
	_, retryRunCancel := context.WithCancel(t.Context())
	defer retryRunCancel()
	r.mu.Lock()
	r.nextCancelToken++
	retryToken := r.nextCancelToken
	r.cancelTokens[dep.ID] = retryToken
	r.cancels[dep.ID] = retryRunCancel
	r.argoRuns[dep.ID] = true
	r.mu.Unlock()
	if _, err := repo.DB.ExecContext(t.Context(),
		"ALTER TABLE argocd_sync_requests RENAME TO argocd_sync_requests_bak",
	); err != nil {
		t.Fatal(err)
	}
	retryRunCtx := withCancelToken(t.Context(), retryToken)
	if _, persisted := r.persistCompletion(
		t.Context(), retryRunCtx, dep.ID, "succeeded", false,
	); persisted {
		t.Fatal("completion unexpectedly persisted during transient DB outage")
	}
	r.mu.Lock()
	_, started := r.completionCancels[dep.ID]
	recordedToken := r.completionTokens[dep.ID]
	r.mu.Unlock()
	if !started || recordedToken != retryToken {
		t.Fatalf(
			"retry did not register ownership: started=%v token=%d want=%d",
			started,
			recordedToken,
			retryToken,
		)
	}
	if _, err := repo.DB.ExecContext(t.Context(),
		"ALTER TABLE argocd_sync_requests_bak RENAME TO argocd_sync_requests",
	); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		r.mu.Lock()
		_, hasRetry = r.completionCancels[dep.ID]
		_, hasToken := r.completionTokens[dep.ID]
		_, hasCancel = r.cancels[dep.ID]
		r.mu.Unlock()
		if !hasRetry && !hasToken && !hasCancel {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf(
				"ErrArgoPending retry did not retire: retry=%v token=%v cancel=%v",
				hasRetry,
				hasToken,
				hasCancel,
			)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// A stale completionTokens entry must not stop KillAll cancelling a newer run.
	succCtx, succCancel := context.WithCancel(t.Context())
	defer succCancel()
	r.mu.Lock()
	r.nextCancelToken++
	succToken := r.nextCancelToken
	r.cancelTokens[dep.ID] = succToken
	r.cancels[dep.ID] = succCancel
	r.completionTokens = map[int64]uint64{dep.ID: retryToken}
	r.completionCancels = map[int64]context.CancelFunc{dep.ID: func() {}}
	r.mu.Unlock()
	r.KillAll()
	if succCtx.Err() == nil {
		t.Fatal("KillAll skipped replacement run cancel handler")
	}
}

func TestFinalizeCancellationRetryKeepsCancelHandler(t *testing.T) {
	r, repo, dep := terminalShutdownFixture(t)
	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.mu.Lock()
	r.nextCancelToken++
	token := r.nextCancelToken
	runCtx = withCancelToken(runCtx, token)
	r.cancelTokens = map[int64]uint64{dep.ID: token}
	r.cancels[dep.ID] = cancel
	r.mu.Unlock()

	r.finalizeCancellation(t.Context(), runCtx, dep.ID)
	if err := r.Cancel(dep.ID); err != nil {
		t.Fatalf("repeat cancel rejected during cancelled retry: %v", err)
	}
	if _, err := repo.DB.ExecContext(
		t.Context(), "DROP TRIGGER reject_shutdown_terminal",
	); err != nil {
		t.Fatal(err)
	}
	r.KillAll()
	stored, err := repo.Queries.GetDeployment(t.Context(), dep.ID)
	if err != nil || stored.Status != "cancelled" {
		t.Fatalf("deployment after cancelled retry = %+v %v", stored, err)
	}
}

type shutdownTestNotifier struct {
	mu     sync.Mutex
	events []events.Event
}

func (n *shutdownTestNotifier) Name() string { return "test" }

func (n *shutdownTestNotifier) Notify(
	_ context.Context,
	evt events.Event,
) (bool, error) {
	n.mu.Lock()
	n.events = append(n.events, evt)
	n.mu.Unlock()
	return false, nil
}

func (n *shutdownTestNotifier) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.events)
}

func TestFailUnclaimedDeploymentNotifiesOnce(t *testing.T) {
	r, repo, _ := podmanFixture(t, "")
	notifier := &shutdownTestNotifier{}
	bus := events.NewBus(repo)
	bus.Register(notifier)
	r.SetEventBus(bus)

	dep := stagingDeployment(t, repo)
	status, transitioned, err := r.completeDeployment(
		t.Context(), t.Context(), dep.ID, "failed", false, true,
	)
	if err != nil || status != "failed" || !transitioned {
		t.Fatalf(
			"first completeDeployment = (%q, %v, %v)",
			status, transitioned, err,
		)
	}
	status, transitioned, err = r.completeDeployment(
		t.Context(), t.Context(), dep.ID, "failed", false, true,
	)
	if err != nil || status != "failed" || transitioned {
		t.Fatalf(
			"second completeDeployment = (%q, %v, %v)",
			status, transitioned, err,
		)
	}

	dep2, err := repo.CreateDeployment(
		t.Context(),
		db.CreateDeploymentParams{
			ReleaseID:     dep.ReleaseID,
			EnvironmentID: dep.EnvironmentID,
			Status:        "pending",
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			r.failUnclaimedDeployment(t.Context(), dep2.Deployment.ID)
		}()
	}
	close(start)
	wg.Wait()
	if got := notifier.count(); got != 1 {
		t.Fatalf("failUnclaimedDeployment sent %d notifications, want 1", got)
	}
}

func TestQueueShutdownPreservesHTTPVerificationLogAndOutcome(t *testing.T) {
	r, repo, _ := podmanFixture(t, "")
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)
	dep := stagingDeployment(t, repo)
	if err := repo.Queries.UpdateDeploymentStatus(
		t.Context(),
		db.UpdateDeploymentStatusParams{ID: dep.ID, Status: "running"},
	); err != nil {
		t.Fatal(err)
	}
	encTarget, err := box.Encrypt("https://example.test/health")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.CreateDeploymentVerification(
		t.Context(),
		db.CreateDeploymentVerificationParams{
			DeploymentID:   dep.ID,
			Type:           string(verification.HTTP),
			Target:         encTarget,
			TimeoutSeconds: 5,
		},
	); err != nil {
		t.Fatal(err)
	}
	queueCtx, cancelQueue := context.WithCancel(t.Context())
	defer cancelQueue()
	origCheck := checkHTTPVerification
	checkHTTPVerification = func(
		_ context.Context,
		_ verification.Settings,
		out io.Writer,
	) error {
		cancelQueue()
		_, writeErr := fmt.Fprintln(out, "HTTP status: 200")
		return writeErr
	}
	defer func() { checkHTTPVerification = origCheck }()

	r.finishDeploymentRun(queueCtx, t.Context(), &deploymentRun{
		deploymentRunClaim: deploymentRunClaim{
			deploymentID:  dep.ID,
			environmentID: dep.EnvironmentID,
		},
		envName: "prod",
	})

	check, err := repo.Queries.GetDeploymentVerification(t.Context(), dep.ID)
	if err != nil || check.Status != "succeeded" {
		t.Fatalf("verification after shutdown = %+v %v", check, err)
	}
	stored, err := repo.Queries.GetDeployment(t.Context(), dep.ID)
	if err != nil || stored.Status != "succeeded" {
		t.Fatalf("deployment after shutdown = %+v %v", stored, err)
	}
	logs, err := repo.Queries.ListDeploymentLogsByDeployment(
		t.Context(),
		dep.ID,
	)
	if err != nil {
		t.Fatal(err)
	}
	foundHTTP := false
	for _, entry := range logs {
		if strings.Contains(entry.Line, "HTTP status: 200") {
			foundHTTP = true
			break
		}
	}
	if !foundHTTP {
		t.Fatalf("expected HTTP status log line to persist, got %+v", logs)
	}
}

func TestBeginShutdownClosesArgoAdmissionButAllowsTerminalRetry(t *testing.T) {
	r, repo, dep := terminalShutdownFixture(t)
	r.BeginShutdown()
	r.mu.Lock()
	stopping := r.stopping
	r.mu.Unlock()
	if !r.admissionClosed.Load() || stopping {
		t.Fatalf(
			"BeginShutdown flags = (admissionClosed=%v, stopping=%v), want (true, false)",
			r.admissionClosed.Load(),
			stopping,
		)
	}
	if _, persisted := r.persistCompletion(
		t.Context(), t.Context(), dep.ID, "succeeded", true,
	); persisted {
		t.Fatal("terminal write unexpectedly succeeded before trigger drop")
	}
	if _, err := repo.DB.ExecContext(
		t.Context(), "DROP TRIGGER reject_shutdown_terminal",
	); err != nil {
		t.Fatal(err)
	}
	r.KillAll()
	stored, err := repo.Queries.GetDeployment(t.Context(), dep.ID)
	if err != nil || stored.Status != "succeeded" {
		t.Fatalf("deployment after BeginShutdown retry = %+v %v", stored, err)
	}
}

func TestBeginShutdownDoesNotBlockOnRunnerMutex(t *testing.T) {
	r := &DeploymentRunner{
		cancels:  make(map[int64]context.CancelFunc),
		attempts: make(map[int64]string),
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	done := make(chan struct{})
	go func() {
		r.BeginShutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("BeginShutdown blocked on r.mu")
	}
	if !r.admissionClosed.Load() {
		t.Fatal("BeginShutdown did not close admission")
	}
}

func TestKillAllAfterVerificationPreservesSucceeded(t *testing.T) {
	r, repo, _ := podmanFixture(t, "")
	dep := stagingDeployment(t, repo)
	if err := repo.Queries.UpdateDeploymentStatus(
		t.Context(),
		db.UpdateDeploymentStatusParams{ID: dep.ID, Status: "running"},
	); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.mu.Lock()
	r.nextCancelToken++
	token := r.nextCancelToken
	runCtx = withCancelToken(runCtx, token)
	r.cancelTokens = map[int64]uint64{dep.ID: token}
	r.cancels[dep.ID] = cancel
	r.mu.Unlock()

	r.KillAll()
	if runCtx.Err() == nil {
		t.Fatal("KillAll did not cancel runCtx")
	}
	if _, persisted := r.persistCompletion(
		t.Context(), runCtx, dep.ID, "succeeded", true,
	); !persisted {
		t.Fatal("expected succeeded completion to persist after KillAll")
	}
	stored, err := repo.Queries.GetDeployment(t.Context(), dep.ID)
	if err != nil || stored.Status != "succeeded" {
		t.Fatalf("deployment after KillAll completion = %+v %v", stored, err)
	}
}

func TestQueueShutdownBeforeVerificationSetupPreservesOutcome(t *testing.T) {
	r, repo, _ := podmanFixture(t, "")
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)
	dep := stagingDeployment(t, repo)
	if err := repo.Queries.UpdateDeploymentStatus(
		t.Context(),
		db.UpdateDeploymentStatusParams{ID: dep.ID, Status: "running"},
	); err != nil {
		t.Fatal(err)
	}
	encTarget, err := box.Encrypt("https://example.test/health")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.CreateDeploymentVerification(
		t.Context(),
		db.CreateDeploymentVerificationParams{
			DeploymentID:   dep.ID,
			Type:           string(verification.HTTP),
			Target:         encTarget,
			TimeoutSeconds: 5,
		},
	); err != nil {
		t.Fatal(err)
	}
	queueCtx, cancelQueue := context.WithCancel(t.Context())
	cancelQueue()
	origCheck := checkHTTPVerification
	checkHTTPVerification = func(
		_ context.Context,
		_ verification.Settings,
		out io.Writer,
	) error {
		_, writeErr := fmt.Fprintln(out, "HTTP status: 200")
		return writeErr
	}
	defer func() { checkHTTPVerification = origCheck }()

	r.finishDeploymentRun(queueCtx, t.Context(), &deploymentRun{
		deploymentRunClaim: deploymentRunClaim{
			deploymentID:  dep.ID,
			environmentID: dep.EnvironmentID,
		},
		envName: "prod",
	})

	check, err := repo.Queries.GetDeploymentVerification(t.Context(), dep.ID)
	if err != nil || check.Status != "succeeded" {
		t.Fatalf("verification after pre-setup cancel = %+v %v", check, err)
	}
	stored, err := repo.Queries.GetDeployment(t.Context(), dep.ID)
	if err != nil || stored.Status != "succeeded" {
		t.Fatalf("deployment after pre-setup cancel = %+v %v", stored, err)
	}
}

func TestKillAllAfterHTTPCheckPreservesSucceeded(t *testing.T) {
	r, repo, _ := podmanFixture(t, "")
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)
	dep := stagingDeployment(t, repo)
	if err := repo.Queries.UpdateDeploymentStatus(
		t.Context(),
		db.UpdateDeploymentStatusParams{ID: dep.ID, Status: "running"},
	); err != nil {
		t.Fatal(err)
	}
	encTarget, err := box.Encrypt("https://example.test/health")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Queries.CreateDeploymentVerification(
		t.Context(),
		db.CreateDeploymentVerificationParams{
			DeploymentID:   dep.ID,
			Type:           string(verification.HTTP),
			Target:         encTarget,
			TimeoutSeconds: 5,
		},
	); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.mu.Lock()
	r.nextCancelToken++
	token := r.nextCancelToken
	runCtx = withCancelToken(runCtx, token)
	r.cancelTokens = map[int64]uint64{dep.ID: token}
	r.cancels[dep.ID] = cancel
	r.mu.Unlock()

	killed := make(chan struct{})
	origCheck := checkHTTPVerification
	checkHTTPVerification = func(
		_ context.Context,
		_ verification.Settings,
		out io.Writer,
	) error {
		if _, err := fmt.Fprintln(out, "HTTP status: 200"); err != nil {
			return err
		}
		go func() {
			r.KillAll()
			close(killed)
		}()
		<-runCtx.Done()
		return nil
	}
	defer func() { checkHTTPVerification = origCheck }()

	r.finishDeploymentRun(t.Context(), runCtx, &deploymentRun{
		deploymentRunClaim: deploymentRunClaim{
			deploymentID:  dep.ID,
			environmentID: dep.EnvironmentID,
		},
		envName: "prod",
	})
	<-killed

	check, err := repo.Queries.GetDeploymentVerification(t.Context(), dep.ID)
	if err != nil || check.Status != "succeeded" {
		t.Fatalf("verification after KillAll = %+v %v", check, err)
	}
	stored, err := repo.Queries.GetDeployment(t.Context(), dep.ID)
	if err != nil || stored.Status != "succeeded" {
		t.Fatalf("deployment after KillAll = %+v %v", stored, err)
	}
}

func TestAdmissionContextCancelsOnBeginShutdown(t *testing.T) {
	r := &DeploymentRunner{
		cancels:  make(map[int64]context.CancelFunc),
		attempts: make(map[int64]string),
	}
	admCtx, cancel := r.admissionContext(t.Context())
	defer cancel()
	r.BeginShutdown()
	if admCtx.Err() == nil {
		t.Fatal(
			"admissionContext was not cancelled synchronously by BeginShutdown",
		)
	}
}

func TestAdmissionClaimContextCancelsOnBeginShutdown(t *testing.T) {
	r := &DeploymentRunner{
		cancels:  make(map[int64]context.CancelFunc),
		attempts: make(map[int64]string),
	}
	parent, cancelParent := context.WithCancel(t.Context())
	defer cancelParent()
	claimFromParent, releaseParent := r.admissionClaimContext(parent)
	defer releaseParent()
	cancelParent()
	if claimFromParent.Err() == nil {
		t.Fatal("admissionClaimContext did not honor parent cancellation")
	}

	claimCtx, release := r.admissionClaimContext(context.Background())
	defer release()
	r.BeginShutdown()
	if claimCtx.Err() == nil {
		t.Fatal(
			"admissionClaimContext was not cancelled synchronously by BeginShutdown",
		)
	}
}

func TestLateClaimCancellationBlocksKillAllUntilPersisted(t *testing.T) {
	r, repo, _ := podmanFixture(t, "")
	dep := stagingDeployment(t, repo)
	entered := make(chan struct{})
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	origHook := onClaimHandoff
	onClaimHandoff = func() {
		close(entered)
		<-release
	}
	defer func() { onClaimHandoff = origHook }()

	queueCtx, cancelQueue := context.WithCancel(t.Context())
	defer cancelQueue()
	runDone := make(chan struct{})
	go func() {
		r.Run(queueCtx, dep.ID, dep.ReleaseID, dep.EnvironmentID)
		close(runDone)
	}()
	defer func() {
		releaseOnce()
		<-runDone
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not reach claim handoff")
	}
	stored, err := repo.Queries.GetDeployment(t.Context(), dep.ID)
	if err != nil || stored.Status != "running" {
		t.Fatalf("expected committed running claim, got %+v %v", stored, err)
	}
	r.BeginShutdown()
	cancelQueue()
	killed := make(chan struct{})
	go func() {
		r.KillAll()
		close(killed)
	}()
	stopDeadline := time.Now().Add(3 * time.Second)
	for {
		r.mu.Lock()
		stopping := r.stopping
		r.mu.Unlock()
		if stopping {
			break
		}
		if time.Now().After(stopDeadline) {
			t.Fatal("KillAll did not enter shutdown")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-killed:
		t.Fatal("KillAll returned before late claim handoff completed")
	case <-time.After(50 * time.Millisecond):
	}
	releaseOnce()
	select {
	case <-killed:
	case <-time.After(5 * time.Second):
		t.Fatal("KillAll did not finish after late claim cancellation")
	}
	stored, err = repo.Queries.GetDeployment(t.Context(), dep.ID)
	if err != nil || stored.Status != "cancelled" || !stored.FinishedAt.Valid {
		t.Fatalf(
			"deployment when KillAll returned = %+v %v, want cancelled with FinishedAt",
			stored,
			err,
		)
	}
}
