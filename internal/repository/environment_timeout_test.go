package repository

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/testutil/sqlitefixture"
)

func TestUpdateEnvironmentTimeoutOnly(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	otherKey := make([]byte, 32)
	if _, err := rand.Read(otherKey); err != nil {
		t.Fatal(err)
	}
	box, err := secret.NewBox(key)
	if err != nil {
		t.Fatal(err)
	}
	otherBox, err := secret.NewBox(otherKey)
	if err != nil {
		t.Fatal(err)
	}

	repo := New(sqlitefixture.Memory(t))
	repo.SetSecretBox(box)

	if _, err := repo.UpdateEnvironmentTimeoutOnly(
		t.Context(),
		db.UpdateEnvironmentParams{
			ID:                         999,
			Name:                       "missing",
			VerificationTimeoutSeconds: 30,
		},
	); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing env err = %v, want sql.ErrNoRows", err)
	}

	env, err := repo.CreateEnvironment(t.Context(), db.CreateEnvironmentParams{
		Name:                       "prod",
		VerificationType:           "http",
		VerificationTarget:         "https://example.invalid/health",
		VerificationTimeoutSeconds: 15,
	})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := repo.UpdateEnvironmentTimeoutOnly(
		t.Context(),
		db.UpdateEnvironmentParams{
			ID:                         env.ID,
			Name:                       "prod-renamed",
			VerificationTimeoutSeconds: 60,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "prod-renamed" ||
		updated.VerificationTimeoutSeconds != 60 ||
		updated.VerificationType != "http" ||
		updated.VerificationTarget != "https://example.invalid/health" {
		t.Fatalf("unexpected updated env: %+v", updated)
	}

	// Unreadable encrypted target must fail and roll back the timeout change.
	repo.SetSecretBox(otherBox)
	if _, err := repo.UpdateEnvironmentTimeoutOnly(
		t.Context(),
		db.UpdateEnvironmentParams{
			ID:                         env.ID,
			Name:                       "should-rollback",
			VerificationTimeoutSeconds: 120,
		},
	); err == nil {
		t.Fatal("expected decryption failure on unreadable verification target")
	}
	repo.SetSecretBox(box)
	after, err := repo.GetEnvironment(t.Context(), env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Name != "prod-renamed" || after.VerificationTimeoutSeconds != 60 {
		t.Fatalf("update committed despite decrypt error: %+v", after)
	}
}
