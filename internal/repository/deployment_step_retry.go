package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"durpdeploy/internal/agentexecution"
	"durpdeploy/internal/db"
	"durpdeploy/internal/mssqldriver"
)

const StepSkipOutsideRetry = "outside_retry"

var (
	ErrStepRetryInvalidSelection = errors.New(
		"invalid step retry selection",
	)
	ErrStepRetryUnsupportedKind = errors.New(
		"single-step retry is only supported for deployments, not runbook executions",
	)
	ErrStepRetrySourceNotFailed = errors.New(
		"single-step retry requires a failed deployment",
	)
	ErrStepRetryCleanupUnconfirmed = errors.New(
		"cannot retry step while prior execution or cleanup is still unconfirmed",
	)
	ErrStepRetryStepNotFailed = errors.New(
		"selected step did not fail in the source deployment",
	)
	ErrStepRetryArtifactGateProtected = errors.New(
		"single-step retry is not supported inside an artifact-gated suffix; create a complete gated deployment instead",
	)
	ErrStepRetryStagingRequired = errors.New(
		"the staging files this step needs are unavailable or have expired",
	)
	ErrStepRetryMutableImage = errors.New(
		"container step requires a digest-pinned image (@sha256:...) or captured immutable image identity to retry",
	)
	ErrStepRetryMissingVariableCapture = errors.New(
		"source deployment is missing its immutable variable capture",
	)
	ErrStepRetryMissingPackagePin = errors.New(
		"source deployment is missing its retained package pin",
	)
	ErrStepRetryUnreproducible = errors.New(
		"source deployment is missing frozen step snapshots required for retry",
	)
	ErrStepRetryActiveConflict = errors.New(
		"a retry for this step target is already active or awaiting cleanup confirmation",
	)
	ErrStepRetryWholeDeploymentRepeat = errors.New(
		"whole-deployment retry or redeploy is not supported for a single-step retry; retry the original deployment or retry a failed step instead",
	)
)

type DeploymentStepRetryRequest struct {
	SourceDeploymentID int64
	StepIndex          int64
	AgentID            string
	ActorUserID        sql.NullInt64
	RequiresApproval   bool
	Idempotency        IdempotencyRequest
	FormatResponse     func(DeploymentStepRetryResult) any
}

type DeploymentStepRetryInfo struct {
	SourceDeploymentID int64  `json:"source_deployment_id"`
	RootDeploymentID   int64  `json:"root_deployment_id"`
	ChildDeploymentID  int64  `json:"child_deployment_id"`
	OriginalStepIndex  int64  `json:"original_step_index"`
	OriginalAgentID    string `json:"original_agent_id,omitempty"`
	RetrySequence      int64  `json:"retry_sequence"`
	ChildStatus        string `json:"child_status,omitempty"`
	ActorUserID        *int64 `json:"actor_user_id,omitempty"`
	ActorName          string `json:"actor_name,omitempty"`
	CreatedAt          int64  `json:"created_at"`
}

type DeploymentStepSelectionInfo struct {
	StepIndex               int64  `json:"step_index"`
	Name                    string `json:"name"`
	ExecutionTarget         string `json:"execution_target"`
	Included                bool   `json:"included"`
	SkipReason              string `json:"skip_reason,omitempty"`
	TargetAgentID           string `json:"target_agent_id,omitempty"`
	RequiresPreviousStaging bool   `json:"requires_previous_staging"`
}

type DeploymentStepRetryLineage struct {
	Parent      *DeploymentStepRetryInfo  `json:"step_retry,omitempty"`
	Retries     []DeploymentStepRetryInfo `json:"step_retries,omitempty"`
	ActiveSlots map[string]int64          `json:"-"`
}

type DeploymentStepRetryResult struct {
	DeploymentResult
	Retry     DeploymentStepRetryInfo
	Selection []DeploymentStepSelectionInfo
	StepName  string
}

func StepRetrySlotKey(stepIndex int64, agentID string) string {
	return fmt.Sprintf("%d:%s", stepIndex, agentID)
}

func IsDigestPinnedImage(ref string) bool {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" || trimmed != ref || strings.HasPrefix(trimmed, "-") ||
		strings.ContainsAny(trimmed, " \t\r\n\x00") {
		return false
	}
	idx := strings.LastIndex(trimmed, "@sha256:")
	if idx <= 0 {
		return false
	}
	prefix := trimmed[:idx]
	digest := trimmed[idx+len("@sha256:"):]
	if strings.HasSuffix(prefix, "/") || strings.HasSuffix(prefix, "@") {
		return false
	}
	return isHex64(digest)
}

