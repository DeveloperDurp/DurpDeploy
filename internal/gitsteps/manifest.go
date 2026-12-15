package gitsteps

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"unicode/utf8"

	"durpdeploy/internal/stepdefinition"

	"go.yaml.in/yaml/v3"
)

const (
	DefaultFolder = ".durpdeploy"
	MaxSteps      = 64
	MaxFileBytes  = 256 << 10
	MaxTotalBytes = 512 << 10
	maxManifest   = 64 << 10
	maxFiles      = 128
)

type manifest struct {
	Version int          `json:"version"`
	Steps   []sourceStep `json:"steps"`
}

type sourceStep struct {
	stepdefinition.Definition
	Script string `json:"script,omitempty"`
}

func readSteps(
	read func(string, int) (string, error),
) ([]stepdefinition.Definition, error) {
	data, err := read("steps.yaml", maxManifest)
	if err != nil {
		return nil, err
	}
	input, err := decodeManifest(data)
	if err != nil {
		return nil, fmt.Errorf("steps.yaml: %w", err)
	}
	files := contentFiles{readFile: read, cache: make(map[string]string)}
	steps := make([]stepdefinition.Definition, len(input.Steps))
	for i, step := range input.Steps {
		if err := step.resolve(&files); err != nil {
			return nil, fmt.Errorf("steps.yaml: steps[%d]: %w", i, err)
		}
		steps[i] = step.Definition
	}
	return steps, nil
}

func decodeManifest(data string) (manifest, error) {
	var input manifest
	decoder := yaml.NewDecoder(strings.NewReader(data))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		return input, err
	}
	if decoder.Decode(new(yaml.Node)) != io.EOF {
		return input, errors.New("expected one YAML document")
	}
	if err := checkYAML(&document, 0); err != nil {
		return input, err
	}
	var plain map[string]any
	if err := document.Decode(&plain); err != nil {
		return input, err
	}
	body, err := json.Marshal(plain)
	if err != nil {
		return input, err
	}
	strict := json.NewDecoder(bytes.NewReader(body))
	strict.DisallowUnknownFields()
	if err := strict.Decode(&input); err != nil {
		return input, err
	}
	if input.Version != 1 || input.Steps == nil || len(input.Steps) > MaxSteps {
		return input, fmt.Errorf(
			"require version 1 and 0 to %d steps",
			MaxSteps,
		)
	}
	return input, nil
}

func checkYAML(node *yaml.Node, depth int) error {
	if depth > 16 || node.Kind == yaml.AliasNode || node.Anchor != "" ||
		node.Style&yaml.TaggedStyle != 0 {
		return fmt.Errorf("unsupported YAML at line %d", node.Line)
	}
	for i, child := range node.Content {
		if node.Kind == yaml.MappingNode && i%2 == 0 && child.Tag != "!!str" {
			return fmt.Errorf("expected a string key at line %d", child.Line)
		}
		if err := checkYAML(child, depth+1); err != nil {
			return err
		}
	}
	return nil
}

type contentFiles struct {
	readFile func(string, int) (string, error)
	cache    map[string]string
	bytes    int
}

func (files *contentFiles) read(field, name string) (string, error) {
	content, cached := files.cache[name]
	if !cached {
		if len(files.cache) >= maxFiles {
			return "", fmt.Errorf("%s: too many referenced files", field)
		}
		var err error
		content, err = files.readFile(name, MaxFileBytes)
		if err != nil {
			return "", fmt.Errorf("%s: %w", field, err)
		}
		files.cache[name] = content
	}
	files.bytes += len(content)
	if files.bytes > MaxTotalBytes {
		return "", fmt.Errorf("%s: referenced content exceeds %d bytes",
			field, MaxTotalBytes)
	}
	return content, nil
}

func (step *sourceStep) resolve(files *contentFiles) error {
	if step.SortOrder != 0 || step.ScriptBody != "" {
		return errors.New("use manifest order and script paths")
	}
	if step.StepKind() != stepdefinition.AnsibleKind {
		content, err := files.read("script", step.Script)
		step.ScriptBody = content
		return err
	}
	if step.Script != "" || step.Ansible == nil {
		return errors.New("kind ansible requires ansible and no script path")
	}
	for _, field := range []struct {
		name  string
		value *string
	}{
		{"ansible.playbook", &step.Ansible.Playbook},
		{"ansible.inventory", &step.Ansible.Inventory},
		{"ansible.known_hosts", &step.Ansible.KnownHosts},
	} {
		if field.name == "ansible.known_hosts" && *field.value == "" {
			continue
		}
		content, err := files.read(field.name, *field.value)
		if err != nil {
			return err
		}
		*field.value = content
	}
	return nil
}

func ValidPath(name string) bool {
	return validPath(name)
}

func validPath(name string) bool {
	return fs.ValidPath(name) && name != "." &&
		!strings.ContainsAny(name, "\\:")
}

func checkText(name string, data []byte, limit int) (string, error) {
	if len(data) == 0 || len(data) > limit || !utf8.Valid(data) ||
		bytes.ContainsRune(data, 0) {
		return "", fmt.Errorf("%q must contain 1 to %d bytes of UTF-8 text",
			name, limit)
	}
	return string(data), nil
}
