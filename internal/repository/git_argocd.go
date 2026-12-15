package repository

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"durpdeploy/internal/argocd"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gitargocd"
)

var errGitArgoEncryption = errors.New(
	"secret encryption is required for Git ArgoCD snapshots",
)

func (r *Repository) EncryptGitArgoSnapshot(
	snapshot gitargocd.Snapshot,
) (string, error) {
	if r.secrets == nil {
		return "", errGitArgoEncryption
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return "", err
	}
	return r.secrets.Encrypt(string(encoded))
}

func (r *Repository) DecryptGitArgoSnapshot(
	ciphertext string,
) (gitargocd.Snapshot, error) {
	var snapshot gitargocd.Snapshot
	if ciphertext == "" {
		return snapshot, nil
	}
	if r.secrets == nil {
		return snapshot, errGitArgoEncryption
	}
	plaintext, err := r.secrets.Decrypt(ciphertext)
	if err != nil || json.Unmarshal([]byte(plaintext), &snapshot) != nil {
		return gitargocd.Snapshot{}, errors.New(
			"cannot decrypt Git ArgoCD snapshot",
		)
	}
	return snapshot, nil
}

func (r *Repository) EncryptArgoGitArchive(
	releaseID int64,
	commitSHA, archiveSHA256 string,
	zipBytes []byte,
) (string, error) {
	if r.secrets == nil {
		return "", errGitArgoEncryption
	}
	payload := fmt.Sprintf(
		"%d/%s/%s\n%s",
		releaseID,
		commitSHA,
		archiveSHA256,
		base64.StdEncoding.EncodeToString(zipBytes),
	)
	return r.secrets.Encrypt(payload)
}

func (r *Repository) DecryptArgoGitArchive(
	snapshot db.ReleaseArgocdGitSnapshot,
) ([]byte, error) {
	if r.secrets == nil {
		return nil, errGitArgoEncryption
	}
	plain, err := r.secrets.Decrypt(snapshot.ArchiveCiphertext)
	if err != nil {
		return nil, err
	}
	prefix := fmt.Sprintf(
		"%d/%s/%s\n",
		snapshot.ReleaseID,
		snapshot.CommitSha,
		snapshot.ArchiveSha256,
	)
	encoded, ok := strings.CutPrefix(plain, prefix)
	if !ok {
		return nil, argocd.ErrChanged
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil ||
		int64(len(data)) != snapshot.ArchiveSize ||
		argocd.Digest(data) != snapshot.ArchiveSha256 {
		return nil, argocd.ErrChanged
	}
	return data, nil
}
