package artifact

import "strings"

const (
	ClassificationNoChanges     = "no_changes"
	ClassificationChanges       = "changes"
	ClassificationIndeterminate = "indeterminate"
)

const (
	ReasonTerraformPlanNoChanges  = "terraform_plan_no_changes"
	ReasonOpenTofuPlanNoChanges   = "opentofu_plan_no_changes"
	ReasonPlanApplyable           = "plan_applyable"
	ReasonResourceChangesPresent  = "resource_changes_present"
	ReasonResourceMoved           = "resource_moved"
	ReasonResourceImportPresent   = "resource_import_present"
	ReasonResourceActionReason    = "resource_action_reason_present"
	ReasonOutputChangesPresent    = "output_changes_present"
	ReasonResourceDriftPresent    = "resource_drift_present"
	ReasonDeferredChangesPresent  = "deferred_changes_present"
	ReasonChecksNotPassed         = "checks_not_passed"
	ReasonUnsupportedFormat       = "unsupported_format_version"
	ReasonMissingStatusFlags      = "missing_status_flags"
	ReasonInvalidStatusFlag       = "invalid_status_flag"
	ReasonPlanIncomplete          = "plan_incomplete"
	ReasonPlanErrored             = "plan_errored"
	ReasonDuplicateField          = "duplicate_field"
	ReasonUnknownPlanField        = "unknown_plan_field"
	ReasonMalformedResourceChange = "malformed_resource_change"
	ReasonMalformedOutputChange   = "malformed_output_change"
	ReasonMalformedChecks         = "malformed_checks"
	ReasonMalformedResourceDrift  = "malformed_resource_drift"
	ReasonMalformedDeferred       = "malformed_deferred_changes"
	ReasonOutputTrackingLimit     = "output_tracking_limit_exceeded"
	ReasonUnknownAction           = "unknown_action"
)

const maxTrackedOutputChangeKeys = 1024

// GateClassification holds the fail-closed no-change decision for a captured
// Terraform plan review. Reason codes are fixed non-secret identifiers.
type GateClassification struct {
	Classification string `json:"no_change_classification,omitempty"`
	Reason         string `json:"classification_reason,omitempty"`
}

const (
	topBitFormatVersion uint32 = 1 << iota
	topBitTerraformVersion
	topBitTimestamp
	topBitVariables
	topBitPlannedValues
	topBitPriorState
	topBitConfiguration
	topBitRelevantAttributes
	topBitComplete
	topBitErrored
	topBitApplyable
	topBitOpenTofuExitCode
	topBitResourceChanges
	topBitOutputChanges
	topBitResourceDrift
	topBitDeferredChanges
	topBitChecks
)

type terraformNoChangeClassifier struct {
	seenTop uint32

	formatVersion string

	hasComplete  bool
	complete     bool
	hasErrored   bool
	errored      bool
	hasApplyable bool
	applyable    bool

	indeterminateReason string
	changeReason        string
}

func (c *terraformNoChangeClassifier) markIndeterminate(reason string) {
	if c.indeterminateReason == "" {
		c.indeterminateReason = reason
	}
}

func (c *terraformNoChangeClassifier) markChanges(reason string) {
	if c.changeReason == "" {
		c.changeReason = reason
	}
}

func (c *terraformNoChangeClassifier) recordTopKey(
	key, canonical string,
	bit uint32,
) bool {
	if c.seenTop&bit != 0 {
		c.markIndeterminate(ReasonDuplicateField)
		return false
	}
	c.seenTop |= bit
	// Exact canonical ASCII keys are required for Terraform JSON classification.
	// Using strings.ToLower is insufficient because strings.EqualFold matches
	// Unicode characters such as U+017F whose lowercase form is unchanged.
	if key != canonical {
		c.markIndeterminate(ReasonUnknownPlanField)
		return false
	}
	return true
}

