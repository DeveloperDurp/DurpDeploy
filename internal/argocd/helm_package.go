package argocd

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"durpdeploy/internal/staging"
)

var ErrHelmUnavailable = errors.New(
	"chart rendering requires Helm and Bash on the DurpDeploy server",
)

// HelmPackage supplies the Helm release name and the selected environment's
// non-secret variables when the selected directory contains a Helm chart.
type HelmPackage struct {
	ReleaseName string
	LoadValues  func(context.Context) (HelmRenderValues, error)
}

type HelmRenderValues struct {
	Variables map[string]string
	Mappings  []HelmValueMapping
}

var helmRenderSlot = make(chan struct{}, 1)

func hasChart(files []*zip.File, directory string) bool {
	name := path.Join(directory, "Chart.yaml")
	for _, file := range files {
		if file.Name == name && file.Mode().IsRegular() {
			return true
		}
	}
	return false
}

func renderHelmPackage(
	ctx context.Context, files []*zip.File, directory, namespace string,
	options HelmPackage,
) (bundle ManifestBundle, resultErr error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	select {
	case helmRenderSlot <- struct{}{}:
		defer func() { <-helmRenderSlot }()
	case <-ctx.Done():
		return bundle, invalidManifest("Helm rendering timed out")
	}
	var values HelmRenderValues
	if options.LoadValues != nil {
		var err error
		values, err = options.LoadValues(ctx)
		if err != nil {
			return bundle, err
		}
	}
	work, err := os.MkdirTemp("", "durpdeploy-helm-")
	if err != nil {
		return bundle, err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(work)) }()
	chart := filepath.Join(work, "chart")
	if err := stageHelmChart(ctx, files, directory, chart, values); err != nil {
		return bundle, err
	}
	manifest, err := helmTemplate(ctx, work, namespace, options.ReleaseName)
	if err != nil {
		return bundle, err
	}
	if err := appendManifestDocuments(&bundle, manifest, namespace,
		map[string]bool{}); err != nil {
		return ManifestBundle{}, err
	}
	if len(bundle.Inventory) == 0 {
		return bundle, ErrNoWorkloadYAML
	}
	bundle.SHA256 = Digest(bundle.Content)
	return bundle, nil
}

func stageHelmChart(
	ctx context.Context, files []*zip.File, directory, chart string,
	values HelmRenderValues,
) error {
	remaining := int64(MaxManifestBytes)
	hasValues := false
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
			return err
		}
		if !file.Mode().IsRegular() || !fs.ValidPath(relative) ||
			relative == "." || strings.Contains(relative, `\`) {
			return ErrManifests
		}
		data, err := readManifestMember(file, &remaining)
		if err != nil {
			return err
		}
		if relative == "values.yaml" {
			hasValues = true
			if len(values.Mappings) != 0 || helmVariablePattern.Match(data) {
				data, err = resolveHelmValues(
					data,
					values.Variables,
					values.Mappings,
				)
				if err != nil {
					return err
				}
			}
		}
		filePath := filepath.Join(chart, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(filePath), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(filePath, data, 0600); err != nil {
			return err
		}
	}
	if !hasValues && len(values.Mappings) != 0 {
		return invalidManifest(
			"the chart must contain values.yaml for Helm value mappings",
		)
	}
	return nil
}

func helmTemplate(
	ctx context.Context, work, namespace, releaseName string,
) ([]byte, error) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		return nil, ErrHelmUnavailable
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		return nil, ErrHelmUnavailable
	}
	if !validName(releaseName, 53) {
		return nil, invalidManifest("invalid Helm release name")
	}
	// Only fixed shell code runs here. Chart data stays in the private working
	// directory. Render offline, skip remote schema references and disable plugins.
	// Limit writable memory separately from Go's reserved virtual address space.
	cmd := exec.CommandContext(
		ctx,
		bash,
		"-c", // #nosec G204 -- executable paths come from the operator's PATH and arguments are separated from the fixed shell code.
		`ulimit -c 0 && ulimit -v 2097152 && ulimit -d 262144 && exec "$@"`,
		"helm-render",
		helm,
		"template",
		"--dry-run=client",
		"--skip-schema-validation",
		"--include-crds",
		"--namespace",
		namespace,
		releaseName,
		"./chart",
	)
	cmd.Dir = work
	cmd.Env = []string{
		"HOME=" + work, "TMPDIR=" + work, "HELM_NO_PLUGINS=1",
		"GOMAXPROCS=1", "GOMEMLIMIT=128MiB",
	}
	var output bytes.Buffer
	cmd.Stdout = staging.LimitWriter(&output, MaxManifestBytes)
	// Helm errors can include chart contents and interpolated values.
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, invalidManifest("Helm rendering timed out")
		}
		return nil, invalidManifest(
			"Helm could not render the chart within the package limits",
		)
	}
	return output.Bytes(), nil
}
