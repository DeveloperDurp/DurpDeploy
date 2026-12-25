package auth

import (
	"context"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
)

// CanManageProject checks the authenticated user's global or project admin role.
// Viewer write restrictions remain enforced by the HTTP middleware.
func CanManageProject(
	ctx context.Context,
	repo *repository.Repository,
	projectID int64,
) bool {
	user := UserFromContext(ctx)
	if user == nil || !CanAuthor(ctx) || !TokenAllowsProject(ctx, projectID) ||
		!tokenRoleAllows(ctx, "admin") {
		return false
	}
	if user.Role == "admin" {
		return true
	}
	member, err := repo.Queries.GetEffectiveProjectMember(
		ctx,
		db.GetEffectiveProjectMemberParams{
			ProjectID: projectID,
			UserID:    user.ID,
		},
	)
	return err == nil && member.Role == "admin"
}
