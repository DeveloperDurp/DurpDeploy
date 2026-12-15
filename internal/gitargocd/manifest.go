package gitargocd

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/gitsteps"

	"go.yaml.in/yaml/v3"
)

const (
	ManifestFile        = "argocd.yaml"
	DefaultWorkloadPath = "workloads"
	MaxManifestBytes    = 64 << 10
	MaxWorkloadFiles    = 256
	MaxWorkloadBytes    = argocd.MaxManifestBytes
	MaxTargets          = 64
)

var (
	// ErrManifestInvalid indicates a schema, syntax, or field violation in
	// argocd.yaml. Messages wrapped with this error contain only safe static
	// categories and line numbers, never raw manifest text.
	ErrManifestInvalid = errors.New("invalid argocd.yaml manifest")
	// ErrWorkloadLayout indicates workload_path overlaps a reserved folder.
	ErrWorkloadLayout = errors.New(
		"workload_path overlaps a reserved repository folder",
	)
	// ErrWorkloadInvalid indicates workload files failed safety or size bounds.
	ErrWorkloadInvalid = errors.New("invalid workload files")

	yamlLinePattern = regexp.MustCompile(`\bline (\d+)\b`)
)

// Manifest is the versioned .durpdeploy/argocd.yaml contract.
// It holds only non-secret ArgoCD workload layout and per-environment
// manifest_path settings; target grants, credentials, and destinations stay
// controlled by DurpDeploy administrators.
type Manifest struct {
	Version      int                     `json:"version"                 yaml:"version"`
	WorkloadPath string                  `json:"workload_path"           yaml:"workload_path"`
	ManifestPath string                  `json:"manifest_path,omitempty" yaml:"manifest_path,omitempty"`
	Targets      map[string]TargetConfig `json:"targets,omitempty"       yaml:"targets,omitempty"`
}

// TargetConfig configures non-secret settings for one already-authorized
// DurpDeploy environment package target.
type TargetConfig struct {
	ManifestPath string `json:"manifest_path" yaml:"manifest_path"`
}

// Snapshot captures the validated argocd.yaml manifest and regular workload
// files read from one pinned Git commit.
type Snapshot struct {
	CommitSHA           string            `json:"commit_sha,omitempty"`
	Manifest            Manifest          `json:"manifest"`
	Files               map[string][]byte `json:"files"`
	ArchiveSHA256       string            `json:"archive_sha256"`
	ArchiveSize         int64             `json:"archive_size"`
	ApprovedTargetPaths map[int64]string  `json:"approved_target_paths,omitempty"`
}

// DecodeManifest parses and validates .durpdeploy/argocd.yaml strictly as data.
func DecodeManifest(data string) (Manifest, error) {
	var input Manifest
	if len(data) == 0 || len(data) > MaxManifestBytes {
		return input, fmt.Errorf(
			"%w: manifest must be 1 to %d bytes",
			ErrManifestInvalid,
			MaxManifestBytes,
		)
	}
	decoder := yaml.NewDecoder(strings.NewReader(data))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		return input, safeYAMLSyntaxError(err)
	}
	if !errors.Is(decoder.Decode(new(yaml.Node)), io.EOF) {
		return input, fmt.Errorf(
			"%w: expected one YAML document",
			ErrManifestInvalid,
		)
	}
	if err := checkYAML(&document, 0); err != nil {
		return input, err
	}
	if err := checkManifestSchema(&document); err != nil {
		return input, err
	}
	var plain map[string]any
	if err := document.Decode(&plain); err != nil {
		return input, fmt.Errorf("%w: invalid field type", ErrManifestInvalid)
	}
	body, err := json.Marshal(plain)
	if err != nil {
		return input, fmt.Errorf("%w: invalid field type", ErrManifestInvalid)
	}
	strict := json.NewDecoder(bytes.NewReader(body))
	strict.DisallowUnknownFields()
	if err := strict.Decode(&input); err != nil {
		return input, fmt.Errorf("%w: invalid field type", ErrManifestInvalid)
	}
	if err := input.NormalizeAndValidate(); err != nil {
		return Manifest{}, err
	}
	return input, nil
}

