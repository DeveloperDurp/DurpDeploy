package argocd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"durpdeploy/internal/staging"

	"go.yaml.in/yaml/v3"
)

var helmVariablePattern = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`)

func resolveHelmValues(
	data []byte, variables map[string]string,
	mappings []HelmValueMapping,
) ([]byte, error) {
	var document, extra yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	budget := 100000
	if err := decoder.Decode(&document); err != nil ||
		len(
			document.Content,
		) != 1 || document.Content[0].Kind != yaml.MappingNode ||
		!boundedYAMLNode(
			&document,
			0,
			&budget,
			true,
		) || !errors.Is(decoder.Decode(&extra), io.EOF) {
		return nil, invalidManifest(
			"Helm values.yaml must contain one YAML mapping document to use DurpDeploy variables",
		)
	}
	remaining := MaxManifestBytes
	root := document.Content[0]
	replaced, err := applyHelmValueMappings(
		root,
		mappings,
		variables,
		&remaining,
	)
	if err != nil {
		return nil, err
	}
	if err := substituteHelmValues(root, variables, replaced, &remaining); err != nil {
		return nil, err
	}
	var resolved bytes.Buffer
	encoder := yaml.NewEncoder(staging.LimitWriter(&resolved, MaxManifestBytes))
	if encoder.Encode(&document) != nil || encoder.Close() != nil {
		return nil, invalidManifest(
			"expanded Helm values exceed the package limits",
		)
	}
	return resolved.Bytes(), nil
}

func substituteHelmValues(node *yaml.Node, variables map[string]string,
	replaced map[*yaml.Node]bool, remaining *int) error {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
		if replaced[node] {
			return nil
		}
		return substituteHelmScalar(node, variables, remaining)
	}
	for index, child := range node.Content {
		if node.Kind == yaml.MappingNode && index%2 == 0 {
			continue
		}
		if err := substituteHelmValues(child, variables, replaced, remaining); err != nil {
			return err
		}
	}
	return nil
}

func substituteHelmScalar(
	node *yaml.Node, variables map[string]string, remaining *int,
) error {
	input := node.Value
	match := helmVariablePattern.FindStringIndex(input)
	if match == nil {
		return nil
	}
	plainReference := node.Style == 0 && match[0] == 0 && match[1] == len(input)
	var resolved strings.Builder
	for match != nil {
		name := input[match[0]+2 : match[1]-1]
		value, ok := variables[name]
		if !ok {
			return invalidManifest(fmt.Sprintf(
				"Helm values.yaml requires a non-secret variable named %s",
				name,
			))
		}
		*remaining -= match[0] + len(value)
		if *remaining < 0 {
			return invalidManifest(
				"expanded Helm values exceed the package limits",
			)
		}
		resolved.WriteString(input[:match[0]])
		resolved.WriteString(value)
		input = input[match[1]:]
		match = helmVariablePattern.FindStringIndex(input)
	}
	*remaining -= len(input)
	if *remaining < 0 {
		return invalidManifest("expanded Helm values exceed the package limits")
	}
	resolved.WriteString(input)
	node.Value = resolved.String()
	if plainReference {
		node.Tag = helmScalarTag(node.Value)
	}
	if node.Tag == "!!str" && node.Style == 0 {
		node.Style = yaml.DoubleQuotedStyle
	}
	return nil
}

// An unquoted, whole-value reference can provide a JSON scalar. Strings
// always stay scalar YAML nodes, even if the variable contains YAML syntax.
func helmScalarTag(value string) string {
	switch value {
	case "true", "false":
		return "!!bool"
	case "null":
		return "!!null"
	}
	if value != "" && strings.ContainsRune("-0123456789", rune(value[0])) &&
		value == strings.TrimSpace(value) && json.Valid([]byte(value)) {
		if strings.ContainsAny(value, ".eE") {
			return "!!float"
		}
		return "!!int"
	}
	return "!!str"
}
