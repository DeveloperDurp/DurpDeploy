package oidc

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sync"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
)

func TestParseClaimsRetainsExactGroups(t *testing.T) {
	raw := []byte(`{
		"sub": "user-1",
		"email": "alice@example.test",
		"email_verified": true,
		"name": "Alice",
		"custom_groups": ["app-deployer", "Payments-Team", "unmapped-group"]
	}`)
	mapping := GroupMapping{
		ClaimName:  "custom_groups",
		Admin:      "app-admin",
		Maintainer: "app-maintainer",
		Deployer:   "app-deployer",
		Viewer:     "app-viewer",
	}
	identity, err := ParseClaims(
		raw,
		"https://idp.example.test/",
		mapping,
		false,
	)
	if err != nil {
		t.Fatalf("ParseClaims() error = %v", err)
	}
	want := []string{"app-deployer", "Payments-Team", "unmapped-group"}
	if !slices.Equal(identity.Groups, want) {
		t.Fatalf("Groups = %v, want %v", identity.Groups, want)
	}
}

func TestResolveIdentityWithSyncAccessGroups(t *testing.T) {
	ctx := t.Context()
	conn, err := migrate.Run(":memory:")
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	repo := repository.New(conn)

	const issuerA = "https://idp-a.example.test/"
	const issuerB = "https://idp-b.example.test/"

	paymentsGroup, err := repo.SaveAccessGroup(ctx, 0, "payments", "")
	if err != nil {
		t.Fatalf("create payments group: %v", err)
	}
	opsGroup, err := repo.SaveAccessGroup(ctx, 0, "ops", "")
	if err != nil {
		t.Fatalf("create ops group: %v", err)
	}
	disabledGroup, err := repo.SaveAccessGroup(ctx, 0, "disabled", "")
	if err != nil {
		t.Fatalf("create disabled group: %v", err)
	}

	if _, err := repo.CreateOIDCAccessGroupMapping(
		ctx, paymentsGroup.ID, issuerA, "Payments-Team", true,
	); err != nil {
		t.Fatalf("map payments: %v", err)
	}
	if _, err := repo.CreateOIDCAccessGroupMapping(
		ctx, opsGroup.ID, issuerA, "Ops-Team", true,
	); err != nil {
		t.Fatalf("map ops: %v", err)
	}
	if _, err := repo.CreateOIDCAccessGroupMapping(
		ctx, disabledGroup.ID, issuerA, "Disabled-Team", false,
	); err != nil {
		t.Fatalf("map disabled: %v", err)
	}
	otherIssuerMapping, err := repo.CreateOIDCAccessGroupMapping(
		ctx, opsGroup.ID, issuerB, "Other-Issuer-Ops", true,
	)
	if err != nil {
		t.Fatalf("map issuerB: %v", err)
	}

	// First login: case mismatch ("payments-team") must NOT match "Payments-Team";
	// unmapped and disabled groups must NOT grant membership.
	identity := ClaimIdentity{
		Issuer:  issuerA,
		Subject: "sub-1",
		Email:   "alice@example.test",
		Name:    "Alice",
		Role:    RoleDeployer,
		Groups: []string{
			"payments-team",
			"Disabled-Team",
			"unmapped",
			"Ops-Team",
		},
		IssuedAt: 1000,
	}
	user, syncResult, err := ResolveIdentityWithSync(ctx, repo, identity)
	if err != nil {
		t.Fatalf("first login: %v", err)
	}
	if !slices.Equal(syncResult.AddedGroupIDs, []int64{opsGroup.ID}) {
		t.Fatalf("added=%v want=[%d]", syncResult.AddedGroupIDs, opsGroup.ID)
	}

	// Add independent local membership to paymentsGroup and an issuerB OIDC row.
	if _, err := repo.AddAccessGroupLocalMember(
		ctx, paymentsGroup.ID, user.ID,
	); err != nil {
		t.Fatalf("add local member: %v", err)
	}
	if _, err := repo.Queries.AddAccessGroupOIDCMember(
		ctx,
		db.AddAccessGroupOIDCMemberParams{
			AccessGroupID: opsGroup.ID,
			UserID:        user.ID,
			OidcMappingID: sql.NullInt64{
				Int64: otherIssuerMapping.ID,
				Valid: true,
			},
		},
	); err != nil {
		t.Fatalf("add issuerB member: %v", err)
	}

	// Second login: Ops-Team removed, exact Payments-Team added.
	identity.Groups = []string{"Payments-Team"}
	identity.IssuedAt = 2000
	_, syncResult, err = ResolveIdentityWithSync(ctx, repo, identity)
	if err != nil {
		t.Fatalf("second login: %v", err)
	}
	if !slices.Equal(syncResult.AddedGroupIDs, []int64{paymentsGroup.ID}) {
		t.Fatalf(
			"added=%v want=[%d]",
			syncResult.AddedGroupIDs,
			paymentsGroup.ID,
		)
	}
	if !slices.Equal(syncResult.RemovedGroupIDs, []int64{opsGroup.ID}) {
		t.Fatalf(
			"removed=%v want=[%d]",
			syncResult.RemovedGroupIDs,
			opsGroup.ID,
		)
	}

	// Local membership in paymentsGroup must still exist alongside the new OIDC row.
	paymentsMembers, err := repo.Queries.ListAccessGroupMembers(
		ctx, paymentsGroup.ID,
	)
	if err != nil {
		t.Fatalf("list payments members: %v", err)
	}
	if len(paymentsMembers) != 2 {
		t.Fatalf(
			"expected local + oidc rows in payments, got %#v",
			paymentsMembers,
		)
	}

	// IssuerB membership in opsGroup must remain untouched.
	opsMembers, err := repo.Queries.ListAccessGroupMembers(ctx, opsGroup.ID)
	if err != nil {
		t.Fatalf("list ops members: %v", err)
	}
	if len(opsMembers) != 1 || !opsMembers[0].OidcIssuer.Valid ||
		opsMembers[0].OidcIssuer.String != issuerB {
		t.Fatalf("expected issuerB row preserved, got %#v", opsMembers)
	}

	// Failed session issuance must roll back OIDC group membership sync.
	identity.Groups = []string{"Ops-Team"}
	identity.IssuedAt = 3000
	_, _, err = ResolveIdentityWithSession(
		ctx, repo, identity,
		func(context.Context, *db.Queries, db.User) error {
			return errors.New("simulated session failure")
		},
	)
	if err == nil {
		t.Fatal("expected ResolveIdentityWithSession to fail")
	}
	afterFail, err := repo.Queries.ListAccessGroupMembers(ctx, opsGroup.ID)
	if err != nil {
		t.Fatalf("list ops members after failed login: %v", err)
	}
	if len(afterFail) != 1 || !afterFail[0].OidcIssuer.Valid ||
		afterFail[0].OidcIssuer.String != issuerB {
		t.Fatalf("failed login leaked group sync change: %#v", afterFail)
	}
}

