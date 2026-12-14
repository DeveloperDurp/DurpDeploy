package artifact

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

const (
	// TerraformAttributeAdd marks an added attribute in a plan diff.
	TerraformAttributeAdd = "add"
	// TerraformAttributeRemove marks a removed attribute in a plan diff.
	TerraformAttributeRemove = "remove"
	// TerraformAttributeUpdate marks a modified attribute in a plan diff.
	TerraformAttributeUpdate = "update"
	// TerraformAttributeRedacted marks a masked attribute whose equality
	// cannot be established without revealing sensitive values.
	TerraformAttributeRedacted = "redacted"
	// TerraformAttributeUnchanged marks an unchanged attribute in a plan diff.
	TerraformAttributeUnchanged = "unchanged"

	maxDiffPathBytes  = 512
	maxDiffAttributes = 500
	maxDiffBytes      = previewValueBytes * 2
)

type terraformDiffer struct {
	attrs          []TerraformAttributeChange
	changedCount   int
	redactedCount  int
	unchangedCount int
	usedBytes      int
	maxBytes       int
	overflow       bool
}

// diffTerraformValues builds a flat, ordered list of attribute changes from
// already-redacted and scrubbed before/after values. If attribute expansion
// exceeds the per-resource budget, it returns empty attributes so callers fall
// back to the bounded before/after display.
func diffTerraformValues(
	before, after any,
) ([]TerraformAttributeChange, int, int, int) {
	if before == nil && after == nil {
		return nil, 0, 0, 0
	}
	d := &terraformDiffer{maxBytes: maxDiffBytes}
	switch {
	case before == nil:
		d.addRoot(after)
	case after == nil:
		d.removeRoot(before)
	default:
		bMap, bOK := before.(map[string]any)
		aMap, aOK := after.(map[string]any)
		if bOK && aOK {
			d.diffMaps("", bMap, aMap)
		} else if reflect.DeepEqual(before, after) {
			action := TerraformAttributeUnchanged
			if containsTerraformRedacted(after) {
				action = TerraformAttributeRedacted
			}
			d.emit(TerraformAttributeChange{
				Path:   "(value)",
				Action: action,
				Value:  formatTerraformAttr(after),
			})
		} else {
			d.emit(TerraformAttributeChange{
				Path:   "(value)",
				Action: TerraformAttributeUpdate,
				Before: formatTerraformAttr(before),
				After:  formatTerraformAttr(after),
			})
		}
	}
	if d.overflow {
		return nil, 0, 0, 0
	}
	return d.attrs, d.changedCount, d.redactedCount, d.unchangedCount
}

func (d *terraformDiffer) emit(change TerraformAttributeChange) {
	if d.overflow {
		return
	}
	size := terraformAttributeSize(change)
	if len(d.attrs) >= maxDiffAttributes || size > d.maxBytes-d.usedBytes {
		d.overflow = true
		return
	}
	d.usedBytes += size
	d.attrs = append(d.attrs, change)
	switch change.Action {
	case TerraformAttributeUnchanged:
		d.unchangedCount++
	case TerraformAttributeRedacted:
		d.redactedCount++
	default:
		d.changedCount++
	}
}

func (d *terraformDiffer) addRoot(after any) {
	aMap, ok := after.(map[string]any)
	if !ok {
		d.emit(TerraformAttributeChange{
			Path:   "(value)",
			Action: TerraformAttributeAdd,
			After:  formatTerraformAttr(after),
		})
		return
	}
	for _, key := range sortedMapKeys(aMap) {
		if d.overflow {
			return
		}
		d.emit(TerraformAttributeChange{
			Path:   key,
			Action: TerraformAttributeAdd,
			After:  formatTerraformAttr(aMap[key]),
		})
	}
}

func (d *terraformDiffer) removeRoot(before any) {
	bMap, ok := before.(map[string]any)
	if !ok {
		d.emit(TerraformAttributeChange{
			Path:   "(value)",
			Action: TerraformAttributeRemove,
			Before: formatTerraformAttr(before),
		})
		return
	}
	for _, key := range sortedMapKeys(bMap) {
		if d.overflow {
			return
		}
		d.emit(TerraformAttributeChange{
			Path:   key,
			Action: TerraformAttributeRemove,
			Before: formatTerraformAttr(bMap[key]),
		})
	}
}

