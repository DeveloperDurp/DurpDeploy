package oidc

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"durpdeploy/internal/db"
)

func TestIdentity_GuardedSyncRejectsStaleRoleFromAnotherConnection(
	t *testing.T,
) {
	// Given
	first, second := newConcurrentIdentityRepositories(t)
	ctx := context.Background()
	user := seedIdentityUser(t, first, db.CreateUserParams{
		Email: "person@example.com", PasswordHash: "hash",
		Name: "Person", Role: "admin",
	})
	identity := testIdentity()
	linkIdentity(t, first, identityLink{Identity: identity, UserID: user.ID})
	seedIdentitySession(t, first, identitySession{
		UserID: user.ID, ID: "stale-role-session",
	})
	if _, err := ResolveIdentity(ctx, second, identity); err != nil {
		t.Fatalf("concurrent role sync: %v", err)
	}

	// When
	err := first.WithTx(ctx, func(queries *db.Queries) error {
		_, updateErr := queries.UpdateOIDCUser(ctx, db.UpdateOIDCUserParams{
			ID: user.ID, Email: user.Email, Name: user.Name,
			Role: "admin", ExpectedRole: "admin",
		})
		return updateErr
	})

	// Then
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stale guarded update error = %v, want sql.ErrNoRows", err)
	}
	updated, err := second.Queries.GetUserByID(ctx, user.ID)
	if err != nil || updated.Role != "viewer" {
		t.Fatalf("user after stale update = %#v, %v", updated, err)
	}
	_, err = first.Queries.GetSession(ctx, db.GetSessionParams{
		ID: "stale-role-session", ExpiresAt: 0,
	})
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf(
			"session after role change error = %v, want sql.ErrNoRows",
			err,
		)
	}
}

func TestIdentity_GuardedSyncRollsBackOnEmailCollision(t *testing.T) {
	// Given
	repo := newIdentityRepository(t)
	ctx := context.Background()
	user := seedIdentityUser(t, repo, db.CreateUserParams{
		Email: "first@example.com", PasswordHash: "hash",
		Name: "First", Role: "admin",
	})
	seedIdentityUser(t, repo, db.CreateUserParams{
		Email: "second@example.com", PasswordHash: "hash",
		Name: "Second", Role: "viewer",
	})
	identity := testIdentity()
	identity.Email, identity.Name, identity.Role = "first@example.com", "First", RoleAdmin
	linkIdentity(t, repo, identityLink{Identity: identity, UserID: user.ID})
	seedIdentitySession(t, repo, identitySession{
		UserID: user.ID, ID: "collision-session",
	})
	colliding := identity
	colliding.Email, colliding.Name = "second@example.com", "Changed"
	colliding.Role, colliding.IssuedAt = RoleViewer, 2000

	// When
	_, err := ResolveIdentity(ctx, repo, colliding)

	// Then
	if !errors.Is(err, ErrIdentityConflict) {
		t.Fatalf("email collision error = %v, want ErrIdentityConflict", err)
	}
	unchanged, err := repo.Queries.GetUserByID(ctx, user.ID)
	if err != nil || unchanged.Email != "first@example.com" ||
		unchanged.Name != "First" || unchanged.Role != "admin" {
		t.Fatalf("user after collision = %#v, %v", unchanged, err)
	}
	if _, err := repo.Queries.GetSession(ctx, db.GetSessionParams{
		ID: "collision-session", ExpiresAt: 0,
	}); err != nil {
		t.Fatalf("session after collision lookup: %v", err)
	}
	identity.IssuedAt = 1500
	if _, err := ResolveIdentity(ctx, repo, identity); err != nil {
		t.Fatalf("resolve after rolled-back collision: %v", err)
	}
}
