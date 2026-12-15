package main

import (
	"encoding/json"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/gitargocd"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/testutil/gitfixture"
)

func TestGitCredentialKeyRotation(t *testing.T) {
	f := newServerStateKeyFixture(t)
	ctx, q := t.Context(), f.repo.Queries
	credential := gitsteps.HTTPSCredential{
		Username: "fixture-reader", Password: "fixture-token",
	}
	remote := gitfixture.StartPrivate(
		t,
		credential.Username,
		credential.Password,
	)
	sha := remote.Commit(t, map[string]string{
		".durpdeploy/steps.yaml": "version: 1\nsteps: [{name: Rotate, script: run.sh}]\n",
		".durpdeploy/run.sh":     "echo rotated\n",
	})
	source := gitsteps.Source{RepositoryURL: remote.URL, Branch: "main"}
	f.repo.SetSecretBox(f.rotation.oldBox)
	ciphertext, err := f.repo.EncryptGitCredential(credential)
	if err != nil {
		t.Fatal(err)
	}
	record, err := json.Marshal(repository.StoredGitStepSource{
		Source: source, EncryptedCredential: ciphertext,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := q.CreateProjectGitSteps(ctx, db.CreateProjectGitStepsParams{
		ProjectID: 1, Generation: "first", SourceJson: string(record),
		NextCheckAt: 60,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.SetAppliedProjectGitSHA(ctx, db.SetAppliedProjectGitSHAParams{
		ProjectID: 1, AppliedSha: "applied", AppliedStepsRevision: "revision",
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.SaveProjectGitCheck(ctx, db.SaveProjectGitCheckParams{
		ProjectID: 1, Generation: "first", NextCheckAt: 60,
		CheckedAt: 55, PendingSha: sha, PendingSteps: "[]",
	}); err != nil {
		t.Fatal(err)
	}
	before, err := q.GetProjectGitSteps(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.rotate(t, true); err == nil {
		t.Fatal("plaintext rotation accepted encrypted Git credentials")
	}
	other, err := q.CreateProject(
		ctx,
		db.CreateProjectParams{Name: "other Git"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.CreateProjectGitSteps(ctx, db.CreateProjectGitStepsParams{
		ProjectID: other.ID, Generation: "other",
		SourceJson: `{"encrypted_credential":"invalid"}`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.rotate(t, false); err == nil {
		t.Fatal("rotating corrupt Git credentials succeeded")
	}
	unchanged, err := q.GetProjectGitSteps(ctx, 1)
	if err != nil || unchanged != before {
		t.Fatalf("failed rotation modified the first Git source: %v", err)
	}

	const legacy = `{"repository_url":"https://git.example.test/repo.git","branch":"main"}`
	if err := q.UpdateProjectGitSourceCiphertext(ctx,
		db.UpdateProjectGitSourceCiphertextParams{
			ProjectID: other.ID, SourceJson: legacy,
		}); err != nil {
		t.Fatal(err)
	}
	if err := f.rotate(t, false); err != nil {
		t.Fatal(err)
	}
	anonymous, err := q.GetProjectGitSteps(ctx, other.ID)
	if err != nil || anonymous.SourceJson != legacy {
		t.Fatalf("rotation changed the legacy Git source: %v", err)
	}
	after, err := q.GetProjectGitSteps(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	var saved repository.StoredGitStepSource
	if err := json.Unmarshal([]byte(after.SourceJson), &saved); err != nil {
		t.Fatal(err)
	}
	after.SourceJson = before.SourceJson
	if after != before || saved.Source != source {
		t.Fatal("key rotation changed Git source or check metadata")
	}
	if _, err := f.repo.DecryptGitCredential(saved.EncryptedCredential); err == nil {
		t.Fatal("old key can still decrypt the Git credential")
	}
	f.repo.SetSecretBox(f.rotation.newBox)
	rotated, err := f.repo.DecryptGitCredential(saved.EncryptedCredential)
	if err != nil || rotated != credential {
		t.Fatalf("new key cannot recover Git credentials: %v", err)
	}
	revision, err := gitsteps.Fetch(ctx, remote.Transport, source, "", rotated)
	if err != nil || revision.CommitSHA != sha || len(revision.Steps) != 1 {
		t.Fatalf("Git fetch after key rotation failed: %v", err)
	}
}

func TestGitArgoCDKeyRotation(t *testing.T) {
	f := newServerStateKeyFixture(t)
	ctx, q := t.Context(), f.repo.Queries
	credential := gitsteps.HTTPSCredential{
		Username: "argo-reader", Password: "argo-token",
	}
	f.repo.SetSecretBox(f.rotation.oldBox)
	credCipher, err := f.repo.EncryptGitCredential(credential)
	if err != nil {
		t.Fatal(err)
	}
	source := gitsteps.Source{
		RepositoryURL: "https://git.example.test/workloads.git",
		Branch:        "main",
	}
	record, err := json.Marshal(repository.StoredGitStepSource{
		Source: source, EncryptedCredential: credCipher,
	})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"cm.yaml": []byte(
			"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: rotated\n",
		),
	}
	zipBytes, archiveSHA, err := gitargocd.BuildWorkloadZIP(files)
	if err != nil {
		t.Fatal(err)
	}
	snap := gitargocd.Snapshot{
		Manifest: gitargocd.Manifest{
			Version:      1,
			WorkloadPath: "workloads",
			ManifestPath: ".",
		},
		Files:         files,
		ArchiveSHA256: archiveSHA,
		ArchiveSize:   int64(len(zipBytes)),
	}
	snapCipher, err := f.repo.EncryptGitArgoSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}
	const commitSHA = "0123456789abcdef0123456789abcdef01234567"
	if err := q.CreateProjectGitSteps(ctx, db.CreateProjectGitStepsParams{
		ProjectID: 1, Generation: "argo-gen", SourceJson: string(record),
		NextCheckAt: 60,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.SetAppliedProjectGitSHA(ctx, db.SetAppliedProjectGitSHAParams{
		ProjectID:             1,
		AppliedSha:            commitSHA,
		AppliedArgocdRevision: "rev-1",
		AppliedArgocdSnapshot: snapCipher,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.SaveProjectGitCheck(ctx, db.SaveProjectGitCheckParams{
		ProjectID: 1, Generation: "argo-gen", NextCheckAt: 60,
		CheckedAt: 55, PendingSha: commitSHA, PendingArgocdSnapshot: snapCipher,
	}); err != nil {
		t.Fatal(err)
	}
	rel, err := q.CreateRelease(ctx, db.CreateReleaseParams{
		ProjectID: 1, Version: "git-argo-rot-1", StepsJson: "[]",
	})
	if err != nil {
		t.Fatal(err)
	}
	archiveCipher, err := f.repo.EncryptArgoGitArchive(
		rel.ID, commitSHA, archiveSHA, zipBytes,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.CreateReleaseArgoGitSnapshot(ctx, db.CreateReleaseArgoGitSnapshotParams{
		ReleaseID: rel.ID, ProjectID: 1,
		RepositoryUrl: source.RepositoryURL, Branch: source.Branch,
		Folder: ".durpdeploy", CommitSha: commitSHA,
		WorkloadPath: "workloads", ManifestPathsJson: "{}",
		ArchiveSha256: archiveSHA,
		ArchiveSize:   int64(len(zipBytes)), ArchiveCiphertext: archiveCipher,
		CreatedAt: 100,
	}); err != nil {
		t.Fatal(err)
	}

	if err := f.rotate(t, true); err == nil {
		t.Fatal("plaintext rotation accepted encrypted Git ArgoCD state")
	}
	if err := f.rotate(t, false); err != nil {
		t.Fatalf("key rotation failed: %v", err)
	}
	after, err := q.GetProjectGitSteps(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	var saved repository.StoredGitStepSource
	if err := json.Unmarshal([]byte(after.SourceJson), &saved); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.DecryptGitCredential(saved.EncryptedCredential); err == nil {
		t.Fatal("old key still decrypts Git ArgoCD credential")
	}
	if _, err := f.repo.DecryptGitArgoSnapshot(after.AppliedArgocdSnapshot); err == nil {
		t.Fatal("old key still decrypts Git ArgoCD applied snapshot")
	}
	f.repo.SetSecretBox(f.rotation.newBox)
	gotCred, err := f.repo.DecryptGitCredential(saved.EncryptedCredential)
	if err != nil || gotCred != credential {
		t.Fatalf("new key failed to decrypt credential: %v", err)
	}
	gotSnap, err := f.repo.DecryptGitArgoSnapshot(after.AppliedArgocdSnapshot)
	if err != nil || gotSnap.ArchiveSHA256 != archiveSHA {
		t.Fatalf("new key failed to decrypt applied snapshot: %v", err)
	}
	gotPending, err := f.repo.DecryptGitArgoSnapshot(
		after.PendingArgocdSnapshot,
	)
	if err != nil || gotPending.ArchiveSHA256 != archiveSHA {
		t.Fatalf("new key failed to decrypt pending snapshot: %v", err)
	}
	relSnap, err := q.GetReleaseArgoGitSnapshot(ctx, rel.ID)
	if err != nil {
		t.Fatal(err)
	}
	gotZip, err := f.repo.DecryptArgoGitArchive(relSnap)
	if err != nil || string(gotZip) != string(zipBytes) {
		t.Fatalf("new key failed to decrypt release archive: %v", err)
	}
}
