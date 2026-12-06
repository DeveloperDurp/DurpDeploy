package argocd

import (
	"reflect"
	"slices"
)

func componentDriftYAML(
	live, desired map[string]any, item componentManagedResource,
) (string, string, error) {
	normalized, err := componentManifestObject(item.NormalizedLive)
	if err != nil || len(normalized) == 0 {
		return "", "", ErrUnavailable
	}
	predicted, err := componentManifestObject(item.PredictedLive)
	if err != nil || len(predicted) == 0 {
		return "", "", ErrUnavailable
	}
	left, right := componentDriftMap(live, desired, normalized, predicted)
	before, err := componentYAML(left)
	if err != nil {
		return "", "", err
	}
	after, err := componentYAML(right)
	return before, after, err
}

// The normalized pair selects changed paths only. Display values always come
// from the already-redacted documents, which retain the context for masking.
func componentDriftMap(
	live, desired, normalized, predicted map[string]any,
) (map[string]any, map[string]any) {
	left, right := map[string]any{}, map[string]any{}
	keys := make(map[string]struct{}, len(live)+len(desired))
	for key := range live {
		keys[key] = struct{}{}
	}
	for key := range desired {
		keys[key] = struct{}{}
	}
	for key := range keys {
		before, beforeExists := normalized[key]
		after, afterExists := predicted[key]
		if beforeExists == afterExists && reflect.DeepEqual(before, after) {
			continue
		}
		current, currentExists := live[key]
		target, targetExists := desired[key]
		if narrowedLeft, narrowedRight, ok := componentDriftBranch(
			key, live, desired, normalized, predicted,
		); ok {
			if narrowedLeft != nil ||
				(currentExists && current == nil && narrowedRight != nil) {
				left[key] = narrowedLeft
			}
			if narrowedRight != nil ||
				(targetExists && target == nil && narrowedLeft != nil) {
				right[key] = narrowedRight
			}
			continue
		}
		if currentExists {
			left[key] = current
		}
		if targetExists {
			right[key] = target
		}
	}
	return left, right
}

func componentDriftBranch(
	key string, live, desired, normalized, predicted map[string]any,
) (left, right any, narrowed bool) {
	old, next := normalized[key], predicted[key]
	running, wanted := live[key], desired[key]
	before, beforeMap := old.(map[string]any)
	after, afterMap := next.(map[string]any)
	current, currentMap := running.(map[string]any)
	target, targetMap := wanted.(map[string]any)
	if (beforeMap || afterMap) && (beforeMap || old == nil) &&
		(afterMap || next == nil) &&
		(currentMap || running == nil) && (targetMap || wanted == nil) {
		l, r := componentDriftMap(current, target, before, after)
		if len(l) != 0 ||
			(currentMap && len(current) == 0 && (!afterMap || len(r) != 0)) {
			left = l
		}
		if len(r) != 0 ||
			(targetMap && len(target) == 0 && (!beforeMap || len(l) != 0)) {
			right = r
		}
		return left, right, true
	}
	beforeList, beforeOK := old.([]any)
	afterList, afterOK := next.([]any)
	currentList, currentOK := running.([]any)
	targetList, targetOK := wanted.([]any)
	if beforeOK && afterOK && currentOK && targetOK {
		return componentDriftList(
			currentList,
			targetList,
			beforeList,
			afterList,
		)
	}
	return nil, nil, false
}

// Align named list entries, including additions and removals. Show other
// changed lists as a unit when their entries cannot be matched reliably.
func componentDriftList(
	live, desired, normalized, predicted []any,
) (left, right any, narrowed bool) {
	current, currentOrder, currentOK := componentDriftItems(live, normalized)
	target, targetOrder, targetOK := componentDriftItems(desired, predicted)
	if !currentOK || !targetOK {
		return nil, nil, false
	}
	currentShared := slices.DeleteFunc(
		slices.Clone(currentOrder),
		func(name string) bool {
			_, ok := target[name]
			return !ok
		},
	)
	targetShared := slices.DeleteFunc(
		slices.Clone(targetOrder),
		func(name string) bool {
			_, ok := current[name]
			return !ok
		},
	)
	reordered := !slices.Equal(currentShared, targetShared)
	var leftItems, rightItems []any
	changedTarget := map[string]map[string]any{}
	for _, name := range currentOrder {
		before := current[name]
		after, ok := target[name]
		if !ok {
			leftItems = append(leftItems, before.display)
			continue
		}
		l, r := componentDriftMap(
			before.display,
			after.display,
			before.hint,
			after.hint,
		)
		if len(l) != 0 || len(r) != 0 || reordered {
			l["name"], r["name"] = name, name
			leftItems = append(leftItems, l)
			changedTarget[name] = r
		}
	}
	for _, name := range targetOrder {
		if _, ok := current[name]; !ok {
			rightItems = append(rightItems, target[name].display)
		} else if item, ok := changedTarget[name]; ok {
			rightItems = append(rightItems, item)
		}
	}
	if len(leftItems) != 0 {
		left = leftItems
	} else if len(live) == 0 && len(rightItems) != 0 {
		left = live
	}
	if len(rightItems) != 0 {
		right = rightItems
	} else if len(desired) == 0 && len(leftItems) != 0 {
		right = desired
	}
	return left, right, true
}

type componentDriftItem struct {
	display map[string]any
	hint    map[string]any
}

func componentDriftItems(
	display, hint []any,
) (map[string]componentDriftItem, []string, bool) {
	if len(display) != len(hint) {
		return nil, nil, false
	}
	items := make(map[string]componentDriftItem, len(display))
	order := make([]string, 0, len(display))
	for i, value := range display {
		item, _ := value.(map[string]any)
		hintItem, _ := hint[i].(map[string]any)
		name, _ := item["name"].(string)
		if _, seen := items[name]; name == "" || seen ||
			hintItem["name"] != name {
			return nil, nil, false
		}
		items[name] = componentDriftItem{display: item, hint: hintItem}
		order = append(order, name)
	}
	return items, order, true
}
