package repository

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"time"

	"durpdeploy/internal/db"
)

type deploymentLifecycleObserver struct {
	mu         sync.RWMutex
	onStart    func(kind, operation string)
	onComplete func(kind, operation, status string, duration time.Duration)
}

// SetDeploymentMetricsObserver registers callbacks fired after committed
// repository-managed deployment start and terminal transitions.
func (r *Repository) SetDeploymentMetricsObserver(
	onStart func(kind, operation string),
	onComplete func(kind, operation, status string, duration time.Duration),
) {
	if r == nil || r.lifecycleMetrics == nil {
		return
	}
	r.lifecycleMetrics.mu.Lock()
	r.lifecycleMetrics.onStart = onStart
	r.lifecycleMetrics.onComplete = onComplete
	r.lifecycleMetrics.mu.Unlock()
}

func (r *Repository) recordDeploymentStarted(kind, operation string) {
	if r == nil || r.lifecycleMetrics == nil {
		return
	}
	r.lifecycleMetrics.mu.RLock()
	fn := r.lifecycleMetrics.onStart
	r.lifecycleMetrics.mu.RUnlock()
	if fn != nil {
		fn(kind, operation)
	}
}

func (r *Repository) recordDeploymentCompleted(
	kind, operation, status string,
	startedAt sql.NullInt64,
	finishedAt int64,
) {
	if r == nil || r.lifecycleMetrics == nil {
		return
	}
	r.lifecycleMetrics.mu.RLock()
	fn := r.lifecycleMetrics.onComplete
	r.lifecycleMetrics.mu.RUnlock()
	if fn == nil {
		return
	}
	duration := -time.Second
	if startedAt.Valid {
		duration = 0
		if finishedAt > startedAt.Int64 {
			duration = time.Duration(finishedAt-startedAt.Int64) * time.Second
		}
	}
	fn(kind, operation, status, duration)
}

// DeploymentCompletion carries committed terminal transition metadata for
// metrics callbacks executed after transaction commit.
type DeploymentCompletion struct {
	Kind       string
	Operation  string
	Status     string
	StartedAt  sql.NullInt64
	FinishedAt int64
}

// RecordDeploymentCompletions notifies the registered metrics observer for
// each committed initial terminal transition.
func (r *Repository) RecordDeploymentCompletions(
	completions []DeploymentCompletion,
) {
	for _, c := range completions {
		r.recordDeploymentCompleted(
			c.Kind,
			c.Operation,
			c.Status,
			c.StartedAt,
			c.FinishedAt,
		)
	}
}

func isTerminalDeploymentStatus(status string) bool {
	switch status {
	case "succeeded",
		"failed",
		"cancelled",
		"rejected",
		"expired",
		"cleanup_unconfirmed":
		return true
	default:
		return false
	}
}

