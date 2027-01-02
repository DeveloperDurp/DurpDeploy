package handler

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net/http"
	"strconv"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
	"github.com/go-chi/chi/v5"
)

func (h *DeploymentHandler) GetDeployment(
	w http.ResponseWriter,
	r *http.Request,
) {
	deployment, ok := h.deploymentFromRequest(w, r)
	if !ok {
		return
	}
	h.renderDeploymentDetail(w, r, deployment, 0)
}

func (h *DeploymentHandler) GetProjectDeployment(
	w http.ResponseWriter,
	r *http.Request,
) {
	projectID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "Invalid project ID", http.StatusBadRequest)
		return
	}
	depID, err := strconv.ParseInt(chi.URLParam(r, "deploymentId"), 10, 64)
	if err != nil {
		http.Error(w, "Invalid deployment ID", http.StatusBadRequest)
		return
	}
	deployment, err := h.repo.Queries.GetDeployment(r.Context(), depID)
	if err != nil {
		if err == sql.ErrNoRows {
			http.Error(w, "Deployment not found", http.StatusNotFound)
		} else {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}
	h.renderDeploymentDetail(w, r, deployment, projectID)
}

func (h *DeploymentHandler) renderDeploymentDetail(
	w http.ResponseWriter,
	r *http.Request,
	deployment db.Deployment,
	scopeProjectID int64,
) {
	id := deployment.ID

	if scopeProjectID > 0 && deployment.Kind != "deployment" {
		http.NotFound(w, r)
		return
	}
	release, err := h.repo.Queries.GetDeploymentRelease(
		r.Context(),
		deployment.ReleaseID,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if scopeProjectID > 0 && release.ProjectID != scopeProjectID {
		http.NotFound(w, r)
		return
	}
	stepSource, err := h.repo.Queries.GetDeploymentStepSource(r.Context(), id)
	if err != nil && err != sql.ErrNoRows {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	selectionJSON := ""
	if err == nil {
		release.StepsJson = stepSource.StepsJson
		selectionJSON = stepSource.SelectionJson
	}
	deploymentSteps, err := h.repo.Queries.ListDeploymentSteps(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	stepSelection := repository.ReadDeploymentStepSelection(
		release.StepsJson,
		selectionJSON,
		deploymentSteps,
	)

	project, err := h.repo.Queries.GetProject(r.Context(), release.ProjectID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	environment, err := h.repo.Queries.GetEnvironment(
		r.Context(),
		deployment.EnvironmentID,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	before, err := LogPageCursor(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Resolve current deployment status before reading log state metadata so a
	// terminal render never pairs a failed badge with stale pre-failure step state.
	queueCtx, waiting, ok := h.deploymentQueueState(w, r, &deployment)
	if !ok {
		return
	}
	var page repository.LogPage
	lazySteps := before == 0
	if lazySteps {
		latestID, err := h.repo.ReadLatestLogID(r.Context(), id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if latestID == 0 {
			limits := h.repo.ResourceLimits().Logs
			page = repository.LogPage{
				Limit:         limits.PageRows,
				ByteLimit:     int(limits.PageBytes),
				LineByteLimit: int(limits.LineBytes),
				Items:         []repository.LogPreview{},
			}
		} else {
			messagesIndex := int64(-1)
			page, err = h.repo.ReadLogPageForStepThrough(
				r.Context(),
				id,
				latestID,
				&messagesIndex,
			)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			page.LastID = latestID
		}
	} else {
		var err error
		page, err = h.repo.ReadLogPage(r.Context(), id, before)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	stateThrough := page.LastID
	if before != 0 {
		// Historical output still shows current deployment and step states.
		stateThrough = math.MaxInt64
	}
	states, err := h.repo.Queries.ListDeploymentLogStateMetadata(r.Context(),
		db.ListDeploymentLogStateMetadataParams{
			DeploymentID: id, LastID: stateThrough,
			QueuedCancellationLine: repository.QueuedCancellationLogLine,
		})
	if err != nil {
		http.Error(w, "Cannot read step states", http.StatusInternalServerError)
		return
	}
	logs := page.Logs()
	_, verificationErr := h.repo.Queries.GetDeploymentVerification(
		r.Context(),
		id,
	)
	if verificationErr != nil && verificationErr != sql.ErrNoRows {
		http.Error(
			w,
			"Cannot read verification state",
			http.StatusInternalServerError,
		)
		return
	}
	queueCtx = pages.WithLogHistory(
		queueCtx,
		page,
		states,
		verificationErr == nil,
	)
	if lazySteps {
		queueCtx = pages.WithLazyStepLogs(queueCtx)
	}
	queueCtx = pages.WithStepSelection(queueCtx, stepSelection)
	queueCtx = pages.WithArtifactDecisionWarning(
		queueCtx,
		r.URL.Query().Get("artifact_decision"),
	)
	retryView, err := h.deploymentStepRetryView(r.Context(), id)
	if err != nil {
		http.Error(
			w,
			"Cannot read step retry state",
			http.StatusInternalServerError,
		)
		return
	}
	queueCtx = pages.WithDeploymentStepRetry(queueCtx, retryView)
	rolloutID, err := h.repo.Queries.GetDeploymentRolloutID(
		r.Context(), db.GetDeploymentRolloutIDParams{
			ProjectID:    project.ID,
			DeploymentID: sql.NullInt64{Int64: id, Valid: true},
		},
	)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		http.Error(
			w,
			"Cannot read deployment rollout",
			http.StatusInternalServerError,
		)
		return
	}
	rollbackID := h.rollbackActionID(queueCtx, deployment)
	inProject := scopeProjectID > 0
	if isFragmentRequest(r) {
		if err := pages.DeploymentDetail(
			project, release, environment, deployment, logs,
			waiting != 0, rollbackID, rolloutID, inProject,
		).Render(queueCtx, w); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}
	pageComponent := pages.DeploymentDetailPage(project, release, environment,
		deployment, logs, waiting != 0, rollbackID, rolloutID, r.URL.Path)
	if inProject {
		pageComponent = pages.ProjectDeploymentDetailPage(
			project, release, environment, deployment, logs,
			waiting != 0, rollbackID, rolloutID, r.URL.Path,
		)
	}
	if err := pageComponent.Render(queueCtx, w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *DeploymentHandler) GetDeploymentStatus(
	w http.ResponseWriter,
	r *http.Request,
) {
	deployment, ok := h.deploymentFromRequest(w, r)
	if !ok {
		return
	}

	queueCtx, waiting, ok := h.deploymentQueueState(w, r, &deployment)
	if !ok {
		return
	}
	if deployment.Status == "failed" ||
		deployment.Status == "succeeded" ||
		deployment.Status == "cancelled" ||
		deployment.Status == "rejected" ||
		deployment.Status == "expired" ||
		deployment.Status == "cleanup_unconfirmed" {
		retryView, err := h.deploymentStepRetryView(r.Context(), deployment.ID)
		if err != nil {
			http.Error(
				w,
				"Cannot read step retry state",
				http.StatusInternalServerError,
			)
			return
		}
		states, err := h.repo.Queries.ListDeploymentLogStateMetadata(
			r.Context(),
			db.ListDeploymentLogStateMetadataParams{
				DeploymentID:           deployment.ID,
				LastID:                 math.MaxInt64,
				QueuedCancellationLine: repository.QueuedCancellationLogLine,
			},
		)
		if err != nil {
			http.Error(
				w,
				"Cannot read step states",
				http.StatusInternalServerError,
			)
			return
		}
		retryView.StepStates = make(map[int]string, len(states))
		for _, state := range states {
			if state.StepIndex.Valid && state.StepState.Valid {
				retryView.StepStates[int(state.StepIndex.Int64)] =
					state.StepState.String
			}
		}
		queueCtx = pages.WithDeploymentStepRetry(queueCtx, retryView)
	}
	var scopeProjectID int64
	if raw := r.URL.Query().Get("project_id"); raw != "" &&
		deployment.Kind == "deployment" {
		if pid, err := strconv.ParseInt(raw, 10, 64); err == nil && pid > 0 {
			release, err := h.repo.Queries.GetDeploymentRelease(
				r.Context(),
				deployment.ReleaseID,
			)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if release.ProjectID == pid {
				scopeProjectID = pid
			}
		}
	}
	rollbackID := h.rollbackActionID(queueCtx, deployment)
	if err := pages.DeploymentStatusUpdate(
		deployment,
		waiting != 0,
		rollbackID,
		scopeProjectID,
	).Render(queueCtx, w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *DeploymentHandler) deploymentFromRequest(
	w http.ResponseWriter,
	r *http.Request,
) (db.Deployment, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "Invalid deployment ID", http.StatusBadRequest)
		return db.Deployment{}, false
	}
	deployment, err := h.repo.Queries.GetDeployment(r.Context(), id)
	if err != nil {
		if err == sql.ErrNoRows {
			http.Error(w, "Deployment not found", http.StatusNotFound)
		} else {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return db.Deployment{}, false
	}
	return deployment, true
}

func (h *DeploymentHandler) deploymentQueueState(
	w http.ResponseWriter,
	r *http.Request,
	deployment *db.Deployment,
) (context.Context, int64, bool) {
	waiting, err := h.repo.Queries.DeploymentWaitingForAgents(
		r.Context(),
		deployment.ID,
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return nil, 0, false
	}
	info, err := auth.ReadDeploymentQueue(r.Context(), h.repo, deployment.ID)
	if err != nil {
		http.Error(
			w,
			"Cannot read deployment queue",
			http.StatusInternalServerError,
		)
		return nil, 0, false
	}
	deployment.Status = info.Status
	deployment.WindowOpensAt = info.WindowOpensAt
	return pages.WithDeploymentQueue(r.Context(), info), waiting, true
}
