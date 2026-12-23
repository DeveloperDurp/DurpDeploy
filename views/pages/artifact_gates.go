package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/pmezard/go-difflib/difflib"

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

	// The deployment snapshot can differ from the refreshed release.
	SkipApprovalWhenNoChanges bool `json:"skip_approval_when_no_changes"`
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

const (
	maxTerraformAttrDiffLines = 400
	maxTerraformPlanDiffLines = 2000
)

type terraformPlanLineBudget struct {
	remaining int
}

type terraformPlanSummary struct {
	ChangingResources    int
	UnchangedResources   int
	HideableResources    int
	HasUnchangedAttrs    bool
	HideUnchangedDefault bool
}

func summarizeTerraformPlan(
	resources []artifact.TerraformResourceChange,
) terraformPlanSummary {
	var summary terraformPlanSummary
	for _, resource := range resources {
		if terraformResourceHasActionChange(resource) {
			summary.ChangingResources++
		} else {
			summary.UnchangedResources++
			if terraformResourceHideable(resource) {
				summary.HideableResources++
			}
		}
		if resource.UnchangedCount > 0 {
			summary.HasUnchangedAttrs = true
		}
	}
	summary.HideUnchangedDefault = summary.ChangingResources > 0 &&
		summary.HideableResources > 0
	return summary
}

func terraformPlanSummaryText(summary terraformPlanSummary) string {
	switch {
	case summary.ChangingResources > 0 && summary.UnchangedResources > 0:
		return fmt.Sprintf(
			"%d changing · %d unchanged",
			summary.ChangingResources,
			summary.UnchangedResources,
		)
	case summary.ChangingResources == 1:
		return "1 resource changing"
	case summary.ChangingResources > 1:
		return fmt.Sprintf("%d resources changing", summary.ChangingResources)
	case summary.UnchangedResources == 1:
		return "1 unchanged resource"
	default:
		return fmt.Sprintf(
			"%d unchanged resources",
			summary.UnchangedResources,
		)
	}
}

func terraformResourceHasActionChange(
	resource artifact.TerraformResourceChange,
) bool {
	if resource.ChangedCount > 0 {
		return true
	}
	for _, action := range resource.Actions {
		switch action {
		case "create", "update", "delete":
			return true
		}
	}
	return false
}

func terraformResourceHideable(
	resource artifact.TerraformResourceChange,
) bool {
	return !terraformResourceHasActionChange(resource) &&
		len(resource.OmittedFields) == 0 &&
		resource.RedactedCount == 0 &&
		!strings.Contains(resource.Before, "[REDACTED]") &&
		!strings.Contains(resource.After, "[REDACTED]")
}

func terraformResourceSummary(
	resource artifact.TerraformResourceChange,
) string {
	if len(resource.OmittedFields) > 0 {
		return "Preview partial"
	}
	if len(resource.Attributes) == 0 {
		return "No attribute details"
	}
	if resource.ChangedCount > 0 &&
		resource.RedactedCount == 0 &&
		resource.UnchangedCount == 0 {
		if slices.Equal(resource.Actions, []string{"create"}) {
			return terraformPlural(
				resource.ChangedCount,
				"attribute added",
				"attributes added",
			)
		}
		if slices.Equal(resource.Actions, []string{"delete"}) {
			return terraformPlural(
				resource.ChangedCount,
				"attribute removed",
				"attributes removed",
			)
		}
		return terraformPlural(
			resource.ChangedCount,
			"attribute changing",
			"attributes changing",
		)
	}
	var parts []string
	if resource.ChangedCount > 0 {
		parts = append(parts, fmt.Sprintf("%d changing", resource.ChangedCount))
	}
	if resource.RedactedCount > 0 {
		parts = append(parts, fmt.Sprintf("%d masked", resource.RedactedCount))
	}
	if resource.UnchangedCount > 0 {
		parts = append(
			parts,
			fmt.Sprintf("%d unchanged", resource.UnchangedCount),
		)
	}
	if len(parts) == 0 {
		return "No attribute details"
	}
	return strings.Join(parts, " · ")
}

func terraformUnchangedLabel(count int) string {
	return terraformPlural(count, "unchanged attribute", "unchanged attributes")
}

func terraformPlural(count int, singular, plural string) string {
	if count == 1 {
		return fmt.Sprintf("1 %s", singular)
	}
	return fmt.Sprintf("%d %s", count, plural)
}

func terraformChangedAttrs(
	attrs []artifact.TerraformAttributeChange,
) []artifact.TerraformAttributeChange {
	var out []artifact.TerraformAttributeChange
	for _, attr := range attrs {
		if attr.Action != artifact.TerraformAttributeUnchanged &&
			attr.Action != artifact.TerraformAttributeRedacted {
			out = append(out, attr)
		}
	}
	return out
}

