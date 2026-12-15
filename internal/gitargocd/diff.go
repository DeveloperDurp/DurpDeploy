package gitargocd

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/pmezard/go-difflib/difflib"
	"go.yaml.in/yaml/v3"
)

const (
	maxFileDiffInputBytes   = 64 << 10
	maxFileDiffInputLines   = 1000
	maxPreviewDiffBytes     = 256 << 10
	maxSecretScanDepth      = 64
	maxSecretScanNodes      = 100000
	diffOmittedLimit        = "Diff omitted because file content exceeds preview diff limits."
	diffOmittedBinary       = "Diff omitted for binary file content."
	diffRedactedK8sManifest = "Diff redacted for Kubernetes Secret manifest."
	diffOmittedTemplate     = "Diff omitted because template or non-plain YAML content cannot be verified free of Kubernetes Secrets."
	diffOmittedHelmChart    = "Diff omitted because Helm chart inputs cannot be verified free of Kubernetes Secrets."
)

var secretKindPattern = regexp.MustCompile(
	`(?im)(?:^|[{,])\s*(?:-\s*)?["']?kind["']?\s*:\s*["']?(?:secret|secretlist)["']?(?:$|\s|[,}#{])`,
)

var privateKeyBlockPattern = regexp.MustCompile(
	`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`,
)

// TargetChange describes a manifest_path change for one configured environment
// target.
type TargetChange struct {
	Environment        string `json:"environment"`
	Action             string `json:"action"`
	BeforeManifestPath string `json:"before_manifest_path,omitempty"`
	AfterManifestPath  string `json:"after_manifest_path,omitempty"`
}

// FileChange describes one added, modified, or removed file in the Git ArgoCD
// preview.
type FileChange struct {
	Path   string `json:"path"`
	Action string `json:"action"`
	Diff   string `json:"diff,omitempty"`
}

// DiffResult summarizes config and workload changes between the current state
// and a pending Git snapshot.
type DiffResult struct {
	TargetChanges        []TargetChange `json:"target_changes"`
	FileChanges          []FileChange   `json:"file_changes"`
	RequiresConfirmation bool           `json:"requires_confirmation"`
}

// ComputeDiff computes target manifest_path changes and bounded unified file
// diffs between the applied snapshot (or nil if none applied) and desired.
func ComputeDiff(
	currentTargets map[string]string,
	applied *Snapshot,
	desired Snapshot,
) DiffResult {
	var result DiffResult
	envNames := slices.Sorted(maps.Keys(currentTargets))
	for _, env := range envNames {
		beforePath := currentTargets[env]
		afterPath := desired.Manifest.EffectiveManifestPath(env)
		if beforePath == afterPath {
			continue
		}
		result.TargetChanges = append(result.TargetChanges, TargetChange{
			Environment:        env,
			Action:             "modified",
			BeforeManifestPath: beforePath,
			AfterManifestPath:  afterPath,
		})
		result.RequiresConfirmation = true
	}

	beforeFiles := map[string][]byte{}
	if applied != nil {
		beforeFiles = applied.Files
	}
	allPaths := make(map[string]struct{}, len(beforeFiles)+len(desired.Files))
	chartDirs := map[string]bool{}
	for p := range beforeFiles {
		allPaths[p] = struct{}{}
		if path.Base(p) == "Chart.yaml" {
			chartDirs[path.Dir(p)] = true
		}
	}
	for p := range desired.Files {
		allPaths[p] = struct{}{}
		if path.Base(p) == "Chart.yaml" {
			chartDirs[path.Dir(p)] = true
		}
	}

	remainingDiffBytes := maxPreviewDiffBytes
	if applied == nil {
		if afterManifest, err := EncodeManifestYAML(desired.Manifest); err == nil {
			diff := formatFileDiff(
				ManifestFile,
				nil,
				afterManifest,
				&remainingDiffBytes,
			)
			result.FileChanges = append(result.FileChanges, FileChange{
				Path:   ManifestFile,
				Action: "added",
				Diff:   diff,
			})
		}
	} else {
		beforeManifest, errA := EncodeManifestYAML(applied.Manifest)
		afterManifest, errB := EncodeManifestYAML(desired.Manifest)
		if errA == nil && errB == nil && !bytes.Equal(beforeManifest, afterManifest) {
			diff := formatFileDiff(
				ManifestFile,
				beforeManifest,
				afterManifest,
				&remainingDiffBytes,
			)
			result.FileChanges = append(result.FileChanges, FileChange{
				Path:   ManifestFile,
				Action: "modified",
				Diff:   diff,
			})
			result.RequiresConfirmation = true
		}
	}

	for _, relPath := range slices.Sorted(maps.Keys(allPaths)) {
		beforeData, hadBefore := beforeFiles[relPath]
		afterData, hasAfter := desired.Files[relPath]
		switch {
		case !hadBefore && hasAfter:
			diff := formatWorkloadFileDiff(
				relPath,
				nil,
				afterData,
				chartDirs,
				&remainingDiffBytes,
			)
			result.FileChanges = append(result.FileChanges, FileChange{
				Path:   relPath,
				Action: "added",
				Diff:   diff,
			})
		case hadBefore && !hasAfter:
			diff := formatWorkloadFileDiff(
				relPath,
				beforeData,
				nil,
				chartDirs,
				&remainingDiffBytes,
			)
			result.FileChanges = append(result.FileChanges, FileChange{
				Path:   relPath,
				Action: "removed",
				Diff:   diff,
			})
			result.RequiresConfirmation = true
		case !bytes.Equal(beforeData, afterData):
			diff := formatWorkloadFileDiff(
				relPath,
				beforeData,
				afterData,
				chartDirs,
				&remainingDiffBytes,
			)
			result.FileChanges = append(result.FileChanges, FileChange{
				Path:   relPath,
				Action: "modified",
				Diff:   diff,
			})
			result.RequiresConfirmation = true
		}
	}

	if result.TargetChanges == nil {
		result.TargetChanges = []TargetChange{}
	}
	if result.FileChanges == nil {
		result.FileChanges = []FileChange{}
	}
	return result
}