func safeYAMLSyntaxError(err error) error {
	if m := yamlLinePattern.FindStringSubmatch(err.Error()); len(m) == 2 {
		return fmt.Errorf(
			"%w: YAML syntax error at line %s",
			ErrManifestInvalid,
			m[1],
		)
	}
	return fmt.Errorf("%w: YAML syntax error", ErrManifestInvalid)
}

// NormalizeAndValidate applies defaults and validates every field of Manifest.
func (m *Manifest) NormalizeAndValidate() error {
	if m.Version != 1 {
		return fmt.Errorf("%w: require version 1", ErrManifestInvalid)
	}
	m.WorkloadPath = strings.TrimSpace(m.WorkloadPath)
	if m.WorkloadPath == "" {
		m.WorkloadPath = DefaultWorkloadPath
	}
	if len(m.WorkloadPath) > 1024 || !gitsteps.ValidPath(m.WorkloadPath) {
		return fmt.Errorf(
			"%w: workload_path must be a dedicated relative directory (at most 1024 bytes)",
			ErrManifestInvalid,
		)
	}
	if pathsOverlap(m.WorkloadPath, gitsteps.DefaultFolder) {
		return fmt.Errorf(
			"%w: workload_path must not overlap %s",
			ErrWorkloadLayout,
			gitsteps.DefaultFolder,
		)
	}
	manifestPath, err := argocd.ManifestDirectory(
		strings.TrimSpace(m.ManifestPath),
	)
	if err != nil {
		return fmt.Errorf(
			"%w: manifest_path must be '.' or a relative path",
			ErrManifestInvalid,
		)
	}
	m.ManifestPath = manifestPath
	if len(m.Targets) > MaxTargets {
		return fmt.Errorf(
			"%w: at most %d targets are allowed",
			ErrManifestInvalid,
			MaxTargets,
		)
	}
	if len(m.Targets) == 0 {
		m.Targets = nil
		return nil
	}
	normalized := make(map[string]TargetConfig, len(m.Targets))
	for rawEnv, target := range m.Targets {
		env := strings.TrimSpace(rawEnv)
		if env == "" || len(env) > 128 || rawEnv != env ||
			strings.ContainsFunc(env, func(r rune) bool {
				return r < ' ' || r == 0x7f
			}) {
			return fmt.Errorf(
				"%w: invalid target environment name",
				ErrManifestInvalid,
			)
		}
		dir, err := argocd.ManifestDirectory(
			strings.TrimSpace(target.ManifestPath),
		)
		if err != nil {
			return fmt.Errorf(
				"%w: target manifest_path must be '.' or a relative path",
				ErrManifestInvalid,
			)
		}
		normalized[env] = TargetConfig{ManifestPath: dir}
	}
	m.Targets = normalized
	return nil
}

// ValidateWorkloadLayout ensures workload_path is disjoint from the manifest
// folder, the default .durpdeploy directory, and any additional reserved
// folders (such as a project's Git Steps folder on the same repository).
func (m Manifest) ValidateWorkloadLayout(
	folder string,
	reservedFolders ...string,
) error {
	if folder == "" {
		folder = gitsteps.DefaultFolder
	}
	if pathsOverlap(m.WorkloadPath, gitsteps.DefaultFolder) {
		return fmt.Errorf(
			"%w: workload_path must not overlap %s",
			ErrWorkloadLayout,
			gitsteps.DefaultFolder,
		)
	}
	if folder == "." {
		if pathsOverlap(m.WorkloadPath, "steps") ||
			pathsOverlap(m.WorkloadPath, "steps.yaml") ||
			pathsOverlap(m.WorkloadPath, ManifestFile) {
			return fmt.Errorf(
				"%w: workload_path must not overlap manifest or steps files",
				ErrWorkloadLayout,
			)
		}
	} else if pathsOverlap(m.WorkloadPath, folder) {
		return fmt.Errorf(
			"%w: workload_path must not overlap manifest folder",
			ErrWorkloadLayout,
		)
	}
	for _, reserved := range reservedFolders {
		if reserved == "" {
			continue
		}
		if pathsOverlap(m.WorkloadPath, reserved) {
			return fmt.Errorf(
				"%w: workload_path must not overlap Git Steps folder",
				ErrWorkloadLayout,
			)
		}
	}
	return nil
}

