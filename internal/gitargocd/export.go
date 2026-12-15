package gitargocd

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"time"

	"durpdeploy/internal/gitsteps"
)

const defaultArgoExportCommitMessage = "Export DurpDeploy ArgoCD configuration"

// ExportFiles builds the repository-relative file map (.durpdeploy/argocd.yaml
// plus any workload files under manifest.WorkloadPath).
func ExportFiles(
	folder string,
	manifest Manifest,
	workloadFiles map[string][]byte,
) (map[string][]byte, []string, error) {
	if folder == "" {
		folder = gitsteps.DefaultFolder
	}
	if folder != "." && !gitsteps.ValidPath(folder) {
		return nil, nil, fmt.Errorf("invalid manifest folder %q", folder)
	}
	if err := manifest.NormalizeAndValidate(); err != nil {
		return nil, nil, err
	}
	if err := manifest.ValidateWorkloadLayout(folder); err != nil {
		return nil, nil, err
	}
	manifestBytes, err := EncodeManifestYAML(manifest)
	if err != nil {
		return nil, nil, err
	}
	manifestPath := ManifestFile
	if folder != "." {
		manifestPath = path.Join(folder, ManifestFile)
	}
	files := map[string][]byte{
		manifestPath: manifestBytes,
	}
	var total, stagedWorkload int
	if len(workloadFiles) > MaxWorkloadFiles {
		return nil, nil, fmt.Errorf(
			"workload files exceed %d files",
			MaxWorkloadFiles,
		)
	}
	for _, relPath := range slices.Sorted(maps.Keys(workloadFiles)) {
		if !gitsteps.ValidPath(relPath) {
			return nil, nil, fmt.Errorf(
				"invalid workload file path %q",
				relPath,
			)
		}
		content := workloadFiles[relPath]
		total += len(content)
		if total > MaxWorkloadBytes {
			return nil, nil, fmt.Errorf(
				"workload files exceed %d bytes",
				MaxWorkloadBytes,
			)
		}
		fullPath := path.Join(manifest.WorkloadPath, relPath)
		files[fullPath] = content
		stagedWorkload++
	}
	var replaceFolders []string
	if stagedWorkload > 0 {
		replaceFolders = []string{manifest.WorkloadPath}
	}
	return files, replaceFolders, nil
}

// ExportZIP packages .durpdeploy/argocd.yaml and workload files into a
// Git-ready ZIP archive for manual commit.
func ExportZIP(
	folder string,
	manifest Manifest,
	workloadFiles map[string][]byte,
) ([]byte, error) {
	files, _, err := ExportFiles(folder, manifest, workloadFiles)
	if err != nil {
		return nil, err
	}
	return ZipFiles(files)
}

// ZipFiles packages repository-relative files into a deterministic ZIP archive.
func ZipFiles(files map[string][]byte) ([]byte, error) {
	var out bytes.Buffer
	writer := zip.NewWriter(&out)
	for _, fullPath := range slices.Sorted(maps.Keys(files)) {
		header := &zip.FileHeader{
			Name:     fullPath,
			Method:   zip.Deflate,
			Modified: time.Time{},
		}
		header.SetMode(0644)
		entry, err := writer.CreateHeader(header)
		if err != nil {
			return nil, err
		}
		if _, err := entry.Write(files[fullPath]); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// PushExport commits .durpdeploy/argocd.yaml and workload files onto a new
// branch off req.Source.Branch via the shared Git push plumbing without
// disturbing .durpdeploy/steps.yaml or existing branches.
func PushExport(
	ctx context.Context,
	transport http.RoundTripper,
	manifest Manifest,
	workloadFiles map[string][]byte,
	req gitsteps.PushRequest,
) (gitsteps.PushResult, error) {
	folder := req.Source.Folder
	if folder == "" {
		folder = gitsteps.DefaultFolder
	}
	files, replaceFolders, err := ExportFiles(folder, manifest, workloadFiles)
	if err != nil {
		return gitsteps.PushResult{}, fmt.Errorf(
			"%w: %w",
			gitsteps.ErrPushInvalid,
			err,
		)
	}
	if req.CommitMessage == "" {
		req.CommitMessage = defaultArgoExportCommitMessage
	}
	return gitsteps.PushFiles(
		ctx,
		transport,
		files,
		replaceFolders,
		nil,
		req,
	)
}
