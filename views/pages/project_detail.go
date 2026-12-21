package pages

import (
	"context"
	"strings"
	"time"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/repository"
)

func projectStageIsCompact(ctx context.Context) bool {
	user := auth.UserFromContext(ctx)
	return user != nil &&
		repository.NormalizeUIDensity(user.UiDensity) ==
			repository.UIDensityCompact
}

func projectStageStatus(stage LifecyclePanelStage) string {
	if stage.LatestAttempt == nil {
		return "not_deployed"
	}
	return stage.LatestAttempt.Status
}

func projectStageStatusTone(status string) string {
	switch status {
	case "succeeded":
		return "success"
	case "failed", "rejected", "expired", "cleanup_unconfirmed":
		return "error"
	case "running", "publishing_artifact", "awaiting_artifact_approval":
		return "warning"
	case "pending_approval", "pending", "queued":
		return "info"
	case "cancelled":
		return "muted"
	default:
		return "idle"
	}
}

func projectStageStatusLabel(stage LifecyclePanelStage) string {
	if stage.LatestAttempt == nil {
		return "Not deployed"
	}
	return strings.ReplaceAll(stage.LatestAttempt.Status, "_", " ")
}

func projectStageNeedsStatusText(status string) bool {
	return status != "succeeded" &&
		status != "failed" &&
		status != "not_deployed"
}

func projectStageTimeRFC3339(ts int64) string {
	return time.Unix(ts, 0).Format(time.RFC3339)
}

func projectStageHasFooter(stage LifecyclePanelStage) bool {
	if stage.ReleaseUpdate != nil && stage.ReleaseUpdate.UpdateAvailable {
		return true
	}
	if stage.LatestAttempt == nil {
		return false
	}
	return stage.LatestDeployment == nil ||
		stage.LatestDeployment.ID != stage.LatestAttempt.ID
}
