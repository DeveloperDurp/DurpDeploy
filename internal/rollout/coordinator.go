package rollout

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
)

const defaultPollInterval = time.Second

// Coordinator polls durable active release rollouts and advances stages one at
// a time. Wakeup signals reduce latency, while polling ensures startup recovery
// and resilience against missed events.
type Coordinator struct {
	repo         *repository.Repository
	runner       *runner.DeploymentRunner
	pollInterval time.Duration

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

func New(
	repo *repository.Repository, rnr *runner.DeploymentRunner,
) *Coordinator {
	return &Coordinator{
		repo:         repo,
		runner:       rnr,
		pollInterval: defaultPollInterval,
	}
}

func (c *Coordinator) SetPollInterval(interval time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if interval > 0 {
		c.pollInterval = interval
	}
}

// Start launches the durable coordinator loop. Calling Start more than once is a
// no-op until Stop completes.
func (c *Coordinator) Start(ctx context.Context) {
	c.mu.Lock()
	if c.cancel != nil {
		c.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	c.cancel = cancel
	c.done = done

	interval := c.pollInterval
	c.mu.Unlock()

	go func() {
		defer close(done)
		c.Step(runCtx)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-c.repo.RolloutReady():
				c.Step(runCtx)
			case <-ticker.C:
				c.Step(runCtx)
			}
		}
	}()
}

// Stop cancels the coordinator loop and waits for any in-flight step to finish.
func (c *Coordinator) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		c.cancel()
		<-c.done
		c.cancel, c.done = nil, nil
	}
}

// Step checks only rollouts that may need a transition.
func (c *Coordinator) Step(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	rows, err := c.repo.Queries.ListReadyReleaseRollouts(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("rollout coordinator: list active rollouts", "err", err)
		}
		return
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		c.advance(ctx, row.ID, row.CancelRequested != 0)
	}
}

// Retry durable cancellation even if the original HTTP request was lost.
func (c *Coordinator) advance(
	ctx context.Context,
	rolloutID int64,
	cancel bool,
) {
	if cancel && c.runner != nil {
		if activeDep, ok, err := c.repo.RolloutActiveCancellationTarget(
			ctx, rolloutID,
		); err != nil {
			if ctx.Err() == nil {
				slog.Error(
					"rollout coordinator: check cancellation target",
					"rollout_id", rolloutID,
					"err", err,
				)
			}
		} else if ok {
			if _, cancelErr := c.runner.CancelDeployment(
				ctx, activeDep,
			); cancelErr != nil && ctx.Err() == nil &&
				!errors.Is(cancelErr, repository.ErrDeploymentQueueConflict) {
				slog.Warn(
					"rollout coordinator: cancel active stage deployment",
					"rollout_id", rolloutID,
					"deployment_id", activeDep.ID,
					"err", cancelErr,
				)
			}
		}
	}
	res, err := c.repo.AdvanceReleaseRollout(ctx, rolloutID)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error(
				"rollout coordinator: advance rollout",
				"rollout_id", rolloutID,
				"err", err,
			)
		}
		return
	}
	LaunchActivated(c.runner, res.ActivatedDeployment)
}

// LaunchActivated starts a newly activated local or ArgoCD stage deployment if
// it was admitted immediately to pending status.
func LaunchActivated(
	rnr *runner.DeploymentRunner, dep *repository.DeploymentResult,
) {
	if rnr == nil || dep == nil {
		return
	}
	d := dep.Deployment
	if d.Status != "pending" || d.AssignedAgentID.Valid {
		return
	}
	go rnr.Run(context.Background(), d.ID, d.ReleaseID, d.EnvironmentID)
}