// FailDeploymentsWithTerminalRemoteStepRuns captures running deployments that
// will transition to a terminal status before running the bulk update so
// callers can emit completion metrics once after commit without double-counting
// already-failed deployments upgraded to cleanup_unconfirmed.
func FailDeploymentsWithTerminalRemoteStepRuns(
	ctx context.Context,
	q *db.Queries,
	now int64,
) ([]DeploymentCompletion, error) {
	running, err := q.ListRunningDeploymentsWithTerminalRemoteStepRuns(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := q.FailDeploymentsWithTerminalRemoteStepRuns(
		ctx,
		sql.NullInt64{Int64: now, Valid: true},
	); err != nil {
		return nil, err
	}
	completions := make([]DeploymentCompletion, 0, len(running))
	for _, row := range running {
		completions = append(completions, DeploymentCompletion{
			Kind:       row.Kind,
			Operation:  row.Operation,
			Status:     row.NextStatus,
			StartedAt:  row.StartedAt,
			FinishedAt: now,
		})
	}
	return completions, nil
}

// DeploymentCompletionsFromRows converts newly transitioned terminal
// deployment rows into completion metric records.
func DeploymentCompletionsFromRows(
	rows []db.Deployment,
	fallbackFinishedAt int64,
) []DeploymentCompletion {
	completions := make([]DeploymentCompletion, 0, len(rows))
	for _, row := range rows {
		if !isTerminalDeploymentStatus(row.Status) {
			continue
		}
		finishedAt := fallbackFinishedAt
		if row.FinishedAt.Valid {
			finishedAt = row.FinishedAt.Int64
		}
		completions = append(completions, DeploymentCompletion{
			Kind:       row.Kind,
			Operation:  row.Operation,
			Status:     row.Status,
			StartedAt:  row.StartedAt,
			FinishedAt: finishedAt,
		})
	}
	return completions
}

// ConfirmContainerCleanup reconciles container cleanup for a runtime namespace
// and emits completion metrics only for rows that transitioned from an active
// (non-terminal) status, excluding previously terminal cleanup_unconfirmed rows.
func (r *Repository) ConfirmContainerCleanup(
	ctx context.Context,
	namespace string,
	now int64,
) ([]db.Deployment, error) {
	var (
		recovered   []db.Deployment
		completions []DeploymentCompletion
	)
	err := r.WithQueueMaintenanceTx(
		ctx,
		func(ctx context.Context, q *db.Queries) error {
			recovered = nil
			completions = nil
			ns := sql.NullString{String: namespace, Valid: true}
			activeIDs, err := q.ListUnconfirmedActiveContainerCleanups(ctx, ns)
			if err != nil {
				return err
			}
			activeSet := make(map[int64]struct{}, len(activeIDs))
			for _, id := range activeIDs {
				activeSet[id] = struct{}{}
			}
			recovered, err = q.ConfirmContainerCleanup(
				ctx,
				db.ConfirmContainerCleanupParams{
					Now:       sql.NullInt64{Int64: now, Valid: true},
					Namespace: ns,
				},
			)
			if err != nil {
				return err
			}
			if err := RecordStartupRecovery(
				ctx,
				q,
				recovered,
				RecoveryCleanupConfirmed,
			); err != nil {
				return err
			}
			for _, row := range recovered {
				if _, wasActive := activeSet[row.ID]; !wasActive {
					continue
				}
				if !isTerminalDeploymentStatus(row.Status) {
					continue
				}
				finishedAt := now
				if row.FinishedAt.Valid {
					finishedAt = row.FinishedAt.Int64
				}
				completions = append(completions, DeploymentCompletion{
					Kind:       row.Kind,
					Operation:  row.Operation,
					Status:     row.Status,
					StartedAt:  row.StartedAt,
					FinishedAt: finishedAt,
				})
			}
			return nil
		},
	)
	if err != nil {
		return nil, err
	}
	r.RecordDeploymentCompletions(completions)
	return recovered, nil
}

// AgentHealthSnapshot returns the current database clock, agents, and
// persisted pairing/creation baselines shared by fleet health evaluation.
func (r *Repository) AgentHealthSnapshot(
	ctx context.Context,
) (int64, []db.Agent, map[string]int64, error) {
	now, err := r.Queries.CurrentUnixTime(ctx)
	if err != nil {
		return 0, nil, nil, err
	}
	agents, err := r.Queries.ListAgents(ctx)
	if err != nil {
		return 0, nil, nil, err
	}
	baselines, err := r.Queries.ListFleetHealthBaselines(ctx)
	if err != nil {
		return 0, nil, nil, err
	}
	return now, agents, agentHealthBaselineByID(baselines), nil
}

// MetricsSettings represents the effective runtime Prometheus metrics settings.
type MetricsSettings struct {
	Enabled            bool   `json:"enabled"`
	ConfiguredExplicit bool   `json:"configured_explicit"`
	ListenAddr         string `json:"listen_addr"`
	ListenerConfigured bool   `json:"listener_configured"`
	UpdatedAt          int64  `json:"updated_at"`
}

// MetricsListenAddr returns the startup-configured dedicated metrics listener
// address, or empty string when disabled.
func (r *Repository) MetricsListenAddr() string {
	addr, _ := r.StartupLookup("DURPDEPLOY_METRICS_LISTEN_ADDR")
	return strings.TrimSpace(addr)
}

// GetMetricsSettings resolves the runtime Prometheus metrics state.
// If no admin has explicitly saved a preference (updated_at == 0) and a
// dedicated metrics listener was configured at startup, metrics start enabled.
func (r *Repository) GetMetricsSettings(
	ctx context.Context,
) (MetricsSettings, error) {
	row, err := r.Queries.GetMetricsSettings(ctx)
	if err != nil {
		return MetricsSettings{}, err
	}
	return r.resolveMetricsSettings(row), nil
}

// UpdateMetricsSettings persists an explicit admin enable/disable decision.
func (r *Repository) UpdateMetricsSettings(
	ctx context.Context,
	enabled bool,
) (MetricsSettings, error) {
	var flag int64
	if enabled {
		flag = 1
	}
	row, err := r.Queries.UpdateMetricsSettings(ctx, flag)
	if err != nil {
		return MetricsSettings{}, err
	}
	return r.resolveMetricsSettings(row), nil
}

// MetricsEnabled reports whether Prometheus metrics exposition is active.
func (r *Repository) MetricsEnabled(ctx context.Context) (bool, error) {
	settings, err := r.GetMetricsSettings(ctx)
	if err != nil {
		return false, err
	}
	return settings.Enabled, nil
}

func (r *Repository) resolveMetricsSettings(
	row db.MetricsSetting,
) MetricsSettings {
	listenAddr := r.MetricsListenAddr()
	listenerConfigured := listenAddr != ""
	explicit := row.UpdatedAt > 0
	enabled := row.Enabled != 0
	if !explicit && listenerConfigured {
		enabled = true
	}
	return MetricsSettings{
		Enabled:            enabled,
		ConfiguredExplicit: explicit,
		ListenAddr:         listenAddr,
		ListenerConfigured: listenerConfigured,
		UpdatedAt:          row.UpdatedAt,
	}
}
