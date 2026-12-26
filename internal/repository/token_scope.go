package repository

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"durpdeploy/internal/db"
	"durpdeploy/internal/roles"
)

// TokenScope describes project coverage and an optional permission ceiling.
// An empty scope without grants preserves legacy global token creation.
type TokenScope struct {
	Scope             string              `json:"scope"`
	Role              string              `json:"role"`
	ProjectIDs        []int64             `json:"project_ids"`
	ExpiresAt         *int64              `json:"expires_at,omitempty"`
	ClearExpiresAt    bool                `json:"-"`
	PreserveExpiresAt bool                `json:"-"`
	Execute           *TokenExecutePolicy `json:"execute,omitempty"`
}

var ErrTokenScope = errors.New("invalid token scope")
var ErrTokenProjectsRequired = errors.New("select at least one project")
var ErrTokenRoleCeiling = errors.New("token role exceeds owner permissions")
var ErrAdminTargetForbidden = errors.New("forbidden target user")

// LockAdminTargetUser acquires a row lock on targetID inside a transaction
// and verifies that actor is an admin targeting a different non-admin user.
func LockAdminTargetUser(
	ctx context.Context,
	q *db.Queries,
	actor db.User,
	targetID int64,
) (db.User, error) {
	if actor.Role != "admin" || targetID == actor.ID {
		return db.User{}, ErrAdminTargetForbidden
	}
	affected, err := q.LockMFAUser(ctx, targetID)
	if err != nil {
		return db.User{}, err
	}
	if affected == 0 {
		return db.User{}, sql.ErrNoRows
	}
	target, err := q.GetUserByID(ctx, targetID)
	if err != nil {
		return db.User{}, err
	}
	if target.Role == "admin" {
		return db.User{}, ErrAdminTargetForbidden
	}
	return target, nil
}

// ValidateTokenMint checks new ceilings without changing stored-token edits.
func (r *Repository) ValidateTokenMint(
	ctx context.Context, user db.User, request TokenScope,
) (TokenScope, error) {
	request.PreserveExpiresAt = false
	grant, err := r.ValidateTokenScope(ctx, user, request)
	if err != nil {
		return grant, err
	}
	return r.checkTokenRoleCeiling(ctx, user, grant)
}

func (r *Repository) checkTokenRoleCeiling(
	ctx context.Context, user db.User, grant TokenScope,
) (TokenScope, error) {
	if grant.Role == "" {
		return grant, nil
	}
	if grant.Scope == TokenScopeGlobal {
		if !roles.AtLeast(user.Role, grant.Role) {
			return grant, ErrTokenRoleCeiling
		}
		return grant, nil
	}
	if user.Role == "admin" {
		return grant, nil
	}
	for _, id := range grant.ProjectIDs {
		member, err := r.Queries.GetEffectiveProjectMember(ctx,
			db.GetEffectiveProjectMemberParams{
				ProjectID: id,
				UserID:    user.ID,
			})
		if err != nil {
			return grant, ErrTokenScope
		}
		authority := user.Role
		if roles.Rank(member.Role) < roles.Rank(authority) {
			authority = member.Role
		}
		// Project admins with global authoring can delegate member management.
		if member.Role == "admin" && roles.AtLeast(user.Role, "maintainer") {
			authority = "admin"
		}
		if !roles.AtLeast(authority, grant.Role) {
			return grant, ErrTokenRoleCeiling
		}
	}
	return grant, nil
}

// ReplaceAdminTokenScope atomically locks the target non-admin user, checks
// token ownership, validates scope and role ceilings against current target
// permissions (preserving execute-token expiry), and updates the token scope.
func (r *Repository) ReplaceAdminTokenScope(
	ctx context.Context,
	actor db.User,
	targetID int64,
	tokenID string,
	request TokenScope,
) (TokenScope, TokenScope, error) {
	type result struct {
		previous TokenScope
		grant    TokenScope
	}
	for attempt := 0; ; attempt++ {
		res, err := withSQLiteBusyRetryValue(
			ctx,
			func() (result, error) {
				prev, grant, err := r.replaceAdminTokenScope(
					ctx, actor, targetID, tokenID, request,
				)
				return result{previous: prev, grant: grant}, err
			},
		)
		var conflict *pgconn.PgError
		if attempt >= 2 || !errors.As(err, &conflict) ||
			conflict.Code != "40001" {
			return res.previous, res.grant, err
		}
		if !waitForRetryBackoff(ctx, attempt) {
			return TokenScope{}, TokenScope{}, ctx.Err()
		}
	}
}

