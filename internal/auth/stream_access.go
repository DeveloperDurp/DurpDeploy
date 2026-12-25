package auth

import (
	"context"
	"net/http"
	"strings"
	"time"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

// CanStreamDeployment rechecks durable credentials, roles and membership.
// Callers stop on false and never expose authorization failures as log data.
func CanStreamDeployment(
	r *http.Request,
	repo *repository.Repository,
	deploymentID int64,
) bool {
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	user := UserFromContext(r.Context())
	if user == nil {
		return false
	}
	userID := user.ID
	r, role, ok := loadStreamCredentials(r, repo, userID)
	if !ok {
		return false
	}
	deployment, err := repo.Queries.GetDeployment(r.Context(), deploymentID)
	if err != nil {
		return false
	}
	if IsExecuteToken(r.Context()) {
		return canExecuteTokenStreamDeployment(
			r.Context(), repo, deployment, userID,
		)
	}
	if role == "admin" && ScopedTokenID(r.Context()) == "" {
		return true
	}
	var projectID int64
	if deployment.Kind == "runbook" {
		execution, err := repo.Queries.GetRunbookExecutionByDeployment(
			r.Context(),
			deploymentID,
		)
		if err != nil {
			return false
		}
		projectID = execution.ProjectID
	} else {
		release, err := repo.Queries.GetRelease(
			r.Context(),
			deployment.ReleaseID,
		)
		if err != nil {
			return false
		}
		projectID = release.ProjectID
	}
	if !TokenAllowsProject(r.Context(), projectID) {
		return false
	}
	if role == "admin" {
		return true
	}
	member, err := repo.Queries.IsEffectiveProjectMember(
		r.Context(),
		db.IsEffectiveProjectMemberParams{ProjectID: projectID, UserID: userID},
	)
	return err == nil && member == 1
}

func canExecuteTokenStreamDeployment(
	ctx context.Context,
	repo *repository.Repository,
	deployment db.Deployment,
	userID int64,
) bool {
	token := TokenFromContext(ctx)
	if token == nil || token.Execute == nil {
		return false
	}
	inv := repository.TokenInvocation{
		TokenID: token.ID,
		UserID:  userID,
		Scope:   token.Scope,
	}
	switch deployment.Kind {
	case "runbook":
		if !token.Execute.AllowRunbooks {
			return false
		}
		execution, err := repo.Queries.GetRunbookExecutionByDeployment(
			ctx, deployment.ID,
		)
		if err != nil || !execution.InvokingTokenID.Valid ||
			execution.InvokingTokenID.String != token.ID {
			return false
		}
		version, err := repo.Queries.GetRunbookVersion(
			ctx,
			db.GetRunbookVersionParams{
				ID:        execution.RunbookVersionID,
				RunbookID: execution.RunbookID,
			},
		)
		if err != nil {
			return false
		}
		release, err := repo.Queries.GetRelease(ctx, version.ReleaseID)
		if err != nil {
			return false
		}
		return repository.VerifyExecuteTokenForRunbookTx(
			ctx,
			repo.Queries,
			inv,
			execution.ProjectID,
			deployment.EnvironmentID,
			execution.RunbookID,
			version,
			release,
		) == nil

	case "deployment":
		if !token.Execute.AllowProjects ||
			!deployment.InvokingTokenID.Valid ||
			deployment.InvokingTokenID.String != token.ID {
			return false
		}
		release, err := repo.Queries.GetRelease(ctx, deployment.ReleaseID)
		if err != nil {
			return false
		}
		return repository.VerifyExecuteTokenForDeploymentTx(
			ctx, repo.Queries, inv, release.ProjectID,
		) == nil

	default:
		return false
	}
}

func loadStreamCredentials(
	r *http.Request, repo *repository.Repository, userID int64,
) (*http.Request, string, bool) {
	if session := SessionFromContext(r.Context()); session != nil {
		current, err := repo.Queries.GetSession(
			r.Context(),
			db.GetSessionParams{ID: session.ID, ExpiresAt: time.Now().Unix()},
		)
		if err != nil || current.UserID != userID {
			return nil, "", false
		}
		return r, current.Role, true
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return nil, "", false
	}
	hash := HashApiToken(token)
	if hash == "" {
		return nil, "", false
	}
	current, grant, err := loadTokenAccess(r.Context(), repo, hash)
	if err != nil || current.UserID != userID {
		return nil, "", false
	}
	r = SetUser(r, &db.User{ID: userID, Role: current.Role})
	return setTokenAccess(r, current.ID, grant), current.Role, true
}
