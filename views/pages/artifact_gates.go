package pages

import (
	"context"
	"encoding/json"

	"durpdeploy/internal/artifact"
	"durpdeploy/internal/db"
)

type ArtifactGateInfo struct {
	DeploymentID           int64               `json:"deployment_id"`
	StepIndex              int64               `json:"step_index"`
	Revision               int64               `json:"revision"`
	Status                 string              `json:"status"`
	DecisionReady          bool                `json:"decision_ready"`
	Publishing             bool                `json:"-"`
	SHA256                 string              `json:"sha256"`
	BundleSHA256           string              `json:"bundle_sha256"`
	BundleSize             int64               `json:"bundle_size"`
	Review                 artifact.GateReview `json:"review"`
	ReviewSource           string              `json:"review_source"`
	ReviewFormat           string              `json:"review_format"`
	ReviewVerified         bool                `json:"review_verified"`
	NoChangeClassification string              `json:"no_change_classification,omitempty"`
	ClassificationReason   string              `json:"classification_reason,omitempty"`
	DecisionKind           string              `json:"decision_kind,omitempty"`
	DecisionReason         string              `json:"decision_reason,omitempty"`
	CreatedAt              int64               `json:"created_at"`
	ExpiresAt              int64               `json:"expires_at"`
	ApprovedBy             int64               `json:"approved_by,omitempty"`
	ApprovedAt             int64               `json:"approved_at,omitempty"`
}

type artifactDecisionWarningKey struct{}

func WithArtifactDecisionWarning(
	ctx context.Context,
	code string,
) context.Context {
	return context.WithValue(ctx, artifactDecisionWarningKey{}, code)
}

func artifactDecisionWarning(ctx context.Context) string {
	code, _ := ctx.Value(artifactDecisionWarningKey{}).(string)
	switch code {
	case "conflict":
		return "The artifact decision was not accepted. Review the current gate below; it may still be preparing, have changed, or have expired."
	case "error":
		return "The artifact decision could not be saved. Check the current gate below before trying again."
	default:
		return ""
	}
}

func artifactGateBadge(status string) string {
	switch status {
	case "approved":
		return "badge-success"
	case "rejected", "expired", "cancelled":
		return "badge-error"
	default:
		return "badge-warning"
	}
}

func NewArtifactGateInfo(gate db.ArtifactGate) ArtifactGateInfo {
	var review artifact.GateReview
	if err := json.Unmarshal([]byte(gate.Review), &review); err != nil {
		review = artifact.GateReview{}
	}
	return ArtifactGateInfo{
		ReviewSource:           "step_output",
		DeploymentID:           gate.DeploymentID,
		StepIndex:              gate.StepIndex,
		Revision:               gate.Revision,
		Status:                 gate.Status,
		SHA256:                 gate.ArtifactSha256,
		BundleSHA256:           gate.BundleSha256,
		BundleSize:             gate.BundleSize,
		Review:                 review,
		NoChangeClassification: gate.NoChangeClassification,
		ClassificationReason:   gate.ClassificationReason,
		DecisionKind:           gate.DecisionKind,
		DecisionReason:         gate.DecisionReason,
		CreatedAt:              gate.CreatedAt,
		ExpiresAt:              gate.ExpiresAt,
		ApprovedBy:             gate.ApprovedBy.Int64,
		ApprovedAt:             gate.ApprovedAt.Int64,
	}
}

func approvalReviewFormatValue(raw string) string {
	switch raw {
	case "summary", "terraform":
		return raw
	default:
		return ""
	}
}
