package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"durpdeploy/internal/db"
	"durpdeploy/internal/gate"
)

type RunbookExecutionRequest struct {
	ProjectID               int64
	RunbookID               int64
	VersionID               int64
	EnvironmentID           int64
	ActorUserID             sql.NullInt64
	ScheduleID              sql.NullInt64
	ScheduleNextRunAt       int64
	ScheduleExpectedRunAt   int64
	FiredAt                 int64
	RetrySourceDeploymentID int64
	AnsibleCheckMode        bool
	InvokingToken           TokenInvocation
}

var ErrRunbookScheduleConflict = errors.New("runbook schedule already fired")

var ErrRunbookGate = errors.New("runbook lifecycle gate blocked execution")
var ErrRunbookRemoteOutcomeUnconfirmed = errors.New(
	"runbook remote outcome is unconfirmed",
)

func (r *Repository) CreateRunbookExecution(
	ctx context.Context,
	arg RunbookExecutionRequest,
) (db.RunbookExecution, DeploymentResult, error) {
	var execution db.RunbookExecution
	var result DeploymentResult
	err := withSQLiteBusyRetry(ctx, func() error {
		return r.withQueueTx(
			ctx,
			func(ctx context.Context, q *db.Queries) error {
				if err := prepareRunbookExecutionAdmission(ctx, q, arg); err != nil {
					return err
				}
				var version db.RunbookVersion
				var err error
				if arg.VersionID == 0 {
					version, err = q.GetLatestRunbookVersion(ctx, arg.RunbookID)
				} else {
					version, err = q.GetRunbookVersion(
						ctx,
						db.GetRunbookVersionParams{
							ID: arg.VersionID, RunbookID: arg.RunbookID,
						},
					)
				}
				if err != nil {
					return err
				}
				project, err := q.GetProject(ctx, arg.ProjectID)
				if err != nil {
					return err
				}
				release, err := q.GetRelease(ctx, version.ReleaseID)
				if err != nil {
					return err
				}
				if err := VerifyExecuteTokenForRunbookTx(
					ctx,
					q,
					arg.InvokingToken,
					arg.ProjectID,
					arg.EnvironmentID,
					arg.RunbookID,
					version,
					release,
				); err != nil {
					return err
				}
				if arg.InvokingToken.TokenID != "" &&
					arg.RetrySourceDeploymentID != 0 {
					if err := verifyExecuteRetryRunbookOwnershipTx(
						ctx, q, arg.InvokingToken, arg.RetrySourceDeploymentID,
					); err != nil {
						return err
					}
				}
				blocked, reason, approval, err := gate.CheckAndApproval(
					ctx, q, project, release, arg.EnvironmentID,
				)
				if err != nil {
					return err
				}
				if blocked {
					return fmt.Errorf("%w: %s", ErrRunbookGate, reason)
				}
				status := "pending"
				if approval {
					status = "pending_approval"
				}
				params := db.CreateDeploymentParams{
					ReleaseID:        version.ReleaseID,
					EnvironmentID:    arg.EnvironmentID,
					Status:           status,
					AnsibleCheckMode: AnsibleCheckMode(arg.AnsibleCheckMode),
				}
				if arg.RetrySourceDeploymentID != 0 {
					result, err = r.createDeploymentFromDeployment(
						ctx,
						q,
						params,
						arg.RetrySourceDeploymentID,
					)
				} else {
					result, err = r.createDeployment(ctx, q, params)
				}
				if err != nil {
					return err
				}
				if err := q.SetRunbookDeploymentKind(
					ctx,
					result.Deployment.ID,
				); err != nil {
					return err
				}
				result.Deployment.Kind = "runbook"
				execution, err = q.CreateRunbookExecution(ctx,
					db.CreateRunbookExecutionParams{
						RunbookVersionID: version.ID,
						DeploymentID:     result.Deployment.ID,
						ActorUserID:      arg.ActorUserID,
						ScheduleID:       arg.ScheduleID,
					})
				if err != nil {
					return err
				}
				if arg.InvokingToken.TokenID != "" {
					tokID := sql.NullString{
						String: arg.InvokingToken.TokenID,
						Valid:  true,
					}
					if err := q.SetRunbookExecutionInvokingToken(
						ctx,
						db.SetRunbookExecutionInvokingTokenParams{
							InvokingTokenID: tokID,
							ID:              execution.ID,
						},
					); err != nil {
						return err
					}
					execution.InvokingTokenID = tokID
				}
				return nil
			},
		)
	})
	if err != nil {
		return db.RunbookExecution{}, DeploymentResult{},
			fmt.Errorf("create runbook execution: %w", err)
	}
	return execution, result, nil
}

func prepareRunbookExecutionAdmission(
	ctx context.Context,
	q *db.Queries,
	arg RunbookExecutionRequest,
) error {
	if err := lockRunbookAdmission(ctx, q, arg); err != nil {
		return err
	}
	if arg.RetrySourceDeploymentID != 0 {
		source, err := q.GetDeployment(
			ctx,
			arg.RetrySourceDeploymentID,
		)
		if err != nil {
			return fmt.Errorf(
				"get retry source deployment: %w",
				err,
			)
		}
		unconfirmed, err := q.HasUnconfirmedContainerCleanup(
			ctx,
			source.ID,
		)
		if err != nil {
			return err
		}
		if unconfirmed != 0 {
			return ErrContainerCleanupUnconfirmed
		}
		active, err := q.HasUnconfirmedRunbookRemoteOutcome(
			ctx, arg.RetrySourceDeploymentID)
		if err != nil {
			return err
		}
		if active != 0 {
			return ErrRunbookRemoteOutcomeUnconfirmed
		}
	}
	if arg.ScheduleID.Valid {
		changed, err := q.AdvanceRunbookSchedule(ctx,
			db.AdvanceRunbookScheduleParams{
				NextRunAt: arg.ScheduleNextRunAt,
				LastFiredAt: sql.NullInt64{
					Int64: arg.FiredAt,
					Valid: true,
				},
				ID:          arg.ScheduleID.Int64,
				NextRunAt_2: arg.ScheduleExpectedRunAt,
			})
		if err != nil {
			return err
		}
		if changed != 1 {
			return ErrRunbookScheduleConflict
		}
	}
	return nil
}

func (r *Repository) ListRunbookLogs(
	ctx context.Context,
	deploymentID int64,
) ([]db.DeploymentLog, error) {
	logs := make([]db.DeploymentLog, 0)
	err := r.ForEachDeploymentLogByDeploymentAsc(ctx, deploymentID,
		func(log db.DeploymentLog) error {
			logs = append(logs, log)
			return nil
		})
	return logs, err
}