func (d *terraformDiffer) diffMaps(
	prefix string,
	before, after map[string]any,
) {
	keys := make([]string, 0, len(before)+len(after))
	for k := range before {
		keys = append(keys, k)
	}
	for k := range after {
		if _, exists := before[k]; !exists {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		if d.overflow {
			return
		}
		path := joinTerraformAttrPath(prefix, key)
		bVal, hasBefore := before[key]
		aVal, hasAfter := after[key]
		switch {
		case !hasBefore:
			d.emit(TerraformAttributeChange{
				Path:   path,
				Action: TerraformAttributeAdd,
				After:  formatTerraformAttr(aVal),
			})
		case !hasAfter:
			d.emit(TerraformAttributeChange{
				Path:   path,
				Action: TerraformAttributeRemove,
				Before: formatTerraformAttr(bVal),
			})
		default:
			d.diffPair(path, bVal, aVal)
		}
	}
}

func (d *terraformDiffer) diffPair(path string, before, after any) {
	if d.overflow {
		return
	}
	canRecurse := len(path) < maxDiffPathBytes &&
		len(d.attrs) < maxDiffAttributes
	if reflect.DeepEqual(before, after) {
		pathRedacted := strings.Contains(path, terraformRedacted)
		if !pathRedacted && !containsTerraformRedacted(after) {
			d.emit(TerraformAttributeChange{
				Path:   path,
				Action: TerraformAttributeUnchanged,
				Value:  formatTerraformAttr(after),
			})
			return
		}
		// Masked values or scrubbed map keys look identical after redaction
		// whether or not the underlying secret rotated. Recurse into containers
		// with unmasked paths to isolate redacted leaves without claiming
		// masked entries are unchanged.
		if !pathRedacted && canRecurse &&
			d.recurseContainers(path, before, after) {
			return
		}
		d.emit(TerraformAttributeChange{
			Path:   path,
			Action: TerraformAttributeRedacted,
			Value:  formatTerraformAttr(after),
		})
		return
	}
	if canRecurse && d.recurseContainers(path, before, after) {
		return
	}
	d.emit(TerraformAttributeChange{
		Path:   path,
		Action: TerraformAttributeUpdate,
		Before: formatTerraformAttr(before),
		After:  formatTerraformAttr(after),
	})
}

func (d *terraformDiffer) recurseContainers(
	path string,
	before, after any,
) bool {
	if bMap, ok := before.(map[string]any); ok {
		if aMap, ok := after.(map[string]any); ok {
			d.diffMaps(path, bMap, aMap)
			return true
		}
	}
	if bSlice, ok := before.([]any); ok {
		if aSlice, ok := after.([]any); ok &&
			canRecurseObjectSlices(bSlice, aSlice) {
			d.diffObjectSlices(path, bSlice, aSlice)
			return true
		}
	}
	return false
}

func containsTerraformRedacted(value any) bool {
	switch data := value.(type) {
	case string:
		return strings.Contains(data, terraformRedacted)
	case map[string]any:
		for key, item := range data {
			if strings.Contains(key, terraformRedacted) ||
				containsTerraformRedacted(item) {
				return true
			}
		}
	case []any:
		for _, item := range data {
			if containsTerraformRedacted(item) {
				return true
			}
		}
	}
	return false
}

// Terraform SDK v2 encodes nested blocks (such as root_block_device or spec)
// as JSON arrays of objects. Recurse when lengths match and at least one pair
// of elements are objects so unchanged block fields stay collapsed.
func canRecurseObjectSlices(before, after []any) bool {
	if len(before) == 0 || len(before) != len(after) {
		return false
	}
	for i := range before {
		_, bMap := before[i].(map[string]any)
		_, aMap := after[i].(map[string]any)
		if bMap && aMap {
			return true
		}
	}
	return false
}

func (d *terraformDiffer) diffObjectSlices(
	prefix string,
	before, after []any,
) {
	for i := range before {
		if d.overflow {
			return
		}
		elemPath := fmt.Sprintf("%s[%d]", prefix, i)
		d.diffPair(elemPath, before[i], after[i])
	}
}

func terraformAttributeSize(attr TerraformAttributeChange) int {
	return len(attr.Path) + len(attr.Before) + len(attr.After) + len(attr.Value)
}

func terraformAttributesSize(attrs []TerraformAttributeChange) int {
	var total int
	for _, attr := range attrs {
		total += terraformAttributeSize(attr)
	}
	return total
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func joinTerraformAttrPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	if isSimpleAttrKey(key) {
		return prefix + "." + key
	}
	return prefix + "[" + strconv.Quote(key) + "]"
}

func isSimpleAttrKey(key string) bool {
	if key == "" {
		return false
	}
	for i := range len(key) {
		c := key[i]
		isValid := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '-'
		if !isValid {
			return false
		}
	}
	return true
}

func formatTerraformAttr(v any) string {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return terraformOmitted
	}
	return string(raw)
}
