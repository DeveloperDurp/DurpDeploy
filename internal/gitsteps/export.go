package gitsteps

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"durpdeploy/internal/stepdefinition"

	"go.yaml.in/yaml/v3"
)

type exportStep struct {
	sourceStep
	ScriptBody string `json:"script_body,omitempty"`
	SortOrder  int64  `json:"sort_order,omitempty"`
}

// Export packages prepared steps in the same manifest format the poller reads.
func Export(steps []stepdefinition.Definition) ([]byte, error) {
	files, err := exportFiles(steps)
	if err != nil {
		return nil, err
	}
	return zipGitFiles(files)
}

// ExportFiles returns folder-relative step manifest and script files.
func ExportFiles(
	steps []stepdefinition.Definition,
) (map[string]string, error) {
	return exportFiles(steps)
}

func exportFiles(
	steps []stepdefinition.Definition,
) (map[string]string, error) {
	files := gitExportFiles{
		byPath:    make(map[string]string),
		byContent: make(map[string]string),
	}
	entries := make([]exportStep, 0, len(steps))
	for i, step := range steps {
		entry := exportStep{sourceStep: sourceStep{Definition: step}}
		prefix := fmt.Sprintf("steps/%03d/", i+1)
		if step.StepKind() == stepdefinition.AnsibleKind {
			if step.Ansible == nil {
				return nil, fmt.Errorf(
					"steps[%d]: missing Ansible configuration",
					i,
				)
			}
			config := *step.Ansible
			config.Playbook = files.add(
				prefix+"playbook.yml",
				config.Playbook,
			)
			config.Inventory = files.add(
				prefix+"inventory.yml",
				config.Inventory,
			)
			if config.KnownHosts != "" {
				config.KnownHosts = files.add(
					prefix+"known_hosts",
					config.KnownHosts,
				)
			}
			entry.Ansible = &config
		} else {
			entry.Script = files.add(
				prefix+exportScriptName(step.Interpreter),
				step.ScriptBody,
			)
		}
		entries = append(entries, entry)
	}
	body, err := encodeGitManifest(entries)
	if err != nil {
		return nil, err
	}
	files.byPath["steps.yaml"] = string(body)
	if _, err := readSteps(func(name string, limit int) (string, error) {
		return checkText(name, []byte(files.byPath[name]), limit)
	}); err != nil {
		return nil, err
	}
	return files.byPath, nil
}

func encodeGitManifest(entries []exportStep) ([]byte, error) {
	jsonBody, err := json.Marshal(struct {
		Version int          `json:"version"`
		Steps   []exportStep `json:"steps"`
	}{Version: 1, Steps: entries})
	if err != nil {
		return nil, err
	}
	// Convert the JSON-tagged schema to block YAML for editing in Git.
	var document struct {
		Version int              `yaml:"version" json:"version"`
		Steps   []map[string]any `yaml:"steps" json:"steps"`
	}
	if err := yaml.Unmarshal(jsonBody, &document); err != nil {
		return nil, err
	}
	for _, step := range document.Steps {
		maps.DeleteFunc(step, func(_ string, value any) bool {
			return value == nil || value == "" || value == 0
		})
	}
	body, err := yaml.Marshal(document)
	if err != nil {
		return nil, err
	}
	if len(body) > maxManifest {
		// The import preparation restores these defaults.
		defaults := map[string]string{
			"kind": stepdefinition.Script, "interpreter": "bash",
			"execution_target": "local", "agent_execution_mode": "host",
		}
		for _, step := range document.Steps {
			maps.DeleteFunc(step, func(key string, value any) bool {
				fallback, ok := defaults[key]
				return ok && value == fallback
			})
		}
		// JSON is valid YAML and avoids block indentation on large manifests.
		return json.Marshal(document)
	}
	return body, nil
}

func zipGitFiles(files map[string]string) ([]byte, error) {
	var result bytes.Buffer
	archive := zip.NewWriter(&result)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		entry, err := archive.Create(DefaultFolder + "/" + name)
		if err != nil {
			return nil, err
		}
		if _, err := entry.Write([]byte(files[name])); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return result.Bytes(), nil
}

func exportScriptName(interpreter string) string {
	switch interpreter {
	case "pwsh":
		return "script.ps1"
	case "python3":
		return "script.py"
	default:
		return "script.sh"
	}
}

type gitExportFiles struct {
	byPath    map[string]string
	byContent map[string]string
}

func (files gitExportFiles) add(name, content string) string {
	if existing, ok := files.byContent[content]; ok {
		return existing
	}
	files.byContent[content] = name
	files.byPath[name] = content
	return name
}
