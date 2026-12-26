package runner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"durpdeploy/internal/events"
	"durpdeploy/internal/metrics"
	"durpdeploy/internal/repository"
)

// SetEventBus wires the runner to publish deployment lifecycle events. Kept
// as a setter (instead of a New parameter) so every existing call site does
// not need to change; only cmd/server/main.go's real server startup calls it.
func (r *DeploymentRunner) SetEventBus(bus *events.Bus) {
	r.bus = bus
}

// SetMetrics wires Prometheus deployment lifecycle metrics into the runner.
func (r *DeploymentRunner) SetMetrics(m *metrics.Metrics) {
	r.metrics = m
}

// BeginShutdown closes new-run and ArgoCD mutation admission without taking
// r.mu, so listener drain cannot stall behind a blocked claim query.
// Terminal-retry admission stays open until KillAll runs after drain.
func (r *DeploymentRunner) BeginShutdown() {
	r.admissionClosed.Store(true)
	r.admissionMu.Lock()
	cancel := r.admissionCancel
	claims := make([]context.CancelFunc, 0, len(r.claimCancels))
	for _, c := range r.claimCancels {
		claims = append(claims, c)
	}
	r.claimCancels = nil
	r.admissionMu.Unlock()
	if cancel != nil {
		cancel()
	}
	for _, c := range claims {
		c()
	}
}

func (r *DeploymentRunner) admissionClaimContext(
	ctx context.Context,
) (context.Context, func()) {
	claimCtx, cancel := context.WithCancel(ctx)
	r.admissionMu.Lock()
	if r.admissionClosed.Load() {
		r.admissionMu.Unlock()
		cancel()
		return claimCtx, func() {}
	}
	if r.claimCancels == nil {
		r.claimCancels = make(map[int64]context.CancelFunc)
	}
	r.nextClaimID++
	id := r.nextClaimID
	r.claimCancels[id] = cancel
	r.admissionMu.Unlock()
	return claimCtx, func() {
		r.admissionMu.Lock()
		delete(r.claimCancels, id)
		r.admissionMu.Unlock()
		cancel()
	}
}

func (r *DeploymentRunner) admissionContext(
	_ context.Context,
) (context.Context, context.CancelFunc) {
	r.admissionMu.Lock()
	if r.admissionCtx == nil {
		r.admissionCtx, r.admissionCancel = context.WithCancel(
			context.Background(),
		)
	}
	if r.admissionClosed.Load() {
		r.admissionCancel()
	}
	admCtx := r.admissionCtx
	r.admissionMu.Unlock()
	if admCtx.Err() != nil {
		return admCtx, func() {}
	}
	return context.WithTimeout(admCtx, 5*time.Second)
}

// KillAll closes admission, cancels attempts, and drains local cleanup and
// admitted terminal-status retries. Retries have a 30-second shutdown budget.
// Remote cancellation still requires agent acknowledgement or lease expiry.
func (r *DeploymentRunner) KillAll() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r.killAll(ctx)
}

func (r *DeploymentRunner) killAll(retryCtx context.Context) {
	r.BeginShutdown()
	r.mu.Lock()
	r.stopping = true
	retryCancels := make([]context.CancelFunc, 0, len(r.completionCancels))
	for _, cancel := range r.completionCancels {
		retryCancels = append(retryCancels, cancel)
	}
	names := make([]string, 0, len(r.attempts))
	for id, cancel := range r.cancels {
		if r.retryOwnsCancelLocked(id) {
			continue
		}
		if tok := r.cancelTokens[id]; tok != 0 &&
			r.explicitCancels[id] != tok {
			if r.shutdownCancelled == nil {
				r.shutdownCancelled = make(map[int64]uint64)
			}
			r.shutdownCancelled[id] = tok
		}
		cancel()
	}
	for id, name := range r.attempts {
		names = append(names, name)
		if r.retryOwnsCancelLocked(id) {
			continue
		}
		if cancel := r.cancels[id]; cancel != nil {
			if tok := r.cancelTokens[id]; tok != 0 &&
				r.explicitCancels[id] != tok {
				if r.shutdownCancelled == nil {
					r.shutdownCancelled = make(map[int64]uint64)
				}
				r.shutdownCancelled[id] = tok
			}
			cancel()
		}
	}
	r.mu.Unlock()
	stop := context.AfterFunc(retryCtx, func() {
		for _, cancel := range retryCancels {
			cancel()
		}
	})
	defer stop()
	for _, name := range names {
		// Container removal must continue after the terminal-retry budget expires.
		ctx, cancel := context.WithTimeout(
			context.WithoutCancel(retryCtx), 10*time.Second,
		)
		output, err := r.engine.command(ctx, r.engine.removeArgs(name)...).
			CombinedOutput()
		cancel()
		if err != nil {
			slog.Error(
				"remove container on shutdown failed",
				"name",
				name,
				"err",
				err,
				"output",
				strings.TrimSpace(string(output)),
			)
		}
	}
	r.localWork.Wait()
	r.mu.Lock()
	staged := make([]int64, 0, len(r.staging))
	for id := range r.staging {
		staged = append(staged, id)
	}
	r.mu.Unlock()
	for _, id := range staged {
		if err := r.cleanupArtifact(id); err != nil {
			slog.Error(
				"staging cleanup on shutdown failed",
				"deployment_id",
				id,
				"err",
				err,
			)
		}
	}
	r.completionWork.Wait()
}

