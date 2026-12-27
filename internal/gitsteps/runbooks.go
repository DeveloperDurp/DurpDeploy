package gitsteps

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"durpdeploy/internal/stepdefinition"

	"go.yaml.in/yaml/v3"
)

const RunbooksManifest = "runbooks/runbooks.yaml"

type Runbook struct {
	Name              string                      `json:"name"`
	Description       string                      `json:"description,omitempty"`
	Steps             []stepdefinition.Definition `json:"steps"`
	Schedules         []RunbookSchedule           `json:"schedules,omitempty"`
	ArtifactReleaseID int64                       `json:"artifact_release_id,omitempty"`
	KeepArtifactPin   bool                        `json:"keep_artifact_pin,omitempty"`
}

type RunbookSchedule struct {
	Name        string `json:"name"`
	Environment string `json:"environment"`
	Cron        string `json:"cron"`
	Version     string `json:"version"`
	Enabled     bool   `json:"enabled"`
}

type runbookManifest[T any] struct {
	Version  int `json:"version"`
	Runbooks []T `json:"runbooks"`
}

type sourceRunbook struct {
	Runbook
	Steps     []sourceStep `json:"steps"`
	Schedules []struct {
		RunbookSchedule
		Version json.RawMessage `json:"version"`
	} `json:"schedules"`
}

type exportRunbook struct {
	Runbook
	Steps []exportStep `json:"steps"`
}

// A pinned version can be a YAML number or a quoted decimal.
func scheduleVersion(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == `"latest"` {
		return "latest", nil
	}
	version := strings.Trim(string(raw), `"`)
	n, err := strconv.ParseInt(version, 10, 64)
	if err != nil || n < 1 || strconv.FormatInt(n, 10) != version {
		return "", errors.New("expected latest or a positive version number")
	}
	return version, nil
}

func runbookFolder(folder string) string {
	if folder == "" {
		folder = DefaultFolder
	}
	return path.Join(folder, "runbooks")
}

// ReadRunbooks resolves all single-file references under the runbooks
// directory. Ansible project_dir remains relative to the repository root.
func ReadRunbooks(
	reader *CommitReader, folder string, denyPaths ...string,
) ([]Runbook, error) {
	return reader.contentFiles(runbookFolder(folder), denyPaths).readRunbooks()
}

func (files *contentFiles) readRunbooks() ([]Runbook, error) {
	data, err := files.readFile("runbooks.yaml", maxManifest)
	if err != nil {
		return nil, err
	}
	var input runbookManifest[sourceRunbook]
	if err := decodeYAML(data, &input); err != nil {
		// YAML errors can contain fragments of untrusted file contents.
		return nil, errors.New("runbooks.yaml: invalid YAML, field or value")
	}
	if input.Version != 1 || input.Runbooks == nil {
		return nil, errors.New(
			"runbooks.yaml: require version 1 and an explicit runbooks list",
		)
	}
	books := make([]Runbook, len(input.Runbooks))
	seen := make(map[string]bool)
	total := 0
	for i, entry := range input.Runbooks {
		book := entry.Runbook
		if !validRunbookName(book.Name) || seen[book.Name] {
			return nil, fmt.Errorf("runbooks[%d]: a unique name is required", i)
		}
		seen[book.Name] = true
		if book.ArtifactReleaseID < 0 ||
			book.KeepArtifactPin && book.ArtifactReleaseID != 0 {
			return nil, fmt.Errorf(
				"runbooks[%d]: invalid artifact selection",
				i,
			)
		}
		total += len(entry.Steps)
		if len(entry.Steps) == 0 || total > MaxSteps {
			return nil, fmt.Errorf(
				"runbooks.yaml: require steps for each runbook and at most %d steps total",
				MaxSteps,
			)
		}
		book.Schedules, err = entry.resolveSchedules(i)
		if err != nil {
			return nil, err
		}
		book.Steps, err = files.resolveSteps(
			entry.Steps,
			fmt.Sprintf("runbooks[%d]", i),
		)
		if err != nil {
			return nil, err
		}
		books[i] = book
	}
	return books, nil
}

func (entry sourceRunbook) resolveSchedules(i int) ([]RunbookSchedule, error) {
	var schedules []RunbookSchedule
	names := make(map[string]bool)
	for j, schedule := range entry.Schedules {
		s := schedule.RunbookSchedule
		version, err := scheduleVersion(schedule.Version)
		if err != nil {
			return nil, err
		}
		if !validRunbookName(s.Name) || names[s.Name] ||
			strings.TrimSpace(s.Environment) == "" ||
			strings.TrimSpace(s.Cron) == "" {
			return nil, fmt.Errorf(
				"runbooks[%d].schedules[%d]: require a unique name, environment and cron",
				i,
				j,
			)
		}
		names[s.Name] = true
		s.Version = version
		schedules = append(schedules, s)
	}
	return schedules, nil
}

func validRunbookName(name string) bool {
	return name != "" && strings.TrimSpace(name) == name &&
		!hasControlChar(name)
}

// ExportRunbooks returns repository-relative paths for both ZIP and Git push.
func ExportRunbooks(folder string, books []Runbook) (map[string][]byte, error) {
	if folder != "" && folder != "." && !validPath(folder) {
		return nil, errors.New("invalid manifest folder")
	}
	dir := runbookFolder(folder)
	files := newExportFiles()
	doc := runbookManifest[exportRunbook]{
		Version:  1,
		Runbooks: make([]exportRunbook, len(books)),
	}
	for i, book := range books {
		entries, err := files.addSteps(
			dir,
			fmt.Sprintf("%03d/", i+1),
			book.Steps,
		)
		if err != nil {
			return nil, err
		}
		doc.Runbooks[i] = exportRunbook{
			Runbook: book,
			Steps:   entries,
		}
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	var document struct {
		Version  int `yaml:"version"`
		Runbooks []struct {
			Fields map[string]any   `yaml:",inline"`
			Steps  []map[string]any `yaml:"steps"`
		} `yaml:"runbooks"`
	}
	if err := yaml.Unmarshal(raw, &document); err != nil {
		return nil, err
	}
	for _, book := range document.Runbooks {
		for _, step := range book.Steps {
			omitEmptyFields(step)
		}
	}
	body, err := yaml.Marshal(document)
	if err != nil {
		return nil, err
	}
	if len(body) > maxManifest {
		body = raw
	}
	files.byPath["runbooks.yaml"] = string(body)
	if _, err := files.contentFiles(dir).readRunbooks(); err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(files.byPath))
	for name, content := range files.byPath {
		if !validPath(name) {
			return nil, errors.New("invalid runbook file path")
		}
		out[path.Join(dir, name)] = []byte(content)
	}
	return out, nil
}

// RunbookReplaceFolders clears stale files inside generated Ansible bundles.
// Other files under runbooks/ can belong to the repository owner.
func RunbookReplaceFolders(folder string, files map[string][]byte) []string {
	prefix := runbookFolder(folder) + "/"
	dirs := make(map[string]struct{})
	for name := range files {
		rel, ok := strings.CutPrefix(name, prefix)
		if !ok {
			continue
		}
		parts := strings.SplitN(rel, "/", 5)
		if len(parts) == 5 && parts[1] == "steps" && parts[3] == "project" {
			dirs[prefix+strings.Join(parts[:4], "/")] = struct{}{}
		}
	}
	return slices.Sorted(maps.Keys(dirs))
}
