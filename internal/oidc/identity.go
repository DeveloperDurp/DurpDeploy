package oidc

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

var (
	ErrIdentityAmbiguous = errors.New("ambiguous OIDC email identity")
	ErrIdentityConflict  = errors.New("OIDC identity conflict")
	ErrIdentityInvalid   = errors.New("invalid OIDC identity")
	ErrIdentityStale     = errors.New("stale OIDC claim snapshot")
	errIdentityRetry     = errors.New("retry OIDC identity resolution")
)

const identityResolveAttempts = 3

// GroupSyncResult summarizes OIDC access-group membership changes applied
// during login without retaining raw claims or provider group strings.
type GroupSyncResult struct {
	AddedGroupIDs   []int64
	RemovedGroupIDs []int64
}

// ResolveIdentity resolves a ClaimIdentity returned by ParseClaims to one local user.
func ResolveIdentity(
	ctx context.Context,
	repo *repository.Repository,
	identity ClaimIdentity,
) (db.User, error) {
	user, _, err := ResolveIdentityWithSync(ctx, repo, identity)
	return user, err
}

// ResolveIdentityWithSync resolves an OIDC identity and synchronizes mapped
// access-group memberships in the same transaction before session issuance.
func ResolveIdentityWithSync(
	ctx context.Context,
	repo *repository.Repository,
	identity ClaimIdentity,
) (db.User, GroupSyncResult, error) {
	return ResolveIdentityWithSession(ctx, repo, identity, nil)
}

// ResolveIdentityWithSession resolves an OIDC identity, synchronizes mapped
// access-group memberships, and runs beforeCommit (e.g. session issuance) in
// the same serializable transaction so login failures roll back access changes.
func ResolveIdentityWithSession(
	ctx context.Context,
	repo *repository.Repository,
	identity ClaimIdentity,
	beforeCommit func(context.Context, *db.Queries, db.User) error,
) (db.User, GroupSyncResult, error) {
	switch identity.Role {
	case RoleAdmin, RoleMaintainer, RoleDeployer, RoleViewer:
	default:
		return db.User{}, GroupSyncResult{}, ErrIdentityInvalid
	}

	var retryErr error
	for range identityResolveAttempts {
		resolved, syncResult, err := resolveIdentity(
			ctx, repo, identity, beforeCommit,
		)
		if !errors.Is(err, errIdentityRetry) {
			return resolved, syncResult, err
		}
		retryErr = err
	}
	return db.User{}, GroupSyncResult{}, fmt.Errorf(
		"resolve OIDC identity after retry: %w",
		retryErr,
	)
}

func resolveIdentity(
	ctx context.Context,
	repo *repository.Repository,
	identity ClaimIdentity,
	beforeCommit func(context.Context, *db.Queries, db.User) error,
) (db.User, GroupSyncResult, error) {
	var resolved db.User
	var syncResult GroupSyncResult
	if err := repo.WithSerializableTx(ctx, func(queries *db.Queries) error {
		syncResult = GroupSyncResult{}
		identityRow, err := queries.GetOIDCIdentity(
			ctx,
			db.GetOIDCIdentityParams{
				Issuer: identity.Issuer, Subject: identity.Subject,
			},
		)
		var user db.User
		switch {
		case err == nil:
			user, err = queries.GetUserByID(ctx, identityRow.UserID)
			if err != nil {
				return fmt.Errorf("get identity user: %w", err)
			}
		case errors.Is(err, sql.ErrNoRows):
			if err := linkIdentityUser(ctx, queries, identity, &user); err != nil {
				return err
			}
		default:
			return fmt.Errorf("get OIDC identity: %w", err)
		}

		if identity.IssuedAt <= 0 {
			return ErrIdentityStale
		}
		updated, iatErr := queries.UpdateOIDCIdentityGroupSyncIAT(
			ctx,
			db.UpdateOIDCIdentityGroupSyncIATParams{
				IssuedAt: identity.IssuedAt,
				Issuer:   identity.Issuer,
				Subject:  identity.Subject,
			},
		)
		if iatErr != nil {
			return fmt.Errorf("record OIDC snapshot timestamp: %w", iatErr)
		}
		if updated == 0 {
			return ErrIdentityStale
		}

		if err := synchronizeIdentityUser(
			ctx, queries, identity, user, &resolved,
		); err != nil {
			return err
		}
		var syncErr error
		syncResult, syncErr = syncOIDCAccessGroups(
			ctx, queries, identity, resolved.ID,
		)
		if syncErr != nil {
			return syncErr
		}
		if beforeCommit != nil {
			return beforeCommit(ctx, queries, resolved)
		}
		return nil
	}); err != nil {
		return db.User{}, GroupSyncResult{}, fmt.Errorf(
			"resolve OIDC identity: %w", err,
		)
	}
	return resolved, syncResult, nil
}

