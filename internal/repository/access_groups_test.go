package repository_test

import (
	"database/sql"
	"errors"
	"sync"
	"testing"

	"github.com/testcontainers/testcontainers-go"

	"durpdeploy/internal/db"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
)

func TestAccessGroupsAcrossDatabases(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		conn, err := migrate.Run(":memory:")
		if err != nil {
			t.Fatalf("migrate sqlite: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		runAccessGroupsContract(t, repository.New(conn))
	})

	testcontainers.SkipIfProviderIsNotHealthy(t)
	for _, backend := range []string{"PostgreSQL", "SQLServer"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			conn := repository.OpenRepositoryDatabase(t, backend)
			runAccessGroupsContract(t, repository.New(conn))
		})
	}
}

func runAccessGroupsContract(t *testing.T, repo *repository.Repository) {
	t.Helper()
	ctx := t.Context()

	user, err := repo.Queries.CreateUser(ctx, db.CreateUserParams{
		Email:        "team-member@example.test",
		PasswordHash: "",
		Name:         "Team Member",
		Role:         "maintainer",
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	otherUser, err := repo.Queries.CreateUser(ctx, db.CreateUserParams{
		Email:        "unrelated@example.test",
		PasswordHash: "",
		Name:         "Unrelated User",
		Role:         "viewer",
	})
	if err != nil {
		t.Fatalf("create other user: %v", err)
	}

	projA, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name:        "Payments API",
		Description: sql.NullString{String: "API", Valid: true},
	})
	if err != nil {
		t.Fatalf("create project A: %v", err)
	}
	projB, err := repo.Queries.CreateProject(ctx, db.CreateProjectParams{
		Name:        "Payments Worker",
		Description: sql.NullString{String: "Worker", Valid: true},
	})
	if err != nil {
		t.Fatalf("create project B: %v", err)
	}

	// Validation and normalized uniqueness.
	if _, err := repo.SaveAccessGroup(ctx, 0, "   ", ""); !errors.Is(
		err, repository.ErrAccessGroupName,
	) {
		t.Fatalf("empty group name err = %v, want ErrAccessGroupName", err)
	}
	group1, err := repo.SaveAccessGroup(
		ctx, 0, "Payments Team", "Owns payments services",
	)
	if err != nil {
		t.Fatalf("create group1: %v", err)
	}
	if _, err := repo.SaveAccessGroup(ctx, 0, "payments team", ""); err == nil {
		t.Fatal("expected duplicate normalized name error")
	}
	group2, err := repo.SaveAccessGroup(ctx, 0, "Ops Review", "Read-only ops")
	if err != nil {
		t.Fatalf("create group2: %v", err)
	}

	// Duplicate local membership fails cleanly.
	if _, err := repo.AddAccessGroupLocalMember(
		ctx, group1.ID, user.ID,
	); err != nil {
		t.Fatalf("add local member: %v", err)
	}
	if _, err := repo.AddAccessGroupLocalMember(
		ctx, group1.ID, user.ID,
	); err == nil {
		t.Fatal("expected duplicate local membership error")
	}

	// Assign group1 to projA (deployer) and projB (viewer).
	if _, err := repo.AssignProjectAccessGroup(
		ctx, projA.ID, group1.ID, "deployer",
	); err != nil {
		t.Fatalf("assign group1 to projA: %v", err)
	}
	if _, err := repo.AssignProjectAccessGroup(
		ctx, projB.ID, group1.ID, "viewer",
	); err != nil {
		t.Fatalf("assign group1 to projB: %v", err)
	}

	// Direct viewer grant on projA overlaps with group1 deployer grant -> deployer wins.
	if err := repo.Queries.AddProjectMember(ctx, db.AddProjectMemberParams{
		ProjectID: projA.ID, UserID: user.ID, Role: "viewer",
	}); err != nil {
		t.Fatalf("add direct member: %v", err)
	}

	// Create enabled OIDC mapping on group2 and assign group2 to projA as admin.
	mapping, err := repo.CreateOIDCAccessGroupMapping(
		ctx, group2.ID,
		"https://idp.example.test/o/durp/", "Exact-Ops-Group", true,
	)
	if err != nil {
		t.Fatalf("create OIDC mapping: %v", err)
	}
	if _, err := repo.Queries.AddAccessGroupOIDCMember(
		ctx,
		db.AddAccessGroupOIDCMemberParams{
			AccessGroupID: group2.ID,
			UserID:        user.ID,
			OidcMappingID: sql.NullInt64{Int64: mapping.ID, Valid: true},
		},
	); err != nil {
		t.Fatalf("add OIDC member: %v", err)
	}
	if _, err := repo.AssignProjectAccessGroup(
		ctx, projA.ID, group2.ID, "admin",
	); err != nil {
		t.Fatalf("assign group2 to projA: %v", err)
	}

	// Effective role on projA is min(global maintainer, project admin) = maintainer,
	// while ProjectRole retains the raw max grant (admin), with 3 sources.
	effA, err := repo.ListEffectiveProjectMembersWithSources(ctx, projA.ID)
	if err != nil {
		t.Fatalf("list effective A: %v", err)
	}
	if len(effA) != 1 || effA[0].UserID != user.ID ||
		effA[0].ProjectRole != "admin" || effA[0].Role != "maintainer" {
		t.Fatalf("unexpected effective A: %#v", effA)
	}
	if len(effA[0].Sources) != 3 {
		t.Fatalf("expected 3 sources on projA, got %#v", effA[0].Sources)
	}

	// Global viewer assigned project admin reports Role=viewer, ProjectRole=admin.
	if err := repo.Queries.AddProjectMember(ctx, db.AddProjectMemberParams{
		ProjectID: projB.ID, UserID: otherUser.ID, Role: "admin",
	}); err != nil {
		t.Fatalf("add global viewer direct admin: %v", err)
	}
	effB, err := repo.ListEffectiveProjectMembersWithSources(ctx, projB.ID)
	if err != nil {
		t.Fatalf("list effective B: %v", err)
	}
	var foundViewer *repository.EffectiveProjectMemberView
	for i := range effB {
		if effB[i].UserID == otherUser.ID {
			foundViewer = &effB[i]
		}
	}
	if foundViewer == nil || foundViewer.Role != "viewer" ||
		foundViewer.ProjectRole != "admin" {
		t.Fatalf("unexpected effective viewer on projB: %#v", foundViewer)
	}
	if err := repo.Queries.RemoveProjectMember(ctx, db.RemoveProjectMemberParams{
		ProjectID: projB.ID, UserID: otherUser.ID,
	}); err != nil {
		t.Fatalf("remove global viewer direct admin: %v", err)
	}

	// Unrelated user has no access.
	isMember, err := repo.Queries.IsEffectiveProjectMember(
		ctx, db.IsEffectiveProjectMemberParams{
			ProjectID: projA.ID, UserID: otherUser.ID,
		},
	)
	if err != nil || isMember != 0 {
		t.Fatalf("unrelated user access = %d, err = %v", isMember, err)
	}

	// Project list returns projA and projB exactly once (no duplicates from overlapping grants).
	projects, err := repo.Queries.ListProjectsForUser(ctx, user.ID)
	if err != nil {
		t.Fatalf("list projects for user: %v", err)
	}
	if len(projects) != 2 {
		t.Fatalf("expected 2 unique projects, got %d", len(projects))
	}

	// Disabling OIDC mapping immediately revokes its grant; local_group and direct remain.
	_, revoked, err := repo.UpdateOIDCAccessGroupMapping(
		ctx, group2.ID, mapping.ID,
		mapping.Issuer, mapping.ProviderGroup, false,
	)
	if err != nil || revoked != 1 {
		t.Fatalf("disable mapping revoked=%d err=%v", revoked, err)
	}
	gotA, err := repo.Queries.GetEffectiveProjectMember(
		ctx, db.GetEffectiveProjectMemberParams{
			ProjectID: projA.ID, UserID: user.ID,
		},
	)
	if err != nil || gotA.Role != "deployer" {
		t.Fatalf(
			"after disabling mapping role=%q err=%v, want deployer",
			gotA.Role,
			err,
		)
	}

	// Removing local member leaves direct viewer on projA and revokes projB completely.
	deleted, err := repo.RemoveAccessGroupLocalMember(ctx, group1.ID, user.ID)
	if err != nil || deleted != 1 {
		t.Fatalf("remove local member deleted=%d err=%v", deleted, err)
	}
	gotA, err = repo.Queries.GetEffectiveProjectMember(
		ctx, db.GetEffectiveProjectMemberParams{
			ProjectID: projA.ID, UserID: user.ID,
		},
	)
	if err != nil || gotA.Role != "viewer" {
		t.Fatalf(
			"after removing local member role=%q err=%v, want viewer",
			gotA.Role,
			err,
		)
	}
	isMemberB, err := repo.Queries.IsEffectiveProjectMember(
		ctx, db.IsEffectiveProjectMemberParams{
			ProjectID: projB.ID, UserID: user.ID,
		},
	)
	if err != nil || isMemberB != 0 {
		t.Fatalf(
			"expected projB inaccessible after last source removal, got %d err=%v",
			isMemberB,
			err,
		)
	}

	// Removing last direct grant removes projA access.
	if err := repo.Queries.RemoveProjectMember(ctx, db.RemoveProjectMemberParams{
		ProjectID: projA.ID, UserID: user.ID,
	}); err != nil {
		t.Fatalf("remove direct member: %v", err)
	}
	isMemberA, err := repo.Queries.IsEffectiveProjectMember(
		ctx, db.IsEffectiveProjectMemberParams{
			ProjectID: projA.ID, UserID: user.ID,
		},
	)
	if err != nil || isMemberA != 0 {
		t.Fatalf(
			"expected projA inaccessible after last source removal, got %d err=%v",
			isMemberA,
			err,
		)
	}

	// DeleteAccessGroup works cleanly across all 3 engines without cascade errors.
	if deletedGroups, err := repo.DeleteAccessGroup(ctx, group2.ID); err != nil ||
		deletedGroups != 1 {
		t.Fatalf("delete group2 deleted=%d err=%v", deletedGroups, err)
	}
	if deletedGroups, err := repo.DeleteAccessGroup(ctx, group1.ID); err != nil ||
		deletedGroups != 1 {
		t.Fatalf("delete group1 deleted=%d err=%v", deletedGroups, err)
	}
}

