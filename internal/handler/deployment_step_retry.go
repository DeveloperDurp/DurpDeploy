package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"durpdeploy/internal/audit"
	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/gate"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
)

func (h *DeploymentHandler) RetryDeploymentStep(
	w http.ResponseWriter,
	r *http.Request,
) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "Invalid deployment ID", http.StatusBadRequest)
		return
	}
	stepIndex, err := strconv.ParseInt(chi.URLParam(r, "stepIndex"), 10, 64)
	if err != nil || stepIndex < 0 {
		http.Error(w, "Invalid step index", http.StatusUnprocessableEntity)
		return
	}

	source, err := h.repo.Queries.GetDeployment(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "Deployment not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if source.Kind != "deployment" {
		status, message := StepRetryErrorStatus(
			repository.ErrStepRetryUnsupportedKind,
		)
		http.Error(w, message, status)
		return
	}
	release, err := h.repo.Queries.GetDeploymentRelease(
		r.Context(),
		source.ReleaseID,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, releaseNotFoundMessage, http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	project, err := h.repo.Queries.GetProject(r.Context(), release.ProjectID)
	if err != nil {
		http.Error(w, projectNotFoundMessage, http.StatusNotFound)
		return
	}

	blocked, reason, requiresApproval, err := gate.CheckAndApproval(
		r.Context(),
		h.repo.Queries,
		project,
		release,
		source.EnvironmentID,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if blocked {
		http.Error(w, reason, http.StatusUnprocessableEntity)
		return
	}

	var actorUserID sql.NullInt64
	if u := auth.UserFromContext(r.Context()); u != nil {
		actorUserID = sql.NullInt64{Int64: u.ID, Valid: true}
	}
	agentID := strings.TrimSpace(r.FormValue("agent_id"))

	result, err := h.repo.CreateDeploymentStepRetry(
		r.Context(),
		repository.DeploymentStepRetryRequest{
			SourceDeploymentID: id,
			StepIndex:          stepIndex,
			AgentID:            agentID,
			ActorUserID:        actorUserID,
			RequiresApproval:   requiresApproval,
		},
	)
	if err != nil {
		status, message := StepRetryErrorStatus(err)
		if status == http.StatusInternalServerError &&
			writeArtifactError(w, err) {
			return
		}
		if errors.Is(err, repository.ErrStepRetryStagingRequired) &&
			r.Header.Get(hxRequestHeader) == "true" {
			SetToastError(w, message)
		}
		http.Error(w, message, status)
		return
	}

	h.startLocalDeployment(result.DeploymentResult)
	audit.SetStepRetryProvenance(
		r,
		result.Retry.SourceDeploymentID,
		result.Retry.RootDeploymentID,
		result.Retry.ChildDeploymentID,
		result.Retry.OriginalStepIndex,
		result.Retry.RetrySequence,
		result.Retry.OriginalAgentID,
	)

	targetURL := fmt.Sprintf("/deployments/%d", result.Deployment.ID)
	if r.Header.Get(hxRequestHeader) == "true" {
		w.Header().Set("HX-Redirect", targetURL)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, targetURL, http.StatusSeeOther)
}

func StepRetryErrorStatus(err error) (int, string) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return http.StatusNotFound, "Deployment not found"
	case errors.Is(err, repository.ErrStepRetryInvalidSelection),
		errors.Is(err, repository.ErrStepRetryUnsupportedKind),
		errors.Is(err, repository.ErrStepRetryArtifactGateProtected),
		errors.Is(err, repository.ErrStepRetryStagingRequired),
		errors.Is(err, repository.ErrStepRetryMutableImage),
		errors.Is(err, repository.ErrStepRetryMissingVariableCapture),
		errors.Is(err, repository.ErrStepRetryMissingPackagePin),
		errors.Is(err, repository.ErrStepRetryUnreproducible),
		errors.Is(err, repository.ErrArgoOperation),
		errors.Is(err, repository.ErrLegacyServerStep),
		errors.Is(err, repository.ErrDeploymentParent):
		return http.StatusUnprocessableEntity, err.Error()
	case errors.Is(err, repository.ErrStepRetrySourceNotFailed),
		errors.Is(err, repository.ErrStepRetryCleanupUnconfirmed),
		errors.Is(err, repository.ErrStepRetryStepNotFailed),
		errors.Is(err, repository.ErrStepRetryActiveConflict),
		errors.Is(err, repository.ErrContainerCleanupUnconfirmed):
		return http.StatusConflict, err.Error()
	default:
		return http.StatusInternalServerError, err.Error()
	}
}

func (h *DeploymentHandler) deploymentStepRetryView(
	ctx context.Context,
	deploymentID int64,
) (pages.DeploymentStepRetryView, error) {
	lineage, err := h.repo.DeploymentStepRetryLineage(ctx, deploymentID)
	if err != nil {
		return pages.DeploymentStepRetryView{}, err
	}
	steps, err := h.repo.Queries.ListDeploymentSteps(ctx, deploymentID)
	if err != nil {
		return pages.DeploymentStepRetryView{}, err
	}
	runs, err := h.repo.Queries.ListRemoteStepRunsByDeployment(
		ctx,
		deploymentID,
	)
	if err != nil {
		return pages.DeploymentStepRetryView{}, err
	}
	byStep := make(map[int64][]db.ListRemoteStepRunsByDeploymentRow)
	for _, run := range runs {
		byStep[run.StepIndex] = append(byStep[run.StepIndex], run)
	}
	return pages.DeploymentStepRetryView{
		Lineage:    lineage,
		Steps:      steps,
		RemoteRuns: byStep,
	}, nil
}