func IsImmutableImageIdentity(ref string) bool {
	if IsDigestPinnedImage(ref) {
		return true
	}
	if strings.HasPrefix(ref, "sha256:") {
		return isHex64(strings.TrimPrefix(ref, "sha256:"))
	}
	return isHex64(ref)
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isLower := c >= 'a' && c <= 'f'
		isUpper := c >= 'A' && c <= 'F'
		if !isDigit && !isLower && !isUpper {
			return false
		}
	}
	return true
}

func (r *Repository) CreateDeploymentStepRetry(
	ctx context.Context,
	req DeploymentStepRetryRequest,
) (DeploymentStepRetryResult, error) {
	if err := r.MaintainArtifactGates(ctx); err != nil {
		return DeploymentStepRetryResult{}, err
	}
	var result DeploymentStepRetryResult
	err := mssqldriver.RetryDeadlock(ctx, func() error {
		return withSQLiteBusyRetry(ctx, func() error {
			result = DeploymentStepRetryResult{}
			return r.withQueueTx(
				ctx,
				func(ctx context.Context, q *db.Queries) error {
					if err := req.Idempotency.Claim(ctx, q); err != nil {
						return err
					}
					var createErr error
					result, createErr = r.createDeploymentStepRetry(ctx, q, req)
					if createErr != nil {
						return createErr
					}
					payload := any(result.Deployment)
					if req.FormatResponse != nil {
						payload = req.FormatResponse(result)
					}
					return req.Idempotency.Complete(ctx, q, payload)
				},
			)
		})
	})
	if err != nil {
		return DeploymentStepRetryResult{}, fmt.Errorf(
			"create deployment step retry: %w",
			err,
		)
	}
	return result, nil
}

