package repository

import (
	"context"
	"database/sql"
	"fmt"

	"durpdeploy/internal/db"

	agentproto "github.com/DeveloperDurp/durpdeploy-agent/protocol"
)

func (r *Repository) RecordAgentPoll(
	ctx context.Context,
	heartbeat db.HeartbeatAgentParams,
	request agentproto.PollRequest,
) (int64, error) {
	return r.RecordAgentPollWithStaging(ctx, heartbeat, request, false)
}

func (r *Repository) RecordAgentPollWithStaging(
	ctx context.Context,
	heartbeat db.HeartbeatAgentParams,
	request agentproto.PollRequest,
	stagingSupported bool,
) (int64, error) {
	return r.RecordAgentPollCapabilities(ctx, heartbeat, AgentPollCapabilities{
		PollRequest: request, Staging: stagingSupported,
	})
}

type AgentPollCapabilities struct {
	agentproto.PollRequest
	Staging  bool
	Artifact bool
}

func (r *Repository) RecordAgentPollCapabilities(
	ctx context.Context,
	heartbeat db.HeartbeatAgentParams,
	request AgentPollCapabilities,
) (int64, error) {
	if request.Protocol == agentproto.AgentV1 {
		request.SupportedInterpreters = []agentproto.Interpreter{
			agentproto.InterpreterBash,
		}
	}
	if request.Protocol != agentproto.AgentV3 {
		request.ExecutionModes = []agentproto.ExecutionMode{
			agentproto.ExecutionHost,
		}
	}
	var (
		changed     int64
		completions []DeploymentCompletion
	)
	err := r.WithQueueMaintenanceTx(
		ctx,
		func(ctx context.Context, q *db.Queries) error {
			changed = 0
			completions = nil
			now, err := q.CurrentUnixTime(ctx)
			if err != nil {
				return fmt.Errorf("read agent heartbeat clock: %w", err)
			}
			heartbeat.Now = sql.NullInt64{Int64: now, Valid: true}
			changed, err = q.HeartbeatAgent(ctx, heartbeat)
			if err != nil {
				return fmt.Errorf("record agent heartbeat: %w", err)
			}
			if changed == 0 {
				return nil
			}
			unchanged, err := request.matchesStoredCapabilities(
				ctx,
				q,
				heartbeat.ID,
			)
			if err != nil {
				return err
			}
			if !unchanged {
				if err := request.recordTransferCapabilities(
					ctx,
					q,
					heartbeat.ID,
				); err != nil {
					return err
				}
				if err := request.recordExecutionCapabilities(ctx, q, heartbeat.ID); err != nil {
					return err
				}
			}
			if request.Protocol == agentproto.AgentV3 &&
				len(request.ContainerRuntimes) > 0 {
				if err := q.ConfirmRemoteStepCleanup(
					ctx,
					db.ConfirmRemoteStepCleanupParams{
						Now: heartbeat.Now, AgentID: heartbeat.ID,
					},
				); err != nil {
					return fmt.Errorf(
						"confirm remote step cleanup: %w",
						err,
					)
				}
				if err := q.ConfirmRemoteDeploymentCleanup(
					ctx,
					db.ConfirmRemoteDeploymentCleanupParams{
						Now: heartbeat.Now, AgentID: heartbeat.ID,
					},
				); err != nil {
					return fmt.Errorf(
						"confirm remote deployment cleanup: %w",
						err,
					)
				}
			}
			if _, err := q.FailUnsupportedWaitingRemoteStepRuns(
				ctx,
				db.FailUnsupportedWaitingRemoteStepRunsParams{
					Now:     heartbeat.Now,
					AgentID: heartbeat.ID,
				},
			); err != nil {
				return fmt.Errorf("fail unsupported remote steps: %w", err)
			}
			if err := q.FailUnsupportedWaitingRemoteDeploymentClaims(ctx,
				db.FailUnsupportedWaitingRemoteDeploymentClaimsParams{
					Now: heartbeat.Now, AgentID: heartbeat.ID,
				}); err != nil {
				return fmt.Errorf("fail unsupported legacy claims: %w", err)
			}
			failed, err := q.FailUnsupportedRemoteDeploymentStatus(ctx,
				db.FailUnsupportedRemoteDeploymentStatusParams{
					Now: heartbeat.Now, AgentID: heartbeat.ID,
				})
			if err != nil {
				return err
			}
			for _, row := range failed {
				completions = append(completions, DeploymentCompletion{
					Kind:       row.Kind,
					Operation:  row.Operation,
					Status:     "failed",
					StartedAt:  row.StartedAt,
					FinishedAt: heartbeat.Now.Int64,
				})
			}
			return nil
		},
	)
	if err == nil {
		r.RecordDeploymentCompletions(completions)
	}
	return changed, err
}

