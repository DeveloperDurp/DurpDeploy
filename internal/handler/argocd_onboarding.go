package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"durpdeploy/internal/db"
	"durpdeploy/internal/gate"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
)

func (h *ArgoHandler) argoSetupEnvironments(
	r *http.Request, project db.Project, selectedID, revision int64,
) ([]db.Environment, error) {
	deploy := DeploymentHandler{repo: h.repo}
	available, err := deploy.availableEnvsForDeployPage(r, project, nil)
	if err != nil {
		return nil, err
	}
	environments := make([]db.Environment, 0, len(available))
	for _, stage := range available {
		environments = append(environments, stage.Environment)
		if stage.Environment.ID == selectedID {
			selectedID = 0
		}
	}
	if selectedID > 0 {
		env, err := h.repo.Queries.GetEnvironment(r.Context(), selectedID)
		if err == nil {
			environments = append(environments, env)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	if revision == 0 {
		rows, err := h.repo.Queries.ListArgoConnections(r.Context(), project.ID)
		if err != nil {
			return nil, err
		}
		environments = slices.DeleteFunc(
			environments,
			func(env db.Environment) bool {
				return slices.ContainsFunc(
					rows,
					func(row db.ArgocdConnection) bool {
						return row.EnvironmentID == env.ID
					},
				)
			},
		)
	}
	return environments, nil
}

func (h *ArgoHandler) chooseArgoEnvironment(
	w http.ResponseWriter, r *http.Request, project db.Project,
) {
	ctx := r.Context()
	var release *db.Release
	if id := argoReturnReleaseID(r); id > 0 {
		row, err := h.repo.Queries.GetRelease(ctx, id)
		if err == nil && row.ProjectID == project.ID &&
			row.Kind == "deployment" {
			release = &row
		}
	}
	targets, err := h.repo.ArgoTargets(ctx, project.ID)
	if err != nil {
		http.Error(w, "Cannot read ArgoCD targets", 500)
		return
	}
	deploy := DeploymentHandler{repo: h.repo}
	environments, err := deploy.availableEnvsForDeployPage(r, project, nil)
	if err != nil {
		http.Error(w, "Cannot read project lifecycle stages", 500)
		return
	}
	if release != nil {
		if err := deploy.argoPromotionStates(ctx, project, *release, targets, environments); err != nil {
			http.Error(w, "Cannot read ArgoCD promotion status", 500)
			return
		}
	}
	if err := pages.ArgoChooseEnvironment(project, release, environments, targets, r.URL.Path).Render(ctx, w); err != nil {
		http.Error(w, "Cannot render ArgoCD environments", 500)
	}
}

func (h *DeploymentHandler) argoPromotionStates(
	ctx context.Context, project db.Project, release db.Release,
	targets []repository.ArgoTarget, environments []pages.AvailableEnv,
) error {
	var pin db.ReleaseArtifact
	gitSnap, gitErr := h.repo.Queries.GetReleaseArgoGitSnapshot(
		ctx,
		release.ID,
	)
	if gitErr == nil {
		pin = db.ReleaseArtifact{
			ReleaseID: release.ID,
			ResolutionKey: repository.ArgoGitArtifactKey(
				gitSnap.ManifestPathsJson,
				gitSnap.SnapshotRevision,
			),
			Sha256: gitSnap.ArchiveSha256,
		}
	} else if !errors.Is(gitErr, sql.ErrNoRows) {
		return gitErr
	} else {
		var err error
		pin, err = h.repo.Queries.GetReleaseArtifact(ctx, release.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	for i := range environments {
		slot := &environments[i]
		index := slices.IndexFunc(
			targets,
			func(target repository.ArgoTarget) bool {
				return target.EnvironmentID == slot.Environment.ID
			},
		)
		if index < 0 {
			continue
		}
		var packagePin *db.ReleaseArtifact
		if targets[index].SourceMode == "package" {
			if pin.ReleaseID == 0 {
				slot.State = pages.GateState{
					Reason: "This release has no package to deploy.",
				}
				continue
			}
			packagePin = &pin
		}
		blocked, reason, needsApproval, err := gate.CheckArgoAndApproval(
			ctx,
			h.repo.Queries,
			project,
			release,
			slot.Environment.ID,
			packagePin,
		)
		if err != nil {
			return err
		}
		slot.State = pages.GateState{
			Deployable: !blocked, Reason: reason, RequiresApproval: needsApproval,
		}
		if packagePin != nil && !blocked {
			prior, err := h.repo.Queries.CountSuccessfulArgoPromotions(
				ctx,
				db.CountSuccessfulArgoPromotionsParams{
					ReleaseID: release.ID, EnvironmentID: slot.Environment.ID,
					RequirePackage: 1, ArtifactKey: packagePin.ResolutionKey,
					ArtifactSha256: packagePin.Sha256,
				},
			)
			if err != nil {
				return err
			}
			slot.State.AlreadyDeployed = prior > 0
		}
	}
	return nil
}
func argoEnvironmentProjectID(r *http.Request) int64 {
	id, err := strconv.ParseInt(r.FormValue("argocd_project_id"), 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

func redirectArgoEnvironment(
	w http.ResponseWriter,
	r *http.Request,
	environmentID int64,
) bool {
	projectID := argoEnvironmentProjectID(r)
	if projectID == 0 {
		return false
	}
	href := fmt.Sprintf(
		"/projects/%d/argocd/edit?environment_id=%d", projectID, environmentID,
	)
	if r.Header.Get(hxRequestHeader) == "true" {
		w.Header().Set(hxRedirectHeader, href)
		w.WriteHeader(http.StatusOK)
	} else {
		http.Redirect(w, r, href, http.StatusSeeOther)
	}
	return true
}

func (h *ReleaseHandler) argoReleaseMode(
	w http.ResponseWriter,
	r *http.Request,
	projectID int64,
) (string, bool) {
	targets, err := h.repo.ArgoTargets(r.Context(), projectID)
	if err != nil {
		http.Error(w, "Cannot read ArgoCD connection", 500)
		return "", false
	}
	for _, target := range targets {
		if target.SourceMode == "package" {
			return "package", true
		}
	}
	if len(targets) == 0 {
		return "", true
	}
	return "existing_source", true
}

func (h *ArgoHandler) ReleaseContext(w http.ResponseWriter, r *http.Request) {
	project, ok := h.project(w, r)
	if !ok {
		return
	}
	connection, err := h.repo.ArgoConnection(r.Context(), project.ID)
	if errors.Is(err, sql.ErrNoRows) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil && !errors.Is(err, repository.ErrArgoTargetRequired) {
		http.Error(w, "Cannot read ArgoCD connection", 500)
		return
	}
	releaseID, _ := strconv.ParseInt(r.URL.Query().Get("release_id"), 10, 64)
	var latest *repository.ArgoSyncRecord
	if releaseID > 0 {
		deployment, err := h.repo.Queries.GetLatestArgoSyncForRelease(
			r.Context(),
			db.GetLatestArgoSyncForReleaseParams{
				ProjectID: project.ID,
				ReleaseID: releaseID,
			},
		)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "Cannot read Application sync history", 500)
			return
		}
		if err == nil {
			record, err := h.repo.ArgoSyncRecord(
				r.Context(),
				project.ID,
				deployment.ID,
			)
			if err != nil {
				http.Error(w, "Cannot read Application sync history", 500)
				return
			}
			latest = &record
		}
	}
	if err := pages.ArgoReleaseContext(project, connection, latest, releaseID).Render(r.Context(), w); err != nil {
		http.Error(w, "Cannot render Application release context", 500)
	}
}
