package argocd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/pmezard/go-difflib/difflib"
	"go.yaml.in/yaml/v3"
)

const (
	maxComponentManifestBytes = 256 << 10
	maxComponentManifestNodes = 10000
	maxComponentDiffLines     = 1000
	componentRedactedValue    = "[redacted]"
)

var ErrComparisonPending = errors.New(
	"ArgoCD has no current comparison for this component. Reload after reconciliation",
)

// ComponentManifest contains display YAML and a unified diff of redacted states.
// An empty YAML document denotes an absent state.
type ComponentManifest struct {
	LiveYAML        string `json:"live_yaml"`
	DesiredYAML     string `json:"desired_yaml"`
	Diff            string `json:"diff"`
	DiffUnavailable bool   `json:"diff_unavailable"`
}

type componentManagedResource struct {
	Group          string `json:"group"`
	Kind           string `json:"kind"`
	Namespace      string `json:"namespace"`
	Name           string `json:"name"`
	LiveState      string `json:"liveState"`
	TargetState    string `json:"targetState"`
	NormalizedLive string `json:"normalizedLiveState"`
	PredictedLive  string `json:"predictedLiveState"`
}

// ReadComponentManifestComparison reads the comparison for one resource from
// the linked Application's inventory.
func (c *Client) ReadComponentManifestComparison(
	ctx context.Context, resource Resource,
) (ComponentManifest, error) {
	key := ComponentKey{
		Group: resource.Group, Kind: resource.Kind, Name: resource.Name,
	}
	if c.config.Application == "" || !key.valid() ||
		!validNamespace(resource.Namespace) {
		return ComponentManifest{}, ErrInvalid
	}
	var reply struct {
		Items []componentManagedResource `json:"items"`
	}
	query := url.Values{
		"group": {resource.Group}, "kind": {resource.Kind},
		"namespace": {resource.Namespace}, "name": {resource.Name},
	}
	err := c.request(
		ctx,
		http.MethodGet,
		"managed-resources",
		query,
		nil,
		&reply,
	)
	if err != nil {
		return ComponentManifest{}, err
	}
	var match *componentManagedResource
	for i := range reply.Items {
		item := &reply.Items[i]
		if item.Group != resource.Group || item.Kind != resource.Kind ||
			item.Namespace != resource.Namespace || item.Name != resource.Name {
			continue
		}
		if match != nil {
			return ComponentManifest{}, ErrUnavailable
		}
		match = item
	}
	if match == nil {
		return ComponentManifest{}, ErrComponentMissing
	}
	return projectComponentComparison(ctx, resource, *match)
}

func projectComponentComparison(
	ctx context.Context, resource Resource, item componentManagedResource,
) (ComponentManifest, error) {
	live, err := componentDisplayObject(item.LiveState, resource, true)
	if err != nil {
		return ComponentManifest{}, err
	}
	desired, err := componentDisplayObject(item.TargetState, resource, false)
	if err != nil || (live == nil && desired == nil) {
		return ComponentManifest{}, ErrUnavailable
	}
	liveYAML, err := componentYAML(live)
	if err != nil {
		return ComponentManifest{}, err
	}
	desiredYAML, err := componentYAML(desired)
	if err != nil {
		return ComponentManifest{}, err
	}
	result := ComponentManifest{LiveYAML: liveYAML, DesiredYAML: desiredYAML}
	if err := ctx.Err(); err != nil {
		return ComponentManifest{}, err
	}
	if live != nil && desired != nil {
		if resource.Sync == "Synced" {
			return result, nil
		}
		liveYAML, desiredYAML, err = componentDriftYAML(live, desired, item)
		if err != nil {
			result.DiffUnavailable = true
			return result, nil
		}
	}
	if liveYAML != desiredYAML &&
		(strings.Count(liveYAML, "\n") > maxComponentDiffLines ||
			strings.Count(desiredYAML, "\n") > maxComponentDiffLines) {
		result.DiffUnavailable = true
		return result, nil
	}
	diff, err := componentUnifiedDiff(liveYAML, desiredYAML)
	if err != nil {
		return ComponentManifest{}, err
	}
	result.Diff = diff
	return result, nil
}

func componentDisplayObject(
	raw string, resource Resource, requireNamespace bool,
) (map[string]any, error) {
	object, err := componentManifestObject(raw)
	if err != nil || object == nil {
		return nil, err
	}
	if !componentManifestMatches(object, resource, requireNamespace) {
		return nil, ErrUnavailable
	}
	budget := maxComponentManifestNodes
	_, err = redactComponentManifest(object, 0, &budget)
	return object, err
}

func componentManifestObject(raw string) (map[string]any, error) {
	if len(raw) > maxComponentManifestBytes {
		return nil, ErrUnavailable
	}
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var object map[string]any
	var trailing any
	if decoder.Decode(&object) != nil || decoder.Decode(&trailing) != io.EOF {
		return nil, ErrUnavailable
	}
	return object, nil
}

func componentYAML(object map[string]any) (string, error) {
	if len(object) == 0 {
		return "", nil
	}
	var output strings.Builder
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	encoder.CompactSeqIndent()
	if encoder.Encode(object) != nil || encoder.Close() != nil ||
		output.Len() > maxComponentManifestBytes {
		return "", ErrUnavailable
	}
	return output.String(), nil
}

