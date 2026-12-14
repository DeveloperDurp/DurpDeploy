package artifact

import (
	"strings"
)

func reviewField(key string, names ...string) string {
	for _, name := range names {
		if strings.EqualFold(key, name) {
			return name
		}
	}
	return ""
}

func (s *reviewJSON) version(target *string) error {
	if err := s.space(); err != nil {
		return err
	}
	if b, _ := s.peek(); b == 'n' {
		return s.literal("null")
	}
	value, _, err := s.stringToken(256)
	if err == nil {
		*target = value
	}
	return err
}

func (s *reviewJSON) terraform(
	render func(terraformResource) (TerraformResourceChange, error),
	classifier *terraformNoChangeClassifier,
) (GateReview, []TerraformResourceChange, error) {
	var counts GateReview
	var changes []TerraformResourceChange
	if render != nil {
		changes = make([]TerraformResourceChange, 0)
	}
	var version string
	var invalid bool
	err := s.object(func(key string) error {
		switch reviewField(key, "format_version", "resource_changes") {
		case "format_version":
			if classifier != nil {
				ok := classifier.recordTopKey(
					key,
					"format_version",
					topBitFormatVersion,
				)
				val, isStr, isNull, err := s.stringOrNullOrSkip(256)
				if err != nil {
					return err
				}
				if isStr {
					version = val
					if ok {
						classifier.formatVersion, classifier.hasFormat = val, true
					}
				} else if !isNull {
					return ErrGateConfig
				} else if ok {
					classifier.markIndeterminate(ReasonUnsupportedFormat)
				}
				return nil
			}
			return s.version(&version)
		case "resource_changes":
			if classifier != nil {
				classifier.recordTopKey(
					key,
					"resource_changes",
					topBitResourceChanges,
				)
			}
			var err error
			counts, changes, invalid, err = s.resources(render, classifier)
			return err
		default:
			if classifier != nil {
				return s.classifyTopField(key, classifier)
			}
			return s.skip()
		}
	})
	if err == nil && (version == "" || invalid ||
		(render != nil && !strings.HasPrefix(version, "1."))) {
		err = ErrGateConfig
	}
	return counts, changes, err
}

func (s *reviewJSON) resources(
	render func(terraformResource) (TerraformResourceChange, error),
	classifier *terraformNoChangeClassifier,
) (GateReview, []TerraformResourceChange, bool, error) {
	var counts GateReview
	var changes []TerraformResourceChange
	if render != nil {
		changes = make([]TerraformResourceChange, 0)
	}
	var invalid bool
	if s.preview != nil {
		*s.preview = terraformPreview{}
	}
	err := s.array(func() error {
		details := render != nil && s.preview.canRetain(len(changes))
		resource, count, bad, err := s.resource(details, classifier)
		if err != nil {
			return err
		}
		counts.Create += count.Create
		counts.Update += count.Update
		counts.Delete += count.Delete
		counts.Read += count.Read
		invalid = invalid || bad
		if render == nil {
			return nil
		}
		if !details {
			s.preview.omitted++
			s.preview.truncated = true
			return nil
		}
		change, err := render(resource)
		if err == nil && s.preview.retain(&change) {
			changes = append(changes, change)
		}
		return err
	})
	return counts, changes, invalid, err
}

type terraformResource struct {
	Address                                                      string
	Actions                                                      []string
	Before, After, BeforeSensitive, AfterSensitive, AfterUnknown any
	omitted                                                      map[string]bool
}

func (s *reviewJSON) resource(
	details bool,
	classifier *terraformNoChangeClassifier,
) (terraformResource, GateReview, bool, error) {
	var resource terraformResource
	var counts GateReview
	var invalid bool
	if err := s.space(); err != nil {
		return resource, counts, invalid, err
	}
	if b, _ := s.peek(); b == 'n' {
		if classifier != nil {
			classifier.markIndeterminate(ReasonMalformedResourceChange)
		}
		return resource, counts, invalid, s.literal("null")
	}
	var seenChange, seenPrevAddr, seenActionReason bool
	err := s.object(func(key string) error {
		switch reviewField(
			key,
			"address",
			"change",
			"previous_address",
			"action_reason",
		) {
		case "address":
			if details {
				return s.resourceAddress(&resource)
			}
		case "previous_address":
			if classifier != nil {
				if seenPrevAddr {
					classifier.markIndeterminate(ReasonDuplicateField)
					return s.skip()
				}
				seenPrevAddr = true
				if key != "previous_address" {
					classifier.markIndeterminate(ReasonMalformedResourceChange)
					return s.skip()
				}
				val, isStr, isNull, err := s.stringOrNullOrSkip(256)
				if err != nil {
					return err
				}
				if !isNull {
					if !isStr {
						classifier.markIndeterminate(
							ReasonMalformedResourceChange,
						)
					} else if val != "" {
						classifier.markChanges(ReasonResourceMoved)
					}
				}
				return nil
			}
		case "action_reason":
			if classifier != nil {
				if seenActionReason {
					classifier.markIndeterminate(ReasonDuplicateField)
					return s.skip()
				}
				seenActionReason = true
				if key != "action_reason" {
					classifier.markIndeterminate(ReasonMalformedResourceChange)
					return s.skip()
				}
				val, isStr, isNull, err := s.stringOrNullOrSkip(256)
				if err != nil {
					return err
				}
				if !isNull {
					if !isStr {
						classifier.markIndeterminate(
							ReasonMalformedResourceChange,
						)
					} else if val != "" {
						classifier.markChanges(ReasonResourceActionReason)
					}
				}
				return nil
			}
		case "change":
			if classifier != nil {
				if seenChange {
					classifier.markIndeterminate(ReasonDuplicateField)
				} else if key != "change" {
					classifier.markIndeterminate(ReasonMalformedResourceChange)
				}
				seenChange = true
			}
			return s.resourceChange(
				&resource,
				&counts,
				&invalid,
				details,
				classifier,
			)
		}
		return s.skip()
	})
	if err == nil && classifier != nil && !seenChange {
		classifier.markIndeterminate(ReasonMalformedResourceChange)
	}
	return resource, counts, invalid, err
}