func (c *terraformNoChangeClassifier) result() GateClassification {
	if c.indeterminateReason != "" {
		return GateClassification{
			Classification: ClassificationIndeterminate,
			Reason:         c.indeterminateReason,
		}
	}
	if c.formatVersion != "1.2" {
		return GateClassification{
			Classification: ClassificationIndeterminate,
			Reason:         ReasonUnsupportedFormat,
		}
	}
	// OpenTofu omits complete and applyable. Only use the producer's
	// explicit -detailed-exitcode result for this pair of missing flags.
	openTofu := c.seenTop&topBitOpenTofuExitCode != 0
	if openTofu && (c.hasComplete || c.hasApplyable) {
		return GateClassification{
			Classification: ClassificationIndeterminate,
			Reason:         ReasonInvalidStatusFlag,
		}
	}
	if !c.hasErrored || (!openTofu && (!c.hasComplete || !c.hasApplyable)) {
		return GateClassification{
			Classification: ClassificationIndeterminate,
			Reason:         ReasonMissingStatusFlags,
		}
	}
	if c.errored {
		return GateClassification{
			Classification: ClassificationIndeterminate,
			Reason:         ReasonPlanErrored,
		}
	}
	if !openTofu && !c.complete {
		return GateClassification{
			Classification: ClassificationIndeterminate,
			Reason:         ReasonPlanIncomplete,
		}
	}
	if c.applyable {
		c.markChanges(ReasonPlanApplyable)
	}
	if c.changeReason != "" {
		return GateClassification{
			Classification: ClassificationChanges,
			Reason:         c.changeReason,
		}
	}
	reason := ReasonTerraformPlanNoChanges
	if openTofu {
		reason = ReasonOpenTofuPlanNoChanges
	}
	return GateClassification{
		Classification: ClassificationNoChanges,
		Reason:         reason,
	}
}

func (s *reviewJSON) booleanOrSkip() (value bool, valid bool, err error) {
	if err := s.space(); err != nil {
		return false, false, err
	}
	b, err := s.peek()
	if err != nil {
		return false, false, err
	}
	switch b {
	case 't':
		return true, true, s.literal("true")
	case 'f':
		return false, true, s.literal("false")
	default:
		return false, false, s.skip()
	}
}

func (s *reviewJSON) stringOrNullOrSkip(
	limit int,
) (value string, isString bool, isNull bool, err error) {
	if err := s.space(); err != nil {
		return "", false, false, err
	}
	b, err := s.peek()
	if err != nil {
		return "", false, false, err
	}
	switch b {
	case 'n':
		return "", false, true, s.literal("null")
	case '"':
		v, _, err := s.stringToken(limit)
		return v, true, false, err
	default:
		return "", false, false, s.skip()
	}
}

func (s *reviewJSON) classifyBoolTopField(
	key, canonical string,
	bit uint32,
	c *terraformNoChangeClassifier,
	hasOut, valOut *bool,
) error {
	ok := c.recordTopKey(key, canonical, bit)
	val, valid, err := s.booleanOrSkip()
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	if !valid {
		c.markIndeterminate(ReasonInvalidStatusFlag)
		return nil
	}
	*hasOut, *valOut = true, val
	return nil
}

func (s *reviewJSON) classifyTopField(
	key string,
	c *terraformNoChangeClassifier,
) error {
	switch reviewField(
		key,
		"terraform_version",
		"timestamp",
		"variables",
		"planned_values",
		"prior_state",
		"configuration",
		"relevant_attributes",
		"complete",
		"errored",
		"applyable",
		"opentofu_plan_exit_code",
		"output_changes",
		"resource_drift",
		"deferred_changes",
		"checks",
	) {
	case "terraform_version":
		c.recordTopKey(key, "terraform_version", topBitTerraformVersion)
		return s.skip()
	case "timestamp":
		c.recordTopKey(key, "timestamp", topBitTimestamp)
		return s.skip()
	case "variables":
		c.recordTopKey(key, "variables", topBitVariables)
		return s.skip()
	case "planned_values":
		c.recordTopKey(key, "planned_values", topBitPlannedValues)
		return s.skip()
	case "prior_state":
		c.recordTopKey(key, "prior_state", topBitPriorState)
		return s.skip()
	case "configuration":
		c.recordTopKey(key, "configuration", topBitConfiguration)
		return s.skip()
	case "relevant_attributes":
		c.recordTopKey(key, "relevant_attributes", topBitRelevantAttributes)
		return s.skip()
	case "complete":
		return s.classifyBoolTopField(
			key, "complete", topBitComplete, c, &c.hasComplete, &c.complete,
		)
	case "errored":
		return s.classifyBoolTopField(
			key, "errored", topBitErrored, c, &c.hasErrored, &c.errored,
		)
	case "applyable":
		return s.classifyBoolTopField(
			key, "applyable", topBitApplyable, c, &c.hasApplyable, &c.applyable,
		)
	case "opentofu_plan_exit_code":
		c.recordTopKey(key, "opentofu_plan_exit_code", topBitOpenTofuExitCode)
		// Only a single JSON digit can be a successful detailed exit code.
		var code int
		omitted, err := s.decodeBounded(&code, 1)
		if omitted || (code != 0 && code != 2) {
			c.markIndeterminate(ReasonInvalidStatusFlag)
		} else if code == 2 {
			// Let result use the generic reason only if no specific change was found.
			c.applyable = true
		}
		return err
	case "output_changes":
		c.recordTopKey(key, "output_changes", topBitOutputChanges)
		return s.classifyOutputChanges(c)
	case "resource_drift":
		c.recordTopKey(key, "resource_drift", topBitResourceDrift)
		return s.classifyNonEmptyArray(
			c,
			ReasonResourceDriftPresent,
			ReasonMalformedResourceDrift,
		)
	case "deferred_changes":
		c.recordTopKey(key, "deferred_changes", topBitDeferredChanges)
		return s.classifyNonEmptyArray(
			c,
			ReasonDeferredChangesPresent,
			ReasonMalformedDeferred,
		)
	case "checks":
		c.recordTopKey(key, "checks", topBitChecks)
		return s.classifyChecks(c)
	default:
		c.markIndeterminate(ReasonUnknownPlanField)
		return s.skip()
	}
}