func (r *Repository) replaceAdminTokenScope(
	ctx context.Context,
	actor db.User,
	targetID int64,
	tokenID string,
	request TokenScope,
) (TokenScope, TokenScope, error) {
	tx, err := r.DB.BeginTx(ctx, &sql.TxOptions{
		Isolation: sql.LevelSerializable,
	})
	if err != nil {
		return TokenScope{}, TokenScope{}, err
	}
	defer tx.Rollback() //nolint:errcheck // Commit closes successful edits.
	q := r.Queries.WithTx(tx)
	target, err := LockAdminTargetUser(ctx, q, actor, targetID)
	if err != nil {
		return TokenScope{}, TokenScope{}, err
	}
	row, err := q.GetApiTokenByID(ctx, tokenID)
	if err != nil || row.UserID != target.ID {
		return TokenScope{}, TokenScope{}, sql.ErrNoRows
	}
	txRepo := &Repository{DB: r.DB, Queries: q}
	grant, err := txRepo.ValidateTokenScope(ctx, target, request)
	if err != nil {
		return TokenScope{}, grant, err
	}
	grant, err = txRepo.checkTokenRoleCeiling(ctx, target, grant)
	if err != nil {
		return TokenScope{}, grant, err
	}
	ids, err := q.ListApiTokenProjectIDs(ctx, tokenID)
	if err != nil {
		return TokenScope{}, grant, err
	}
	previous := TokenScope{
		Scope:      row.Scope,
		Role:       row.TokenRole,
		ProjectIDs: ids,
	}
	if row.ExpiresAt.Valid {
		v := row.ExpiresAt.Int64
		previous.ExpiresAt = &v
	}
	if row.Scope == TokenScopeExecute {
		prevPolicy, err := LoadTokenExecutePolicy(ctx, q, tokenID)
		if err == nil {
			previous.Execute = prevPolicy
		} else if !errors.Is(err, ErrTokenScope) {
			return TokenScope{}, grant, err
		}
	}
	if grant.Scope == TokenScopeExecute && grant.PreserveExpiresAt {
		if !row.ExpiresAt.Valid || row.ExpiresAt.Int64 <= time.Now().Unix() {
			return previous, grant, errors.Join(
				ErrTokenScope, ErrTokenExpiryRequired,
			)
		}
	}
	if err := SaveTokenScope(ctx, q, tokenID, grant); err != nil {
		return previous, grant, err
	}
	return previous, grant, tx.Commit()
}

// ReplaceTokenScope returns the grants replaced by this committed edit.
func (r *Repository) ReplaceTokenScope(
	ctx context.Context, id string, grant TokenScope,
) (TokenScope, error) {
	for attempt := 0; ; attempt++ {
		previous, err := withSQLiteBusyRetryValue(
			ctx,
			func() (TokenScope, error) {
				return r.replaceTokenScope(ctx, id, grant)
			},
		)
		var conflict *pgconn.PgError
		if attempt >= 2 || !errors.As(err, &conflict) ||
			conflict.Code != "40001" {
			return previous, err
		}
		if !waitForRetryBackoff(ctx, attempt) {
			return TokenScope{}, ctx.Err()
		}
	}
}

func (r *Repository) replaceTokenScope(
	ctx context.Context, id string, grant TokenScope,
) (TokenScope, error) {
	tx, err := r.DB.BeginTx(ctx, &sql.TxOptions{
		Isolation: sql.LevelSerializable,
	})
	if err != nil {
		return TokenScope{}, err
	}
	defer tx.Rollback() //nolint:errcheck // Commit closes successful edits.
	q := r.Queries.WithTx(tx)
	row, err := q.GetApiTokenByID(ctx, id)
	if err != nil {
		return TokenScope{}, err
	}
	ids, err := q.ListApiTokenProjectIDs(ctx, id)
	if err != nil {
		return TokenScope{}, err
	}
	previous := TokenScope{
		Scope:      row.Scope,
		Role:       row.TokenRole,
		ProjectIDs: ids,
	}
	if row.ExpiresAt.Valid {
		v := row.ExpiresAt.Int64
		previous.ExpiresAt = &v
	}
	if row.Scope == TokenScopeExecute {
		prevPolicy, err := LoadTokenExecutePolicy(ctx, q, id)
		if err == nil {
			previous.Execute = prevPolicy
		} else if !errors.Is(err, ErrTokenScope) {
			return TokenScope{}, err
		}
	}
	if grant.Scope == TokenScopeExecute && grant.PreserveExpiresAt {
		if !row.ExpiresAt.Valid || row.ExpiresAt.Int64 <= time.Now().Unix() {
			return previous, errors.Join(ErrTokenScope, ErrTokenExpiryRequired)
		}
	}
	if err := SaveTokenScope(ctx, q, id, grant); err != nil {
		return previous, err
	}
	return previous, tx.Commit()
}

