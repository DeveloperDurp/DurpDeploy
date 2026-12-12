package main

import (
	"encoding/json"
	"testing"

	"durpdeploy/internal/db"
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