func TestOIDCMappingUpdateSerializesWithMemberSync(t *testing.T) {
	testcontainers.SkipIfProviderIsNotHealthy(t)
	for _, backend := range []string{"PostgreSQL", "SQLServer"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			repo := repository.New(
				repository.OpenRepositoryDatabase(t, backend),
			)
			user, err := repo.Queries.CreateUser(ctx, db.CreateUserParams{
				Email: "race@example.test", Name: "Race User", Role: "deployer",
			})
			if err != nil {
				t.Fatalf("create user: %v", err)
			}
			group, err := repo.SaveAccessGroup(ctx, 0, "race-group", "")
			if err != nil {
				t.Fatalf("create group: %v", err)
			}
			mapping, err := repo.CreateOIDCAccessGroupMapping(
				ctx, group.ID, "https://idp.example.test/", "Old-Group", true,
			)
			if err != nil {
				t.Fatalf("create mapping: %v", err)
			}

			// Run concurrent retarget/disable and serialized OIDC insert on two DB connections.
			var wg sync.WaitGroup
			wg.Add(2)
			var updateErr, syncErr error
			go func() {
				defer wg.Done()
				_, _, updateErr = repo.UpdateOIDCAccessGroupMapping(
					ctx, group.ID, mapping.ID,
					"https://idp.example.test/", "New-Group", true,
				)
			}()
			go func() {
				defer wg.Done()
				syncErr = repo.WithSerializableTx(
					ctx,
					func(q *db.Queries) error {
						enabled, qErr := q.ListEnabledOIDCAccessGroupMappingsByIssuer(
							ctx,
							"https://idp.example.test/",
						)
						if qErr != nil {
							return qErr
						}
						for _, m := range enabled {
							if m.ProviderGroup != "Old-Group" {
								continue
							}
							if _, addErr := q.AddAccessGroupOIDCMember(
								ctx,
								db.AddAccessGroupOIDCMemberParams{
									AccessGroupID: m.AccessGroupID,
									UserID:        user.ID,
									OidcMappingID: sql.NullInt64{
										Int64: m.ID,
										Valid: true,
									},
								},
							); addErr != nil {
								return addErr
							}
						}
						return nil
					},
				)
			}()
			wg.Wait()
			if updateErr != nil {
				t.Fatalf("update mapping err: %v", updateErr)
			}
			if syncErr != nil {
				t.Fatalf("sync tx err: %v", syncErr)
			}

			// After retarget to New-Group, Old-Group sync must NOT leave stale membership behind.
			members, err := repo.Queries.ListAccessGroupMembers(ctx, group.ID)
			if err != nil {
				t.Fatalf("list members: %v", err)
			}
			if len(members) != 0 {
				t.Fatalf(
					"stale OIDC membership survived concurrent retarget: %#v",
					members,
				)
			}
		})
	}
}

