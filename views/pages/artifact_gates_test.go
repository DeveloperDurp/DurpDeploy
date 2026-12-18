package pages

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"durpdeploy/internal/artifact"
)

func TestTerraformAttrDiffLines(t *testing.T) {
	// Single-line scalars emit one remove and one add line.
	scalar := terraformAttrDiffLines(`"t3.small"`, `"t3.medium"`)
	if len(scalar) != 2 ||
		scalar[0].Kind != "remove" || scalar[0].Text != `"t3.small"` ||
		scalar[1].Kind != "add" || scalar[1].Text != `"t3.medium"` {
		t.Fatalf("scalar=%+v", scalar)
	}

	// Multiline JSON strings are unwrapped and diffed with collapsed context.
	var beforeLines, afterLines []string
	for i := range 12 {
		line := "line-" + string(rune('a'+i))
		beforeLines = append(beforeLines, line)
		if i == 10 {
			afterLines = append(afterLines, "line-changed")
		} else {
			afterLines = append(afterLines, line)
		}
	}
	beforeJSON := `"` + strings.Join(beforeLines, `\n`) + `"`
	afterJSON := `"` + strings.Join(afterLines, `\n`) + `"`
	multi := terraformAttrDiffLines(beforeJSON, afterJSON)
	var sawSkip, sawContext, sawRemove, sawAdd bool
	for _, line := range multi {
		switch line.Kind {
		case "skip":
			sawSkip = true
		case "context":
			sawContext = true
		case "remove":
			if line.Text == "line-k" {
				sawRemove = true
			}
		case "add":
			if line.Text == "line-changed" {
				sawAdd = true
			}
		}
	}
	if !sawSkip || !sawContext || !sawRemove || !sawAdd {
		t.Fatalf("multiline diff=%+v", multi)
	}
}

func TestTerraformPlanViewSeparatesChangingRedactedAndUnchanged(t *testing.T) {
	raw := `{"format_version":"1.2","resource_changes":[` +
		`{"address":"aws_instance.web","change":{"actions":["update"],` +
		`"before":{"ami":"ami-1","instance_type":"t3.small","secret":"a"},` +
		`"after":{"ami":"ami-1","instance_type":"t3.medium","secret":"b"},` +
		`"before_sensitive":{"secret":true},"after_sensitive":{"secret":true}}},` +
		`{"address":"aws_vpc.main","change":{"actions":["no-op"],` +
		`"before":{"cidr_block":"10.0.0.0/16"},` +
		`"after":{"cidr_block":"10.0.0.0/16"},` +
		`"before_sensitive":false,"after_sensitive":false}}` +
		`]}`
	preview, err := artifact.TerraformPreviewReader(strings.NewReader(raw), nil)
	if err != nil {
		t.Fatalf("preview error: %v", err)
	}

	var buf bytes.Buffer
	if err := TerraformPlanView(preview).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render error: %v", err)
	}
	html := buf.String()

	for _, want := range []string{
		`data-hide-unchanged-default="true"`,
		`data-unchanged-resources="1"`,
		`data-terraform-toggle-resources`,
		`data-terraform-toggle-attrs`,
		`1 changing · 1 unchanged`,
		`1 changing · 1 masked · 1 unchanged`,
		`data-terraform-changed`,
		`data-terraform-redacted`,
		`masked — equality unverified`,
		`data-terraform-unchanged`,
		`1 unchanged attribute`,
		`data-terraform-resource-unchanged`,
		`aws_instance.web`,
		`aws_vpc.main`,
		`t3.small`,
		`t3.medium`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("rendered HTML missing %q:\n%s", want, html)
		}
	}
}

func TestTerraformPlanViewTruncatedNoOpStaysUnchangedAndVisible(t *testing.T) {
	large := `"` + strings.Repeat("x", 70000) + `"`
	raw := `{"format_version":"1.2","resource_changes":[` +
		`{"address":"aws_vpc.partial","change":{"actions":["no-op"],` +
		`"before":` + large + `,"after":` + large + `,` +
		`"before_sensitive":false,"after_sensitive":false}}` +
		`]}`
	preview, err := artifact.TerraformPreviewReader(strings.NewReader(raw), nil)
	if err != nil {
		t.Fatalf("preview error: %v", err)
	}

	var buf bytes.Buffer
	if err := TerraformPlanView(preview).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render error: %v", err)
	}
	html := buf.String()
	if !strings.Contains(html, "1 unchanged resource") {
		t.Fatalf("truncated no-op was miscounted as changing:\n%s", html)
	}
	if !strings.Contains(html, "Preview partial") ||
		!strings.Contains(html, "[OMITTED FROM PREVIEW]") ||
		strings.Contains(html, "data-terraform-resource-unchanged") {
		t.Fatalf(
			"truncated no-op lost partial notice or became hidden:\n%s",
			html,
		)
	}
}