func (r *Repository) createDeploymentStepRetry(
	ctx context.Context,
	q *db.Queries,
	req DeploymentStepRetryRequest,
) (DeploymentStepRetryResult, error) {
	source, err := q.GetDeployment(ctx, req.SourceDeploymentID)
	if err != nil {
		return DeploymentStepRetryResult{}, err
	}
	if rows, err := q.LockDeploymentEnvironment(
		ctx,
		source.EnvironmentID,
	); err != nil {
		return DeploymentStepRetryResult{}, err
	} else if rows == 0 {
		return DeploymentStepRetryResult{}, ErrDeploymentParent
	}
	if err := lockRelease(ctx, q, source.ReleaseID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return DeploymentStepRetryResult{}, ErrDeploymentParent
		}
		return DeploymentStepRetryResult{}, err
	}
	source, err = q.GetDeployment(ctx, req.SourceDeploymentID)
	if err != nil {
		return DeploymentStepRetryResult{}, err
	}
	if source.Kind != "deployment" {
		return DeploymentStepRetryResult{}, ErrStepRetryUnsupportedKind
	}
	if source.Operation == ArgoSyncOperation {
		return DeploymentStepRetryResult{}, ErrArgoOperation
	}
	if source.Status != "failed" {
		return DeploymentStepRetryResult{}, ErrStepRetrySourceNotFailed
	}

	if err := checkStepRetrySourceBarriers(ctx, q, source.ID); err != nil {
		return DeploymentStepRetryResult{}, err
	}

	stepSource, sourceSteps, releaseStepCount, err := loadStepRetrySourceSteps(
		ctx, q, source.ID,
	)
	if err != nil {
		return DeploymentStepRetryResult{}, err
	}
	if req.StepIndex < 0 || req.StepIndex >= releaseStepCount ||
		req.StepIndex >= int64(len(sourceSteps)) {
		return DeploymentStepRetryResult{}, fmt.Errorf(
			"%w: step index %d is out of range",
			ErrStepRetryInvalidSelection,
			req.StepIndex,
		)
	}
	selected := sourceSteps[req.StepIndex]
	if selected.StepIndex != req.StepIndex {
		return DeploymentStepRetryResult{}, ErrStepRetryUnreproducible
	}
	if selected.Included == 0 {
		return DeploymentStepRetryResult{}, ErrStepRetryStepNotFailed
	}

	agentID := strings.TrimSpace(req.AgentID)
	if err := validateStepRetryTargetFailure(
		ctx, q, source.ID, selected, agentID,
	); err != nil {
		return DeploymentStepRetryResult{}, err
	}

	if err := validateStepRetryArtifact(sourceSteps, req.StepIndex); err != nil {
		return DeploymentStepRetryResult{}, err
	}

	includeFollowing := agentID == ""
	includedSet := make(map[int]bool, releaseStepCount)
	pinnedImages := make(map[int]string)
	includedSnapshots := make([]DeploymentStepSnapshot, 0, releaseStepCount)
	for i := 0; i < int(releaseStepCount); i++ {
		step := sourceSteps[i]
		isSelected := int64(i) == req.StepIndex
		if !isSelected &&
			(!includeFollowing || int64(i) <= req.StepIndex ||
				step.Included == 0) {
			continue
		}
		pinnedImage, err := validateStepRetryContainerImageWithGate(
			ctx, q, source.ID, step,
		)
		if err != nil {
			return DeploymentStepRetryResult{}, err
		}
		includedSet[i] = true
		pinnedImages[i] = pinnedImage
		image := step.ContainerImage
		if pinnedImage != "" {
			image = pinnedImage
		}
		includedSnapshots = append(
			includedSnapshots,
			stepSnapshotFromDeploymentStep(step, image, pinnedImage),
		)
	}

	varSnapshot, err := q.GetDeploymentVariableSnapshot(ctx, source.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return DeploymentStepRetryResult{}, ErrStepRetryMissingVariableCapture
	}
	if err != nil {
		return DeploymentStepRetryResult{}, err
	}
	// Verify the captured ciphertext decrypts cleanly before creating child.
	if _, err := r.deploymentVariables(ctx, q, source.ID); err != nil {
		return DeploymentStepRetryResult{}, fmt.Errorf(
			"%w: %v", ErrStepRetryMissingVariableCapture, err,
		)
	}

	hasPackagePin, err := validateStepRetryPackagePin(ctx, q, source)
	if err != nil {
		return DeploymentStepRetryResult{}, err
	}

	rootID := source.ID
	if parent, err := q.GetDeploymentStepRetryByChild(ctx, source.ID); err == nil {
		rootID = parent.RootDeploymentID
	} else if !errors.Is(err, sql.ErrNoRows) {
		return DeploymentStepRetryResult{}, err
	}

	if err := q.ReleaseCompletedStepRetrySlots(
		ctx,
		source.EnvironmentID,
	); err != nil {
		return DeploymentStepRetryResult{}, err
	}
	slots, err := q.ListDeploymentStepRetrySlotsBySource(ctx, rootID)
	if err != nil {
		return DeploymentStepRetryResult{}, err
	}
	if hasOverlappingRetrySlot(slots, req.StepIndex, agentID) {
		return DeploymentStepRetryResult{}, ErrStepRetryActiveConflict
	}

	gated, err := r.validateSelectedRetryStepSnapshots(
		ctx, q, source, sourceSteps, includedSnapshots,
	)
	if err != nil {
		return DeploymentStepRetryResult{}, err
	}

	now, err := q.CurrentUnixTime(ctx)
	if err != nil {
		return DeploymentStepRetryResult{}, err
	}
	if stepNeedsPriorStaging(
		sourceSteps[:releaseStepCount], req.StepIndex, includedSet,
	) {
		ownerID, err := resolveRetryStagingOwner(
			ctx, q, source.ID, req.StepIndex,
		)
		if err != nil {
			return DeploymentStepRetryResult{}, err
		}
		if err := r.checkRetryStaging(
			ctx, q, ownerID, req.StepIndex, now,
		); err != nil {
			return DeploymentStepRetryResult{}, err
		}
	}
	maxSeq, err := q.GetMaxDeploymentStepRetrySequence(
		ctx,
		db.GetMaxDeploymentStepRetrySequenceParams{
			RootDeploymentID:  rootID,
			OriginalStepIndex: req.StepIndex,
			TargetKey:         agentID,
		},
	)
	if err != nil {
		return DeploymentStepRetryResult{}, err
	}
	nextSeq := maxSeq + 1

	noteText := fmt.Sprintf(
		"Retry #%d of deployment #%d step %d (%s)",
		nextSeq, source.ID, req.StepIndex+1, selected.Name,
	)
	if agentID != "" {
		noteText = fmt.Sprintf(
			"Retry #%d of deployment #%d step %d (%s @ %s)",
			nextSeq, source.ID, req.StepIndex+1, selected.Name, agentID,
		)
	}
	initialStatus := "queued"
	if req.RequiresApproval {
		initialStatus = "pending_approval"
	}
	child, err := q.CreateDeployment(ctx, db.CreateDeploymentParams{
		ReleaseID:        source.ReleaseID,
		EnvironmentID:    source.EnvironmentID,
		Status:           initialStatus,
		Forced:           0,
		Note:             sql.NullString{String: noteText, Valid: true},
		AnsibleCheckMode: source.AnsibleCheckMode,
		ActivatedSeq:     -1,
	})
	if err != nil {
		if isForeignKeyViolation(err) {
			return DeploymentStepRetryResult{}, ErrDeploymentParent
		}
		return DeploymentStepRetryResult{}, fmt.Errorf(
			"insert step retry deployment: %w", err,
		)
	}

	if err := q.CreateDeploymentVariableSnapshot(
		ctx,
		db.CreateDeploymentVariableSnapshotParams{
			DeploymentID: child.ID,
			Value:        varSnapshot.Value,
		},
	); err != nil {
		return DeploymentStepRetryResult{}, err
	}

	txRepo := *r
	txRepo.Queries = q
	if err := txRepo.validateAnsibleCapturedVariables(
		ctx,
		child,
		includedSnapshots,
	); err != nil {
		return DeploymentStepRetryResult{}, err
	}
	if gated {
		if err := q.CreateArtifactGateRun(ctx, child.ID); err != nil {
			return DeploymentStepRetryResult{}, err
		}
	}

	if hasPackagePin {
		if err := q.CopyDeploymentArtifact(ctx, db.CopyDeploymentArtifactParams{
			DeploymentID:   child.ID,
			DeploymentID_2: source.ID,
		}); err != nil {
			return DeploymentStepRetryResult{}, err
		}
	}

	selection, err := copyStepRetrySteps(
		ctx,
		q,
		source.ID,
		child.ID,
		sourceSteps[:releaseStepCount],
		req.StepIndex,
		includedSet,
		agentID,
		pinnedImages,
		stepSource.StepsJson,
	)
	if err != nil {
		return DeploymentStepRetryResult{}, err
	}

	retryRow, err := q.CreateDeploymentStepRetry(
		ctx,
		db.CreateDeploymentStepRetryParams{
			ChildDeploymentID:  child.ID,
			SourceDeploymentID: source.ID,
			RootDeploymentID:   rootID,
			OriginalStepIndex:  req.StepIndex,
			OriginalAgentID: sql.NullString{
				String: agentID,
				Valid:  agentID != "",
			},
			RetrySequence: nextSeq,
			ActorUserID:   req.ActorUserID,
			CreatedAt:     now,
		},
	)
	if err != nil {
		return DeploymentStepRetryResult{}, err
	}

	if err := q.CreateDeploymentStepRetrySlot(
		ctx,
		db.CreateDeploymentStepRetrySlotParams{
			SourceDeploymentID: rootID,
			OriginalStepIndex:  req.StepIndex,
			TargetKey:          agentID,
			EnvironmentID:      source.EnvironmentID,
			ChildDeploymentID:  child.ID,
			CreatedAt:          now,
		},
	); err != nil {
		if isUniqueViolation(err) {
			return DeploymentStepRetryResult{}, ErrStepRetryActiveConflict
		}
		return DeploymentStepRetryResult{}, err
	}

	queueAudit(ctx, child.ID, "deployment_queue_created")
	if err := advanceEnvironmentQueue(ctx, q, source.EnvironmentID); err != nil {
		return DeploymentStepRetryResult{}, err
	}
	child, err = q.GetDeployment(ctx, child.ID)
	if err != nil {
		return DeploymentStepRetryResult{}, err
	}

	info := DeploymentStepRetryInfo{
		SourceDeploymentID: retryRow.SourceDeploymentID,
		RootDeploymentID:   retryRow.RootDeploymentID,
		ChildDeploymentID:  retryRow.ChildDeploymentID,
		OriginalStepIndex:  retryRow.OriginalStepIndex,
		OriginalAgentID:    retryRow.OriginalAgentID.String,
		RetrySequence:      retryRow.RetrySequence,
		ChildStatus:        child.Status,
		CreatedAt:          retryRow.CreatedAt,
	}
	if retryRow.ActorUserID.Valid {
		id := retryRow.ActorUserID.Int64
		info.ActorUserID = &id
	}
	return DeploymentStepRetryResult{
		DeploymentResult: DeploymentResult{
			Deployment: child,
			Mode:       ExecutionLocal,
		},
		Retry:     info,
		Selection: selection,
		StepName:  selected.Name,
	}, nil
}

