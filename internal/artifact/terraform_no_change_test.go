package artifact

import (
	"bytes"
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"
)

func TestTerraformNoChangeClassifier(t *testing.T) {
	cases := []struct {
		name               string
		json               string
		wantClassification string
		wantReason         string
	}{
		{
			name:               "real empty plan omitted collections",
			json:               `{"format_version":"1.2","terraform_version":"1.13.5","planned_values":{},"configuration":{},"timestamp":"2026-10-10T00:00:00Z","complete":true,"errored":false,"applyable":false}`,
			wantClassification: ClassificationNoChanges,
			wantReason:         ReasonTerraformPlanNoChanges,
		},
		{
			name:               "empty arrays and passing checks",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[],"output_changes":{},"resource_drift":[],"deferred_changes":[],"checks":[{"status":"pass","instances":[{"status":"pass"}]}]}`,
			wantClassification: ClassificationNoChanges,
			wantReason:         ReasonTerraformPlanNoChanges,
		},
		{
			name:               "explicit no-op resources and outputs",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"null_resource.a","change":{"actions":["no-op"],"before":{},"after":{}}}],"output_changes":{"out_a":{"actions":["no-op"],"before":"1","after":"1"}}}`,
			wantClassification: ClassificationNoChanges,
			wantReason:         ReasonTerraformPlanNoChanges,
		},
		{
			name:               "resource create change",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":true,"resource_changes":[{"address":"null_resource.a","change":{"actions":["create"]}}]}`,
			wantClassification: ClassificationChanges,
			wantReason:         ReasonResourceChangesPresent,
		},
		{
			name:               "resource read action",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"data.example.a","change":{"actions":["read"]}}]}`,
			wantClassification: ClassificationChanges,
			wantReason:         ReasonResourceChangesPresent,
		},
		{
			name:               "output-only change with zero resource changes",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":true,"resource_changes":[],"output_changes":{"endpoint":{"actions":["update"],"before":"a","after":"b"}}}`,
			wantClassification: ClassificationChanges,
			wantReason:         ReasonOutputChangesPresent,
		},
		{
			name:               "output-only create even if applyable false",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[],"output_changes":{"endpoint":{"actions":["create"]}}}`,
			wantClassification: ClassificationChanges,
			wantReason:         ReasonOutputChangesPresent,
		},
		{
			name:               "resource move previous_address",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"null_resource.new","previous_address":"null_resource.old","change":{"actions":["no-op"]}}]}`,
			wantClassification: ClassificationChanges,
			wantReason:         ReasonResourceMoved,
		},
		{
			name:               "resource import",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"null_resource.a","change":{"actions":["no-op"],"importing":{"id":"abc"}}}]}`,
			wantClassification: ClassificationChanges,
			wantReason:         ReasonResourceImportPresent,
		},
		{
			name:               "resource generated_config",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"null_resource.a","change":{"actions":["no-op"],"generated_config":"resource \"a\" \"b\" {}"}}]}`,
			wantClassification: ClassificationChanges,
			wantReason:         ReasonResourceImportPresent,
		},
		{
			name:               "resource replace_paths",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"null_resource.a","change":{"actions":["no-op"],"replace_paths":[["triggers"]]}}]}`,
			wantClassification: ClassificationChanges,
			wantReason:         ReasonResourceChangesPresent,
		},
		{
			name:               "resource action_reason",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"null_resource.a","action_reason":"replace_because_tainted","change":{"actions":["no-op"]}}]}`,
			wantClassification: ClassificationChanges,
			wantReason:         ReasonResourceActionReason,
		},
		{
			name:               "resource drift present",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_drift":[{"address":"null_resource.a","change":{"actions":["update"]}}]}`,
			wantClassification: ClassificationChanges,
			wantReason:         ReasonResourceDriftPresent,
		},
		{
			name:               "deferred changes present",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"deferred_changes":[{"reason":"unknown"}]}`,
			wantClassification: ClassificationChanges,
			wantReason:         ReasonDeferredChangesPresent,
		},
		{
			name:               "applyable true with empty changes",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":true,"resource_changes":[],"output_changes":{}}`,
			wantClassification: ClassificationChanges,
			wantReason:         ReasonPlanApplyable,
		},
		{
			name:               "failed check",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"checks":[{"status":"fail"}]}`,
			wantClassification: ClassificationChanges,
			wantReason:         ReasonChecksNotPassed,
		},
		{
			name:               "unknown check instance",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"checks":[{"status":"pass","instances":[{"status":"unknown"}]}]}`,
			wantClassification: ClassificationChanges,
			wantReason:         ReasonChecksNotPassed,
		},
		{
			name:               "unsupported older format 1.1",
			json:               `{"format_version":"1.1","complete":true,"errored":false,"applyable":false,"resource_changes":[]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonUnsupportedFormat,
		},
		{
			name:               "missing status flags",
			json:               `{"format_version":"1.2","resource_changes":[]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonMissingStatusFlags,
		},
		{
			name:               "null complete flag",
			json:               `{"format_version":"1.2","complete":null,"errored":false,"applyable":false}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonInvalidStatusFlag,
		},
		{
			name:               "incomplete plan",
			json:               `{"format_version":"1.2","complete":false,"errored":false,"applyable":false}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonPlanIncomplete,
		},
		{
			name:               "errored plan",
			json:               `{"format_version":"1.2","complete":true,"errored":true,"applyable":false}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonPlanErrored,
		},
		{
			name:               "duplicate complete field",
			json:               `{"format_version":"1.2","complete":false,"complete":true,"errored":false,"applyable":false}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonDuplicateField,
		},
		{
			name:               "duplicate case-variant complete field",
			json:               `{"format_version":"1.2","Complete":false,"complete":true,"errored":false,"applyable":false}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonUnknownPlanField,
		},
		{
			name:               "duplicate resource actions",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"a","change":{"actions":["create"],"actions":["no-op"]}}]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonDuplicateField,
		},
		{
			name:               "unknown top-level extension field",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"action_invocations":[{"name":"run"}]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonUnknownPlanField,
		},
		{
			name:               "empty resource actions",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"a","change":{"actions":[]}}]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonMalformedResourceChange,
		},
		{
			name:               "duplicate no-op resource actions",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"a","change":{"actions":["no-op","no-op"]}}]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonMalformedResourceChange,
		},
		{
			name:               "malformed output_changes value",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"output_changes":{"out":"not-an-object"}}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonMalformedOutputChange,
		},
		{
			name:               "unknown output action",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"output_changes":{"out":{"actions":["mystery"]}}}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonUnknownAction,
		},
		{
			name:               "malformed checks missing status",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"checks":[{"instances":[]}]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonMalformedChecks,
		},
		{
			name:               "unicode long-s format_version",
			json:               `{"format_ver` + "\u017f" + `ion":"1.2","complete":true,"errored":false,"applyable":false}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonUnknownPlanField,
		},
		{
			name:               "unicode long-s resource_changes",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_change` + "\u017f" + `":[]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonUnknownPlanField,
		},
		{
			name:               "duplicate output_changes key both no-op",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"output_changes":{"x":{"actions":["no-op"]},"x":{"actions":["no-op"]}}}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonDuplicateField,
		},
		{
			name:               "empty output_changes key",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"output_changes":{"":{"actions":["no-op"]}}}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonMalformedOutputChange,
		},
		{
			name:               "nested case variant Previous_Address",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"a","Previous_Address":null,"change":{"actions":["no-op"]}}]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonMalformedResourceChange,
		},
		{
			name:               "nested case variant Action_Reason",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"a","Action_Reason":null,"change":{"actions":["no-op"]}}]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonMalformedResourceChange,
		},
		{
			name:               "nested case variant Importing",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"a","change":{"actions":["no-op"],"Importing":null}}]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonMalformedResourceChange,
		},
		{
			name:               "nested case variant Generated_Config",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"a","change":{"actions":["no-op"],"Generated_Config":null}}]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonMalformedResourceChange,
		},
		{
			name:               "nested case variant Replace_Paths",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"a","change":{"actions":["no-op"],"Replace_Paths":null}}]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonMalformedResourceChange,
		},
		{
			name:               "unicode long-s checks instances",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"checks":[{"status":"pass","in` + "\u017f" + `tances":[{"status":"fail"}]}]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonMalformedChecks,
		},
		{
			name:               "unicode long-s checks status",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"checks":[{"statu` + "\u017f" + `":"fail","status":"pass"}]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonMalformedChecks,
		},
		{
			name:               "mixed case checks Instances",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"checks":[{"status":"pass","Instances":[{"status":"fail"}]}]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonMalformedChecks,
		},
		{
			name:               "unicode long-s check instance status",
			json:               `{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"checks":[{"status":"pass","instances":[{"statu` + "\u017f" + `":"fail"}]}]}`,
			wantClassification: ClassificationIndeterminate,
			wantReason:         ReasonMalformedChecks,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, got, err := ParseGateReviewWithClassificationReader(
				strings.NewReader(tc.json),
				"terraform",
			)
			if err != nil {
				t.Fatalf("unexpected parse error: %v", err)
			}
			if got.Classification != tc.wantClassification ||
				got.Reason != tc.wantReason {
				t.Fatalf(
					"got (%q, %q), want (%q, %q)",
					got.Classification, got.Reason,
					tc.wantClassification, tc.wantReason,
				)
			}
		})
	}
}

