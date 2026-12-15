package repository

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"durpdeploy/internal/db"
)

const StepSkipReasonOperatorExcluded = "operator_excluded"

var (
	// ErrInvalidStepSelection reports malformed, empty, duplicate, out-of-range,
	// or dependency-violating step selection requests (HTTP 422).
	ErrInvalidStepSelection = errors.New("invalid step selection")
	// ErrStaleStepSelection reports a snapshot_sha256 mismatch caused by a
	// release refresh or cross-release reference (HTTP 409).
	ErrStaleStepSelection = errors.New("release snapshot changed")
)

// StepSelectionRequest identifies which release snapshot step indices to run.
type StepSelectionRequest struct {
	SnapshotSHA256 string `json:"snapshot_sha256"`
	StepIndices    []int  `json:"step_indices"`
}

// FrozenStepSelection is the canonical immutable selection recorded on a
// deployment and exposed through API responses and deployment details.
type FrozenStepSelection struct {
	SnapshotSHA256  string `json:"snapshot_sha256"`
	TotalSteps      int    `json:"total_steps"`
	IncludedIndices []int  `json:"included_indices"`
	ExcludedIndices []int  `json:"excluded_indices"`
	Partial         bool   `json:"partial"`
}

// DeploymentStepSummary describes a release step's frozen selection status in
// deployment API responses.
type DeploymentStepSummary struct {
	StepIndex               int64  `json:"step_index"`
	Name                    string `json:"name"`
	Kind                    string `json:"kind"`
	ExecutionTarget         string `json:"execution_target"`
	RequiresPreviousStaging bool   `json:"requires_previous_staging"`
	Included                bool   `json:"included"`
	SkipReason              string `json:"skip_reason,omitempty"`
	TargetAgentID           string `json:"target_agent_id,omitempty"`
}

// DeploymentAPIResponse is the canonical JSON representation returned by
// deployment creation, idempotent replay, re-run, and detail endpoints.
type DeploymentAPIResponse struct {
	db.Deployment
	StepSelection *FrozenStepSelection    `json:"step_selection,omitempty"`
	Steps         []DeploymentStepSummary `json:"steps,omitempty"`
}

// BuildDeploymentStepSummaries converts persisted deployment_steps rows into
// public step summaries, omitting appended environment verification steps.
func BuildDeploymentStepSummaries(
	selection FrozenStepSelection,
	rows []db.DeploymentStep,
) []DeploymentStepSummary {
	steps := make([]DeploymentStepSummary, 0, len(rows))
	for _, row := range rows {
		if int(row.StepIndex) >= selection.TotalSteps &&
			selection.TotalSteps > 0 {
			continue
		}
		steps = append(steps, DeploymentStepSummary{
			StepIndex:               row.StepIndex,
			Name:                    row.Name,
			Kind:                    row.Kind,
			ExecutionTarget:         row.ExecutionTarget,
			RequiresPreviousStaging: row.RequiresPreviousStaging != 0,
			Included:                row.Included != 0,
			SkipReason:              row.SkipReason,
			TargetAgentID:           row.TargetAgentID.String,
		})
	}
	return steps
}

// ReleaseStepsSnapshotSHA256 returns the hex SHA-256 digest of a release's
// frozen steps_json payload.
func ReleaseStepsSnapshotSHA256(stepsJSON string) string {
	sum := sha256.Sum256([]byte(stepsJSON))
	return hex.EncodeToString(sum[:])
}

