package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"durpdeploy/internal/db"
)

const MaxQueueResolveReasonLen = 500

var (
	ErrQueueRecoveryBlocked = errors.New(
		"deployment queue has unresolved execution, cleanup, or buffered logs",
	)
	ErrQueueResolveInvalidReason = errors.New(
		"resolution reason must be 1 to 500 bytes without control characters",
	)
	ErrQueueResolveActiveDeployment = fmt.Errorf(
		"%w: cannot resolve an active deployment",
		ErrQueueRecoveryBlocked,
	)
	ErrQueueResolveLocalBarrier = fmt.Errorf(
		"%w: cannot override local container cleanup barrier",
		ErrQueueRecoveryBlocked,
	)
	ErrQueueResolveArgoBarrier = fmt.Errorf(
		"%w: cannot override active ArgoCD sync",
		ErrQueueRecoveryBlocked,
	)
	ErrQueueResolveActiveAgent = fmt.Errorf(
		"%w: revoke blocking agents or wait for cleanup confirmation first",
		ErrQueueRecoveryBlocked,
	)
	ErrQueueResolveNotOrphaned = fmt.Errorf(
		"%w: deployment has no revoked or missing remote agent blockers",
		ErrQueueRecoveryBlocked,
	)
)

// QueueRecovery describes persisted evidence, never an assertion of cleanup.
type QueueRecovery struct {
	DeploymentID       int64                              `json:"deployment_id"`
	ProjectID          int64                              `json:"project_id"`
	ProjectName        string                             `json:"project_name"`
	EnvironmentID      int64                              `json:"environment_id"`
	EnvironmentName    string                             `json:"environment_name"`
	Status             string                             `json:"status"`
	BlockerIDs         []int64                            `json:"blocker_ids"`
	LocalNamespace     bool                               `json:"local_namespace"`
	CleanupConfirmed   bool                               `json:"cleanup_confirmed"`
	CleanupOverridden  bool                               `json:"cleanup_overridden"`
	CleanupEvidence    bool                               `json:"cleanup_evidence"`
	BufferedLogs       int64                              `json:"buffered_remote_logs"`
	CanReconcile       bool                               `json:"can_reconcile"`
	CanResolveOrphaned bool                               `json:"can_resolve_orphaned"`
	RemoteRuns         []db.ListDeploymentRecoveryRunsRow `json:"remote_runs"`
}

// QueueResolutionResult reports an explicit operator-attested queue override.
type QueueResolutionResult struct {
	DeploymentID       int64    `json:"deployment_id"`
	Changed            bool     `json:"changed"`
	SlotReleased       bool     `json:"slot_released"`
	OverriddenRuns     int64    `json:"overridden_remote_runs"`
	OverriddenAgentIDs []string `json:"overridden_agent_ids,omitempty"`
}

func NormalizeQueueResolveReason(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 || len(trimmed) > MaxQueueResolveReasonLen {
		return "", ErrQueueResolveInvalidReason
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return "", ErrQueueResolveInvalidReason
		}
	}
	return trimmed, nil
}

func (r *Repository) DeploymentQueueDiagnostics(
	ctx context.Context,
) ([]QueueRecovery, error) {
	result := []QueueRecovery{}
	err := r.WithTx(ctx, func(q *db.Queries) error {
		ids, err := q.ListDeploymentQueueSlots(ctx)
		if err != nil {
			return err
		}
		for _, id := range ids {
			state, err := deploymentQueueRecovery(ctx, q, id)
			if err != nil {
				return err
			}
			result = append(result, state)
		}
		return nil
	})
	return result, err
}

func (r *Repository) OrphanedRemoteDeployments(
	ctx context.Context,
) ([]QueueRecovery, error) {
	result := []QueueRecovery{}
	err := r.WithTx(ctx, func(q *db.Queries) error {
		ids, err := q.ListOrphanedRemoteDeployments(ctx)
		if err != nil {
			return err
		}
		for _, id := range ids {
			state, err := deploymentQueueRecovery(ctx, q, id)
			if err != nil {
				return err
			}
			result = append(result, state)
		}
		return nil
	})
	return result, err
}

