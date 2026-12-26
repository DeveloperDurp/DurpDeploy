package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"durpdeploy/internal/agentexecution"
	"durpdeploy/internal/artifact"
	"durpdeploy/internal/db"
	"durpdeploy/internal/stepdefinition"
)

var (
	ErrDeploymentApprovalConflict = errors.New(
		"deployment is not pending approval",
	)
	ErrContainerCleanupUnconfirmed = errors.New(
		"container cleanup unconfirmed; retry after successful runtime reconciliation",
	)
	// ErrLegacyServerStep is returned when a release still contains a
	// local step without a container image. Local steps always run in a
	// container, so such releases cannot execute; recreate the step and
	// create a new release.
	ErrLegacyServerStep = errors.New(
		"legacy local step has no container image; " +
			"recreate the step and create a new release",
	)
)

type ExecutionMode string

const (
	ExecutionLocal  ExecutionMode = "local"
	ExecutionRemote ExecutionMode = "remote"
)

type DeploymentResult struct {
	Deployment    db.Deployment
	Mode          ExecutionMode
	StepSelection *FrozenStepSelection
	Steps         []DeploymentStepSummary
}

func (r DeploymentResult) APIResponse() DeploymentAPIResponse {
	return DeploymentAPIResponse{
		Deployment:    r.Deployment,
		StepSelection: r.StepSelection,
		Steps:         r.Steps,
	}
}

func (r *Repository) CreateDeployment(
	ctx context.Context,
	arg db.CreateDeploymentParams,
) (DeploymentResult, error) {
	return r.CreateDeploymentIdempotent(ctx, arg, IdempotencyRequest{})
}

func (r *Repository) CreateDeploymentWithSelection(
	ctx context.Context,
	arg db.CreateDeploymentParams,
	selection *StepSelectionRequest,
) (DeploymentResult, error) {
	return r.CreateDeploymentIdempotentWithSelection(
		ctx, arg, IdempotencyRequest{}, selection,
	)
}

func (r *Repository) CreateDeploymentIdempotent(
	ctx context.Context, arg db.CreateDeploymentParams,
	request IdempotencyRequest,
) (DeploymentResult, error) {
	return r.CreateDeploymentIdempotentWithSelection(ctx, arg, request, nil)
}

type lockedLifecycleKey struct{}

func (r *Repository) withReleaseLifecycleQueueTx(
	ctx context.Context,
	releaseID int64,
	fn func(context.Context, *db.Queries) error,
) error {
	const maxLifecycleRetries = 5
	for range maxLifecycleRetries {
		candidateLC, err := r.releaseCandidateLifecycle(ctx, releaseID)
		if err != nil {
			return err
		}
		err = withSQLiteBusyRetry(ctx, func() error {
			return r.withQueueTx(
				ctx,
				func(ctx context.Context, q *db.Queries) error {
					if candidateLC.Valid {
						lockedLC, err := q.LockLifecycle(ctx, candidateLC.Int64)
						if err != nil {
							return err
						}
						if lockedLC == 0 {
							return errDeploymentLifecycleChanged
						}
					}
					txCtx := context.WithValue(
						ctx, lockedLifecycleKey{}, candidateLC,
					)
					return fn(txCtx, q)
				},
			)
		})
		if errors.Is(err, errDeploymentLifecycleChanged) {
			continue
		}
		return err
	}
	return errors.New("project lifecycle changed concurrently")
}

