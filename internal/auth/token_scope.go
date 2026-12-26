package auth

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"strings"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/mssqldriver"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/roles"
)

type tokenAccessKey struct{}

// IsReadOnlyLintRequest identifies only caller-supplied text analysis.
// It grants no access to stored projects, scripts, or other POST operations.
func IsReadOnlyLintRequest(r *http.Request) bool {
	return r.Method == http.MethodPost && r.URL.Path == "/api/v1/lint"
}

type TokenAccess struct {
	ID        string
	ProjectID int64
	repository.TokenScope
}

func setTokenProject(ctx context.Context, projectID int64) {
	if token := TokenFromContext(ctx); token != nil {
		token.ProjectID = projectID
	}
}

func TokenFromContext(ctx context.Context) *TokenAccess {
	token, _ := ctx.Value(tokenAccessKey{}).(*TokenAccess)
	return token
}

func ScopedTokenID(ctx context.Context) string {
	if token := TokenFromContext(ctx); token != nil && token.Scope == "scoped" {
		return token.ID
	}
	return ""
}

func TokenAllowsProject(ctx context.Context, projectID int64) bool {
	token := TokenFromContext(ctx)
	if token == nil || token.Scope == repository.TokenScopeGlobal {
		return true
	}
	if token.Scope == repository.TokenScopeScoped {
		return slices.Contains(token.ProjectIDs, projectID)
	}
	if token.Scope == repository.TokenScopeExecute {
		return executeTokenAllowsProject(token, projectID)
	}
	return false
}

func tokenRoleAllows(ctx context.Context, role string) bool {
	token := TokenFromContext(ctx)
	if token == nil ||
		token.Scope == repository.TokenScopeGlobal && token.Role == "" {
		return true
	}
	if token.Scope == repository.TokenScopeExecute {
		return false
	}
	return roles.AtLeast(token.Role, role)
}

func loadTokenAccess(
	ctx context.Context, repo *repository.Repository, hash string,
) (db.GetApiTokenByHashRow, repository.TokenScope, error) {
	var row db.GetApiTokenByHashRow
	var grant repository.TokenScope
	err := mssqldriver.RetryDeadlock(ctx, func() error {
		var err error
		row, grant, err = readTokenAccess(ctx, repo, hash)
		return err
	})
	return row, grant, err
}

// readTokenAccess reads token permissions and selected projects from one snapshot.
// Serializable also prevents mixed grants on SQL Server's locking reads.
func readTokenAccess(
	ctx context.Context, repo *repository.Repository, hash string,
) (db.GetApiTokenByHashRow, repository.TokenScope, error) {
	params := db.GetApiTokenByHashParams{
		TokenHash: hash,
		ExpiresAt: sql.NullInt64{Int64: time.Now().Unix(), Valid: true},
	}
	row, err := repo.Queries.GetApiTokenByHash(ctx, params)
	if err != nil {
		return row, repository.TokenScope{}, err
	}
	grant := repository.TokenScope{Scope: row.Scope, Role: row.TokenRole}
	if row.ExpiresAt.Valid {
		exp := row.ExpiresAt.Int64
		grant.ExpiresAt = &exp
	}
	if grant.Scope == repository.TokenScopeScoped ||
		grant.Scope == repository.TokenScopeExecute {
		tx, err := repo.DB.BeginTx(ctx, &sql.TxOptions{
			Isolation: sql.LevelSerializable,
		})
		if err != nil {
			return row, grant, err
		}
		defer tx.Rollback() //nolint:errcheck // Commit closes successful reads.
		q := repo.Queries.WithTx(tx)
		row, err = q.GetApiTokenByHash(ctx, params)
		if err != nil {
			return row, grant, err
		}
		grant = repository.TokenScope{Scope: row.Scope, Role: row.TokenRole}
		if row.ExpiresAt.Valid {
			exp := row.ExpiresAt.Int64
			grant.ExpiresAt = &exp
		}
		switch grant.Scope {
		case repository.TokenScopeScoped:
			grant.ProjectIDs, err = q.ListApiTokenProjectIDs(ctx, row.ID)
			if err != nil {
				return row, grant, err
			}
		case repository.TokenScopeExecute:
			grant.Execute, err = repository.LoadTokenExecutePolicy(
				ctx, q, row.ID,
			)
			if err != nil {
				return row, grant, err
			}
			if grant.Execute.Coverage == repository.ExecuteCoverageScoped {
				grant.ProjectIDs, err = q.ListApiTokenProjectIDs(ctx, row.ID)
				if err != nil {
					return row, grant, err
				}
			}
		}
		if err := tx.Commit(); err != nil {
			return row, grant, err
		}
	}
	if grant.Scope == repository.TokenScopeExecute {
		if !repository.ExecutePolicyValid(grant) {
			return row, grant, repository.ErrTokenScope
		}
		return row, grant, nil
	}
	if grant.Scope == repository.TokenScopeScoped {
		if len(grant.ProjectIDs) == 0 || !roles.Valid(grant.Role) {
			return row, grant, repository.ErrTokenScope
		}
	} else if grant.Scope != repository.TokenScopeGlobal ||
		grant.Role != "" && !roles.Valid(grant.Role) {
		return row, grant, repository.ErrTokenScope
	}
	return row, grant, nil
}