func TestOpenTofuPlanClassification(t *testing.T) {
	const plan = `{"format_version":"1.2","terraform_version":"1.13.12",` +
		`"planned_values":{"root_module":{}},"configuration":{"root_module":{}},` +
		`"timestamp":"2026-12-23T00:00:00Z",`
	const ok = `"errored":false,"opentofu_plan_exit_code":0`
	const changed = `"errored":false,"opentofu_plan_exit_code":2`
	const output = `"output_changes":{"out":{"actions":["update"]}}`
	for _, tc := range []struct {
		fields, classification, reason string
	}{
		{ok, ClassificationNoChanges, ReasonOpenTofuPlanNoChanges},
		{`"errored":false`, ClassificationIndeterminate, ReasonMissingStatusFlags},
		{`"opentofu_plan_exit_code":0`, ClassificationIndeterminate, ReasonMissingStatusFlags},
		{`"errored":true,"opentofu_plan_exit_code":0`, ClassificationIndeterminate, ReasonPlanErrored},
		{changed, ClassificationChanges, ReasonPlanApplyable},
		{changed + "," + output, ClassificationChanges, ReasonOutputChangesPresent},
		{output + "," + changed, ClassificationChanges, ReasonOutputChangesPresent},
		{ok + `,"complete":false`, ClassificationIndeterminate, ReasonInvalidStatusFlag},
		{ok + `,"applyable":true`, ClassificationIndeterminate, ReasonInvalidStatusFlag},
		{ok + `,"opentofu_plan_exit_code":0`, ClassificationIndeterminate, ReasonDuplicateField},
		{ok + `,"resource_changes":[{"change":{"actions":["read"]}}]`, ClassificationChanges, ReasonResourceChangesPresent},
		{ok + "," + output, ClassificationChanges, ReasonOutputChangesPresent},
		{ok + `,"resource_drift":[{}]`, ClassificationChanges, ReasonResourceDriftPresent},
		{ok + `,"checks":[{"status":"unknown"}]`, ClassificationChanges, ReasonChecksNotPassed},
	} {
		_, got, err := ParseGateReviewWithClassificationReader(
			strings.NewReader(plan+tc.fields+"}"), "terraform",
		)
		if err != nil || got.Classification != tc.classification ||
			got.Reason != tc.reason {
			t.Errorf("%s: got %+v, %v", tc.fields, got, err)
		}
	}
	for _, code := range []string{"null", "false", `"0"`, "1", "-1", "0.0", "[]"} {
		raw := plan + `"errored":false,"opentofu_plan_exit_code":` + code + "}"
		_, got, err := ParseGateReviewWithClassificationReader(
			strings.NewReader(raw), "terraform",
		)
		if err != nil || got.Classification != ClassificationIndeterminate ||
			got.Reason != ReasonInvalidStatusFlag {
			t.Errorf("exit code %s: got %+v, %v", code, got, err)
		}
	}
}