func (s *reviewJSON) classifyNonEmptyArray(
	c *terraformNoChangeClassifier,
	changeReason, malformedReason string,
) error {
	if err := s.space(); err != nil {
		return err
	}
	b, err := s.peek()
	if err != nil {
		return err
	}
	if b == 'n' {
		return s.literal("null")
	}
	if b != '[' {
		c.markIndeterminate(malformedReason)
		return s.skip()
	}
	return s.array(func() error {
		c.markChanges(changeReason)
		return s.skip()
	})
}

func (s *reviewJSON) classifyOutputChanges(
	c *terraformNoChangeClassifier,
) error {
	if err := s.space(); err != nil {
		return err
	}
	b, err := s.peek()
	if err != nil {
		return err
	}
	if b == 'n' {
		return s.literal("null")
	}
	if b != '{' {
		c.markIndeterminate(ReasonMalformedOutputChange)
		return s.skip()
	}
	seenOutputs := make(map[string]struct{})
	return s.object(func(name string) error {
		if name == "" {
			c.markIndeterminate(ReasonMalformedOutputChange)
		} else if _, dup := seenOutputs[name]; dup {
			c.markIndeterminate(ReasonDuplicateField)
		} else if len(seenOutputs) >= maxTrackedOutputChangeKeys {
			c.markIndeterminate(ReasonOutputTrackingLimit)
		} else {
			seenOutputs[name] = struct{}{}
		}
		return s.classifyOutputChangeEntry(c)
	})
}

func (s *reviewJSON) classifyOutputChangeEntry(
	c *terraformNoChangeClassifier,
) error {
	if err := s.space(); err != nil {
		return err
	}
	b, err := s.peek()
	if err != nil {
		return err
	}
	if b != '{' {
		c.markIndeterminate(ReasonMalformedOutputChange)
		return s.skip()
	}
	seenActions := false
	err = s.object(func(key string) error {
		if strings.EqualFold(key, "actions") {
			if seenActions {
				c.markIndeterminate(ReasonDuplicateField)
				return s.skip()
			}
			if key != "actions" {
				c.markIndeterminate(ReasonMalformedOutputChange)
				return s.skip()
			}
			seenActions = true
			return s.classifyStrictActions(
				c,
				ReasonOutputChangesPresent,
				ReasonMalformedOutputChange,
			)
		}
		return s.skip()
	})
	if err != nil {
		return err
	}
	if !seenActions {
		c.markIndeterminate(ReasonMalformedOutputChange)
	}
	return nil
}

