package api

import (
	"strings"
	"testing"

	"durpdeploy/internal/stepdefinition"
)

func TestGitStepPlanRequiresPreviousStagingCanonicalDiff(t *testing.T) {
	trueVal := true
	falseVal := false
	base := stepdefinition.Definition{
		Kind:            stepdefinition.Script,
		Name:            "Deploy",
		ScriptBody:      "echo ok",
		Interpreter:     "bash",
		ExecutionTarget: "local",
		ContainerImage:  "harbor.durp.info/dockerhub/library/bash:5.2",
		SortOrder:       1,
		VariableNames:   []string{},
	}

	// Explicit true matches omitted default with no update.
	planSame := gitStepPlan{}
	nextTrue := base
	nextTrue.RequiresPreviousStaging = &trueVal
	if err := planSame.matchStep(
		gitStepRow{ID: 1, Definition: base}, nextTrue, 0, 0,
	); err != nil {
		t.Fatal(err)
	}
	if len(planSame.result.Changes) != 0 {
		t.Fatalf(
			"expected explicit true to match default without changes, got %+v",
			planSame.result.Changes,
		)
	}

	// Changing from default (omitted/true) to false emits an update with diff.
	planFalse := gitStepPlan{includeDiff: true, diffBudget: 65536}
	nextFalse := base
	nextFalse.RequiresPreviousStaging = &falseVal
	if err := planFalse.matchStep(
		gitStepRow{ID: 1, Definition: base}, nextFalse, 0, 0,
	); err != nil {
		t.Fatal(err)
	}
	if len(planFalse.result.Changes) != 1 ||
		planFalse.result.Changes[0].Action != "update" ||
		!strings.Contains(
			planFalse.result.Changes[0].Diff,
			"requires_previous_staging: false",
		) {
		t.Fatalf(
			"expected diff showing requires_previous_staging: false, got %+v",
			planFalse.result.Changes,
		)
	}
}
