package argocd

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"durpdeploy/internal/containerenv"

	"go.yaml.in/yaml/v3"
)

const MaxHelmValueMappings = 64

var ErrHelmValueMapping = errors.New("invalid Helm values path")

// HelmValueVariablePath distinguishes path names from placeholder identifiers.
// A leading dot addresses a root key whose name is also an identifier.
func HelmValueVariablePath(name string) string {
	if len(name) > 255 || !strings.ContainsAny(name, `.[\]`) {
		return ""
	}
	path := strings.TrimPrefix(name, ".")
	if parseHelmValuePath(path) == nil {
		return ""
	}
	return path
}

type HelmValueMapping struct {
	Path     string
	Variable string
}

type helmValueStep struct {
	key   string
	index int
}

var (
	helmPathField = regexp.MustCompile(
		`^(?:[^.\[\]\\\s\x00-\x1f\x7f]|\\[.\[\]\\])+`,
	)
	helmPathIndex = regexp.MustCompile(`^\[(0|[1-9][0-9]{0,5})\]`)
	helmPathKeys  = strings.NewReplacer(
		`\.`,
		".",
		`\[`,
		"[",
		`\]`,
		"]",
		`\\`,
		`\`,
	)
)

func parseHelmValuePath(path string) []helmValueStep {
	if len(path) == 0 || len(path) > 255 || !utf8.ValidString(path) {
		return nil
	}
	var steps []helmValueStep
	for {
		field := helmPathField.FindString(path)
		if field == "" {
			return nil
		}
		steps = append(
			steps,
			helmValueStep{key: helmPathKeys.Replace(field), index: -1},
		)
		path = path[len(field):]
		for strings.HasPrefix(path, "[") {
			brackets := helmPathIndex.FindString(path)
			if brackets == "" {
				return nil
			}
			index, _ := strconv.Atoi(brackets[1 : len(brackets)-1])
			steps = append(steps, helmValueStep{index: index})
			path = path[len(brackets):]
		}
		if path == "" {
			return steps
		}
		if !strings.HasPrefix(path, ".") {
			return nil
		}
		path = path[1:]
	}
}

func ValidateHelmValueMappings(mappings []HelmValueMapping) error {
	if len(mappings) > MaxHelmValueMappings {
		return fmt.Errorf("%w: use up to %d mappings",
			ErrHelmValueMapping, MaxHelmValueMappings)
	}
	paths := make(map[string]bool, len(mappings))
	for index, mapping := range mappings {
		if parseHelmValuePath(mapping.Path) == nil {
			return fmt.Errorf(
				"%w: row %d needs a values path such as image.tag",
				ErrHelmValueMapping,
				index+1,
			)
		}
		if containerenv.ValidateName(mapping.Variable, false) != nil &&
			HelmValueVariablePath(mapping.Variable) == "" {
			return fmt.Errorf("%w: row %d needs a DurpDeploy variable name",
				ErrHelmValueMapping, index+1)
		}
		if paths[mapping.Path] {
			return fmt.Errorf("%w: path %q is listed twice",
				ErrHelmValueMapping, mapping.Path)
		}
		paths[mapping.Path] = true
	}
	return nil
}

func helmValueAtPath(node *yaml.Node, path string) *yaml.Node {
	steps := parseHelmValuePath(path)
	if steps == nil {
		return nil
	}
	for _, step := range steps {
		if node.Anchor != "" {
			return nil
		}
		if step.index >= 0 {
			if node.Kind != yaml.SequenceNode ||
				step.index >= len(node.Content) {
				return nil
			}
			node = node.Content[step.index]
			continue
		}
		node = helmMappingChild(node, step.key)
		if node == nil {
			return nil
		}
	}
	if node.Anchor != "" {
		return nil
	}
	return node
}

func helmMappingChild(node *yaml.Node, key string) *yaml.Node {
	if node.Kind == yaml.MappingNode {
		for index := 0; index < len(node.Content); index += 2 {
			field := node.Content[index]
			if field.Tag != "!!merge" && field.Value == key {
				return node.Content[index+1]
			}
		}
	}
	return nil
}

func applyHelmValueMappings(
	root *yaml.Node, mappings []HelmValueMapping, variables map[string]string,
	remaining *int,
) (map[*yaml.Node]bool, error) {
	replaced := make(map[*yaml.Node]bool, len(mappings))
	for _, mapping := range mappings {
		node := helmValueAtPath(root, mapping.Path)
		if node == nil || node.Kind != yaml.ScalarNode {
			return nil, invalidManifest(fmt.Sprintf(
				"Helm values.yaml path %q must point to a scalar defined directly",
				mapping.Path,
			))
		}
		value, ok := variables[mapping.Variable]
		if !ok {
			return nil, invalidManifest(fmt.Sprintf(
				"Helm values.yaml path %q requires a non-secret variable named %s",
				mapping.Path,
				mapping.Variable,
			))
		}
		*remaining -= len(value)
		if *remaining < 0 {
			return nil, invalidManifest(
				"expanded Helm values exceed the package limits",
			)
		}
		if !setHelmPathScalar(node, value) {
			return nil, invalidManifest(fmt.Sprintf(
				"Helm variable %s must match the scalar type at %q",
				mapping.Variable, mapping.Path))
		}
		replaced[node] = true
	}
	return replaced, nil
}

func setHelmPathScalar(node *yaml.Node, value string) bool {
	tag := helmScalarTag(value)
	targetTag := helmChartScalarTag(node)
	switch targetTag {
	case "!!str":
		match := helmVariablePattern.FindStringIndex(node.Value)
		if node.Style != 0 || match == nil || match[0] != 0 ||
			match[1] != len(node.Value) {
			tag = "!!str"
		}
	case "!!null":
		// The chart has not assigned a type.
	case "!!float":
		if tag != "!!float" && tag != "!!int" {
			return false
		}
		tag = "!!float"
	case "!!int", "!!bool":
		if targetTag != tag {
			return false
		}
	default:
		return false
	}
	node.Value, node.Tag, node.Style = value, tag, 0
	if tag == "!!str" {
		node.Style = yaml.DoubleQuotedStyle
	}
	return true
}

// Helm's YAML-to-JSON reader keeps YAML 1.1 booleans and converts timestamps
// to strings. Match the type Helm sees while preserving quoted chart values.
func helmChartScalarTag(node *yaml.Node) string {
	if node.Tag == "!!timestamp" {
		return "!!str"
	}
	if node.Tag == "!!str" && node.Style == 0 {
		switch node.Value {
		case "y", "Y", "yes", "Yes", "YES", "on", "On", "ON",
			"n", "N", "no", "No", "NO", "off", "Off", "OFF":
			return "!!bool"
		}
	}
	return node.Tag
}
