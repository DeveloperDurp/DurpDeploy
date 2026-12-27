package gitsteps

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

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
	files, err := exportFiles(DefaultFolder, steps)
	if err != nil {
		return nil, err
	}
	return zipGitFiles(files)
}

// ExportFiles returns folder-relative step manifest and script files for the
// default manifest folder.
func ExportFiles(
	steps []stepdefinition.Definition,
) (map[string]string, error) {
	return exportFiles(DefaultFolder, steps)
}

// ExportFilesForFolder returns folder-relative step manifest, script, and
// Ansible bundle files for the configured manifest folder.
func ExportFilesForFolder(
	folder string,
	steps []stepdefinition.Definition,
) (map[string]string, error) {
	if folder == "" {
		folder = DefaultFolder
	}
	return exportFiles(folder, steps)
}

func exportFiles(
	folder string,
	steps []stepdefinition.Definition,
) (map[string]string, error) {
	files := newExportFiles()
	entries, err := files.addSteps(folder, "", steps)
	if err != nil {
		return nil, err
	}
	body, err := encodeGitManifest(entries)
	if err != nil {
		return nil, err
	}
	files.byPath["steps.yaml"] = string(body)
	if _, err := files.contentFiles(folder).readSteps(); err != nil {
		return nil, err
	}
	return files.byPath, nil
}

func newExportFiles() gitExportFiles {
	return gitExportFiles{
		byPath:    make(map[string]string),
		byContent: make(map[string]string),
	}
}

func (files gitExportFiles) addSteps(
	folder, dir string, steps []stepdefinition.Definition,
) ([]exportStep, error) {
	entries := make([]exportStep, 0, len(steps))
	for i, step := range steps {
		entry := exportStep{sourceStep: sourceStep{Definition: step}}
		entry.Definition.Ansible = nil
		prefix := fmt.Sprintf("%ssteps/%03d/", dir, i+1)
		if step.StepKind() == stepdefinition.AnsibleKind {
			if step.Ansible == nil {
				return nil, fmt.Errorf(
					"steps[%d]: missing Ansible configuration",
					i,
				)
			}
			entry.Ansible = files.addAnsible(folder, prefix, *step.Ansible)
		} else {
			entry.Script = files.add(
				prefix+exportScriptName(step.Interpreter),
				step.ScriptBody,
			)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func (files gitExportFiles) addAnsible(
	folder, prefix string, ansible stepdefinition.Ansible,
) *sourceAnsible {
	config := sourceAnsible{Ansible: ansible}
	if config.HasProjectBundle() {
		playbookPath := config.EffectivePlaybookPath()
		relDir := prefix + "project"
		repoDir := relDir
		if folder != "." {
			repoDir = path.Join(folder, relDir)
		}
		files.byPath[relDir+"/"+playbookPath] = config.Playbook
		for _, rel := range slices.Sorted(maps.Keys(config.Ansible.Files)) {
			files.byPath[relDir+"/"+rel] = config.Ansible.Files[rel]
		}
		config.ProjectDir = repoDir
		config.Playbook = playbookPath
		config.PlaybookPath = nil
		config.Files = nil
		config.Ansible.PlaybookPath = ""
		config.Ansible.Files = nil
	} else {
		config.Playbook = files.add(
			prefix+"playbook.yml",
			config.Playbook,
		)
	}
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
	return &config
}

func (files gitExportFiles) contentFiles(folder string) *contentFiles {
	return newContentFiles(
		func(name string, limit int) (string, error) {
			return checkText(name, []byte(files.byPath[name]), limit)
		},
		func(dir string) (map[string]string, error) {
			relDir := dir
			if folder != "." {
				var ok bool
				relDir, ok = strings.CutPrefix(dir, folder+"/")
				if !ok {
					return nil, fmt.Errorf("cannot find folder %q", dir)
				}
			}
			prefix := relDir + "/"
			out := make(map[string]string)
			for p, content := range files.byPath {
				if rel, ok := strings.CutPrefix(p, prefix); ok {
					text, err := checkBundleText(
						p,
						[]byte(content),
						MaxFileBytes,
					)
					if err != nil {
						return nil, err
					}
					out[rel] = text
				}
			}
			if len(out) == 0 {
				return nil, fmt.Errorf("cannot find folder %q", dir)
			}
			return out, nil
		},
	)
}

func omitEmptyFields(step map[string]any) {
	maps.DeleteFunc(step, func(_ string, value any) bool {
		return value == nil || value == "" || value == 0
	})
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
		omitEmptyFields(step)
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

// ExportReplaceFolders returns the repository-relative directories that a
// push should clear before staging exported step files. For non-root manifest
// folders this is the folder itself; for root-folder exports it clears each
// generated Ansible bundle directory (steps/NNN/project) without touching
// unrelated repository files.
func ExportReplaceFolders(folder string, files map[string]string) []string {
	if folder == "" {
		folder = DefaultFolder
	}
	if folder != "." {
		return []string{folder}
	}
	dirs := make(map[string]struct{})
	for relPath := range files {
		parts := strings.Split(relPath, "/")
		if len(parts) >= 4 && parts[0] == "steps" && parts[2] == "project" {
			dirs[path.Join(parts[0], parts[1], parts[2])] = struct{}{}
		}
	}
	return slices.Sorted(maps.Keys(dirs))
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