func checkStepRetrySourceBarriers(
	ctx context.Context,
	q *db.Queries,
	sourceID int64,
) error {
	unconfirmed, err := q.HasUnconfirmedContainerCleanup(ctx, sourceID)
	if err != nil {
		return err
	}
	if unconfirmed != 0 {
		return ErrStepRetryCleanupUnconfirmed
	}
	barrier, err := q.HasStepRetrySourceCleanupBarrier(ctx, sourceID)
	if err != nil {
		return err
	}
	if barrier != 0 {
		return ErrStepRetryCleanupUnconfirmed
	}
	blockers, err := q.ListDeploymentQueueBlockers(ctx, sourceID)
	if err != nil {
		return err
	}
	for _, blockerID := range blockers {
		if blockerID == sourceID {
			return ErrStepRetryCleanupUnconfirmed
		}
	}
	return nil
}

func loadStepRetrySourceSteps(
	ctx context.Context,
	q *db.Queries,
	sourceID int64,
) (db.DeploymentStepSource, []db.DeploymentStep, int64, error) {
	stepSource, err := q.GetDeploymentStepSource(ctx, sourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return db.DeploymentStepSource{}, nil, 0, ErrStepRetryUnreproducible
	}
	if err != nil {
		return db.DeploymentStepSource{}, nil, 0, err
	}
	var rawSteps []json.RawMessage
	if err := json.Unmarshal([]byte(stepSource.StepsJson), &rawSteps); err != nil ||
		len(rawSteps) == 0 {
		return db.DeploymentStepSource{}, nil, 0, ErrStepRetryUnreproducible
	}
	sourceSteps, err := q.ListDeploymentSteps(ctx, sourceID)
	if err != nil {
		return db.DeploymentStepSource{}, nil, 0, err
	}
	if len(sourceSteps) < len(rawSteps) {
		return db.DeploymentStepSource{}, nil, 0, ErrStepRetryUnreproducible
	}
	return stepSource, sourceSteps, int64(len(rawSteps)), nil
}

