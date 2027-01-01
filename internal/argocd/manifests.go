package argocd

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

const MaxManifestBytes = 2 << 20
const MaxManifestResources = 500
const maxYAMLFolderOptions = 20

var ErrManifests = errors.New(
	"invalid workload YAML; check the selected directory, apiVersion, kind, names, namespace, and manifest limits",
)

var ErrNoWorkloadYAML = errors.New(
	"no workload YAML found in the selected folder",
)

// ManifestFolderError includes alternate folders from the validated ZIP.
type ManifestFolderError struct {
	Path    string
	Folders []string
	err     error
}

func (e *ManifestFolderError) Error() string { return e.err.Error() }

func (e *ManifestFolderError) Unwrap() error { return e.err }

func invalidManifest(
	reason string,
) error {
	return fmt.Errorf("%w: %s", ErrManifests, reason)
}

// ManifestBundle contains private content. Only Inventory belongs in previews.
type ManifestBundle struct {
	Content   []byte
	SHA256    string
	Inventory []Resource
}

func ManifestDirectory(value string) (string, error) {
	if value == "" {
		value = "."
	}
	if len(value) > 4000 || strings.ContainsAny(value, "\\\x00\r\n") ||
		strings.HasPrefix(value, "/") || path.Clean(value) != value ||
		value == ".." || strings.HasPrefix(value, "../") {
		return "", ErrManifests
	}
	return value, nil
}

// ReadManifestZIP runs after the existing package client validates ZIP safety.
// Read workload YAML directly or render the selected Helm chart in isolation.
func ReadManifestZIP(
	ctx context.Context,
	filename, directory, namespace string,
	helm ...HelmPackage,
) (ManifestBundle, error) {
	var result ManifestBundle
	archive, err := zip.OpenReader(filename)
	if err != nil {
		return result, ErrManifests
	}
	defer func() { _ = archive.Close() }()
	return readManifestArchive(
		ctx,
		archive.File,
		directory,
		namespace,
		helm...,
	)
}

// ReadManifestZIPBytes validates workload YAML or renders a Helm chart from
// an in-memory ZIP archive (such as a frozen Git workload snapshot).
func ReadManifestZIPBytes(
	ctx context.Context,
	data []byte,
	directory, namespace string,
	helm ...HelmPackage,
) (ManifestBundle, error) {
	var result ManifestBundle
	if len(data) == 0 || len(data) > 4*MaxManifestBytes {
		return result, ErrManifests
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return result, ErrManifests
	}
	return readManifestArchive(
		ctx,
		archive.File,
		directory,
		namespace,
		helm...,
	)
}

func readManifestArchive(
	ctx context.Context,
	files []*zip.File,
	directory, namespace string,
	helm ...HelmPackage,
) (ManifestBundle, error) {
	var result ManifestBundle
	directory, err := ManifestDirectory(directory)
	if err != nil || !validNamespace(namespace) {
		return result, ErrManifests
	}
	if len(helm) > 0 && hasChart(files, directory) {
		return renderHelmPackage(
			ctx,
			files,
			directory,
			namespace,
			helm[0],
		)
	}
	remaining := int64(MaxManifestBytes)
	result, err = readManifestMembers(
		ctx,
		files,
		directory,
		namespace,
		&remaining,
	)
	if errors.Is(err, ErrManifests) {
		return result, manifestFolderError(
			ctx,
			err,
			files,
			directory,
			namespace,
			len(helm) > 0,
		)
	}
	return result, err
}

// WorkloadInspection summarizes static data-only validation of a workload
// directory (either plain Kubernetes YAML or a Helm chart).
type WorkloadInspection struct {
	Mode           string     `json:"mode"`
	ChartName      string     `json:"chart_name,omitempty"`
	ChartVersion   string     `json:"chart_version,omitempty"`
	ManifestSHA256 string     `json:"manifest_sha256,omitempty"`
	Resources      []Resource `json:"resources,omitempty"`
}

