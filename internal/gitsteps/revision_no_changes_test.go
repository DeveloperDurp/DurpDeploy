package gitsteps

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"

	"durpdeploy/internal/stepdefinition"
)

func TestStepsRevisionLegacyCompatibilityAndAutoSkipDrift(t *testing.T) {
	legacyStep := stepdefinition.Definition{
		Kind:                 stepdefinition.Script,
		Name:                 "Terraform plan",
		ScriptBody:           "terraform plan",
		Interpreter:          "bash",
		ExecutionTarget:      "local",
		AgentExecutionMode:   "host",
		AgentSelectors:       []string{},
		ContainerImage:       "harbor.durp.info/dockerhub/library/bash:5.2",
		NetworkMode:          "bridge",
		ApprovalArtifactPath: "tfplan",
		ApprovalReviewPath:   "review.json",
		ApprovalReviewFormat: "terraform",
		VariableNames:        []string{},
	}

	gotDisabled, err := StepsRevision([]stepdefinition.Definition{legacyStep})
	if err != nil {
		t.Fatal(err)
	}
	// SHA-256 of the legacy JSON, before either optional flag was added.
	// Pin the wire format and digest independently of Revision.
	const legacyRevision = "72c3389cfe6083d2bfd6e9766d8f481a" +
		"e68dc38e3bac61782dc9dec830739529"
	if gotDisabled != legacyRevision {
		t.Fatalf(
			"disabled revision drifted from legacy hash: got=%s want=%s",
			gotDisabled, legacyRevision,
		)
	}

	enabledStep := legacyStep
	enabledStep.SkipApprovalWhenNoChanges = true
	gotEnabled, err := StepsRevision([]stepdefinition.Definition{enabledStep})
	if err != nil {
		t.Fatal(err)
	}
	if gotEnabled == gotDisabled {
		t.Fatal(
			"enabling skip_approval_when_no_changes did not change StepsRevision",
		)
	}

	// Verify Git Export + readSteps round-trips skip_approval_when_no_changes.
	archive, err := Export([]stepdefinition.Definition{enabledStep})
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string]string, len(zr.File))
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		files[strings.TrimPrefix(f.Name, DefaultFolder+"/")] = string(data)
	}
	if !strings.Contains(
		files["steps.yaml"],
		"skip_approval_when_no_changes: true",
	) {
		t.Fatalf("exported steps.yaml missing flag:\n%s", files["steps.yaml"])
	}
	parsed, err := readSteps(func(name string, _ int) (string, error) {
		return files[name], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed) != 1 || !parsed[0].SkipApprovalWhenNoChanges {
		t.Fatalf("round-tripped steps=%+v", parsed)
	}

	// Explicit true must match legacy hash; explicit false must change it and
	// round-trip through Export + readSteps.
	explicitTrue := legacyStep
	explicitTrue.RequiresPreviousStaging = new(true)
	gotTrue, err := StepsRevision([]stepdefinition.Definition{explicitTrue})
	if err != nil {
		t.Fatal(err)
	}
	if gotTrue != gotDisabled {
		t.Fatalf("explicit true drifted from legacy hash: got=%s want=%s",
			gotTrue, gotDisabled)
	}
	independent := legacyStep
	independent.RequiresPreviousStaging = stepdefinition.RequiresPreviousStagingPtr(
		false,
	)
	gotFalse, err := StepsRevision([]stepdefinition.Definition{independent})
	if err != nil {
		t.Fatal(err)
	}
	if gotFalse == gotDisabled {
		t.Fatal("setting requires_previous_staging=false did not change hash")
	}
	indArchive, err := Export([]stepdefinition.Definition{independent})
	if err != nil {
		t.Fatal(err)
	}
	indZR, err := zip.NewReader(
		bytes.NewReader(indArchive),
		int64(len(indArchive)),
	)
	if err != nil {
		t.Fatal(err)
	}
	indFiles := make(map[string]string, len(indZR.File))
	for _, f := range indZR.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		indFiles[strings.TrimPrefix(f.Name, DefaultFolder+"/")] = string(data)
	}
	indParsed, err := readSteps(func(name string, _ int) (string, error) {
		return indFiles[name], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(indParsed) != 1 || indParsed[0].RequiresStagingFromPrevious() {
		t.Fatalf("round-tripped independent step=%+v", indParsed)
	}
}

func TestAnsibleStepRejectsSkipApprovalWhenNoChanges(t *testing.T) {
	step := stepdefinition.Definition{
		Kind:                      stepdefinition.AnsibleKind,
		Name:                      "Ansible invalid",
		ExecutionTarget:           "local",
		ContainerImage:            "harbor.durp.info/dockerhub/library/alpine:3.20",
		NetworkMode:               "none",
		ApprovalArtifactPath:      "tfplan",
		ApprovalReviewPath:        "review.json",
		ApprovalReviewFormat:      "terraform",
		SkipApprovalWhenNoChanges: true,
		Ansible: &stepdefinition.Ansible{
			Connection: "local",
			Playbook:   "- hosts: localhost\n  tasks: []\n",
			Inventory:  "all:\n  hosts:\n    localhost: {}\n",
		},
	}
	if err := step.ValidateKind(); err == nil {
		t.Fatal(
			"expected Ansible step with skip_approval_when_no_changes to be rejected",
		)
	}
}