func terraformRedactedAttrs(
	attrs []artifact.TerraformAttributeChange,
) []artifact.TerraformAttributeChange {
	var out []artifact.TerraformAttributeChange
	for _, attr := range attrs {
		if attr.Action == artifact.TerraformAttributeRedacted {
			out = append(out, attr)
		}
	}
	return out
}

func terraformUnchangedAttrs(
	attrs []artifact.TerraformAttributeChange,
) []artifact.TerraformAttributeChange {
	var out []artifact.TerraformAttributeChange
	for _, attr := range attrs {
		if attr.Action == artifact.TerraformAttributeUnchanged {
			out = append(out, attr)
		}
	}
	return out
}

func terraformMutedValue(value string) bool {
	return value == "null" || value == `"(known after apply)"`
}

type terraformDiffLine struct {
	Kind string
	Text string
}

func terraformAttrDiffLines(before, after string) []terraformDiffLine {
	return terraformAttrDiffLinesWithBudget(
		before,
		after,
		&terraformPlanLineBudget{remaining: maxTerraformPlanDiffLines},
	)
}

func terraformAttrDiffLinesWithBudget(
	before, after string,
	budget *terraformPlanLineBudget,
) []terraformDiffLine {
	beforeText, afterText := unwrapMultilineStrings(before, after)
	if !strings.Contains(beforeText, "\n") &&
		!strings.Contains(afterText, "\n") {
		return []terraformDiffLine{
			{Kind: "remove", Text: beforeText},
			{Kind: "add", Text: afterText},
		}
	}
	beforeLines := strings.Split(beforeText, "\n")
	afterLines := strings.Split(afterText, "\n")
	if len(beforeLines) > maxTerraformAttrDiffLines ||
		len(afterLines) > maxTerraformAttrDiffLines ||
		budget == nil || budget.remaining <= 2 {
		return []terraformDiffLine{
			{Kind: "remove", Text: beforeText},
			{Kind: "add", Text: afterText},
		}
	}
	groups := difflib.NewMatcher(beforeLines, afterLines).GetGroupedOpCodes(3)
	if len(groups) == 0 {
		return []terraformDiffLine{
			{Kind: "remove", Text: beforeText},
			{Kind: "add", Text: afterText},
		}
	}
	var out []terraformDiffLine
	prevEnd := 0
	for _, group := range groups {
		first := group[0]
		if skipped := first.J1 - prevEnd; skipped > 0 {
			out = append(out, terraformSkipLine(skipped))
		}
		for _, op := range group {
			switch op.Tag {
			case 'e':
				for _, line := range afterLines[op.J1:op.J2] {
					out = append(out, terraformDiffLine{
						Kind: "context",
						Text: line,
					})
				}
			case 'd':
				for _, line := range beforeLines[op.I1:op.I2] {
					out = append(out, terraformDiffLine{
						Kind: "remove",
						Text: line,
					})
				}
			case 'i':
				for _, line := range afterLines[op.J1:op.J2] {
					out = append(out, terraformDiffLine{
						Kind: "add",
						Text: line,
					})
				}
			case 'r':
				for _, line := range beforeLines[op.I1:op.I2] {
					out = append(out, terraformDiffLine{
						Kind: "remove",
						Text: line,
					})
				}
				for _, line := range afterLines[op.J1:op.J2] {
					out = append(out, terraformDiffLine{
						Kind: "add",
						Text: line,
					})
				}
			}
			if len(out) > budget.remaining {
				budget.remaining = 0
				return []terraformDiffLine{
					{Kind: "remove", Text: beforeText},
					{Kind: "add", Text: afterText},
				}
			}
		}
		prevEnd = group[len(group)-1].J2
	}
	if skipped := len(afterLines) - prevEnd; skipped > 0 {
		out = append(out, terraformSkipLine(skipped))
	}
	if len(out) > budget.remaining {
		budget.remaining = 0
		return []terraformDiffLine{
			{Kind: "remove", Text: beforeText},
			{Kind: "add", Text: afterText},
		}
	}
	budget.remaining -= len(out)
	return out
}

func terraformSkipLine(count int) terraformDiffLine {
	return terraformDiffLine{
		Kind: "skip",
		Text: "⋯ " + terraformPlural(
			count,
			"unchanged line",
			"unchanged lines",
		),
	}
}

func unwrapMultilineStrings(before, after string) (string, string) {
	if !strings.HasPrefix(before, `"`) || !strings.HasPrefix(after, `"`) {
		return before, after
	}
	var bStr, aStr string
	if json.Unmarshal([]byte(before), &bStr) != nil ||
		json.Unmarshal([]byte(after), &aStr) != nil {
		return before, after
	}
	if !strings.Contains(bStr, "\n") && !strings.Contains(aStr, "\n") {
		return before, after
	}
	return bStr, aStr
}