// ValidateTokenScope never converts an empty scoped selection to global access.
func (r *Repository) ValidateTokenScope(
	ctx context.Context, user db.User, grant TokenScope,
) (TokenScope, error) {
	now := time.Now().Unix()
	if grant.Scope == "" {
		if grant.Execute != nil {
			grant.Scope = TokenScopeExecute
		} else {
			grant.Scope = TokenScopeGlobal
			if grant.Role != "" || grant.ProjectIDs != nil {
				grant.Scope = TokenScopeScoped
			}
		}
	}
	if grant.Scope == TokenScopeExecute {
		return r.validateExecuteScope(ctx, user, grant, now)
	}
	if grant.Execute != nil {
		return grant, ErrTokenScope
	}
	if grant.ExpiresAt != nil && *grant.ExpiresAt <= now {
		return grant, errors.Join(ErrTokenScope, ErrTokenExpiryPast)
	}
	if grant.Scope == TokenScopeGlobal {
		if len(grant.ProjectIDs) != 0 || grant.Role != "" &&
			!roles.Valid(grant.Role) {
			return grant, ErrTokenScope
		}
		grant.ProjectIDs = []int64{}
		return grant, nil
	}
	if grant.Scope != TokenScopeScoped || !roles.Valid(grant.Role) {
		return grant, ErrTokenScope
	}
	if len(grant.ProjectIDs) == 0 {
		return grant, errors.Join(ErrTokenScope, ErrTokenProjectsRequired)
	}
	grant.ProjectIDs = slices.Clone(grant.ProjectIDs)
	slices.Sort(grant.ProjectIDs)
	grant.ProjectIDs = slices.Compact(grant.ProjectIDs)
	return grant, r.validateTokenProjects(ctx, user, grant.ProjectIDs)
}

func (r *Repository) validateTokenProjects(
	ctx context.Context, user db.User, ids []int64,
) error {
	for _, id := range ids {
		if id <= 0 {
			return ErrTokenScope
		}
		if _, err := r.Queries.GetProject(ctx, id); err != nil {
			return ErrTokenScope
		}
		if user.Role != "admin" {
			member, err := r.Queries.IsEffectiveProjectMember(ctx,
				db.IsEffectiveProjectMemberParams{
					ProjectID: id,
					UserID:    user.ID,
				})
			if err != nil || member != 1 {
				return ErrTokenScope
			}
		}
	}
	return nil
}

// CreateTokenWithScope creates an API token row and saves its validated scope
// inside the caller's transaction. Creation failures return a zero row; scope
// persistence failures return the created row alongside the error.
func CreateTokenWithScope(
	ctx context.Context,
	q *db.Queries,
	params db.CreateApiTokenParams,
	grant TokenScope,
) (db.ApiToken, error) {
	if q == nil {
		return db.ApiToken{}, errors.New("transaction queries are required")
	}
	params.Scope = grant.Scope
	if grant.ExpiresAt != nil {
		params.ExpiresAt = sql.NullInt64{Int64: *grant.ExpiresAt, Valid: true}
	}
	row, err := q.CreateApiToken(ctx, params)
	if err != nil {
		return db.ApiToken{}, err
	}
	if err := SaveTokenScope(ctx, q, row.ID, grant); err != nil {
		return row, err
	}
	row.Scope = grant.Scope
	row.TokenRole = grant.Role
	if grant.ExpiresAt != nil {
		row.ExpiresAt = sql.NullInt64{Int64: *grant.ExpiresAt, Valid: true}
	}
	return row, nil
}

// SaveTokenScope runs inside the transaction that creates or updates the token.
func SaveTokenScope(
	ctx context.Context, q *db.Queries, id string, grant TokenScope,
) error {
	var n int64
	var err error
	if grant.ExpiresAt != nil || grant.ClearExpiresAt {
		var expiresAt sql.NullInt64
		if grant.ExpiresAt != nil {
			expiresAt = sql.NullInt64{Int64: *grant.ExpiresAt, Valid: true}
		}
		n, err = q.SetApiTokenScopeAndExpiry(
			ctx,
			db.SetApiTokenScopeAndExpiryParams{
				ID:        id,
				Scope:     grant.Scope,
				TokenRole: grant.Role,
				ExpiresAt: expiresAt,
			},
		)
	} else {
		n, err = q.SetApiTokenScope(ctx, db.SetApiTokenScopeParams{
			ID: id, Scope: grant.Scope, TokenRole: grant.Role,
		})
	}
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrTokenScope
	}
	if err := q.DeleteApiTokenProjects(ctx, id); err != nil {
		return err
	}
	for _, projectID := range grant.ProjectIDs {
		if err := q.AddApiTokenProject(ctx, db.AddApiTokenProjectParams{
			TokenID: id, ProjectID: projectID,
		}); err != nil {
			return err
		}
	}
	return saveTokenExecutePolicyTx(ctx, q, id, grant)
}