func validateStepRetryTargetFailure(
	ctx context.Context,
	q *db.Queries,
	sourceID int64,
	selected db.DeploymentStep,
	agentID string,
) error {
	switch selected.ExecutionTarget {
	case "local":
		if agentID != "" {
			return fmt.Errorf(
				"%w: agent_id is only allowed for remote agent steps",
				ErrStepRetryInvalidSelection,
			)
		}
		stateRow, err := q.GetLatestDeploymentStepLogState(
			ctx,
			db.GetLatestDeploymentStepLogStateParams{
				DeploymentID: sourceID,
				StepIndex: sql.NullInt64{
					Int64: selected.StepIndex,
					Valid: true,
				},
			},
		)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrStepRetryStepNotFailed
		}
		if err != nil {
			return err
		}
		if !stateRow.StepState.Valid || stateRow.StepState.String != "failed" {
			return ErrStepRetryStepNotFailed
		}
		return nil
	case "agent":
		if agentID == "" {
			return fmt.Errorf(
				"%w: agent_id is required for remote agent steps",
				ErrStepRetryInvalidSelection,
			)
		}
		run, err := q.GetRemoteStepRun(ctx, db.GetRemoteStepRunParams{
			DeploymentID: sourceID,
			StepIndex:    selected.StepIndex,
			AgentID:      agentID,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf(
				"%w: agent %q did not run step %d in deployment #%d",
				ErrStepRetryInvalidSelection,
				agentID,
				selected.StepIndex+1,
				sourceID,
			)
		}
		if err != nil {
			return err
		}
		if run.State != "failed" {
			return ErrStepRetryStepNotFailed
		}
		return nil
	default:
		return ErrStepRetryUnreproducible
	}
}

func validateStepRetryArtifact(
	sourceSteps []db.DeploymentStep,
	stepIndex int64,
) error {
	for i := int64(0); i <= stepIndex && int(i) < len(sourceSteps); i++ {
		if sourceSteps[i].ApprovalArtifactPath != "" {
			return ErrStepRetryArtifactGateProtected
		}
	}
	return nil
}