func componentManifestMatches(
	object map[string]any, resource Resource, requireNamespace bool,
) bool {
	apiVersion, _ := object["apiVersion"].(string)
	group, version, grouped := strings.Cut(apiVersion, "/")
	if !grouped {
		group, version = "", apiVersion
	}
	if group != resource.Group || (grouped && group == "") ||
		componentVersion(version) == "" || object["kind"] != resource.Kind {
		return false
	}
	if group == "" &&
		(resource.Kind == "Secret" || resource.Kind == "ConfigMap") &&
		version != "v1" {
		return false
	}
	metadata, _ := object["metadata"].(map[string]any)
	if metadata["name"] != resource.Name {
		return false
	}
	namespace, exists := metadata["namespace"]
	if !exists {
		return !requireNamespace
	}
	return namespace == resource.Namespace
}

// Mask data values in core Secrets and ConfigMaps, including embedded objects.
// Omit status, metadata annotations, and metadata managed fields. Mask literal
// env values and values associated with recognized credential field names.
func redactComponentManifest(value any, depth int, budget *int) (any, error) {
	*budget--
	if *budget < 0 || depth > 64 {
		return nil, ErrUnavailable
	}
	switch field := value.(type) {
	case map[string]any:
		kind, _ := field["kind"].(string)
		apiVersion, _ := field["apiVersion"].(string)
		if depth == 0 || (kind != "" && apiVersion != "") {
			delete(field, "status")
		}
		if apiVersion != "" && !strings.Contains(apiVersion, "/") &&
			(kind == "Secret" || kind == "ConfigMap") {
			maskComponentData(field)
		}
		if metadata, ok := field["metadata"].(map[string]any); ok {
			delete(metadata, "annotations")
			delete(metadata, "managedFields")
		}
		if env, ok := field["env"].([]any); ok {
			for _, item := range env {
				entry, _ := item.(map[string]any)
				maskComponentField(entry, "value")
			}
		}
		if name, ok := field["name"].(string); ok && componentCredentialKey(name) {
			maskComponentField(field, "value")
			maskComponentField(field, "string")
		}
		if key, ok := field["key"].(string); ok && componentCredentialKey(key) {
			maskComponentField(field, "value")
			maskComponentField(field, "values")
		}
		for key, child := range field {
			if componentCredentialKey(key) {
				field[key] = componentRedactedValue
				continue
			}
			redacted, err := redactComponentManifest(child, depth+1, budget)
			if err != nil {
				return nil, err
			}
			field[key] = redacted
		}
	case []any:
		for i, child := range field {
			redacted, err := redactComponentManifest(child, depth+1, budget)
			if err != nil {
				return nil, err
			}
			field[i] = redacted
		}
	case json.Number:
		// Preserve JSON numbers exactly, including integers beyond float precision.
		number, tag := string(field), "!!int"
		if strings.ContainsAny(number, ".eE") {
			tag = "!!float"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: number}, nil
	}
	return value, nil
}

func maskComponentData(object map[string]any) {
	for _, key := range []string{"data", "binaryData", "stringData"} {
		if data, ok := object[key].(map[string]any); ok {
			for entry := range data {
				if !componentKeyPattern.MatchString(entry) {
					delete(data, entry)
					continue
				}
				data[entry] = componentRedactedValue
			}
		} else {
			maskComponentField(object, key)
		}
	}
}

func maskComponentField(object map[string]any, key string) {
	if _, exists := object[key]; exists {
		object[key] = componentRedactedValue
	}
}

var componentCredentialSeparators = strings.NewReplacer(
	"-", "", "_", "", ".", "", "/", "", " ", "",
)

func componentCredentialKey(key string) bool {
	key = componentCredentialSeparators.Replace(strings.ToLower(key))
	switch key {
	case "automountserviceaccounttoken":
		return false
	case "auth",
		"authorization",
		"proxyauthorization",
		"jwt",
		"cookie",
		"setcookie",
		"connectionstring",
		"databaseurl",
		"clientkeydata",
		"dockerconfigjson",
		"tlskey",
		"accesskeyid",
		"passwordhash",
		"sessionid",
		"secretdata":
		return true
	}
	for _, suffix := range []string{
		"password", "passwd", "passphrase", "token", "secret", "apikey",
		"privatekey", "accesskey", "credential", "credentials", "privatelabel",
	} {
		if strings.HasSuffix(key, suffix) {
			return true
		}
	}
	return false
}

func componentUnifiedDiff(live, desired string) (string, error) {
	if live == desired {
		return "", nil
	}
	liveLines, desiredLines := strings.SplitAfter(live, "\n"),
		strings.SplitAfter(desired, "\n")
	// YAML has a final newline. SplitAfter adds an empty element after it.
	diff, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A: liveLines[:len(liveLines)-1], B: desiredLines[:len(desiredLines)-1],
		FromFile: "live.yaml", ToFile: "desired.yaml", Context: 3,
	})
	if err != nil {
		return "", ErrUnavailable
	}
	return diff, nil
}
