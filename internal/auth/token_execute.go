package auth

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/repository"
	"durpdeploy/internal/roles"
)

// IsExecuteToken reports whether the request authenticated with an
// execute-only API token.
func IsExecuteToken(ctx context.Context) bool {
	token := TokenFromContext(ctx)
	return token != nil &&
		token.Scope == repository.TokenScopeExecute &&
		token.Execute != nil
}

// ExecuteTokenID returns the token ID when authenticated with an execute-only
// API token, or empty string otherwise.
func ExecuteTokenID(ctx context.Context) string {
	if IsExecuteToken(ctx) {
		return TokenFromContext(ctx).ID
	}
	return ""
}

// OwnerEffectiveRoleFromContext intersects the token owner's global role with
// any project membership role loaded by project middleware.
func OwnerEffectiveRoleFromContext(ctx context.Context) string {
	user := UserFromContext(ctx)
	if user == nil {
		return ""
	}
	role := user.Role
	if member, ok := ctx.Value(projectRoleKey{}).(string); ok &&
		roles.Rank(member) < roles.Rank(role) {
		return member
	}
	return role
}

// TokenInvocationFromContext builds a repository.TokenInvocation when the
// request is authenticated via an API token.
func TokenInvocationFromContext(
	ctx context.Context,
) repository.TokenInvocation {
	token := TokenFromContext(ctx)
	if token == nil {
		return repository.TokenInvocation{}
	}
	inv := repository.TokenInvocation{
		TokenID: token.ID,
		Scope:   token.Scope,
	}
	if user := UserFromContext(ctx); user != nil {
		inv.UserID = user.ID
	}
	return inv
}

func executeTokenAllowsProject(token *TokenAccess, projectID int64) bool {
	if token == nil || token.Execute == nil {
		return false
	}
	switch token.Execute.Coverage {
	case repository.ExecuteCoverageGlobal:
		return true
	case repository.ExecuteCoverageScoped:
		return slices.Contains(token.ProjectIDs, projectID)
	case repository.ExecuteCoveragePinned:
		for _, g := range token.Execute.RunbookGrants {
			if g.ProjectID == projectID {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func matchRoutePattern(r *http.Request) string {
	rctx := chi.RouteContext(r.Context())
	if rctx == nil {
		return ""
	}
	if pattern := rctx.RoutePattern(); pattern != "" &&
		!strings.HasSuffix(pattern, "/*") {
		return pattern
	}
	if rctx.Routes == nil {
		return ""
	}
	probe := chi.NewRouteContext()
	if !rctx.Routes.Match(probe, r.Method, r.URL.Path) {
		return ""
	}
	return probe.RoutePattern()
}

var (
	executeAlwaysPatterns = map[string]struct{}{
		"GET /api/v1/version":        {},
		"GET /api/v1/users/me":       {},
		"GET /api/v1/execute-grants": {},
	}
	executeRunbookPatterns = map[string]struct{}{
		"GET /api/v1/execute-grants/projects/{id}/runbooks":                      {},
		"POST /api/v1/projects/{id}/runbooks/{runbookId}/executions":             {},
		"GET /api/v1/projects/{id}/runbook-executions":                           {},
		"GET /api/v1/projects/{id}/runbook-executions/{executionId}":             {},
		"GET /api/v1/projects/{id}/runbook-executions/{executionId}/logs":        {},
		"GET /api/v1/projects/{id}/runbook-executions/{executionId}/logs/page":   {},
		"GET /api/v1/projects/{id}/runbook-executions/{executionId}/logs.txt":    {},
		"GET /api/v1/projects/{id}/runbook-executions/{executionId}/logs/stream": {},
		"POST /api/v1/projects/{id}/runbook-executions/{executionId}/cancel":     {},
		"POST /api/v1/projects/{id}/runbook-executions/{executionId}/retry":      {},
	}
	executeProjectPatterns = map[string]struct{}{
		"GET /api/v1/execute-grants/projects/{id}/releases":      {},
		"POST /api/v1/projects/{id}/deployments":                 {},
		"GET /api/v1/deployments":                                {},
		"GET /api/v1/projects/{id}/deployments":                  {},
		"GET /api/v1/deployments/{id}":                           {},
		"GET /api/v1/deployments/{id}/status":                    {},
		"GET /api/v1/deployments/{id}/logs":                      {},
		"GET /api/v1/deployments/{id}/logs/page":                 {},
		"GET /api/v1/deployments/{id}/logs.txt":                  {},
		"GET /api/v1/deployments/{id}/logs/stream":               {},
		"GET /api/v1/deployments/{id}/logs/{logId}":              {},
		"GET /api/v1/deployments/{id}/events":                    {},
		"POST /api/v1/deployments/{id}/cancel":                   {},
		"POST /api/v1/deployments/{id}/retry":                    {},
		"POST /api/v1/projects/{id}/rollouts":                    {},
		"GET /api/v1/projects/{id}/rollouts":                     {},
		"GET /api/v1/projects/{id}/rollouts/{rolloutId}":         {},
		"POST /api/v1/projects/{id}/rollouts/{rolloutId}/pause":  {},
		"POST /api/v1/projects/{id}/rollouts/{rolloutId}/resume": {},
		"POST /api/v1/projects/{id}/rollouts/{rolloutId}/cancel": {},

		"POST /api/v1/projects/{id}/rollouts/{rolloutId}/redeploy": {},
	}
)

func executeTokenRouteAllowed(r *http.Request) bool {
	token := TokenFromContext(r.Context())
	if token == nil || token.Scope != repository.TokenScopeExecute ||
		token.Execute == nil {
		return false
	}
	pattern := matchRoutePattern(r)
	if pattern == "" {
		return false
	}
	key := r.Method + " " + pattern
	if _, ok := executeAlwaysPatterns[key]; ok {
		return true
	}
	if token.Execute.AllowRunbooks {
		if _, ok := executeRunbookPatterns[key]; ok {
			return true
		}
	}
	if token.Execute.AllowProjects {
		if _, ok := executeProjectPatterns[key]; ok {
			return true
		}
	}
	return false
}

func executeTokenOwnerAllowsRoute(r *http.Request) bool {
	token := TokenFromContext(r.Context())
	if token == nil || token.Scope != repository.TokenScopeExecute ||
		token.Execute == nil {
		return false
	}
	pattern := matchRoutePattern(r)
	if pattern == "" {
		return false
	}
	key := r.Method + " " + pattern
	effective := OwnerEffectiveRoleFromContext(r.Context())
	if _, ok := executeRunbookPatterns[key]; ok {
		return token.Execute.AllowRunbooks &&
			roles.AtLeast(effective, "maintainer")
	}
	if _, ok := executeProjectPatterns[key]; ok {
		return token.Execute.AllowProjects &&
			roles.AtLeast(effective, "deployer")
	}
	return false
}