// NormalizedStepSelection validates the syntax of an explicit selection and
// returns a sorted canonical copy suitable for idempotency fingerprinting.
func NormalizedStepSelection(
	req StepSelectionRequest,
) (StepSelectionRequest, error) {
	digest := strings.ToLower(strings.TrimSpace(req.SnapshotSHA256))
	if digest == "" {
		return StepSelectionRequest{}, fmt.Errorf(
			"%w: snapshot_sha256 is required",
			ErrInvalidStepSelection,
		)
	}
	if len(req.StepIndices) == 0 {
		return StepSelectionRequest{}, fmt.Errorf(
			"%w: select at least one release step",
			ErrInvalidStepSelection,
		)
	}
	indices := make([]int, len(req.StepIndices))
	seen := make(map[int]struct{}, len(req.StepIndices))
	for i, idx := range req.StepIndices {
		if idx < 0 {
			return StepSelectionRequest{}, fmt.Errorf(
				"%w: step index %d must be non-negative",
				ErrInvalidStepSelection,
				idx,
			)
		}
		if _, dup := seen[idx]; dup {
			return StepSelectionRequest{}, fmt.Errorf(
				"%w: duplicate step index %d",
				ErrInvalidStepSelection,
				idx,
			)
		}
		seen[idx] = struct{}{}
		indices[i] = idx
	}
	slices.Sort(indices)
	return StepSelectionRequest{
		SnapshotSHA256: digest,
		StepIndices:    indices,
	}, nil
}

// ProtectedArtifactSegmentStart returns the zero-based index of the first
// artifact-producing approval step in steps, or -1 if none exists.
func ProtectedArtifactSegmentStart(steps []DeploymentStepSnapshot) int {
	for i, step := range steps {
		if step.ApprovalArtifactPath != "" {
			return i
		}
	}
	return -1
}

// applyStepSelection validates an optional operator selection against the
// locked release snapshot, marks excluded steps with StepSkipReasonOperatorExcluded,
// and returns the frozen selection metadata and serialized selection_json.
func applyStepSelection(
	stepsJSON string,
	steps []DeploymentStepSnapshot,
	req *StepSelectionRequest,
) (FrozenStepSelection, string, error) {
	digest := ReleaseStepsSnapshotSHA256(stepsJSON)
	n := len(steps)
	if req == nil {
		included := make([]int, n)
		for i := range n {
			included[i] = i
		}
		return FrozenStepSelection{
			SnapshotSHA256:  digest,
			TotalSteps:      n,
			IncludedIndices: included,
			ExcludedIndices: []int{},
			Partial:         false,
		}, "", nil
	}

	normalized, err := NormalizedStepSelection(*req)
	if err != nil {
		return FrozenStepSelection{}, "", err
	}
	if normalized.SnapshotSHA256 != digest {
		return FrozenStepSelection{}, "", fmt.Errorf(
			"%w: snapshot_sha256 does not match the current release snapshot",
			ErrStaleStepSelection,
		)
	}
	if n == 0 {
		return FrozenStepSelection{}, "", fmt.Errorf(
			"%w: release has no steps to select",
			ErrInvalidStepSelection,
		)
	}
	includedSet := make([]bool, n)
	for _, idx := range normalized.StepIndices {
		if idx >= n {
			return FrozenStepSelection{}, "", fmt.Errorf(
				"%w: step index %d is out of range for release with %d steps",
				ErrInvalidStepSelection,
				idx,
				n,
			)
		}
		includedSet[idx] = true
	}

	if err := validateProtectedArtifactSegment(steps, includedSet); err != nil {
		return FrozenStepSelection{}, "", err
	}
	if err := validateStagingDependencies(steps, includedSet); err != nil {
		return FrozenStepSelection{}, "", err
	}

	excluded := make([]int, 0, n-len(normalized.StepIndices))
	for i := range n {
		if includedSet[i] {
			steps[i].SkipReason = ""
		} else {
			steps[i].SkipReason = StepSkipReasonOperatorExcluded
			excluded = append(excluded, i)
		}
	}

	frozen := FrozenStepSelection{
		SnapshotSHA256:  digest,
		TotalSteps:      n,
		IncludedIndices: normalized.StepIndices,
		ExcludedIndices: excluded,
		Partial:         len(excluded) > 0,
	}
	if !frozen.Partial {
		return frozen, "", nil
	}
	encoded, err := json.Marshal(frozen)
	if err != nil {
		return FrozenStepSelection{}, "", err
	}
	return frozen, string(encoded), nil
}