// InspectWorkloadZIPBytes validates a workload directory inside an in-memory
// ZIP archive strictly as data without executing Helm or repository hooks.
func InspectWorkloadZIPBytes(
	ctx context.Context,
	data []byte,
	directory, namespace string,
) (WorkloadInspection, error) {
	var result WorkloadInspection
	directory, err := ManifestDirectory(directory)
	if err != nil || !validNamespace(namespace) {
		return result, ErrManifests
	}
	if len(data) == 0 || len(data) > 4*MaxManifestBytes {
		return result, ErrManifests
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return result, ErrManifests
	}
	if hasChart(archive.File, directory) {
		return inspectHelmChartData(ctx, archive.File, directory)
	}
	remaining := int64(MaxManifestBytes)
	bundle, err := readManifestMembers(
		ctx,
		archive.File,
		directory,
		namespace,
		&remaining,
	)
	if err != nil {
		return result, err
	}
	return WorkloadInspection{
		Mode:           "yaml",
		ManifestSHA256: bundle.SHA256,
		Resources:      bundle.Inventory,
	}, nil
}

func inspectHelmChartData(
	ctx context.Context,
	files []*zip.File,
	directory string,
) (WorkloadInspection, error) {
	var result WorkloadInspection
	remaining := int64(MaxManifestBytes)
	var chartBytes []byte
	var valuesBytes []byte
	var subchartCharts [][]byte
	hasTemplates := false
	hasSubcharts := false
	for _, file := range files {
		relative := file.Name
		if directory != "." {
			var ok bool
			relative, ok = strings.CutPrefix(file.Name, directory+"/")
			if !ok {
				continue
			}
		}
		if file.Mode().IsDir() {
			continue
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if !file.Mode().IsRegular() || relative == "." ||
			!fs.ValidPath(relative) || strings.Contains(relative, `\`) {
			return result, ErrManifests
		}
		data, err := readManifestMember(file, &remaining)
		if err != nil {
			return result, err
		}
		switch {
		case relative == "Chart.yaml":
			chartBytes = data
		case relative == "values.yaml":
			valuesBytes = data
		case strings.HasPrefix(relative, "templates/"):
			hasTemplates = true
		case strings.HasPrefix(relative, "charts/"):
			hasSubcharts = true
			if isSubchartManifest(relative) {
				if len(data) == 0 || len(data) > 64<<10 {
					return result, invalidManifest(
						"invalid subchart Chart.yaml",
					)
				}
				subchartCharts = append(subchartCharts, data)
			}
		}
	}
	if len(chartBytes) == 0 || len(chartBytes) > 64<<10 ||
		(!hasTemplates && !hasSubcharts) {
		return result, invalidManifest(
			"Helm chart requires Chart.yaml with templates/ or charts/",
		)
	}
	name, version, err := parseChartYAML(chartBytes)
	if err != nil {
		return result, err
	}
	for _, subChart := range subchartCharts {
		if _, _, err := parseChartYAML(subChart); err != nil {
			return result, err
		}
	}
	if len(valuesBytes) > 0 {
		if err := validateHelmValuesYAML(valuesBytes); err != nil {
			return result, err
		}
	}
	return WorkloadInspection{
		Mode:         "helm",
		ChartName:    name,
		ChartVersion: version,
	}, nil
}

var chartSemVerPattern = regexp.MustCompile(
	`^v?(0|[1-9][0-9]*)(?:\.(0|[1-9][0-9]*)(?:\.(0|[1-9][0-9]*))?)?(?:-(?:0|[1-9][0-9]*|[0-9]*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9][0-9]*|[0-9]*[a-zA-Z-][0-9a-zA-Z-]*))*)?(?:\+[0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*)?$`,
)

func parseChartYAML(data []byte) (string, string, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var node yaml.Node
	if err := decoder.Decode(&node); err != nil || len(node.Content) == 0 {
		return "", "", invalidManifest("invalid Chart.yaml")
	}
	if !errors.Is(decoder.Decode(new(yaml.Node)), io.EOF) {
		return "", "", invalidManifest("Chart.yaml must be one YAML document")
	}
	budget := 10000
	if !boundedYAMLNode(&node, 0, &budget, false) {
		return "", "", invalidManifest("invalid Chart.yaml structure")
	}
	decoded, err := decodeManifestNode(node.Content[0])
	obj, ok := decoded.(map[string]any)
	if err != nil || !ok {
		return "", "", invalidManifest("Chart.yaml must be a YAML mapping")
	}
	apiVersion, _ := obj["apiVersion"].(string)
	name, _ := obj["name"].(string)
	version := chartYAMLVersion(node.Content[0])
	if (apiVersion != "v1" && apiVersion != "v2") ||
		!validName(name, 253) || version == "" ||
		len(version) > 128 || !chartSemVerPattern.MatchString(version) {
		return "", "", invalidManifest(
			"Chart.yaml requires valid apiVersion, name, and SemVer version",
		)
	}
	return name, version, nil
}

func chartYAMLVersion(mapping *yaml.Node) string {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return ""
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value != "version" {
			continue
		}
		val := mapping.Content[i+1]
		if val.Kind != yaml.ScalarNode {
			return ""
		}
		switch val.Tag {
		case "!!str", "!!int", "!!float":
			return strings.TrimSpace(val.Value)
		default:
			return ""
		}
	}
	return ""
}

func isSubchartManifest(relative string) bool {
	parts := strings.Split(relative, "/")
	if len(parts) < 3 || len(parts)%2 == 0 ||
		parts[len(parts)-1] != "Chart.yaml" {
		return false
	}
	for i := 0; i < len(parts)-1; i += 2 {
		if parts[i] != "charts" || parts[i+1] == "" {
			return false
		}
	}
	return true
}

func validateHelmValuesYAML(data []byte) error {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var node yaml.Node
	err := decoder.Decode(&node)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return invalidManifest("invalid values.yaml")
	}
	if !errors.Is(decoder.Decode(new(yaml.Node)), io.EOF) {
		return invalidManifest("values.yaml must be one YAML document")
	}
	if len(node.Content) == 0 || node.Content[0].Tag == "!!null" {
		return nil
	}
	budget := 100000
	if !boundedYAMLNode(&node, 0, &budget, true) ||
		node.Content[0].Kind != yaml.MappingNode {
		return invalidManifest("values.yaml must be a bounded YAML mapping")
	}
	return nil
}

func readManifestMembers(
	ctx context.Context,
	members []*zip.File,
	directory, namespace string,
	remaining *int64,
) (ManifestBundle, error) {
	var result ManifestBundle
	identities := map[string]bool{}
	for _, file := range selectedManifestFiles(members, directory) {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		data, err := readManifestMember(file, remaining)
		if err != nil {
			return result, err
		}
		if err := appendManifestDocuments(&result, data, namespace, identities); err != nil {
			return result, err
		}
	}
	if len(result.Inventory) == 0 {
		return result, errors.Join(ErrNoWorkloadYAML, ErrManifests)
	}
	result.SHA256 = Digest(result.Content)
	return result, nil
}

func manifestFolderError(
	ctx context.Context,
	err error,
	members []*zip.File,
	selected, namespace string,
	allowHelm bool,
) error {
	folders := alternateManifestFolders(
		members,
		selected,
		errors.Is(err, ErrNoWorkloadYAML),
	)
	// Bound all speculative reads together. Preparation validates the selected
	// folder again before it freezes a chart.
	remaining := int64(MaxManifestBytes)
	valid := folders[:0]
	for _, folder := range folders {
		if ctx.Err() != nil || remaining == 0 {
			break
		}
		if allowHelm && hasChart(members, folder) {
			valid = append(valid, folder)
			continue
		}
		if _, folderErr := readManifestMembers(ctx, members, folder, namespace, &remaining); folderErr == nil {
			valid = append(valid, folder)
		}
	}
	if len(valid) == 0 && !errors.Is(err, ErrNoWorkloadYAML) {
		return err
	}
	return &ManifestFolderError{Path: selected, Folders: valid, err: err}
}

func alternateManifestFolders(
	members []*zip.File,
	selected string,
	empty bool,
) []string {
	if empty && selected == "." {
		return nil
	}
	seen := make(map[string]bool)
	var folders []string
	for _, file := range members {
		if !isManifestFile(file) ||
			(empty && strings.HasPrefix(file.Name, selected+"/")) {
			continue
		}
		folder := path.Dir(file.Name)
		if folder == selected || seen[folder] {
			continue
		}
		if _, err := ManifestDirectory(folder); err != nil {
			continue
		}
		seen[folder] = true
		folders = append(folders, folder)
	}
	sort.Strings(folders)
	return folders[:min(len(folders), maxYAMLFolderOptions)]
}

func isManifestFile(file *zip.File) bool {
	ext := path.Ext(file.Name)
	return !file.FileInfo().IsDir() && (ext == ".yaml" || ext == ".yml")
}

func selectedManifestFiles(members []*zip.File, directory string) []*zip.File {
	files := make([]*zip.File, 0)
	for _, file := range members {
		if !isManifestFile(file) {
			continue
		}
		if directory != "." && !strings.HasPrefix(file.Name, directory+"/") {
			continue
		}
		files = append(files, file)
	}
	sort.Slice(
		files,
		func(i, j int) bool { return files[i].Name < files[j].Name },
	)
	return files
}

func readManifestMember(file *zip.File, remaining *int64) ([]byte, error) {
	declared := file.UncompressedSize64
	if declared > MaxManifestBytes {
		return nil, ErrManifests
	}
	size := int64(declared)
	if size > *remaining {
		return nil, ErrManifests
	}
	*remaining -= size
	reader, err := file.Open()
	if err != nil {
		return nil, ErrManifests
	}
	data, readErr := io.ReadAll(io.LimitReader(reader, size+1))
	closeErr := reader.Close()
	if readErr != nil || closeErr != nil || int64(len(data)) != size {
		return nil, ErrManifests
	}
	return data, nil
}

func appendManifestDocuments(
	result *ManifestBundle,
	data []byte,
	namespace string,
	identities map[string]bool,
) error {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var node yaml.Node
		err := decoder.Decode(&node)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return ErrManifests
		}
		if len(node.Content) == 0 || node.Content[0].Tag == "!!null" {
			continue
		}
		if err := appendManifestDocument(result, &node, namespace, identities); err != nil {
			return err
		}
	}
}

func appendManifestDocument(
	result *ManifestBundle,
	node *yaml.Node,
	namespace string,
	identities map[string]bool,
) error {
	budget := 100000
	if !boundedYAMLNode(node, 0, &budget, false) {
		return ErrManifests
	}
	value, err := decodeManifestNode(node.Content[0])
	if err != nil {
		return ErrManifests
	}
	return appendManifestObject(result, value, namespace, identities)
}

func appendManifestObject(
	result *ManifestBundle,
	value any,
	namespace string,
	identities map[string]bool,
) error {
	object, ok := value.(map[string]any)
	if !ok {
		return ErrManifests
	}
	// Argo CD expands top-level items arrays regardless of the kind.
	// Publish the validated children so the chart matches the inventory.
	items, list := object["items"].([]any)
	resource, err := manifestResource(object, namespace, list)
	if err != nil {
		return err
	}
	if list {
		for _, item := range items {
			if err := appendManifestObject(result, item, namespace, identities); err != nil {
				return err
			}
		}
		return nil
	}
	if items, exists := object["items"]; exists && items == nil {
		if _, hasSpec := object["spec"]; !hasSpec {
			return ErrManifests
		}
	}
	key := resource.Group + "/" + resource.Kind + "/" + namespace + "/" + resource.Name
	if identities[key] || len(result.Inventory) >= MaxManifestResources {
		return ErrManifests
	}
	identities[key] = true
	canonical, err := json.Marshal(object)
	if err != nil || len(result.Content)+len(canonical)+5 > MaxManifestBytes {
		return ErrManifests
	}
	result.Content = append(result.Content, canonical...)
	result.Content = append(result.Content, '\n', '-', '-', '-', '\n')
	result.Inventory = append(result.Inventory, resource)
	return nil
}

// boundedYAMLNode already checked every mapping key. Only decode scalars with
// yaml.v3 to avoid its additional quadratic duplicate-key scan.
func decodeManifestNode(node *yaml.Node) (any, error) {
	switch node.Kind {
	case yaml.MappingNode:
		object := make(map[string]any, len(node.Content)/2)
		for i := 0; i < len(node.Content); i += 2 {
			value, err := decodeManifestNode(node.Content[i+1])
			if err != nil {
				return nil, err
			}
			object[node.Content[i].Value] = value
		}
		return object, nil
	case yaml.SequenceNode:
		values := make([]any, 0, len(node.Content))
		for _, child := range node.Content {
			value, err := decodeManifestNode(child)
			if err != nil {
				return nil, err
			}
			values = append(values, value)
		}
		return values, nil
	default:
		var value any
		err := node.Decode(&value)
		return value, err
	}
}

func boundedYAMLNode(
	node *yaml.Node,
	depth int,
	budget *int,
	helmValues bool,
) bool {
	*budget--
	if *budget < 0 || depth > 64 ||
		(!helmValues && (node.Kind == yaml.AliasNode || node.Anchor != "")) {
		return false
	}
	if node.Kind == yaml.MappingNode {
		type mappingKey struct {
			name  string
			merge bool
		}
		keys := map[mappingKey]bool{}
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			identity := mappingKey{name: key.Value, merge: key.Tag == "!!merge"}
			if key.Kind != yaml.ScalarNode ||
				(!helmValues && key.Tag != "!!str") ||
				keys[identity] {
				return false
			}
			keys[identity] = true
		}
	}
	for _, child := range node.Content {
		if !boundedYAMLNode(child, depth+1, budget, helmValues) {
			return false
		}
	}
	return true
}

var manifestKind = regexp.MustCompile(`^[A-Za-z]([-A-Za-z0-9]*[A-Za-z0-9])?$`)

func validAPIVersion(value string) bool {
	group, version, grouped := strings.Cut(value, "/")
	if !grouped {
		return validNamespace(value)
	}
	return validName(group, 253) && validNamespace(version)
}

func manifestResource(
	object map[string]any,
	namespace string,
	list bool,
) (Resource, error) {
	version, _ := object["apiVersion"].(string)
	kind, _ := object["kind"].(string)
	metadata, ok := object["metadata"].(map[string]any)
	if !validAPIVersion(version) || len(kind) > 253 ||
		!manifestKind.MatchString(kind) {
		return Resource{}, invalidManifest(
			"include a valid Kubernetes apiVersion and kind",
		)
	}
	if (!ok && (!list || object["metadata"] != nil)) ||
		object["status"] != nil {
		return Resource{}, invalidManifest(
			"include metadata and remove server-generated status",
		)
	}
	name, _ := metadata["name"].(string)
	ns, hasNamespace := metadata["namespace"]
	if hasNamespace && ns != namespace {
		return Resource{}, invalidManifest(
			"a resource namespace differs from the configured application destination",
		)
	}
	if !list && !validManifestName(kind, name) {
		return Resource{}, invalidManifest(
			"use valid Kubernetes names; Service names must be a single DNS label starting with a letter",
		)
	}
	if err := manifestMetadata(metadata); err != nil {
		return Resource{}, err
	}
	// Argo CD defaults the destination only for namespaced resources.
	// Do not inject a namespace into cluster-scoped objects.
	group, _, grouped := strings.Cut(version, "/")
	if !grouped {
		group = ""
	}
	return Resource{
		Group:     group,
		Kind:      kind,
		Namespace: namespace,
		Name:      name,
	}, nil
}

func validManifestName(kind, name string) bool {
	if kind == "Service" {
		return validNamespace(name) &&
			name[0] >= 'a' && name[0] <= 'z'
	}
	return validName(name, 253)
}

func manifestMetadata(metadata map[string]any) error {
	for key := range metadata {
		if key != "name" && key != "namespace" && key != "labels" &&
			key != "annotations" {
			return invalidManifest(
				"metadata may contain only name, namespace, labels, and annotations",
			)
		}
	}
	if raw, exists := metadata["annotations"]; exists {
		annotations, ok := raw.(map[string]any)
		if !ok {
			return ErrManifests
		}
		for key := range annotations {
			if strings.HasPrefix(key, "argocd.argoproj.io/") ||
				strings.HasPrefix(key, "helm.sh/") {
				return ErrManifests
			}
		}
	}
	return nil
}

func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func BuildManifestChart(
	name string,
	bundle ManifestBundle,
) (string, []byte, error) {
	if !validName(name, 53) || len(bundle.Content) == 0 ||
		len(bundle.Content) > MaxManifestBytes ||
		Digest(bundle.Content) != bundle.SHA256 {
		return "", nil, ErrManifests
	}
	version := "0.0.0-sha" + Digest(
		append(
			[]byte("durpdeploy-manifests/v1\n"+name+"\n"),
			bundle.Content...),
	)
	files := []struct {
		name string
		data []byte
	}{
		{
			"Chart.yaml",
			[]byte(
				fmt.Sprintf(
					"apiVersion: v2\nname: %s\nversion: %s\ntype: application\n",
					name,
					version,
				),
			),
		},
		{"manifests.yaml", bundle.Content},
		{
			"templates/resources.yaml",
			[]byte("{{ .Files.Get \"manifests.yaml\" }}\n"),
		},
	}
	var output bytes.Buffer
	compressed := gzip.NewWriter(&output)
	archive := tar.NewWriter(compressed)
	for _, file := range files {
		if err := archive.WriteHeader(&tar.Header{Name: name + "/" + file.name, Mode: 0600, Size: int64(len(file.data))}); err != nil {
			return "", nil, err
		}
		if _, err := archive.Write(file.data); err != nil {
			return "", nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return "", nil, err
	}
	if err := compressed.Close(); err != nil {
		return "", nil, err
	}
	return version, output.Bytes(), nil
}