func TestTerraformPlanViewBoundsCumulativeMultilineDiffHTML(t *testing.T) {
	var bLines, aLines []string
	for i := range 200 {
		bLines = append(bLines, fmt.Sprintf("old-%d", i))
		aLines = append(aLines, fmt.Sprintf("new-%d", i))
	}
	beforeVal := `"` + strings.Join(bLines, `\n`) + `"`
	afterVal := `"` + strings.Join(aLines, `\n`) + `"`
	attrs := make([]artifact.TerraformAttributeChange, 0, 200)
	for i := range 200 {
		attrs = append(attrs, artifact.TerraformAttributeChange{
			Path:   fmt.Sprintf("policy_%d", i),
			Action: artifact.TerraformAttributeUpdate,
			Before: beforeVal,
			After:  afterVal,
		})
	}
	preview := artifact.TerraformReviewResponse{
		Resources: []artifact.TerraformResourceChange{{
			Address:      "example.policies",
			Actions:      []string{"update"},
			Attributes:   attrs,
			ChangedCount: len(attrs),
		}},
	}
	var buf bytes.Buffer
	if err := TerraformPlanView(preview).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render error: %v", err)
	}
	html := buf.String()
	if diffRows := strings.Count(html, "tf-diff-remove"); diffRows >
		maxTerraformPlanDiffLines+len(attrs) {
		t.Fatalf("cumulative diff lines not bounded: %d rows", diffRows)
	}
	if len(html) > 2<<20 {
		t.Fatalf("rendered HTML expanded unexpectedly: %d bytes", len(html))
	}
}

func TestTerraformPlanViewShowsOnlyUnchangedResourcesByDefault(t *testing.T) {
	raw := `{"format_version":"1.2","resource_changes":[` +
		`{"address":"aws_vpc.main","change":{"actions":["no-op"],` +
		`"before":{"cidr_block":"10.0.0.0/16"},` +
		`"after":{"cidr_block":"10.0.0.0/16"},` +
		`"before_sensitive":false,"after_sensitive":false}}` +
		`]}`
	preview, err := artifact.TerraformPreviewReader(strings.NewReader(raw), nil)
	if err != nil {
		t.Fatalf("preview error: %v", err)
	}
	var buf bytes.Buffer
	if err := TerraformPlanView(preview).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render error: %v", err)
	}
	if !strings.Contains(buf.String(), `data-hide-unchanged-default="false"`) {
		t.Fatalf("expected unchanged-only plan to show resources by default")
	}
}

func TestTerraformPlanViewBudgetFallbackMaskedNoOpStaysVisible(t *testing.T) {
	preview := artifact.TerraformReviewResponse{
		Resources: []artifact.TerraformResourceChange{
			{
				Address:      "aws_instance.web",
				Actions:      []string{"update"},
				ChangedCount: 1,
				Attributes: []artifact.TerraformAttributeChange{{
					Path:   "instance_type",
					Action: artifact.TerraformAttributeUpdate,
					Before: `"t3.small"`,
					After:  `"t3.medium"`,
				}},
			},
			{
				Address: "aws_secretsmanager_secret.wide_noop",
				Actions: []string{"no-op"},
				Before:  `{"token": "[REDACTED]"}`,
				After:   `{"token": "[REDACTED]"}`,
			},
		},
	}
	var buf bytes.Buffer
	if err := TerraformPlanView(preview).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render error: %v", err)
	}
	html := buf.String()
	if strings.Contains(html, "data-terraform-resource-unchanged") {
		t.Fatalf("masked fallback no-op resource should not be hidden:\n%s",
			html)
	}
}

func TestArtifactGatesDownloadLinkDisablesHTMXBoost(t *testing.T) {
	var buf bytes.Buffer
	err := ArtifactGates([]ArtifactGateInfo{{
		DeploymentID: 42,
		StepIndex:    1,
		Status:       "awaiting",
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
	}}).Render(context.Background(), &buf)
	if err != nil {
		t.Fatalf("render error: %v", err)
	}
	html := buf.String()
	want := `href="/deployments/42/artifact-gates/1/artifact" download hx-boost="false"`
	if !strings.Contains(html, want) {
		t.Fatalf("rendered HTML missing %q:\n%s", want, html)
	}
}