func validateStepRetryContainerImageWithGate(
	ctx context.Context,
	q *db.Queries,
	sourceID int64,
	step db.DeploymentStep,
) (string, error) {
	pinnedImage, err := validateStepRetryContainerImage(step)
	if err == nil || !errors.Is(err, ErrStepRetryMutableImage) ||
		step.ExecutionTarget != "local" {
		return pinnedImage, err
	}
	imageID, gateErr := q.GetArtifactGateImage(
		ctx,
		db.GetArtifactGateImageParams{
			DeploymentID: sourceID,
			StepIndex:    step.StepIndex,
		},
	)
	if errors.Is(gateErr, sql.ErrNoRows) {
		return "", err
	}
	if gateErr != nil {
		return "", gateErr
	}
	if IsImmutableImageIdentity(imageID) {
		return imageID, nil
	}
	return "", err
}

func validateStepRetryContainerImage(
	selected db.DeploymentStep,
) (string, error) {
	usesContainer := selected.ExecutionTarget == "local" ||
		(selected.ExecutionTarget == "agent" &&
			selected.AgentExecutionMode == "container")
	if !usesContainer {
		return "", nil
	}
	if strings.TrimSpace(selected.ContainerImage) == "" {
		if selected.ExecutionTarget == "local" {
			return "", ErrLegacyServerStep
		}
		return "", ErrStepRetryMutableImage
	}
	if selected.ResolvedImage != "" &&
		IsImmutableImageIdentity(selected.ResolvedImage) {
		return selected.ResolvedImage, nil
	}
	if IsDigestPinnedImage(selected.ContainerImage) {
		return selected.ContainerImage, nil
	}
	return "", ErrStepRetryMutableImage
}