func setTokenAccess(
	r *http.Request, id string, grant repository.TokenScope,
) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), tokenAccessKey{},
		&TokenAccess{ID: id, TokenScope: grant}))
}

// TokenScopeMiddleware rejects APIs without a selected-project boundary.
// Project and deployment middleware resolve IDs before allowing project APIs.
func TokenScopeMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := strings.TrimPrefix(r.URL.Path, "/api/v1")
			tokenPath := strings.TrimPrefix(path, "/admin")
			token := TokenFromContext(r.Context())
			if token != nil && token.Scope == repository.TokenScopeExecute {
				if !executeTokenRouteAllowed(r) {
					RenderJSONError(
						w,
						http.StatusForbidden,
						"token is restricted to authorized execution operations",
					)
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			if token != nil &&
				(token.Scope != repository.TokenScopeGlobal ||
					token.Role != "") &&
				isAdminUserSettingsPath(path) {
				RenderJSONError(
					w,
					http.StatusForbidden,
					"restricted tokens cannot manage user settings or tokens",
				)
				return
			}
			if token != nil &&
				token.Role != "" && (tokenPath == "/tokens" ||
				strings.HasPrefix(tokenPath, "/tokens/")) {
				RenderJSONError(w, http.StatusForbidden,
					"tokens with a permission ceiling cannot manage API tokens")
				return
			}
			if token != nil && token.Role != "" &&
				(path == "/access-groups" ||
					strings.HasPrefix(path, "/access-groups/")) {
				RenderJSONError(
					w,
					http.StatusForbidden,
					"tokens with a permission ceiling cannot manage access groups",
				)
				return
			}
			if ScopedTokenID(r.Context()) == "" {
				next.ServeHTTP(w, r)
				return
			}
			if !IsReadOnlyLintRequest(r) &&
				!scopedTokenPathAllowed(r.Method, path) {
				RenderJSONError(w, http.StatusForbidden,
					"token is restricted to selected projects")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func scopedTokenPathAllowed(method, path string) bool {
	allowed := strings.HasPrefix(path, "/projects/") ||
		strings.HasPrefix(path, "/deployments/")
	if method == http.MethodGet {
		allowed = allowed || slices.Contains([]string{
			"/version", "/users/me", "/projects", "/deployments",
			"/environments", "/lifecycles", "/project-groups",
		}, path) || strings.HasPrefix(path, "/environments/") ||
			strings.HasPrefix(path, "/lifecycles/")
	}
	// Shared definitions and credentials have no project write boundary.
	if strings.Contains(path, "/templates") ||
		strings.HasPrefix(path, "/lifecycles/") &&
			(strings.Contains(path, "/variables") ||
				strings.Contains(path, "/credentials")) {
		allowed = false
	}
	return allowed
}

func isAdminUserSettingsPath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/admin/users/")
	if !ok {
		return false
	}
	_, sub, ok := strings.Cut(rest, "/")
	if !ok {
		return false
	}
	sub = strings.TrimSuffix(sub, "/")
	return sub == "preferences" ||
		sub == "tokens" ||
		strings.HasPrefix(sub, "tokens/")
}

// ValidateAdminTargetUser reports whether actor may manage preferences or API
// tokens for target. Administrators may target only other non-admin users.
func ValidateAdminTargetUser(actor, target db.User) bool {
	return actor.Role == "admin" &&
		target.ID != actor.ID &&
		target.Role != "admin"
}
