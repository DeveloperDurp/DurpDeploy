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
	MaxTotalBytes = 8 << 20
	maxManifest   = 256 << 10
	maxFiles      = 128
)

type manifest struct {
	Version int          `json:"version"`
	Steps   []sourceStep `json:"steps"`
}

type sourceAnsible struct {
	stepdefinition.Ansible
	ProjectDir   string          `json:"project_dir,omitempty"`
	PlaybookPath json.RawMessage `json:"playbook_path,omitempty"`
	Files        json.RawMessage `json:"files,omitempty"`
}

type sourceStep struct {
	stepdefinition.Definition
	Script  string         `json:"script,omitempty"`
	Ansible *sourceAnsible `json:"ansible,omitempty"`
}

type bundleReader func(dir string) (map[string]string, error)

func readSteps(
	read func(string, int) (string, error),
) ([]stepdefinition.Definition, error) {
	return readStepsWithBundle(read, nil)
}

func readStepsWithBundle(
	read func(string, int) (string, error),
	readBundle bundleReader,
) ([]stepdefinition.Definition, error) {
	return newContentFiles(read, readBundle).readSteps()
}

func newContentFiles(
	read func(string, int) (string, error),
	readBundle bundleReader,
) *contentFiles {
	return &contentFiles{
		readFile:    read,
		readBundle:  readBundle,
		cache:       make(map[string]string),
		bundleCache: make(map[string]map[string]string),
	}
}

func (files *contentFiles) readSteps() ([]stepdefinition.Definition, error) {
	data, err := files.readFile("steps.yaml", maxManifest)
	if err != nil {
		return nil, err
	}
	input, err := decodeManifest(data)
	if err != nil {
		return nil, fmt.Errorf("steps.yaml: %w", err)
	}
	return files.resolveSteps(input.Steps, "steps.yaml")
}

func (files *contentFiles) resolveSteps(
	input []sourceStep, label string,
) ([]stepdefinition.Definition, error) {
	steps := make([]stepdefinition.Definition, len(input))
	for i, step := range input {
		if err := step.resolve(files); err != nil {
			return nil, fmt.Errorf("%s: steps[%d]: %w", label, i, err)
		}
		steps[i] = step.Definition
	}
	return steps, nil
}

func decodeManifest(data string) (manifest, error) {
	var input manifest
	if err := decodeYAML(data, &input); err != nil {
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

func decodeYAML(data string, input any) error {
	decoder := yaml.NewDecoder(strings.NewReader(data))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		return err
	}
	if decoder.Decode(new(yaml.Node)) != io.EOF {
		return errors.New("expected one YAML document")
	}
	if err := checkYAML(&document, 0); err != nil {
		return err
	}
	var plain map[string]any
	if err := document.Decode(&plain); err != nil {
		return err
	}
	body, err := json.Marshal(plain)
	if err != nil {
		return err
	}
	strict := json.NewDecoder(bytes.NewReader(body))
	strict.DisallowUnknownFields()
	return strict.Decode(input)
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
	readFile    func(string, int) (string, error)
	readBundle  bundleReader
	cache       map[string]string
	bundleCache map[string]map[string]string
	bytes       int
	bundleBytes int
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

func (files *contentFiles) readAnsibleProject(
	dir, playbookPath string,
) (string, map[string]string, error) {
	if !validPath(dir) || len(dir) > 1024 {
		return "", nil, fmt.Errorf(
			"ansible.project_dir: %q must be a relative repository path",
			dir,
		)
	}
	if !validPath(playbookPath) || len(playbookPath) > 1024 {
		return "", nil, fmt.Errorf(
			"ansible.playbook: %q must be a relative path inside project_dir",
			playbookPath,
		)
	}
	if files.readBundle == nil {
		return "", nil, errors.New(
			"ansible.project_dir is unavailable in this reader",
		)
	}
	entries, cached := files.bundleCache[dir]
	if !cached {
		var err error
		entries, err = files.readBundle(dir)
		if err != nil {
			return "", nil, fmt.Errorf("ansible.project_dir: %w", err)
		}
		files.bundleCache[dir] = entries
	}
	playbook, found := entries[playbookPath]
	if !found {
		return "", nil, fmt.Errorf(
			"ansible.playbook: cannot find %q inside project_dir %q",
			playbookPath,
			dir,
		)
	}
	if len(playbook) == 0 || len(playbook) > MaxFileBytes {
		return "", nil, fmt.Errorf(
			"ansible.playbook: %q must contain 1 to %d bytes of UTF-8 text",
			playbookPath,
			MaxFileBytes,
		)
	}
	stepTotal := len(playbook)
	var supporting map[string]string
	if len(entries) > 1 {
		supporting = make(map[string]string, len(entries)-1)
		for relPath, content := range entries {
			if relPath == playbookPath {
				continue
			}
			stepTotal += len(content)
			if stepTotal > stepdefinition.MaxAnsibleBundleTotalBytes {
				return "", nil, fmt.Errorf(
					"ansible.project_dir: bundled content exceeds %d bytes",
					stepdefinition.MaxAnsibleBundleTotalBytes,
				)
			}
			supporting[relPath] = content
		}
	}
	files.bundleBytes += stepTotal
	if files.bundleBytes > stepdefinition.MaxAnsibleBundleCombinedBytes {
		return "", nil, fmt.Errorf(
			"ansible.project_dir: combined Ansible bundle content exceeds %d bytes",
			stepdefinition.MaxAnsibleBundleCombinedBytes,
		)
	}
	return playbook, supporting, nil
}

func (step *sourceStep) resolve(files *contentFiles) error {
	if step.SortOrder != 0 || step.ScriptBody != "" {
		return errors.New("use manifest order and script paths")
	}
	if step.StepKind() != stepdefinition.AnsibleKind {
		if step.Ansible != nil {
			step.Definition.Ansible = &step.Ansible.Ansible
		}
		content, err := files.read("script", step.Script)
		step.ScriptBody = content
		return err
	}
	if step.Script != "" || step.Ansible == nil {
		return errors.New("kind ansible requires ansible and no script path")
	}
	if len(step.Ansible.PlaybookPath) > 0 || len(step.Ansible.Files) > 0 {
		return errors.New(
			"use ansible.project_dir and ansible.playbook paths in the manifest",
		)
	}
	resolved := step.Ansible.Ansible
	if step.Ansible.ProjectDir != "" {
		playbookPath := resolved.Playbook
		playbook, bundle, err := files.readAnsibleProject(
			step.Ansible.ProjectDir,
			playbookPath,
		)
		if err != nil {
			return err
		}
		resolved.Playbook = playbook
		resolved.PlaybookPath = playbookPath
		resolved.Files = bundle
	} else {
		content, err := files.read("ansible.playbook", resolved.Playbook)
		if err != nil {
			return err
		}
		resolved.Playbook = content
	}
	for _, field := range []struct {
		name  string
		value *string
	}{
		{"ansible.inventory", &resolved.Inventory},
		{"ansible.known_hosts", &resolved.KnownHosts},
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
	step.Definition.Ansible = &resolved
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

func checkBundleText(name string, data []byte, limit int) (string, error) {
	if len(data) > limit || !utf8.Valid(data) || bytes.ContainsRune(data, 0) {
		return "", fmt.Errorf(
			"%q must contain valid UTF-8 text without NUL bytes up to %d bytes",
			name, limit,
		)
	}
	return string(data), nil
}
