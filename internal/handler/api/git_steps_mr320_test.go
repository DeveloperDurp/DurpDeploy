package api

import (
	"context"
	"net/http"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/testutil/sqlitefixture"
)

func TestGitPlanFromSourceRejectsUnreadableAppliedArgoSnapshot(t *testing.T) {
	conn := sqlitefixture.Memory(t)
	repo := repository.New(conn)
	h := &StepHandler{repo: repo}

	row := db.ProjectGitStep{
		ProjectID:             1,
		Generation:            "gen1",
		SourceJson:            `{"repository_url":"https://example.invalid/repo.git","branch":"main","folder":"."}`,
		PendingSha:            "deadbeef",
		PendingSteps:          `[]`,
		AppliedArgocdSnapshot: "not-valid-ciphertext",
	}
	if _, err := h.gitPlanFromSource(
		t.Context(), repo.Queries, row, false,
	); err == nil {
		t.Fatal("expected error when AppliedArgocdSnapshot cannot be decrypted")
	}
}

func TestFetchGitCandidateFailsClosedAndClearsPendingOnBadSnapshot(
	t *testing.T,
) {
	conn := sqlitefixture.Memory(t)
	repo := repository.New(conn)
	called := false
	h := &StepHandler{
		repo: repo,
		fetchCommit: func(
			context.Context, http.RoundTripper, gitsteps.Source, string,
			gitsteps.HTTPSCredential, func(string, *gitsteps.CommitReader) error,
		) (string, error) {
			called = true
			return "", nil
		},
	}
	row := db.ProjectGitStep{
		ProjectID:             1,
		Generation:            "gen1",
		SourceJson:            `{"source":{"repository_url":"https://example.invalid/repo.git","branch":"main","folder":"."}}`,
		PendingSha:            "deadbeef",
		PendingSteps:          `[]`,
		PendingArgocdSnapshot: "stale-argo",
		AppliedArgocdSnapshot: "not-valid-ciphertext",
	}
	result := db.SaveProjectGitCheckParams{
		ProjectID:             1,
		PendingSha:            row.PendingSha,
		PendingSteps:          row.PendingSteps,
		PendingArgocdSnapshot: row.PendingArgocdSnapshot,
	}
	if err := h.fetchGitCandidate(t.Context(), row, &result, false); err == nil {
		t.Fatal("expected error on unreadable AppliedArgocdSnapshot")
	}
	if called {
		t.Fatal(
			"fetchCommit must not run when AppliedArgocdSnapshot fails to decrypt",
		)
	}
	if result.PendingSha != "" || result.PendingSteps != "" ||
		result.PendingArgocdSnapshot != "" {
		t.Fatalf("pending candidate not cleared: %+v", result)
	}
}