func (request AgentPollCapabilities) recordExecutionCapabilities(
	ctx context.Context,
	q *db.Queries,
	agentID string,
) error {
	if err := q.SetAgentProtocol(ctx, db.SetAgentProtocolParams{
		ID: agentID,
		AgentProtocol: sql.NullString{
			String: string(request.Protocol), Valid: true,
		},
	}); err != nil {
		return fmt.Errorf("record agent protocol: %w", err)
	}
	if err := clearAgentCapabilities(ctx, q, agentID); err != nil {
		return fmt.Errorf("replace agent interpreters: %w", err)
	}
	for _, value := range request.SupportedInterpreters {
		if _, err := q.AddAgentInterpreter(
			ctx,
			db.AddAgentInterpreterParams{
				AgentID: agentID, Interpreter: string(value),
			},
		); err != nil {
			return fmt.Errorf("record agent interpreter: %w", err)
		}
	}
	for _, mode := range request.ExecutionModes {
		if err := q.AddAgentExecutionMode(
			ctx,
			db.AddAgentExecutionModeParams{
				AgentID: agentID, ExecutionMode: string(mode),
			},
		); err != nil {
			return fmt.Errorf("record execution mode: %w", err)
		}
	}
	for _, runtime := range request.ContainerRuntimes {
		if err := q.AddAgentContainerRuntime(
			ctx,
			db.AddAgentContainerRuntimeParams{
				AgentID: agentID, Runtime: string(runtime),
			},
		); err != nil {
			return fmt.Errorf("record container runtime: %w", err)
		}
	}
	for _, interpreter := range request.ContainerInterpreters {
		if err := q.AddAgentContainerInterpreter(
			ctx,
			db.AddAgentContainerInterpreterParams{
				AgentID: agentID, Interpreter: string(interpreter),
			},
		); err != nil {
			return fmt.Errorf("record container interpreter: %w", err)
		}
	}
	return nil
}

func clearAgentCapabilities(
	ctx context.Context,
	q *db.Queries,
	agentID string,
) error {
	if _, err := q.DeleteAgentInterpreters(ctx, agentID); err != nil {
		return fmt.Errorf("clear host interpreters: %w", err)
	}
	if err := q.DeleteAgentExecutionModes(ctx, agentID); err != nil {
		return fmt.Errorf("clear execution modes: %w", err)
	}
	if err := q.DeleteAgentContainerRuntimes(ctx, agentID); err != nil {
		return fmt.Errorf("clear container runtimes: %w", err)
	}
	if err := q.DeleteAgentContainerInterpreters(ctx, agentID); err != nil {
		return fmt.Errorf("clear container interpreters: %w", err)
	}
	return nil
}

func clearAgentTransferCapabilities(
	ctx context.Context,
	q *db.Queries,
	agentID string,
) error {
	if err := q.ClearAgentStagingCapability(ctx, agentID); err != nil {
		return err
	}
	if err := q.ClearAgentArtifactCapability(ctx, agentID); err != nil {
		return err
	}
	return q.ClearAgentResourcePolicy(ctx, agentID)
}
