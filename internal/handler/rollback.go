package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/verification"
	"durpdeploy/views/pages"
	"github.com/go-chi/chi/v5"
)

const rollbackRenderError = "Cannot render rollback"

func (h *DeploymentHandler) rollbackActionID(
	ctx context.Context, deployment db.Deployment,
) int64 {
	if !pages.CanWrite(ctx) ||
		(deployment.Status != "succeeded" && deployment.Status != "failed" &&
			deployment.Status != "cancelled") {
		return 0
	}
	if _, err := h.repo.PreviewRollback(ctx, deployment.ID); err == nil {
		return deployment.ID
	} else if !errors.Is(err, repository.ErrRollbackConflict) {
		return 0
	}
	release, err := h.repo.Queries.GetDeploymentRelease(
		ctx,
		deployment.ReleaseID,
	)
	if err != nil {
		return 0
	}
	latest, err := h.repo.Queries.GetLatestProjectEnvironmentDeployment(ctx,
		db.GetLatestProjectEnvironmentDeploymentParams{
			ProjectID:     release.ProjectID,
			EnvironmentID: deployment.EnvironmentID,
		})
	if err != nil || latest.ID == deployment.ID {
		return 0
	}
	if preview, err := h.repo.PreviewRollback(ctx, latest.ID); err == nil &&
		!preview.Blocked {
		return latest.ID
	}
	return 0
}

func RollbackErrorStatus(err error) int {
	var gateErr *repository.RollbackGateError
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return http.StatusNotFound
	case errors.As(err, &gateErr), errors.Is(err, verification.ErrInvalid):
		return http.StatusUnprocessableEntity
	case errors.Is(err, repository.ErrRollbackConflict),
		errors.Is(err, repository.ErrArgoOperation),
		errors.Is(err, repository.ErrRollbackTargetChanged),
		errors.Is(err, repository.ErrNoRollbackTarget),
		errors.Is(err, repository.ErrLegacyServerStep),
		errors.Is(err, repository.ErrContainerCleanupUnconfirmed):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

func (h *DeploymentHandler) RollbackConfirmation(
	w http.ResponseWriter, r *http.Request,
) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "Invalid deployment ID", http.StatusBadRequest)
		return
	}
	preview, err := h.repo.PreviewRollback(r.Context(), id)
	if err != nil {
		w.WriteHeader(RollbackErrorStatus(err))
		if pages.RollbackUnavailable(id, err.Error(), r.URL.Path).
			Render(r.Context(), w) != nil {
			http.Error(
				w,
				rollbackRenderError,
				http.StatusInternalServerError,
			)
		}
		return
	}
	if err := pages.RollbackConfirmation(preview, r.URL.Path).
		Render(r.Context(), w); err != nil {
		http.Error(w, rollbackRenderError, http.StatusInternalServerError)
	}
}

func (h *DeploymentHandler) RollbackDeployment(
	w http.ResponseWriter, r *http.Request,
) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "Invalid deployment ID", http.StatusBadRequest)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid rollback form", http.StatusBadRequest)
		return
	}
	target, err := strconv.ParseInt(r.FormValue("target_deployment_id"), 10, 64)
	if err != nil || target <= 0 {
		http.Error(w, "Target deployment ID is required", http.StatusBadRequest)
		return
	}
	result, err := h.repo.CreateRollback(r.Context(), id, target)
	if err != nil {
		if writeArtifactError(w, err) {
			return
		}
		w.WriteHeader(RollbackErrorStatus(err))
		if pages.RollbackUnavailable(id, err.Error(), r.URL.Path).
			Render(r.Context(), w) != nil {
			http.Error(
				w,
				rollbackRenderError,
				http.StatusInternalServerError,
			)
		}
		return
	}
	h.startLocalDeployment(result)
	http.Redirect(w, r, fmt.Sprintf("/deployments/%d", result.Deployment.ID),
		http.StatusSeeOther)
}