func validateStepRetryPackagePin(
	ctx context.Context,
	q *db.Queries,
	source db.Deployment,
) (bool, error) {
	depArt, err := q.GetDeploymentArtifact(ctx, source.ID)
	if err == nil {
		if strings.TrimSpace(depArt.Sha256) == "" {
			return false, ErrStepRetryMissingPackagePin
		}
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if _, relErr := q.GetReleaseArtifact(ctx, source.ReleaseID); relErr == nil {
		return false, ErrStepRetryMissingPackagePin
	} else if !errors.Is(relErr, sql.ErrNoRows) {
		return false, relErr
	}
	return false, nil
}

func hasOverlappingRetrySlot(
	slots []db.DeploymentStepRetrySlot,
	stepIndex int64,
	agentID string,
) bool {
	for _, slot := range slots {
		if slot.OriginalStepIndex == stepIndex && slot.TargetKey == agentID {
			return true
		}
		if agentID == "" {
			if slot.TargetKey == "" || slot.OriginalStepIndex >= stepIndex {
				return true
			}
			continue
		}
		if slot.TargetKey == "" && slot.OriginalStepIndex <= stepIndex {
			return true
		}
	}
	return false
}

func stepNeedsPriorStaging(
	steps []db.DeploymentStep,
	stepIndex int64,
	includedSet map[int]bool,
) bool {
	if stepIndex <= 0 {
		return false
	}
	for i := int(stepIndex); i < len(steps); i++ {
		if (i == int(stepIndex) || includedSet[i]) &&
			steps[i].RequiresPreviousStaging != 0 {
			return true
		}
	}
	return false
}

func (r *Repository) validateSelectedRetryStepSnapshots(
	ctx context.Context,
	q *db.Queries,
	source db.Deployment,
	sourceSteps []db.DeploymentStep,
	includedSnapshots []DeploymentStepSnapshot,
) (bool, error) {
	release, err := q.GetRelease(ctx, source.ReleaseID)
	if err != nil {
		return false, err
	}
	for _, snapshot := range includedSnapshots {
		if err := agentexecution.ValidateLimitsWithPolicy(
			snapshot.TimeoutSeconds,
			snapshot.MaxRetries,
			r.ResourceLimits().Execution,
		); err != nil {
			return false, fmt.Errorf("step %q: %w", snapshot.Name, err)
		}
	}
	allSnapshots := make([]DeploymentStepSnapshot, len(sourceSteps))
	for i, step := range sourceSteps {
		allSnapshots[i] = stepSnapshotFromDeploymentStep(
			step, step.ContainerImage, step.ResolvedImage,
		)
	}
	if err := validateAnsibleCheckMode(
		source.AnsibleCheckMode.Int64,
		allSnapshots,
	); err != nil {
		return false, err
	}
	txRepo := *r
	txRepo.Queries = q
	if err := txRepo.validateAnsibleAdmission(
		ctx,
		release.ProjectID,
		source.EnvironmentID,
		includedSnapshots,
	); err != nil {
		return false, err
	}
	return validateDeploymentArtifactGate(release.Kind, includedSnapshots)
}

func stepSnapshotFromDeploymentStep(
	step db.DeploymentStep,
	image, resolvedImage string,
) DeploymentStepSnapshot {
	return DeploymentStepSnapshot{
		CreateDeploymentStepParams: db.CreateDeploymentStepParams{
			SourceStepID:              step.SourceStepID,
			Name:                      step.Name,
			ScriptBody:                step.ScriptBody,
			TimeoutSeconds:            step.TimeoutSeconds,
			MaxRetries:                step.MaxRetries,
			ExecutionTarget:           step.ExecutionTarget,
			Interpreter:               step.Interpreter,
			AgentExecutionMode:        step.AgentExecutionMode,
			ContainerImage:            image,
			VariableNames:             step.VariableNames,
			NetworkMode:               step.NetworkMode,
			ApprovalArtifactPath:      step.ApprovalArtifactPath,
			ApprovalReviewPath:        step.ApprovalReviewPath,
			ApprovalReviewFormat:      step.ApprovalReviewFormat,
			SkipApprovalWhenNoChanges: step.SkipApprovalWhenNoChanges,
			RequiresPreviousStaging: sql.NullInt64{
				Int64: step.RequiresPreviousStaging, Valid: true,
			},
			ResolvedImage: resolvedImage,
			Kind:          step.Kind,
			AnsibleJson:   step.AnsibleJson,
		},
	}
}

func copyStepRetrySteps(
	ctx context.Context,
	q *db.Queries,
	sourceID, childID int64,
	sourceSteps []db.DeploymentStep,
	selectedIndex int64,
	includedSet map[int]bool,
	agentID string,
	pinnedImages map[int]string,
	stepsJSON string,
) ([]DeploymentStepSelectionInfo, error) {
	n, err := q.LockDeploymentSnapshot(ctx, childID)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, sql.ErrNoRows
	}
	selection := make([]DeploymentStepSelectionInfo, len(sourceSteps))
	for i, step := range sourceSteps {
		isSelected := int64(i) == selectedIndex
		isIncluded := includedSet[i]
		skipReason := ""
		targetAgent := sql.NullString{}
		image := step.ContainerImage
		resolved := step.ResolvedImage
		if isIncluded {
			if isSelected && agentID != "" {
				targetAgent = sql.NullString{String: agentID, Valid: true}
			}
			if pinnedImage := pinnedImages[i]; pinnedImage != "" {
				image = pinnedImage
				resolved = pinnedImage
			}
		} else if step.Included == 0 && step.SkipReason != "" {
			skipReason = step.SkipReason
		} else {
			skipReason = StepSkipOutsideRetry
		}
		if _, err := q.CreateDeploymentStep(ctx, db.CreateDeploymentStepParams{
			DeploymentID:              childID,
			StepIndex:                 int64(i),
			SourceStepID:              step.SourceStepID,
			Name:                      step.Name,
			ScriptBody:                step.ScriptBody,
			TimeoutSeconds:            step.TimeoutSeconds,
			MaxRetries:                step.MaxRetries,
			ExecutionTarget:           step.ExecutionTarget,
			Interpreter:               step.Interpreter,
			AgentExecutionMode:        step.AgentExecutionMode,
			ContainerImage:            image,
			VariableNames:             step.VariableNames,
			NetworkMode:               step.NetworkMode,
			ApprovalArtifactPath:      step.ApprovalArtifactPath,
			ApprovalReviewPath:        step.ApprovalReviewPath,
			ApprovalReviewFormat:      step.ApprovalReviewFormat,
			SkipApprovalWhenNoChanges: step.SkipApprovalWhenNoChanges,
			RequiresPreviousStaging: sql.NullInt64{
				Int64: step.RequiresPreviousStaging, Valid: true,
			},
			SkipReason:    skipReason,
			TargetAgentID: targetAgent,
			ResolvedImage: resolved,
			Kind:          step.Kind,
			AnsibleJson:   step.AnsibleJson,
		}); err != nil {
			return nil, err
		}
		if isIncluded {
			selectors, err := q.ListDeploymentStepSelectors(
				ctx,
				db.ListDeploymentStepSelectorsParams{
					DeploymentID: sourceID,
					StepIndex:    int64(i),
				},
			)
			if err != nil {
				return nil, err
			}
			for _, label := range selectors {
				if _, err := q.AddDeploymentStepSelector(
					ctx,
					db.AddDeploymentStepSelectorParams{
						DeploymentID: childID,
						StepIndex:    int64(i),
						Label:        label,
					},
				); err != nil {
					return nil, err
				}
			}
		}
		selection[i] = DeploymentStepSelectionInfo{
			StepIndex:               int64(i),
			Name:                    step.Name,
			ExecutionTarget:         step.ExecutionTarget,
			Included:                isIncluded,
			SkipReason:              skipReason,
			TargetAgentID:           targetAgent.String,
			RequiresPreviousStaging: step.RequiresPreviousStaging != 0,
		}
	}
	frozen, err := q.FreezeDeploymentStepSourceJSON(
		ctx,
		db.FreezeDeploymentStepSourceJSONParams{
			StepsJson:    stepsJSON,
			DeploymentID: childID,
		},
	)
	if err != nil {
		return nil, err
	}
	if frozen == 0 {
		return nil, sql.ErrNoRows
	}
	// Persist skipped markers for all excluded steps once at creation so
	// pre-execution failures and queued/pending cancellations never omit or
	// duplicate them.
	for _, item := range selection {
		if item.Included {
			continue
		}
		if _, err := q.CreateStepDeploymentLog(
			ctx,
			db.CreateStepDeploymentLogParams{
				DeploymentID: childID,
				Line: fmt.Sprintf(
					"Not run: skipped (%s).", item.SkipReason,
				),
				StepIndex: sql.NullInt64{Int64: item.StepIndex, Valid: true},
				StepName:  sql.NullString{String: item.Name, Valid: true},
				StepState: sql.NullString{},
			},
		); err != nil {
			return nil, err
		}
	}
	return selection, nil
}

