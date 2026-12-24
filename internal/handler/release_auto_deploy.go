package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/runner"
)

const autoDeployNote = "Auto-deployed on release creation"

// AutoDeployNewRelease triggers a stage-1 deployment for a newly created
// release when stage 1 of the project's lifecycle enables auto-deploy and the
// project has not opted out. Policy resolution, approval enforcement, and queue
// admission run atomically inside CreateAutoDeployment. Failures are logged
// without discarding the committed release snapshot.
func AutoDeployNewRelease(
	ctx context.Context,
	repo *repository.Repository,
	rnr *runner.DeploymentRunner,
	projectID int64,
	release db.Release,
) {
	inv := auth.TokenInvocationFromContext(ctx)
	if user := auth.UserFromContext(ctx); user != nil {
		inv.UserID = user.ID
	}
	result, triggered, err := repo.CreateAutoDeployment(
		ctx, projectID, release.ID, autoDeployNote, inv,
	)
	if err != nil {
		slog.Warn(
			"auto-deploy failed to create deployment",
			"project_id", projectID,
			"release_id", release.ID,
			"error", err,
		)
		return
	}
	if !triggered {
		return
	}
	if result.Mode == repository.ExecutionLocal &&
		result.Deployment.Status == "pending" && rnr != nil {
		deployment := result.Deployment
		go rnr.Run(
			context.Background(),
			deployment.ID,
			deployment.ReleaseID,
			deployment.EnvironmentID,
		)
	}
	recordAutoDeployAudit(ctx, repo, projectID, release, result.Deployment)
}

func recordAutoDeployAudit(
	ctx context.Context,
	repo *repository.Repository,
	projectID int64,
	release db.Release,
	deployment db.Deployment,
) {
	var userID sql.NullInt64
	if user := auth.UserFromContext(ctx); user != nil {
		userID = sql.NullInt64{Int64: user.ID, Valid: true}
	}
	details, err := json.Marshal(map[string]any{
		"trigger":         "release_created",
		"project_id":      projectID,
		"release_id":      release.ID,
		"release_version": release.Version,
		"environment_id":  deployment.EnvironmentID,
		"status":          deployment.Status,
	})
	if err != nil {
		slog.Warn(
			"auto-deploy audit encode failed",
			"deployment_id", deployment.ID,
			"error", err,
		)
		return
	}
	audit.Record(ctx, repo, audit.Entry{
		UserID:     userID,
		Action:     "auto_deploy_release",
		EntityType: "deployment",
		EntityID:   sql.NullInt64{Int64: deployment.ID, Valid: true},
		Details:    string(details),
	})
}