func formatWorkloadFileDiff(
	relPath string,
	before, after []byte,
	chartDirs map[string]bool,
	remaining *int,
) string {
	if isHelmChartInput(relPath, chartDirs) {
		return diffOmittedHelmChart
	}
	return formatFileDiff(relPath, before, after, remaining)
}

func isHelmChartInput(relPath string, chartDirs map[string]bool) bool {
	if len(chartDirs) == 0 {
		return false
	}
	if chartDirs["."] {
		return true
	}
	for dir := range chartDirs {
		if strings.HasPrefix(relPath, dir+"/") {
			return true
		}
	}
	return false
}

func formatFileDiff(
	relPath string,
	before, after []byte,
	remaining *int,
) string {
	if !isTextContent(before) || !isTextContent(after) {
		return diffOmittedBinary
	}
	if len(before) > maxFileDiffInputBytes ||
		len(after) > maxFileDiffInputBytes {
		return diffOmittedLimit
	}
	if notice := secretRedactionNotice(relPath, before); notice != "" {
		return notice
	}
	if notice := secretRedactionNotice(relPath, after); notice != "" {
		return notice
	}
	beforeLines := difflib.SplitLines(string(before))
	afterLines := difflib.SplitLines(string(after))
	if len(beforeLines) > maxFileDiffInputLines ||
		len(afterLines) > maxFileDiffInputLines {
		return diffOmittedLimit
	}
	fromFile := "a/" + relPath
	toFile := "b/" + relPath
	if before == nil {
		fromFile = "/dev/null"
	}
	if after == nil {
		toFile = "/dev/null"
	}
	diff, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        beforeLines,
		B:        afterLines,
		FromFile: fromFile,
		ToFile:   toFile,
		Context:  3,
	})
	if err != nil {
		return diffOmittedLimit
	}
	if len(diff) > *remaining {
		return diffOmittedLimit
	}
	*remaining -= len(diff)
	return diff
}

func isTextContent(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	return utf8.Valid(data) && !bytes.ContainsRune(data, 0)
}

func secretRedactionNotice(relPath string, data []byte) string {
	if len(data) == 0 {
		return ""
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if secretKindPattern.Match(data) || privateKeyBlockPattern.Match(data) {
		return diffRedactedK8sManifest
	}
	// Helm templates or files containing Go template directives can compute
	// Kubernetes resource kinds or secret values dynamically at render time;
	// fail closed rather than exposing raw template text in preview diffs.
	if bytes.Contains(data, []byte("{{")) {
		return diffOmittedTemplate
	}
	ext := strings.ToLower(path.Ext(relPath))
	inTemplates := strings.HasPrefix(relPath, "templates/") ||
		strings.Contains(relPath, "/templates/")
	switch ext {
	case ".yaml", ".yml", ".json", ".tpl", ".tmpl":
	default:
		if !inTemplates {
			return ""
		}
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	budget := maxSecretScanNodes
	for {
		var doc yaml.Node
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return ""
		}
		if err != nil {
			// Fail closed on unparseable YAML/JSON/template files so secret
			// content cannot bypass AST inspection via syntax errors.
			return diffOmittedTemplate
		}
		if nodeContainsSecret(&doc, 0, &budget) {
			return diffRedactedK8sManifest
		}
	}
}

func nodeContainsSecret(node *yaml.Node, depth int, budget *int) bool {
	if node == nil {
		return false
	}
	if node.Kind == yaml.AliasNode {
		return true
	}
	if depth > maxSecretScanDepth || *budget <= 0 {
		// Fail closed if structure exceeds scan bounds.
		return true
	}
	*budget--
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i]
			val := node.Content[i+1]
			if nodeContainsSecret(key, depth+1, budget) {
				return true
			}
			if key.Kind == yaml.ScalarNode &&
				strings.EqualFold(strings.TrimSpace(key.Value), "kind") {
				if val.Kind == yaml.AliasNode {
					return true
				}
				if val.Kind == yaml.ScalarNode {
					kind := strings.TrimSpace(val.Value)
					if strings.EqualFold(kind, "Secret") ||
						strings.EqualFold(kind, "SecretList") {
						return true
					}
				}
			}
			if nodeContainsSecret(val, depth+1, budget) {
				return true
			}
		}
		return false
	}
	for _, child := range node.Content {
		if nodeContainsSecret(child, depth+1, budget) {
			return true
		}
	}
	return false
}