func (r *Repository) DeploymentStepRetryLineage(
	ctx context.Context,
	deploymentID int64,
) (DeploymentStepRetryLineage, error) {
	lineage := DeploymentStepRetryLineage{
		ActiveSlots: map[string]int64{},
	}
	rootID := deploymentID
	parent, err := r.Queries.GetDeploymentStepRetryByChild(ctx, deploymentID)
	if err == nil {
		rootID = parent.RootDeploymentID
		info := retryInfoFromChildRow(parent)
		lineage.Parent = &info
	} else if !errors.Is(err, sql.ErrNoRows) {
		return lineage, err
	}
	children, err := r.Queries.ListDeploymentStepRetriesByRoot(ctx, rootID)
	if err != nil {
		return lineage, err
	}
	for _, row := range children {
		if row.SourceDeploymentID == deploymentID ||
			(lineage.Parent == nil && row.RootDeploymentID == deploymentID) {
			lineage.Retries = append(lineage.Retries, retryInfoFromRootRow(row))
		}
	}
	slots, err := r.Queries.ListDeploymentStepRetrySlotsBySource(ctx, rootID)
	if err != nil {
		return lineage, err
	}
	for _, slot := range slots {
		lineage.ActiveSlots[StepRetrySlotKey(
			slot.OriginalStepIndex, slot.TargetKey,
		)] = slot.ChildDeploymentID
	}
	return lineage, nil
}

func retryInfoFromChildRow(
	row db.GetDeploymentStepRetryByChildRow,
) DeploymentStepRetryInfo {
	info := DeploymentStepRetryInfo{
		SourceDeploymentID: row.SourceDeploymentID,
		RootDeploymentID:   row.RootDeploymentID,
		ChildDeploymentID:  row.ChildDeploymentID,
		OriginalStepIndex:  row.OriginalStepIndex,
		OriginalAgentID:    row.OriginalAgentID.String,
		RetrySequence:      row.RetrySequence,
		ChildStatus:        row.ChildStatus,
		ActorName:          row.ActorName,
		CreatedAt:          row.CreatedAt,
	}
	if row.ActorUserID.Valid {
		id := row.ActorUserID.Int64
		info.ActorUserID = &id
	}
	return info
}

func retryInfoFromRootRow(
	row db.ListDeploymentStepRetriesByRootRow,
) DeploymentStepRetryInfo {
	info := DeploymentStepRetryInfo{
		SourceDeploymentID: row.SourceDeploymentID,
		RootDeploymentID:   row.RootDeploymentID,
		ChildDeploymentID:  row.ChildDeploymentID,
		OriginalStepIndex:  row.OriginalStepIndex,
		OriginalAgentID:    row.OriginalAgentID.String,
		RetrySequence:      row.RetrySequence,
		ChildStatus:        row.ChildStatus,
		ActorName:          row.ActorName,
		CreatedAt:          row.CreatedAt,
	}
	if row.ActorUserID.Valid {
		id := row.ActorUserID.Int64
		info.ActorUserID = &id
	}
	return info
}