func deploymentQueueRecovery(
	ctx context.Context,
	q *db.Queries,
	id int64,
) (QueueRecovery, error) {
	d, err := q.GetDeployment(ctx, id)
	if err != nil {
		return QueueRecovery{}, err
	}
	meta, err := q.GetDeploymentQueueContext(ctx, id)
	if err != nil {
		return QueueRecovery{}, err
	}
	blockers, err := q.ListDeploymentQueueBlockers(ctx, id)
	if err != nil {
		return QueueRecovery{}, err
	}
	buffered, err := q.CountDeploymentBufferedRemoteLogs(ctx, id)
	if err != nil {
		return QueueRecovery{}, err
	}
	runs, err := q.ListDeploymentRecoveryRuns(ctx, id)
	if err != nil {
		return QueueRecovery{}, err
	}
	activeArgo, err := q.HasActiveDeploymentArgoSync(ctx, id)
	if err != nil {
		return QueueRecovery{}, err
	}
	if blockers == nil {
		blockers = []int64{}
	}
	if runs == nil {
		runs = []db.ListDeploymentRecoveryRunsRow{}
	}
	evidence := queueCleanupEvidence(d, runs)
	overridden := queueCleanupOverridden(d, runs)
	unresolved, resolveErr := evaluateOrphanedResolution(
		d,
		runs,
		activeArgo != 0,
	)
	return QueueRecovery{
		DeploymentID:       id,
		ProjectID:          meta.ProjectID,
		ProjectName:        meta.ProjectName,
		EnvironmentID:      meta.EnvironmentID,
		EnvironmentName:    meta.EnvironmentName,
		Status:             d.Status,
		BlockerIDs:         blockers,
		LocalNamespace:     d.ContainerNamespace.Valid,
		CleanupConfirmed:   d.CleanupConfirmedAt.Valid,
		CleanupOverridden:  overridden,
		CleanupEvidence:    evidence,
		BufferedLogs:       buffered,
		CanReconcile:       len(blockers) == 0 && buffered == 0 && evidence,
		CanResolveOrphaned: unresolved > 0 && resolveErr == nil,
		RemoteRuns:         runs,
	}, nil
}

func queueCleanupEvidence(
	d db.Deployment,
	runs []db.ListDeploymentRecoveryRunsRow,
) bool {
	if d.CleanupConfirmedAt.Valid {
		return true
	}
	if d.ContainerNamespace.Valid {
		return false
	}
	for _, run := range runs {
		if run.CleanupConfirmedAt.Valid {
			return true
		}
	}
	return false
}

func queueCleanupOverridden(
	d db.Deployment,
	runs []db.ListDeploymentRecoveryRunsRow,
) bool {
	if d.CleanupOverriddenAt.Valid {
		return true
	}
	for _, run := range runs {
		if run.CleanupOverriddenAt.Valid {
			return true
		}
	}
	return false
}

func isActiveDeploymentStatus(status string) bool {
	switch status {
	case "queued", "pending", "pending_approval", "running",
		"publishing_artifact", "awaiting_artifact_approval":
		return true
	default:
		return false
	}
}

func runNeedsResolution(run db.ListDeploymentRecoveryRunsRow) bool {
	if run.HasBufferedLogs != 0 {
		return true
	}
	switch run.State {
	case "claimed", "started", "cancel_requested":
		return true
	case "lost", "cancel_unconfirmed":
		return !run.CleanupOverriddenAt.Valid
	case "cleanup_unconfirmed":
		return !run.CleanupConfirmedAt.Valid && !run.CleanupOverriddenAt.Valid
	default:
		return false
	}
}

func evaluateOrphanedResolution(
	d db.Deployment,
	runs []db.ListDeploymentRecoveryRunsRow,
	activeArgo bool,
) (int, error) {
	if isActiveDeploymentStatus(d.Status) {
		return 0, ErrQueueResolveActiveDeployment
	}
	if d.ContainerNamespace.Valid {
		return 0, ErrQueueResolveLocalBarrier
	}
	if activeArgo {
		return 0, ErrQueueResolveArgoBarrier
	}
	unresolved := 0
	for _, run := range runs {
		if !runNeedsResolution(run) {
			continue
		}
		if run.AgentStatus != "revoked" && run.AgentStatus != "missing" {
			return 0, ErrQueueResolveActiveAgent
		}
		unresolved++
	}
	return unresolved, nil
}