func (s *reviewJSON) classifyStrictActions(
	c *terraformNoChangeClassifier,
	changeReason, malformedReason string,
) error {
	if err := s.space(); err != nil {
		return err
	}
	b, err := s.peek()
	if err != nil {
		return err
	}
	if b != '[' {
		c.markIndeterminate(malformedReason)
		return s.skip()
	}
	count := 0
	onlyNoOp := true
	err = s.array(func() error {
		count++
		val, isStr, _, err := s.stringOrNullOrSkip(64)
		if err != nil {
			return err
		}
		if !isStr {
			onlyNoOp = false
			c.markIndeterminate(malformedReason)
			return nil
		}
		switch val {
		case "no-op":
		case "create", "update", "delete", "read", "forget":
			onlyNoOp = false
			c.markChanges(changeReason)
		default:
			onlyNoOp = false
			c.markIndeterminate(ReasonUnknownAction)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if count != 1 {
		// Empty actions or multiple actions (e.g. ["no-op", "no-op"]) cannot
		// prove a single no-op action. If a known change action was already
		// recorded (e.g. ["delete", "create"]), leave it as changes unless
		// malformed.
		if count == 0 || onlyNoOp {
			c.markIndeterminate(malformedReason)
		}
	}
	return nil
}

func (s *reviewJSON) classifyChecks(c *terraformNoChangeClassifier) error {
	if err := s.space(); err != nil {
		return err
	}
	b, err := s.peek()
	if err != nil {
		return err
	}
	if b == 'n' {
		return s.literal("null")
	}
	if b != '[' {
		c.markIndeterminate(ReasonMalformedChecks)
		return s.skip()
	}
	return s.array(func() error {
		return s.classifyCheckItem(c)
	})
}

func (s *reviewJSON) classifyCheckField(
	key, canonical string,
	seen *bool,
	c *terraformNoChangeClassifier,
	parse func() error,
) error {
	if *seen {
		c.markIndeterminate(ReasonDuplicateField)
		return s.skip()
	}
	if key != canonical {
		c.markIndeterminate(ReasonMalformedChecks)
		return s.skip()
	}
	*seen = true
	return parse()
}

func (s *reviewJSON) classifyCheckItem(c *terraformNoChangeClassifier) error {
	if err := s.space(); err != nil {
		return err
	}
	b, err := s.peek()
	if err != nil {
		return err
	}
	if b != '{' {
		c.markIndeterminate(ReasonMalformedChecks)
		return s.skip()
	}
	seenStatus := false
	seenInstances := false
	err = s.object(func(key string) error {
		switch reviewField(key, "status", "instances") {
		case "status":
			return s.classifyCheckField(
				key,
				"status",
				&seenStatus,
				c,
				func() error {
					return s.classifyCheckStatus(c)
				},
			)
		case "instances":
			return s.classifyCheckField(
				key,
				"instances",
				&seenInstances,
				c,
				func() error {
					return s.classifyCheckInstances(c)
				},
			)
		default:
			return s.skip()
		}
	})
	if err != nil {
		return err
	}
	if !seenStatus {
		c.markIndeterminate(ReasonMalformedChecks)
	}
	return nil
}

func (s *reviewJSON) classifyCheckStatus(c *terraformNoChangeClassifier) error {
	val, isStr, _, err := s.stringOrNullOrSkip(64)
	if err != nil {
		return err
	}
	if !isStr {
		c.markIndeterminate(ReasonMalformedChecks)
		return nil
	}
	switch val {
	case "pass":
	case "fail", "error", "unknown":
		c.markChanges(ReasonChecksNotPassed)
	default:
		c.markIndeterminate(ReasonMalformedChecks)
	}
	return nil
}

func (s *reviewJSON) classifyCheckInstance(
	c *terraformNoChangeClassifier,
) error {
	if err := s.space(); err != nil {
		return err
	}
	b, err := s.peek()
	if err != nil {
		return err
	}
	if b != '{' {
		c.markIndeterminate(ReasonMalformedChecks)
		return s.skip()
	}
	seenStatus := false
	err = s.object(func(key string) error {
		if strings.EqualFold(key, "status") {
			return s.classifyCheckField(
				key,
				"status",
				&seenStatus,
				c,
				func() error {
					return s.classifyCheckStatus(c)
				},
			)
		}
		return s.skip()
	})
	if err != nil {
		return err
	}
	if !seenStatus {
		c.markIndeterminate(ReasonMalformedChecks)
	}
	return nil
}

func (s *reviewJSON) classifyCheckInstances(
	c *terraformNoChangeClassifier,
) error {
	if err := s.space(); err != nil {
		return err
	}
	b, err := s.peek()
	if err != nil {
		return err
	}
	if b == 'n' {
		return s.literal("null")
	}
	if b != '[' {
		c.markIndeterminate(ReasonMalformedChecks)
		return s.skip()
	}
	return s.array(func() error {
		return s.classifyCheckInstance(c)
	})
}

func classifyResourceActions(
	c *terraformNoChangeClassifier,
	count int,
	sawNonString, sawChange, sawUnknown bool,
) {
	if sawNonString {
		c.markIndeterminate(ReasonMalformedResourceChange)
		return
	}
	if sawUnknown {
		c.markIndeterminate(ReasonUnknownAction)
		return
	}
	if sawChange {
		c.markChanges(ReasonResourceChangesPresent)
		return
	}
	if count != 1 {
		c.markIndeterminate(ReasonMalformedResourceChange)
	}
}