func (r *DeploymentRunner) beginLocalWork() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopping {
		return false
	}
	r.localWork.Add(1)
	return true
}

func (r *DeploymentRunner) Broker() *LogBroker {
	return r.broker
}

func (r *DeploymentRunner) trackAttempt(deploymentID int64, name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts[deploymentID] = name
}

func (r *DeploymentRunner) untrackAttempt(deploymentID int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.attempts, deploymentID)
}

func (r *DeploymentRunner) RegisterCancel(
	deploymentID int64,
	cancel context.CancelFunc,
) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cancels[deploymentID] = cancel
}

func (r *DeploymentRunner) UnregisterCancel(deploymentID int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.cancels, deploymentID)
	delete(r.cancelTokens, deploymentID)
	delete(r.explicitCancels, deploymentID)
	delete(r.shutdownCancelled, deploymentID)
	delete(r.argoRuns, deploymentID)
}

func (r *DeploymentRunner) retryOwnsCancelLocked(deploymentID int64) bool {
	retryToken := r.completionTokens[deploymentID]
	return retryToken != 0 && retryToken == r.cancelTokens[deploymentID]
}

func (r *DeploymentRunner) unregisterCancelIfTokenLocked(
	deploymentID int64,
	token uint64,
) {
	if r.cancelTokens[deploymentID] != token {
		return
	}
	delete(r.cancels, deploymentID)
	delete(r.cancelTokens, deploymentID)
	delete(r.explicitCancels, deploymentID)
	delete(r.shutdownCancelled, deploymentID)
	delete(r.argoRuns, deploymentID)
}

func (r *DeploymentRunner) markExplicitCancelLocked(deploymentID int64) {
	tok := r.cancelTokens[deploymentID]
	if tok == 0 {
		return
	}
	if r.explicitCancels == nil {
		r.explicitCancels = make(map[int64]uint64)
	}
	r.explicitCancels[deploymentID] = tok
	if r.shutdownCancelled[deploymentID] == tok {
		delete(r.shutdownCancelled, deploymentID)
	}
}

func (r *DeploymentRunner) unregisterCancelIfToken(
	deploymentID int64,
	token uint64,
) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unregisterCancelIfTokenLocked(deploymentID, token)
}

func (r *DeploymentRunner) Cancel(deploymentID int64) error {
	// Preserve immediate cancellation of finite scripts during a database outage.
	r.mu.Lock()
	if cancel, ok := r.cancels[deploymentID]; ok && !r.argoRuns[deploymentID] {
		r.markExplicitCancelLocked(deploymentID)
		cancel()
		r.mu.Unlock()
		return nil
	}
	r.mu.Unlock()
	argo := false
	if r.repo != nil {
		ctx, finish := context.WithTimeout(context.Background(), 5*time.Second)
		var err error
		argo, err = r.repo.RequestArgoCancellation(ctx, deploymentID)
		finish()
		if err != nil {
			return err
		}
	}
	r.mu.Lock()
	cancel, ok := r.cancels[deploymentID]
	if ok {
		r.markExplicitCancelLocked(deploymentID)
		cancel()
		r.mu.Unlock()
		return nil
	}
	r.mu.Unlock()
	if argo {
		return nil
	}
	// Publication can finish between the HTTP status read and this lookup.
	if r.repo != nil {
		ctx, finish := context.WithTimeout(context.Background(), 5*time.Second)
		defer finish()
		err := r.repo.RejectArtifact(ctx, deploymentID, "cancelled")
		if !errors.Is(err, repository.ErrArtifactGate) &&
			!errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return fmt.Errorf("deployment %d is not running", deploymentID)
}