func validateProtectedArtifactSegment(
	steps []DeploymentStepSnapshot,
	included []bool,
) error {
	start := ProtectedArtifactSegmentStart(steps)
	if start < 0 {
		return nil
	}
	allIncluded := true
	allExcluded := true
	for i := start; i < len(steps); i++ {
		if included[i] {
			allExcluded = false
		} else {
			allIncluded = false
		}
	}
	if allIncluded || allExcluded {
		return nil
	}
	return fmt.Errorf(
		"%w: steps %d through %d form a protected artifact approval segment starting at %q and must be included or excluded together",
		ErrInvalidStepSelection,
		start+1,
		len(steps),
		steps[start].Name,
	)
}

func validateStagingDependencies(
	steps []DeploymentStepSnapshot,
	included []bool,
) error {
	anyEarlierExcluded := false
	for i, step := range steps {
		if !included[i] {
			anyEarlierExcluded = true
			continue
		}
		if i == 0 || !anyEarlierExcluded {
			continue
		}
		requiresStaging := !step.RequiresPreviousStaging.Valid ||
			step.RequiresPreviousStaging.Int64 != 0
		if requiresStaging {
			return fmt.Errorf(
				"%w: step %d (%s) requires staging files from earlier excluded steps; mark the step independent in the project definition or include all earlier steps",
				ErrInvalidStepSelection,
				i+1,
				step.Name,
			)
		}
	}
	return nil
}

// applyFrozenSelectionJSON restores a source deployment's frozen selection
// onto decoded steps for whole-deployment retry and re-run.
func applyFrozenSelectionJSON(
	stepsJSON, selectionJSON string,
	steps []DeploymentStepSnapshot,
) (string, error) {
	if strings.TrimSpace(selectionJSON) == "" {
		return "", nil
	}
	var frozen FrozenStepSelection
	if err := json.Unmarshal([]byte(selectionJSON), &frozen); err != nil {
		return "", fmt.Errorf("decode frozen step selection: %w", err)
	}
	req := &StepSelectionRequest{
		SnapshotSHA256: ReleaseStepsSnapshotSHA256(stepsJSON),
		StepIndices:    frozen.IncludedIndices,
	}
	_, encoded, err := applyStepSelection(stepsJSON, steps, req)
	return encoded, err
}

// ReadDeploymentStepSelection reconstructs the canonical selection summary
// from a deployment's frozen source and step rows.
func ReadDeploymentStepSelection(
	stepsJSON, selectionJSON string,
	deploymentSteps []db.DeploymentStep,
) FrozenStepSelection {
	var frozen FrozenStepSelection
	if strings.TrimSpace(selectionJSON) != "" &&
		json.Unmarshal([]byte(selectionJSON), &frozen) == nil {
		if frozen.IncludedIndices == nil {
			frozen.IncludedIndices = []int{}
		}
		if frozen.ExcludedIndices == nil {
			frozen.ExcludedIndices = []int{}
		}
		return frozen
	}
	var rawSteps []json.RawMessage
	_ = json.Unmarshal([]byte(stepsJSON), &rawSteps)
	total := len(rawSteps)
	if total == 0 && len(deploymentSteps) > 0 {
		total = len(deploymentSteps)
	}
	included := make([]int, 0, total)
	excluded := make([]int, 0)
	byIndex := make(map[int]db.DeploymentStep, len(deploymentSteps))
	for _, s := range deploymentSteps {
		byIndex[int(s.StepIndex)] = s
	}
	for i := range total {
		if s, ok := byIndex[i]; ok && s.Included == 0 {
			excluded = append(excluded, i)
		} else {
			included = append(included, i)
		}
	}
	return FrozenStepSelection{
		SnapshotSHA256:  ReleaseStepsSnapshotSHA256(stepsJSON),
		TotalSteps:      total,
		IncludedIndices: included,
		ExcludedIndices: excluded,
		Partial:         len(excluded) > 0,
	}
}

func includedStepSnapshots(
	steps []DeploymentStepSnapshot,
) []DeploymentStepSnapshot {
	out := make([]DeploymentStepSnapshot, 0, len(steps))
	for _, step := range steps {
		if step.SkipReason == "" {
			out = append(out, step)
		}
	}
	return out
}