func TestToggleOIDCAccessGroupMappingRejectsStaleTarget(t *testing.T) {
	ctx := t.Context()
	conn, err := migrate.Run(":memory:")
	if err != nil {
		t.Fatalf("migrate sqlite: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	repo := repository.New(conn)

	group, err := repo.SaveAccessGroup(ctx, 0, "toggle-group", "")
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	mapping, err := repo.CreateOIDCAccessGroupMapping(
		ctx, group.ID, "https://idp.example.test/", "Old-Group", true,
	)
	if err != nil {
		t.Fatalf("create mapping: %v", err)
	}
	if _, _, err := repo.UpdateOIDCAccessGroupMapping(
		ctx, group.ID, mapping.ID,
		"https://idp.example.test/", "New-Group", false,
	); err != nil {
		t.Fatalf("retarget mapping: %v", err)
	}
	if _, _, err := repo.ToggleOIDCAccessGroupMapping(
		ctx, group.ID, mapping.ID,
		"https://idp.example.test/", "Old-Group", true,
	); !errors.Is(err, repository.ErrOIDCGroupMappingStale) {
		t.Fatalf("stale toggle err = %v, want ErrOIDCGroupMappingStale", err)
	}
	got, err := repo.Queries.GetOIDCAccessGroupMapping(
		ctx,
		db.GetOIDCAccessGroupMappingParams{
			AccessGroupID: group.ID,
			ID:            mapping.ID,
		},
	)
	if err != nil {
		t.Fatalf("get mapping: %v", err)
	}
	if got.ProviderGroup != "New-Group" || got.Enabled != 0 {
		t.Fatalf("stale toggle corrupted mapping: %#v", got)
	}
	toggled, _, err := repo.ToggleOIDCAccessGroupMapping(
		ctx, group.ID, mapping.ID,
		"https://idp.example.test/", "New-Group", true,
	)
	if err != nil {
		t.Fatalf("fresh toggle failed: %v", err)
	}
	if toggled.ProviderGroup != "New-Group" || toggled.Enabled != 1 {
		t.Fatalf("unexpected toggled mapping: %#v", toggled)
	}
}