// ReconcileDeploymentQueue only releases an existing slot with no blockers.
// It does not create cleanup evidence or change a terminal outcome.
func (r *Repository) ReconcileDeploymentQueue(
	ctx context.Context,
	id int64,
	entry db.CreateAuditLogParams,
) (bool, error) {
	changed := false
	err := withSQLiteBusyRetry(ctx, func() error {
		changed = false
		d, err := r.Queries.GetDeployment(ctx, id)
		if err != nil {
			return err
		}
		return r.withQueueTx(
			ctx,
			func(ctx context.Context, q *db.Queries) error {
				if _, err := q.LockDeploymentEnvironment(
					ctx,
					d.EnvironmentID,
				); err != nil {
					return err
				}
				owner, err := q.GetDeploymentSlot(ctx, id)
				switch {
				case errors.Is(err, sql.ErrNoRows):
					return nil
				case err != nil:
					return err
				case owner != id:
					return nil
				}
				state, err := deploymentQueueRecovery(ctx, q, id)
				if err != nil {
					return err
				}
				// Missing protocol rows are not proof that deleted work stopped.
				if len(state.BlockerIDs) != 0 || state.BufferedLogs != 0 ||
					!state.CleanupEvidence {
					return ErrQueueRecoveryBlocked
				}
				if err := advanceDeploymentQueue(ctx, q, id); err != nil {
					return err
				}
				entry.Action = "reconcile_deployment_queue"
				entry.EntityType = "deployment"
				entry.EntityID = sql.NullInt64{Int64: id, Valid: true}
				if _, err := q.CreateAuditLog(ctx, entry); err != nil {
					return err
				}
				changed = true
				return nil
			},
		)
	})
	return changed && err == nil, err
}

// ResolveOrphanedDeploymentQueue records an explicit administrator override for
// unresolved remote work belonging to revoked or missing agents, without
// fabricating cleanup_confirmed_at, and advances the queue slot when unblocked.
func (r *Repository) ResolveOrphanedDeploymentQueue(
	ctx context.Context,
	id int64,
	rawReason string,
	entry db.CreateAuditLogParams,
) (QueueResolutionResult, error) {
	reason, err := NormalizeQueueResolveReason(rawReason)
	if err != nil {
		return QueueResolutionResult{}, err
	}
	result := QueueResolutionResult{DeploymentID: id}
	err = withSQLiteBusyRetry(ctx, func() error {
		result = QueueResolutionResult{DeploymentID: id}
		initial, err := r.Queries.GetDeployment(ctx, id)
		if err != nil {
			return err
		}
		return r.withQueueTx(
			ctx,
			func(ctx context.Context, q *db.Queries) error {
				if _, err := q.LockDeploymentEnvironment(
					ctx,
					initial.EnvironmentID,
				); err != nil {
					return err
				}
				return resolveOrphanedDeploymentTx(
					ctx,
					q,
					id,
					reason,
					entry,
					&result,
				)
			},
		)
	})
	if err != nil {
		return QueueResolutionResult{}, err
	}
	return result, nil
}

func resolveOrphanedDeploymentTx(
	ctx context.Context,
	q *db.Queries,
	id int64,
	reason string,
	entry db.CreateAuditLogParams,
	result *QueueResolutionResult,
) error {
	d, err := q.GetDeployment(ctx, id)
	if err != nil {
		return err
	}
	owner, ownerErr := q.GetDeploymentSlot(ctx, id)
	if ownerErr != nil && !errors.Is(ownerErr, sql.ErrNoRows) {
		return ownerErr
	}
	ownsSlot := ownerErr == nil && owner == id
	runs, err := q.ListDeploymentRecoveryRuns(ctx, id)
	if err != nil {
		return err
	}
	activeArgo, err := q.HasActiveDeploymentArgoSync(ctx, id)
	if err != nil {
		return err
	}
	unresolved, blockErr := evaluateOrphanedResolution(d, runs, activeArgo != 0)
	if blockErr != nil {
		return blockErr
	}
	if unresolved == 0 {
		if !ownsSlot {
			return nil
		}
		return resolveStaleOverriddenSlotTx(
			ctx,
			q,
			d,
			runs,
			reason,
			entry,
			result,
		)
	}
	now, err := q.CurrentUnixTime(ctx)
	if err != nil {
		return err
	}
	stepCount, err := q.OverrideOrphanedRemoteStepRuns(
		ctx,
		db.OverrideOrphanedRemoteStepRunsParams{Now: now, DeploymentID: id},
	)
	if err != nil {
		return err
	}
	claimCount, err := q.OverrideOrphanedRemoteDeploymentClaims(
		ctx,
		db.OverrideOrphanedRemoteDeploymentClaimsParams{
			Now:          now,
			DeploymentID: id,
		},
	)
	if err != nil {
		return err
	}
	if stepCount+claimCount == 0 {
		return ErrQueueResolveActiveAgent
	}
	if err := q.MarkDeploymentCleanupOverridden(
		ctx,
		db.MarkDeploymentCleanupOverriddenParams{
			Now:          sql.NullInt64{Int64: now, Valid: true},
			DeploymentID: id,
		},
	); err != nil {
		return err
	}
	slotReleased, err := advanceResolvedSlotTx(ctx, q, id, owner, ownerErr)
	if err != nil {
		return err
	}
	agents := collectOrphanedAgentIDs(runs)
	auditEntry, err := buildResolveAuditEntry(
		entry,
		id,
		reason,
		stepCount+claimCount,
		agents,
		slotReleased,
	)
	if err != nil {
		return err
	}
	if _, err := q.CreateAuditLog(ctx, auditEntry); err != nil {
		return err
	}
	result.Changed = true
	result.SlotReleased = slotReleased
	result.OverriddenRuns = stepCount + claimCount
	result.OverriddenAgentIDs = agents
	return nil
}

