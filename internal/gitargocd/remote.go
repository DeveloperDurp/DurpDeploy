package gitargocd

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"durpdeploy/internal/gitsteps"
)

// RevisionContent holds the commit SHA and parsed ArgoCD snapshot from a fetch.
// When the remote branch tip matches knownSHA, Snapshot is nil.
type RevisionContent struct {
	CommitSHA string
	Snapshot  *Snapshot
}

// Fetch reads one shallow branch revision over HTTPS via the shared loopback
// Git relay and validates .durpdeploy/argocd.yaml plus its bounded workload
// tree strictly as data (no hooks, symlinks, submodules, or script execution).
func Fetch(
	ctx context.Context,
	transport http.RoundTripper,
	source gitsteps.Source,
	knownSHA string,
	credential gitsteps.HTTPSCredential,
) (RevisionContent, error) {
	folder := source.Folder
	if folder == "" {
		folder = gitsteps.DefaultFolder
	}
	var snapshot *Snapshot
	sha, err := gitsteps.FetchCommit(
		ctx, transport, source, knownSHA, credential,
		func(_ string, reader *gitsteps.CommitReader) error {
			parsed, readErr := ReadSnapshot(reader, folder)
			if readErr != nil {
				return readErr
			}
			snapshot = &parsed
			return nil
		},
	)
	return RevisionContent{CommitSHA: sha, Snapshot: snapshot}, err
}

// ReadSnapshot reads and validates argocd.yaml and its bounded workload tree
// from an already-fetched Git commit.
func ReadSnapshot(
	reader *gitsteps.CommitReader,
	folder string,
) (Snapshot, error) {
	raw, err := reader.File(folder, ManifestFile, MaxManifestBytes)
	if err != nil {
		return Snapshot{}, err
	}
	manifest, err := DecodeManifest(raw)
	if err != nil {
		return Snapshot{}, fmt.Errorf("%s: %w", ManifestFile, err)
	}
	if err := manifest.ValidateWorkloadLayout(folder); err != nil {
		return Snapshot{}, fmt.Errorf("%s: %w", ManifestFile, err)
	}
	entries, err := reader.ListTree(manifest.WorkloadPath, MaxWorkloadFiles)
	if err != nil {
		if strings.Contains(err.Error(), "symlink") {
			return Snapshot{}, fmt.Errorf(
				"%w: repository contains a symlink",
				ErrWorkloadInvalid,
			)
		}
		if strings.Contains(err.Error(), "submodule") {
			return Snapshot{}, fmt.Errorf(
				"%w: repository contains a submodule",
				ErrWorkloadInvalid,
			)
		}
		return Snapshot{}, fmt.Errorf(
			"%w: cannot read workload folder",
			ErrWorkloadInvalid,
		)
	}
	files := make(map[string][]byte, len(entries))
	remaining := MaxWorkloadBytes
	prefix := manifest.WorkloadPath + "/"
	for _, entry := range entries {
		relPath, ok := strings.CutPrefix(entry.Path, prefix)
		if !ok {
			continue
		}
		if !gitsteps.ValidPath(relPath) {
			return Snapshot{}, fmt.Errorf(
				"%w: invalid workload file path",
				ErrWorkloadInvalid,
			)
		}
		if remaining <= 0 {
			return Snapshot{}, fmt.Errorf(
				"%w: workload folder exceeds %d bytes",
				ErrWorkloadInvalid,
				MaxWorkloadBytes,
			)
		}
		data, err := reader.Blob(entry.OID, remaining)
		if err != nil {
			return Snapshot{}, fmt.Errorf(
				"%w: cannot read workload file within package limits",
				ErrWorkloadInvalid,
			)
		}
		remaining -= len(data)
		files[relPath] = data
	}
	zipBytes, archiveSHA, err := BuildWorkloadZIP(files)
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: %w", ErrWorkloadInvalid, err)
	}
	return Snapshot{
		Manifest:      manifest,
		Files:         files,
		ArchiveSHA256: archiveSHA,
		ArchiveSize:   int64(len(zipBytes)),
	}, nil
}