func TestOIDCResolveSerializesWithMappingUpdate(t *testing.T) {
	ctx := t.Context()
	first, second := newConcurrentIdentityRepositories(t)
	group, err := first.SaveAccessGroup(ctx, 0, "oidc-race", "")
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	mapping, err := first.CreateOIDCAccessGroupMapping(
		ctx, group.ID, "https://idp.example.test/", "Old-Group", true,
	)
	if err != nil {
		t.Fatalf("create mapping: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	var updateErr, loginErr error
	go func() {
		defer wg.Done()
		_, _, updateErr = first.UpdateOIDCAccessGroupMapping(
			ctx, group.ID, mapping.ID,
			"https://idp.example.test/", "New-Group", true,
		)
	}()
	go func() {
		defer wg.Done()
		_, _, loginErr = ResolveIdentityWithSync(
			ctx,
			second,
			ClaimIdentity{
				Issuer:   "https://idp.example.test/",
				Subject:  "race-sub",
				Email:    "race@example.test",
				Name:     "Race User",
				Role:     RoleDeployer,
				Groups:   []string{"Old-Group"},
				IssuedAt: 1000,
			},
		)
	}()
	wg.Wait()
	if updateErr != nil {
		t.Fatalf("update mapping err: %v", updateErr)
	}
	if loginErr != nil {
		t.Fatalf("login sync err: %v", loginErr)
	}

	// After retarget to New-Group, Old-Group login must leave zero members.
	members, err := first.Queries.ListAccessGroupMembers(ctx, group.ID)
	if err != nil {
		t.Fatalf("list members: %v", err)
	}
	if len(members) != 0 {
		t.Fatalf(
			"stale OIDC membership survived concurrent retarget: %#v",
			members,
		)
	}
}

func TestResolveIdentityRejectsStaleGroupSnapshot(t *testing.T) {
	ctx := t.Context()
	conn, err := migrate.Run(":memory:")
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	repo := repository.New(conn)

	const issuer = "https://idp-stale.example.test/"
	group, err := repo.SaveAccessGroup(ctx, 0, "payments", "")
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	if _, err := repo.CreateOIDCAccessGroupMapping(
		ctx, group.ID, issuer, "Payments-Team", true,
	); err != nil {
		t.Fatalf("create mapping: %v", err)
	}

	// Newer snapshot commits WITHOUT Payments-Team.
	newer := ClaimIdentity{
		Issuer:   issuer,
		Subject:  "stale-sub",
		Email:    "stale@example.test",
		Name:     "Stale User",
		Role:     RoleDeployer,
		Groups:   []string{},
		IssuedAt: 2000,
	}
	if _, _, err := ResolveIdentityWithSync(ctx, repo, newer); err != nil {
		t.Fatalf("newer login failed: %v", err)
	}

	// Older snapshot carrying Payments-Team must be rejected and leave group empty.
	older := newer
	older.Groups = []string{"Payments-Team"}
	older.IssuedAt = 1000
	if _, _, err := ResolveIdentityWithSync(ctx, repo, older); !errors.Is(
		err, ErrIdentityStale,
	) {
		t.Fatalf("older login err = %v, want ErrIdentityStale", err)
	}

	// Equal timestamp must also be rejected (1s OIDC resolution).
	equal := newer
	equal.Groups = []string{"Payments-Team"}
	if _, _, err := ResolveIdentityWithSync(ctx, repo, equal); !errors.Is(
		err, ErrIdentityStale,
	) {
		t.Fatalf("equal-iat login err = %v, want ErrIdentityStale", err)
	}

	// Missing timestamp (0) and fractional iat claim must be rejected.
	missing := newer
	missing.Groups = []string{"Payments-Team"}
	missing.IssuedAt = 0
	if _, _, err := ResolveIdentityWithSync(ctx, repo, missing); !errors.Is(
		err, ErrIdentityStale,
	) {
		t.Fatalf("missing-iat login err = %v, want ErrIdentityStale", err)
	}
	rawFrac := []byte(`{
		"sub": "frac-1",
		"email": "frac@example.test",
		"email_verified": true,
		"groups": ["app-deployer"],
		"iat": 2000.5
	}`)
	parsedFrac, err := ParseClaims(
		rawFrac, issuer,
		GroupMapping{
			ClaimName:  "groups",
			Admin:      "app-admin",
			Maintainer: "app-maintainer",
			Deployer:   "app-deployer",
			Viewer:     "app-viewer",
		},
		false,
	)
	if err != nil {
		t.Fatalf("ParseClaims fractional iat unexpected err: %v", err)
	}
	if parsedFrac.IssuedAt != 0 {
		t.Fatalf("fractional iat parsed as %d, want 0", parsedFrac.IssuedAt)
	}

	// auth_time alone (without iat) must NOT be accepted as token issuance time.
	rawAuthTimeOnly := []byte(`{
		"sub": "at-1",
		"email": "at@example.test",
		"email_verified": true,
		"groups": ["app-deployer"],
		"auth_time": 9999
	}`)
	parsedAuthTime, err := ParseClaims(
		rawAuthTimeOnly, issuer,
		GroupMapping{
			ClaimName:  "groups",
			Admin:      "app-admin",
			Maintainer: "app-maintainer",
			Deployer:   "app-deployer",
			Viewer:     "app-viewer",
		},
		false,
	)
	if err != nil {
		t.Fatalf("ParseClaims auth_time-only unexpected err: %v", err)
	}
	if parsedAuthTime.IssuedAt != 0 {
		t.Fatalf(
			"auth_time fallback populated IssuedAt = %d, want 0",
			parsedAuthTime.IssuedAt,
		)
	}
	if _, _, err := ResolveIdentityWithSync(
		ctx, repo, parsedAuthTime,
	); !errors.Is(err, ErrIdentityStale) {
		t.Fatalf("auth_time-only login err = %v, want ErrIdentityStale", err)
	}

	members, err := repo.Queries.ListAccessGroupMembers(ctx, group.ID)
	if err != nil {
		t.Fatalf("list members: %v", err)
	}
	if len(members) != 0 {
		t.Fatalf("stale snapshot restored revoked membership: %#v", members)
	}
}