func resolveStaleOverriddenSlotTx(
	ctx context.Context,
	q *db.Queries,
	d db.Deployment,
	runs []db.ListDeploymentRecoveryRunsRow,
	reason string,
	entry db.CreateAuditLogParams,
	result *QueueResolutionResult,
) error {
	blockers, err := q.ListDeploymentQueueBlockers(ctx, d.ID)
	if err != nil {
		return err
	}
	buffered, err := q.CountDeploymentBufferedRemoteLogs(ctx, d.ID)
	if err != nil {
		return err
	}
	if len(blockers) != 0 || buffered != 0 || !queueCleanupOverridden(d, runs) {
		return ErrQueueResolveNotOrphaned
	}
	if err := advanceDeploymentQueue(ctx, q, d.ID); err != nil {
		return err
	}
	auditEntry, err := buildResolveAuditEntry(
		entry,
		d.ID,
		reason,
		0,
		nil,
		true,
	)
	if err != nil {
		return err
	}
	if _, err := q.CreateAuditLog(ctx, auditEntry); err != nil {
		return err
	}
	result.Changed = true
	result.SlotReleased = true
	return nil
}

func advanceResolvedSlotTx(
	ctx context.Context,
	q *db.Queries,
	id, owner int64,
	ownerErr error,
) (bool, error) {
	if errors.Is(ownerErr, sql.ErrNoRows) {
		return false, nil
	}
	canAdvance := owner == id
	if !canAdvance {
		ownerState, err := deploymentQueueRecovery(ctx, q, owner)
		if err != nil {
			return false, err
		}
		canAdvance = ownerState.BufferedLogs == 0 &&
			(ownerState.CleanupEvidence || ownerState.CleanupOverridden)
	}
	if !canAdvance {
		return false, nil
	}
	if err := advanceDeploymentQueue(ctx, q, id); err != nil {
		return false, err
	}
	nextOwner, err := q.GetDeploymentSlot(ctx, id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return true, nil
	case err != nil:
		return false, err
	default:
		return nextOwner != owner, nil
	}
}

func collectOrphanedAgentIDs(
	runs []db.ListDeploymentRecoveryRunsRow,
) []string {
	seen := make(map[string]struct{}, len(runs))
	agents := make([]string, 0, len(runs))
	for _, run := range runs {
		if !runNeedsResolution(run) {
			continue
		}
		if _, ok := seen[run.AgentID]; ok {
			continue
		}
		seen[run.AgentID] = struct{}{}
		agents = append(agents, run.AgentID)
	}
	slices.Sort(agents)
	return agents
}

func buildResolveAuditEntry(
	entry db.CreateAuditLogParams,
	deploymentID int64,
	reason string,
	overriddenRuns int64,
	agentIDs []string,
	slotReleased bool,
) (db.CreateAuditLogParams, error) {
	details := map[string]any{}
	if entry.Details.Valid && strings.TrimSpace(entry.Details.String) != "" {
		if err := json.Unmarshal(
			[]byte(entry.Details.String),
			&details,
		); err != nil {
			return db.CreateAuditLogParams{}, err
		}
	}
	details["acknowledge_unconfirmed_cleanup"] = true
	details["reason"] = reason
	details["overridden_remote_runs"] = overriddenRuns
	details["slot_released"] = slotReleased
	if len(agentIDs) > 0 {
		details["overridden_agent_ids"] = agentIDs
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		return db.CreateAuditLogParams{}, err
	}
	entry.Action = "resolve_queue_slot"
	entry.EntityType = "deployment"
	entry.EntityID = sql.NullInt64{Int64: deploymentID, Valid: true}
	entry.Details = sql.NullString{String: string(encoded), Valid: true}
	return entry, nil
}
