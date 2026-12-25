package oidc

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestIdentity_ResolvesOneUserWhenConcurrent(t *testing.T) {
	// Given
	repo := newIdentityRepository(t)
	identity := testIdentity()
	start := make(chan struct{})
	results := make(chan identityResult, 2)
	var workers sync.WaitGroup
	for i := range 2 {
		workerIdentity := identity
		workerIdentity.IssuedAt += int64(i)
		workers.Go(func() {
			<-start
			user, err := ResolveIdentity(
				context.Background(), repo, workerIdentity,
			)
			results <- identityResult{userID: user.ID, err: err}
		})
	}

	// When
	close(start)
	workers.Wait()
	close(results)

	// Then
	var userID int64
	succeeded := 0
	for result := range results {
		if errors.Is(result.err, ErrIdentityStale) {
			continue
		}
		if result.err != nil {
			t.Fatalf("concurrent resolve identity: %v", result.err)
		}
		succeeded++
		if userID == 0 {
			userID = result.userID
		}
		if result.userID != userID {
			t.Fatalf("resolved user ID = %d, want %d", result.userID, userID)
		}
	}
	if succeeded == 0 || userID == 0 || countOIDCIdentities(t, repo) != 1 {
		t.Fatalf(
			"concurrent resolution user ID = %d, identities = %d",
			userID,
			countOIDCIdentities(t, repo),
		)
	}
}

type identityResult struct {
	userID int64
	err    error
}
