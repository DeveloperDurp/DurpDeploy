package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/gitsteps"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/testutil/gitfixture"
)

func TestFetchGitCandidatePreservesPendingPreviewOnReadTimeout(
	t *testing.T,
) {
	conn, err := migrate.Run(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	repo := repository.New(conn)
	box, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo.SetSecretBox(box)

	remote := gitfixture.Start(t)
	sha1 := remote.Commit(t, map[string]string{
		".durpdeploy/argocd.yaml": "version: 1\nworkload_path: workloads\n",
		"workloads/cm.yaml":       "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: v1\n",
	})
	sha2 := remote.Commit(t, map[string]string{
		"workloads/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: v2\n",
	})
	repo.ArtifactClient.HTTP.Transport = remote.Transport

	sourceJSON, err := json.Marshal(repository.StoredGitStepSource{
		Source: gitsteps.Source{
			RepositoryURL: remote.URL,
			Branch:        "main",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	row := db.ProjectGitStep{
		ProjectID:             1,
		Generation:            "gen-1",
		SourceJson:            string(sourceJSON),
		PendingSha:            sha1,
		PendingSteps:          `[{"name":"old"}]`,
		PendingArgocdSnapshot: "encrypted-pending-v1",
	}
	h := NewStepHandler(repo)
	// Exercise the exact production scenario: outer ctx passed to
	// fetchGitCandidate stays live (ctx.Err() == nil), while FetchCommit
	// resolves sha2 != "" and its child timeout expires during the read
	// callback.
	var observedSHA string
	h.fetchCommit = func(
		_ context.Context,
		transport http.RoundTripper,
		source gitsteps.Source,
		known string,
		cred gitsteps.HTTPSCredential,
		_ func(sha string, reader *gitsteps.CommitReader) error,
	) (string, error) {
		childCtx := &triggerDeadlineContext{
			Context: t.Context(),
			done:    make(chan struct{}),
		}
		sha, fetchErr := gitsteps.FetchCommit(
			childCtx,
			transport,
			source,
			known,
			cred,
			func(_ string, reader *gitsteps.CommitReader) error {
				close(childCtx.done)
				childCtx.propagate()
				_, readErr := reader.ListTree("workloads", 10)
				return readErr
			},
		)
		observedSHA = sha
		return sha, fetchErr
	}

	var result db.SaveProjectGitCheckParams
	err = h.fetchGitCandidate(t.Context(), row, &result, false)
	if observedSHA != sha2 {
		t.Fatalf("FetchCommit resolved sha = %q, want %q", observedSHA, sha2)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf(
			"fetchGitCandidate err = %v, want wrapped context.DeadlineExceeded",
			err,
		)
	}
	if result.PendingSha != sha1 ||
		result.PendingSteps != `[{"name":"old"}]` ||
		result.PendingArgocdSnapshot != "encrypted-pending-v1" {
		t.Fatalf(
			"read timeout discarded pending preview: got (%q, %q, %q), want (%q, %q, %q)",
			result.PendingSha,
			result.PendingSteps,
			result.PendingArgocdSnapshot,
			sha1,
			`[{"name":"old"}]`,
			"encrypted-pending-v1",
		)
	}
}

type triggerDeadlineContext struct {
	context.Context
	done      chan struct{}
	propagate func()
}

func (c *triggerDeadlineContext) Done() <-chan struct{} { return c.done }

// FetchCommit derives one timeout context. Run its cancellation callback
// synchronously so ListTree cannot race a background cancellation goroutine.
func (c *triggerDeadlineContext) AfterFunc(f func()) func() bool {
	var stopped atomic.Bool
	c.propagate = func() {
		if !stopped.Swap(true) {
			f()
		}
	}
	return func() bool { return !stopped.Swap(true) }
}

func (c *triggerDeadlineContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return c.Context.Err()
	}
}