func (s *reviewJSON) resourceChange(
	resource *terraformResource,
	counts *GateReview,
	invalid *bool,
	details bool,
	classifier *terraformNoChangeClassifier,
) error {
	if err := s.space(); err != nil {
		return err
	}
	if b, _ := s.peek(); b == 'n' {
		if classifier != nil {
			classifier.markIndeterminate(ReasonMalformedResourceChange)
		}
		return s.literal("null")
	}
	var seenActions, seenImporting, seenGenConfig, seenReplacePaths bool
	err := s.object(func(key string) error {
		switch reviewField(
			key,
			"actions",
			"importing",
			"generated_config",
			"replace_paths",
		) {
		case "actions":
			if classifier != nil {
				if seenActions {
					classifier.markIndeterminate(ReasonDuplicateField)
				} else if key != "actions" {
					classifier.markIndeterminate(ReasonMalformedResourceChange)
				}
				seenActions = true
			}
			actions, err := s.actions(details)
			resource.Actions, *counts, *invalid = actions.list, actions.counts, !actions.valid
			resource.markOmitted("actions", actions.omitted)
			if err == nil && classifier != nil {
				classifyResourceActions(
					classifier,
					actions.elementCount,
					actions.sawNonString,
					actions.sawChange,
					actions.sawUnknown,
				)
			}
			return err
		case "importing":
			if classifier != nil {
				if seenImporting {
					classifier.markIndeterminate(ReasonDuplicateField)
					return s.skip()
				}
				seenImporting = true
				if key != "importing" {
					classifier.markIndeterminate(ReasonMalformedResourceChange)
					return s.skip()
				}
				if err := s.space(); err != nil {
					return err
				}
				if b, _ := s.peek(); b != 'n' {
					classifier.markChanges(ReasonResourceImportPresent)
				}
				return s.skip()
			}
		case "generated_config":
			if classifier != nil {
				if seenGenConfig {
					classifier.markIndeterminate(ReasonDuplicateField)
					return s.skip()
				}
				seenGenConfig = true
				if key != "generated_config" {
					classifier.markIndeterminate(ReasonMalformedResourceChange)
					return s.skip()
				}
				val, isStr, isNull, err := s.stringOrNullOrSkip(64)
				if err != nil {
					return err
				}
				if !isNull {
					if !isStr {
						classifier.markIndeterminate(
							ReasonMalformedResourceChange,
						)
					} else if val != "" {
						classifier.markChanges(ReasonResourceImportPresent)
					}
				}
				return nil
			}
		case "replace_paths":
			if classifier != nil {
				if seenReplacePaths {
					classifier.markIndeterminate(ReasonDuplicateField)
					return s.skip()
				}
				seenReplacePaths = true
				if key != "replace_paths" {
					classifier.markIndeterminate(ReasonMalformedResourceChange)
					return s.skip()
				}
				return s.classifyNonEmptyArray(
					classifier,
					ReasonResourceChangesPresent,
					ReasonMalformedResourceChange,
				)
			}
		}
		if details {
			return s.resourceValue(resource, key)
		}
		return s.skip()
	})
	if err == nil && classifier != nil && !seenActions {
		classifier.markIndeterminate(ReasonMalformedResourceChange)
	}
	return err
}

func (s *reviewJSON) resourceValue(
	resource *terraformResource,
	key string,
) error {
	field := reviewField(
		key,
		"before",
		"after",
		"before_sensitive",
		"after_sensitive",
		"after_unknown",
	)
	var target *any
	switch field {
	case "before":
		target = &resource.Before
	case "after":
		target = &resource.After
	case "before_sensitive":
		target = &resource.BeforeSensitive
	case "after_sensitive":
		target = &resource.AfterSensitive
	case "after_unknown":
		target = &resource.AfterUnknown
	default:
		return s.skip()
	}
	*target = nil
	omitted, err := s.decodePreview(target, previewValueBytes)
	resource.markOmitted(field, omitted)
	return err
}

func (s *reviewJSON) resourceAddress(resource *terraformResource) error {
	if err := s.space(); err != nil {
		return err
	}
	if b, _ := s.peek(); b == 'n' {
		return s.literal("null")
	}
	if b, _ := s.peek(); b != '"' {
		return ErrGateConfig
	}
	omitted, err := s.decodePreview(&resource.Address, previewAddressBytes)
	resource.markOmitted("address", omitted)
	if omitted {
		resource.Address = terraformOmitted
	}
	return err
}