// releaseCandidateLifecycle reads the release and its project in separate
// autocommit queries so SQL Server never holds a shared lock on releases while
// probing projects, which would invert the project -> release write lock order
// in lockRelease and deadlock under concurrent deployment admission.
func (r *Repository) releaseCandidateLifecycle(
	ctx context.Context,
	releaseID int64,
) (sql.NullInt64, error) {
	release, err := r.Queries.GetRelease(ctx, releaseID)
	if err == nil {
		var project db.Project
		project, err = r.Queries.GetProject(ctx, release.ProjectID)
		if err == nil {
			return project.LifecycleID, nil
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return sql.NullInt64{}, nil
	}
	return sql.NullInt64{}, err
}

func (r *Repository) CreateDeploymentIdempotentWithSelection(
	ctx context.Context, arg db.CreateDeploymentParams,
	request IdempotencyRequest,
	selection *StepSelectionRequest,
) (DeploymentResult, error) {
	return r.CreateDeploymentIdempotentWithSelectionForToken(
		ctx, arg, request, selection, TokenInvocation{},
	)
}

func (r *Repository) CreateDeploymentIdempotentWithSelectionForToken(
	ctx context.Context, arg db.CreateDeploymentParams,
	request IdempotencyRequest,
	selection *StepSelectionRequest,
	inv TokenInvocation,
) (DeploymentResult, error) {
	if err := r.MaintainArtifactGates(ctx); err != nil {
		return DeploymentResult{}, err
	}
	var result DeploymentResult
	err := r.withReleaseLifecycleQueueTx(
		ctx,
		arg.ReleaseID,
		func(ctx context.Context, q *db.Queries) error {
			result = DeploymentResult{}
			var isExecuteToken bool
			if inv.TokenID != "" {
				release, err := q.GetRelease(ctx, arg.ReleaseID)
				if err != nil {
					return err
				}
				if err := VerifyExecuteTokenForDeploymentTx(
					ctx, q, inv, release.ProjectID,
				); err != nil {
					return err
				}
				tok, err := q.GetApiTokenByID(ctx, inv.TokenID)
				if err != nil {
					return err
				}
				isExecuteToken = tok.Scope == TokenScopeExecute
			}
			if err := request.Claim(ctx, q); err != nil {
				return err
			}
			var createErr error
			result, createErr = r.createDeploymentWithSelection(
				ctx, q, arg, selection,
			)
			if createErr != nil {
				return createErr
			}
			if inv.TokenID != "" {
				tokID := sql.NullString{String: inv.TokenID, Valid: true}
				if err := q.SetDeploymentInvokingToken(
					ctx,
					db.SetDeploymentInvokingTokenParams{
						InvokingTokenID: tokID,
						ID:              result.Deployment.ID,
					},
				); err != nil {
					return err
				}
				result.Deployment.InvokingTokenID = tokID
			}
			if isExecuteToken {
				release, err := q.GetRelease(ctx, arg.ReleaseID)
				if err != nil {
					return err
				}
				return request.Complete(ctx, q, map[string]any{
					"id":             result.Deployment.ID,
					"project_id":     release.ProjectID,
					"release_id":     result.Deployment.ReleaseID,
					"environment_id": result.Deployment.EnvironmentID,
					"status":         result.Deployment.Status,
					"created_at":     result.Deployment.CreatedAt,
				})
			}
			return request.Complete(ctx, q, result.APIResponse())
		},
	)
	if err != nil {
		return DeploymentResult{}, fmt.Errorf("create deployment: %w", err)
	}
	return result, nil
}

func (r *Repository) CreateDeploymentFromDeployment(
	ctx context.Context,
	arg db.CreateDeploymentParams,
	sourceDeploymentID int64,
) (DeploymentResult, error) {
	return r.CreateDeploymentFromDeploymentForToken(
		ctx, arg, sourceDeploymentID, TokenInvocation{},
	)
}

func (r *Repository) CreateDeploymentFromDeploymentForToken(
	ctx context.Context,
	arg db.CreateDeploymentParams,
	sourceDeploymentID int64,
	inv TokenInvocation,
) (DeploymentResult, error) {
	if err := r.MaintainArtifactGates(ctx); err != nil {
		return DeploymentResult{}, err
	}
	var result DeploymentResult
	err := r.withReleaseLifecycleQueueTx(
		ctx,
		arg.ReleaseID,
		func(ctx context.Context, q *db.Queries) error {
			result = DeploymentResult{}
			if inv.TokenID != "" {
				release, err := q.GetRelease(ctx, arg.ReleaseID)
				if err != nil {
					return err
				}
				if err := VerifyExecuteTokenForDeploymentTx(
					ctx, q, inv, release.ProjectID,
				); err != nil {
					return err
				}
				if err := verifyExecuteRetryDeploymentOwnershipTx(
					ctx, q, inv, sourceDeploymentID,
				); err != nil {
					return err
				}
			}
			var err error
			result, err = r.createDeploymentFromDeployment(
				ctx, q, arg, sourceDeploymentID,
			)
			if err != nil {
				return err
			}
			if inv.TokenID != "" {
				tokID := sql.NullString{String: inv.TokenID, Valid: true}
				if err := q.SetDeploymentInvokingToken(
					ctx,
					db.SetDeploymentInvokingTokenParams{
						InvokingTokenID: tokID,
						ID:              result.Deployment.ID,
					},
				); err != nil {
					return err
				}
				result.Deployment.InvokingTokenID = tokID
			}
			return nil
		},
	)
	if err != nil {
		return DeploymentResult{}, fmt.Errorf(
			"create deployment from deployment: %w", err,
		)
	}
	return result, nil
}

func (r *Repository) ApproveDeployment(
	ctx context.Context,
	approval db.CreateApprovalParams,
) (DeploymentResult, error) {
	return r.approveDeployment(ctx, approval, false)
}

func (r *Repository) ApproveDeploymentAsGlobalAdmin(
	ctx context.Context,
	approval db.CreateApprovalParams,
) (DeploymentResult, error) {
	return r.approveDeployment(ctx, approval, true)
}

func (r *Repository) approveDeployment(
	ctx context.Context, approval db.CreateApprovalParams, global bool,
) (DeploymentResult, error) {
	var result DeploymentResult
	err := r.WithDeploymentTx(
		ctx,
		approval.DeploymentID,
		func(ctx context.Context, q *db.Queries) error {
			locked, err := q.LockDeploymentApproval(ctx, approval.DeploymentID)
			if err != nil {
				return fmt.Errorf("lock deployment approval: %w", err)
			}
			if locked == 0 {
				if _, err := q.GetDeployment(
					ctx,
					approval.DeploymentID,
				); err != nil {
					return err
				}
				return ErrDeploymentApprovalConflict
			}
			deployment, err := q.GetDeployment(ctx, approval.DeploymentID)
			if err != nil {
				return fmt.Errorf("get deployment: %w", err)
			}
			if err := requireArgoAppProjectApprover(
				ctx, q, deployment, &approval, global,
			); err != nil {
				return err
			}
			if _, err := q.CreateApproval(ctx, approval); err != nil {
				return fmt.Errorf("create approval: %w", err)
			}
			changed, err := q.ApproveDeploymentStatus(
				ctx,
				approval.DeploymentID,
			)
			if err != nil {
				return fmt.Errorf("approve deployment status: %w", err)
			}
			if changed != 1 {
				return ErrDeploymentApprovalConflict
			}
			if err := advanceEnvironmentQueue(
				ctx,
				q,
				deployment.EnvironmentID,
			); err != nil {
				return err
			}
			deployment, err = q.GetDeployment(ctx, deployment.ID)
			if err != nil {
				return err
			}
			result = deploymentResult(deployment)
			return nil
		},
	)
	if err != nil {
		return DeploymentResult{}, fmt.Errorf("approve deployment: %w", err)
	}
	if result.Mode == ExecutionRemote {
		r.notifyRemoteWork(result.Deployment.AssignedAgentID.String)
	}
	r.NotifyRollout()
	return result, nil
}

func deploymentResult(deployment db.Deployment) DeploymentResult {
	mode := ExecutionLocal
	if deployment.AssignedAgentID.Valid {
		mode = ExecutionRemote
	}
	return DeploymentResult{Deployment: deployment, Mode: mode}
}

func (r *Repository) deploymentStepsFromRelease(
	raw string,
) ([]DeploymentStepSnapshot, error) {
	return r.decodeDeploymentSteps(raw, false)
}

func (r *Repository) decodeDeploymentSteps(
	raw string,
	forRefresh bool,
) ([]DeploymentStepSnapshot, error) {
	// Deployment position follows the array, including legacy snapshots whose
	// sort_order metadata was ignored by this decoder.
	var source []struct {
		stepdefinition.Definition
		SortOrder json.RawMessage `json:"sort_order"`
	}
	if err := json.Unmarshal([]byte(raw), &source); err != nil {
		return nil, fmt.Errorf("decode release steps: %w", err)
	}
	steps := make([]DeploymentStepSnapshot, len(source))
	for i, step := range source {
		if err := step.ValidateKind(); err != nil {
			return nil, fmt.Errorf("step %q: %w", step.Name, err)
		}
		// Refresh replaces historical limits with validated project steps.
		// Retain malformed/negative and legacy-image checks on the old source.
		if !forRefresh || step.TimeoutSeconds < 0 || step.MaxRetries < 0 {
			if err := agentexecution.ValidateLimitsWithPolicy(step.TimeoutSeconds, step.MaxRetries, r.ResourceLimits().Execution); err != nil {
				return nil, fmt.Errorf("step %q: %w", step.Name, err)
			}
		}
		target := step.ExecutionTarget
		if target == "" {
			target = "local"
		}
		if target != "local" && target != "agent" {
			return nil, fmt.Errorf(
				"step %q has unknown execution target %q",
				step.Name, target,
			)
		}
		if target == "local" &&
			strings.TrimSpace(step.ContainerImage) == "" {
			return nil, fmt.Errorf(
				"step %q: %w", step.Name, ErrLegacyServerStep,
			)
		}
		mode, err := agentexecution.Parse(agentexecution.Config{
			Target: target, Mode: step.AgentExecutionMode,
			Image: step.ContainerImage, VariableNames: step.VariableNames,
		})
		if err != nil {
			return nil, fmt.Errorf("step %q: %w", step.Name, err)
		}
		if err := artifact.ValidateGateConfig(
			target,
			step.NetworkMode,
			step.ApprovalArtifactPath,
			step.ApprovalReviewPath,
			step.ApprovalReviewFormat,
			step.SkipApprovalWhenNoChanges,
		); err != nil {
			return nil, err
		}
		skipNoChanges := int64(0)
		if step.SkipApprovalWhenNoChanges {
			skipNoChanges = 1
		}
		steps[i] = DeploymentStepSnapshot{
			CreateDeploymentStepParams: db.CreateDeploymentStepParams{
				Kind: step.StepKind(), AnsibleJson: step.Ansible.JSON(),
				Name:                      step.Name,
				ScriptBody:                step.ScriptBody,
				TimeoutSeconds:            step.TimeoutSeconds,
				MaxRetries:                step.MaxRetries,
				ExecutionTarget:           target,
				AgentExecutionMode:        string(mode),
				Interpreter:               step.Interpreter,
				ContainerImage:            step.ContainerImage,
				NetworkMode:               step.NetworkMode,
				ApprovalArtifactPath:      step.ApprovalArtifactPath,
				ApprovalReviewPath:        step.ApprovalReviewPath,
				ApprovalReviewFormat:      step.ApprovalReviewFormat,
				SkipApprovalWhenNoChanges: skipNoChanges,
				RequiresPreviousStaging:   step.RequiresPreviousStagingColumn(),
				VariableNames: marshalVariableNames(
					step.VariableNames,
				),
			},
			Selectors: step.AgentSelectors,
		}
	}
	return steps, nil
}

// marshalVariableNames encodes the optional restriction as the JSON array text
// the deployment_steps.variable_names column stores. Missing (legacy) and
// unrestricted values both store "[]", never "".
func marshalVariableNames(variableNames []string) string {
	if variableNames == nil {
		variableNames = []string{}
	}
	encoded, err := json.Marshal(variableNames)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}