func TestTerraformNoChangeClassifierRejectsMalformedAndTrailing(t *testing.T) {
	for _, raw := range []string{
		`{"format_version":"1.2","complete":true,"errored":false,"applyable":false} {}`,
		`{"format_version":"1.2","complete":true,"errored":false,"applyable":false`,
		`{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"change":{"actions":["unknown-action"]}}]}`,
		`null`,
	} {
		if _, _, err := ParseGateReviewWithClassificationReader(
			strings.NewReader(raw),
			"terraform",
		); !errors.Is(err, ErrGateConfig) {
			t.Fatalf("expected ErrGateConfig for %s, got %v", raw, err)
		}
	}
}

func TestTerraformNoChangeClassifierInspectsBeyondPreviewLimits(t *testing.T) {
	// Preview retains at most 100 resources. A change at index 125 must still
	// be classified as changes, never no_changes.
	var buf bytes.Buffer
	buf.WriteString(
		`{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[`,
	)
	for i := range 125 {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(
			`{"address":"null_resource.noop","change":{"actions":["no-op"]}}`,
		)
	}
	buf.WriteString(
		`,{"address":"null_resource.late_change","change":{"actions":["update"]}}]}`,
	)

	counts, got, err := ParseGateReviewWithClassificationReader(
		&buf,
		"terraform",
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if counts.Update != 1 {
		t.Fatalf("expected update count 1, got %+v", counts)
	}
	if got.Classification != ClassificationChanges ||
		got.Reason != ReasonResourceChangesPresent {
		t.Fatalf("got classification %+v, want changes", got)
	}
}

func TestTerraformNoChangeClassifierOutputTrackingLimit(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteString(
		`{"format_version":"1.2","complete":true,"errored":false,"applyable":false,"output_changes":{`,
	)
	for i := range maxTrackedOutputChangeKeys + 1 {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(`"o`)
		buf.WriteString(strings.Repeat("0", 4))
		buf.WriteString(string(rune('a' + (i % 26))))
		buf.WriteString(string(rune('a' + ((i / 26) % 26))))
		buf.WriteString(string(rune('a' + ((i / 676) % 26))))
		buf.WriteString(`":{"actions":["no-op"]}`)
	}
	buf.WriteString(`}}`)

	_, got, err := ParseGateReviewWithClassificationReader(&buf, "terraform")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Classification != ClassificationIndeterminate ||
		got.Reason != ReasonOutputTrackingLimit {
		t.Fatalf(
			"got %+v, want indeterminate (%s)",
			got,
			ReasonOutputTrackingLimit,
		)
	}
}

func TestTerraformNoChangeClassifierBoundedAllocations(t *testing.T) {
	const padding = 32 << 20
	reader := io.MultiReader(
		strings.NewReader(`{"prior_state":"`),
		&reviewPaddingReader{remaining: padding},
		strings.NewReader(
			`","format_version":"1.2","complete":true,"errored":false,"applyable":false,"resource_changes":[{"address":"a","change":{"actions":["no-op"]}}]}`,
		),
	)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, got, err := ParseGateReviewWithClassificationReader(reader, "terraform")
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if got.Classification != ClassificationNoChanges {
		t.Fatalf("got %+v, want no_changes", got)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > padding/4 {
		t.Fatalf("allocated %d bytes for %d padding", allocated, padding)
	}
}

func TestValidateGateConfigSkipApprovalWhenNoChanges(t *testing.T) {
	if err := ValidateGateConfig(
		"local", "bridge", "tfplan", "review.json", "terraform", true,
	); err != nil {
		t.Fatalf("valid terraform auto-skip rejected: %v", err)
	}
	for _, tc := range []struct {
		target, network, artifact, review, format string
	}{
		{"local", "none", "", "", ""},
		{"local", "none", "plan", "review.json", "summary"},
		{"agent", "none", "tfplan", "review.json", "terraform"},
		{"agent", "none", "", "", ""},
	} {
		if err := ValidateGateConfig(
			tc.target, tc.network, tc.artifact, tc.review, tc.format, true,
		); !errors.Is(err, ErrGateConfig) {
			t.Fatalf("expected ErrGateConfig for %+v, got %v", tc, err)
		}
	}
}