func syncOIDCAccessGroups(
	ctx context.Context,
	queries *db.Queries,
	identity ClaimIdentity,
	userID int64,
) (GroupSyncResult, error) {
	if identity.Issuer == "" {
		return GroupSyncResult{}, nil
	}
	claimGroups := make(map[string]struct{}, len(identity.Groups))
	for _, group := range identity.Groups {
		if group != "" {
			claimGroups[group] = struct{}{}
		}
	}
	mappings, err := queries.ListEnabledOIDCAccessGroupMappingsByIssuer(
		ctx, identity.Issuer,
	)
	if err != nil {
		return GroupSyncResult{}, fmt.Errorf(
			"list OIDC access group mappings: %w", err,
		)
	}
	desired := make(map[int64]db.OidcAccessGroupMapping)
	for _, mapping := range mappings {
		if _, ok := claimGroups[mapping.ProviderGroup]; ok {
			desired[mapping.ID] = mapping
		}
	}
	existing, err := queries.ListUserOIDCAccessGroupMembersByIssuer(
		ctx,
		db.ListUserOIDCAccessGroupMembersByIssuerParams{
			UserID: userID,
			Issuer: identity.Issuer,
		},
	)
	if err != nil {
		return GroupSyncResult{}, fmt.Errorf(
			"list OIDC access group memberships: %w", err,
		)
	}

	var result GroupSyncResult
	present := make(map[int64]bool, len(existing))
	for _, row := range existing {
		if !row.OidcMappingID.Valid {
			continue
		}
		mappingID := row.OidcMappingID.Int64
		if _, keep := desired[mappingID]; keep && row.Enabled == 1 {
			present[mappingID] = true
			continue
		}
		deleted, err := queries.DeleteAccessGroupOIDCMemberByID(ctx, row.ID)
		if err != nil {
			return GroupSyncResult{}, fmt.Errorf(
				"remove OIDC access group membership: %w", err,
			)
		}
		if deleted > 0 {
			result.RemovedGroupIDs = append(
				result.RemovedGroupIDs, row.AccessGroupID,
			)
		}
	}
	for _, mapping := range mappings {
		if _, ok := desired[mapping.ID]; !ok || present[mapping.ID] {
			continue
		}
		if _, err := queries.AddAccessGroupOIDCMember(
			ctx,
			db.AddAccessGroupOIDCMemberParams{
				AccessGroupID: mapping.AccessGroupID,
				UserID:        userID,
				OidcMappingID: sql.NullInt64{Int64: mapping.ID, Valid: true},
			},
		); err != nil {
			if isUniqueConstraint(err) {
				continue
			}
			return GroupSyncResult{}, fmt.Errorf(
				"add OIDC access group membership: %w", err,
			)
		}
		result.AddedGroupIDs = append(
			result.AddedGroupIDs, mapping.AccessGroupID,
		)
	}
	return result, nil
}