func pathsOverlap(a, b string) bool {
	if a == "." || b == "." || a == b {
		return true
	}
	return strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// EffectiveManifestPath resolves the workload manifest_path for envName.
func (m Manifest) EffectiveManifestPath(envName string) string {
	if target, ok := m.Targets[envName]; ok && target.ManifestPath != "" {
		return target.ManifestPath
	}
	if m.ManifestPath != "" {
		return m.ManifestPath
	}
	return "."
}

// EncodeManifestYAML serializes a validated Manifest to canonical block YAML.
func EncodeManifestYAML(m Manifest) ([]byte, error) {
	if err := m.NormalizeAndValidate(); err != nil {
		return nil, err
	}
	if m.ManifestPath == "." {
		m.ManifestPath = ""
	}
	body, err := yaml.Marshal(m)
	if err != nil {
		return nil, err
	}
	if len(body) > MaxManifestBytes {
		return nil, fmt.Errorf(
			"manifest exceeds %d bytes",
			MaxManifestBytes,
		)
	}
	return body, nil
}

// BuildWorkloadZIP packs workload files into a deterministic ZIP archive and
// returns its bytes and SHA-256 hex digest.
func BuildWorkloadZIP(files map[string][]byte) ([]byte, string, error) {
	if len(files) == 0 {
		return nil, "", errors.New("workload folder contains no files")
	}
	if len(files) > MaxWorkloadFiles {
		return nil, "", fmt.Errorf(
			"workload folder exceeds %d files",
			MaxWorkloadFiles,
		)
	}
	var total int
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for _, relPath := range slices.Sorted(maps.Keys(files)) {
		if !gitsteps.ValidPath(relPath) {
			return nil, "", fmt.Errorf("invalid workload file path %q", relPath)
		}
		content := files[relPath]
		total += len(content)
		if total > MaxWorkloadBytes {
			return nil, "", fmt.Errorf(
				"workload files exceed %d bytes",
				MaxWorkloadBytes,
			)
		}
		header := &zip.FileHeader{
			Name:     relPath,
			Method:   zip.Deflate,
			Modified: time.Time{},
		}
		header.SetMode(0644)
		entry, err := writer.CreateHeader(header)
		if err != nil {
			return nil, "", err
		}
		if _, err := entry.Write(content); err != nil {
			return nil, "", err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	zipBytes := buf.Bytes()
	sum := sha256.Sum256(zipBytes)
	return zipBytes, hex.EncodeToString(sum[:]), nil
}

// TargetStateRevision hashes the current project's package target manifest
// paths together with the applied workload archive digest for drift detection.
func TargetStateRevision(
	manifestPaths map[string]string,
	archiveSHA256 string,
) string {
	type pair struct {
		Env  string `json:"env"`
		Path string `json:"path"`
	}
	items := make([]pair, 0, len(manifestPaths))
	for _, env := range slices.Sorted(maps.Keys(manifestPaths)) {
		items = append(items, pair{Env: env, Path: manifestPaths[env]})
	}
	payload, _ := json.Marshal(struct {
		Archive string `json:"archive"`
		Targets []pair `json:"targets"`
	}{
		Archive: archiveSHA256,
		Targets: items,
	})
	return gitsteps.Revision(payload)
}

func checkYAML(node *yaml.Node, depth int) error {
	if depth > 16 || node.Kind == yaml.AliasNode || node.Anchor != "" ||
		node.Style&yaml.TaggedStyle != 0 {
		return fmt.Errorf(
			"%w: unsupported YAML at line %d",
			ErrManifestInvalid,
			node.Line,
		)
	}
	var seen map[string]struct{}
	if node.Kind == yaml.MappingNode {
		seen = make(map[string]struct{}, len(node.Content)/2)
	}
	for i, child := range node.Content {
		if node.Kind == yaml.MappingNode && i%2 == 0 {
			if child.Kind != yaml.ScalarNode || child.Tag != "!!str" {
				return fmt.Errorf(
					"%w: expected a string key at line %d",
					ErrManifestInvalid,
					child.Line,
				)
			}
			if _, dup := seen[child.Value]; dup {
				return fmt.Errorf(
					"%w: duplicate key at line %d",
					ErrManifestInvalid,
					child.Line,
				)
			}
			seen[child.Value] = struct{}{}
		}
		if err := checkYAML(child, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func checkManifestSchema(document *yaml.Node) error {
	if len(document.Content) != 1 ||
		document.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("%w: root must be a YAML mapping", ErrManifestInvalid)
	}
	root := document.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		key, val := root.Content[i], root.Content[i+1]
		switch key.Value {
		case "version":
			if val.Kind != yaml.ScalarNode || val.Tag != "!!int" {
				return fmt.Errorf(
					"%w: invalid field type at line %d",
					ErrManifestInvalid,
					val.Line,
				)
			}
		case "workload_path", "manifest_path":
			if val.Kind != yaml.ScalarNode ||
				(val.Tag != "!!str" && val.Tag != yamlNullTag) {
				return fmt.Errorf(
					"%w: invalid field type at line %d",
					ErrManifestInvalid,
					val.Line,
				)
			}
		case "targets":
			if err := checkManifestTargetsSchema(val); err != nil {
				return err
			}
		default:
			return fmt.Errorf(
				"%w: unknown field at line %d",
				ErrManifestInvalid,
				key.Line,
			)
		}
	}
	return nil
}

const yamlNullTag = "!!null"

func checkManifestTargetsSchema(targets *yaml.Node) error {
	if targets.Kind == yaml.ScalarNode && targets.Tag == yamlNullTag {
		return nil
	}
	if targets.Kind != yaml.MappingNode {
		return fmt.Errorf(
			"%w: targets must be a mapping at line %d",
			ErrManifestInvalid,
			targets.Line,
		)
	}
	if len(targets.Content)/2 > MaxTargets {
		return fmt.Errorf(
			"%w: at most %d targets are allowed",
			ErrManifestInvalid,
			MaxTargets,
		)
	}
	for i := 0; i+1 < len(targets.Content); i += 2 {
		if err := checkManifestTargetEntrySchema(targets.Content[i+1]); err != nil {
			return err
		}
	}
	return nil
}

func checkManifestTargetEntrySchema(entry *yaml.Node) error {
	if entry.Kind == yaml.ScalarNode && entry.Tag == yamlNullTag {
		return nil
	}
	if entry.Kind != yaml.MappingNode {
		return fmt.Errorf(
			"%w: target entry must be a mapping at line %d",
			ErrManifestInvalid,
			entry.Line,
		)
	}
	for j := 0; j+1 < len(entry.Content); j += 2 {
		tk, tv := entry.Content[j], entry.Content[j+1]
		if tk.Value != "manifest_path" {
			return fmt.Errorf(
				"%w: unknown target field at line %d",
				ErrManifestInvalid,
				tk.Line,
			)
		}
		if tv.Kind != yaml.ScalarNode ||
			(tv.Tag != "!!str" && tv.Tag != yamlNullTag) {
			return fmt.Errorf(
				"%w: invalid target field type at line %d",
				ErrManifestInvalid,
				tv.Line,
			)
		}
	}
	return nil
}