func linkIdentityUser(
	ctx context.Context,
	queries *db.Queries,
	identity ClaimIdentity,
	linkedUser *db.User,
) error {
	var user db.User
	var err error
	userID, found, findErr := findUserIDByEmail(
		ctx,
		queries,
		identity.Email,
	)
	if findErr != nil {
		return findErr
	}
	if found {
		user, err = queries.GetUserByID(ctx, userID)
		if err != nil {
			return fmt.Errorf("get matched email user: %w", err)
		}
	} else {
		user, err = queries.CreateUser(ctx, db.CreateUserParams{
			Email: identity.Email, PasswordHash: "", Name: identity.Name,
			Role: string(identity.Role),
		})
		if err != nil {
			if !isUniqueConstraint(err) {
				return fmt.Errorf("create JIT user: %w", err)
			}
			userID, found, findErr = findUserIDByEmail(
				ctx,
				queries,
				identity.Email,
			)
			if findErr != nil {
				return findErr
			}
			if !found {
				return fmt.Errorf("create JIT user: %w", err)
			}
			user, findErr = queries.GetUserByID(ctx, userID)
			if findErr != nil {
				return fmt.Errorf("get raced JIT user: %w", findErr)
			}
		}
	}

	_, err = queries.CreateOIDCIdentity(
		ctx,
		db.CreateOIDCIdentityParams{
			Issuer: identity.Issuer, Subject: identity.Subject, UserID: user.ID,
		},
	)
	if err != nil {
		if !isUniqueConstraint(err) {
			return fmt.Errorf("create OIDC identity: %w", err)
		}
		existing, readErr := queries.GetOIDCIdentity(
			ctx,
			db.GetOIDCIdentityParams{
				Issuer: identity.Issuer, Subject: identity.Subject,
			},
		)
		switch {
		case readErr == nil && existing.UserID == user.ID:
		case readErr == nil:
			return ErrIdentityConflict
		case errors.Is(readErr, sql.ErrNoRows):
			return ErrIdentityConflict
		default:
			return fmt.Errorf("reread OIDC identity: %w", readErr)
		}
	}
	*linkedUser = user
	return nil
}

func synchronizeIdentityUser(
	ctx context.Context,
	queries *db.Queries,
	identity ClaimIdentity,
	user db.User,
	resolved *db.User,
) error {
	matchedUserID, found, err := findUserIDByEmail(
		ctx,
		queries,
		identity.Email,
	)
	if err != nil {
		return err
	}
	if found && matchedUserID != user.ID {
		return ErrIdentityConflict
	}

	roleChanged := user.Role != string(identity.Role)
	*resolved, err = queries.UpdateOIDCUser(ctx, db.UpdateOIDCUserParams{
		Email: identity.Email, Name: identity.Name, Role: string(identity.Role),
		ID: user.ID, ExpectedRole: user.Role,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return errIdentityRetry
	}
	if err != nil {
		if isUniqueConstraint(err) {
			racedUserID, racedFound, findErr := findUserIDByEmail(
				ctx,
				queries,
				identity.Email,
			)
			if findErr != nil {
				return findErr
			}
			if racedFound && racedUserID != user.ID {
				return ErrIdentityConflict
			}
		}
		return fmt.Errorf("synchronize OIDC user claims: %w", err)
	}
	if roleChanged {
		if err := auth.InvalidateBrowserAuthInTx(ctx, queries, user.ID); err != nil {
			return fmt.Errorf("invalidate browser authentication: %w", err)
		}
	}
	return nil
}

func findUserIDByEmail(
	ctx context.Context,
	queries *db.Queries,
	email string,
) (int64, bool, error) {
	// ponytail: O(n) small-team email lookup; add a case-folded unique index/query if user counts make callback latency matter.
	users, err := queries.ListUsers(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("list users for email link: %w", err)
	}
	var userID int64
	for _, user := range users {
		if !strings.EqualFold(user.Email, email) {
			continue
		}
		if userID != 0 {
			return 0, false, ErrIdentityAmbiguous
		}
		userID = user.ID
	}
	return userID, userID != 0, nil
}

func isUniqueConstraint(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "unique") ||
		strings.Contains(message, "duplicate")
}
