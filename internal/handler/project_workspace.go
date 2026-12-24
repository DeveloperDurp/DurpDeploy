package handler

import (
	"database/sql"
	"net/http"
	"slices"

	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/views/pages"
)

func (h *ProjectHandler) GetProject(w http.ResponseWriter, r *http.Request) {
	id, err := parseProjectID(r)
	if err != nil {
		http.Error(w, "Invalid project ID", http.StatusBadRequest)
		return
	}

	project, err := h.repo.Queries.GetProject(r.Context(), id)
	if err != nil {
		if err == sql.ErrNoRows {
			http.Error(w, "Project not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	variables, err := h.repo.ListVariablesByProject(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	environments, err := h.repo.Queries.ListEnvironments(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	data, err := h.loadProjectPanelData(r, []db.Project{project}, environments)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	panel, err := h.buildPanelForProject(r, project, data, false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	panel.Inheritance, err = h.repo.InheritedVariables(
		r.Context(),
		project,
		variables,
	)
	if err != nil {
		http.Error(w, "Unable to load inherited variables", 500)
		return
	}

	credentials, err := h.repo.ProjectCredentials(
		r.Context(),
		id,
		variables,
		panel.Inheritance,
	)
	if err != nil {
		http.Error(w, "Unable to load credential status", 500)
		return
	}
	panel.CredentialStatus = repository.SummarizeCredentials(credentials)
	panel.ArgoTargets, err = h.repo.ArgoTargets(r.Context(), id)
	if err != nil {
		http.Error(w, "Unable to load ArgoCD targets", 500)
		return
	}
	envNames := make(map[int64]string, len(data.envsByID))
	for envID, env := range data.envsByID {
		envNames[envID] = env.Name
	}
	panel.AutoDeploy = repository.ResolveProjectAutoDeployStatus(
		project,
		data.stages[project.LifecycleID.Int64],
		envNames,
		len(panel.ArgoTargets) > 0,
	)
	for _, target := range panel.ArgoTargets {
		if slices.ContainsFunc(
			panel.Stages,
			func(stage pages.LifecyclePanelStage) bool {
				return stage.Environment.ID == target.EnvironmentID
			},
		) {
			continue
		}
		stage := pages.LifecyclePanelStage{
			Environment: db.Environment{
				ID: target.EnvironmentID, Name: target.EnvironmentName,
			},
		}
		panel.Stages = append(panel.Stages, populateStageView(id, stage, data))
	}
	if err := h.loadProjectPromotion(r, project, data, &panel); err != nil {
		if err == sql.ErrNoRows {
			http.Error(w, releaseNotFoundMessage, http.StatusNotFound)
		} else {
			http.Error(w, "Unable to load release promotion", http.StatusInternalServerError)
		}
		return
	}
	panel.ActiveRollout, err = h.repo.Queries.LatestActiveProjectRollout(
		r.Context(), project.ID,
	)
	if err != nil && err != sql.ErrNoRows {
		http.Error(
			w,
			"Unable to load active rollout",
			http.StatusInternalServerError,
		)
		return
	}
	page := pages.ProjectDetail(project, panel, variables, environments)
	if !isFragmentRequest(r) {
		page = pages.ProjectDetailPage(
			project,
			panel,
			variables,
			environments,
			r.URL.Path,
		)
	}
	if err := page.Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *ProjectHandler) loadProjectPromotion(
	r *http.Request,
	project db.Project,
	data *projectPanelData,
	panel *pages.LifecyclePanel,
) error {
	ctx, q := r.Context(), h.repo.Queries
	if !pages.CanDeploy(ctx) || !project.LifecycleID.Valid ||
		panel.Releases.LatestRelease == nil {
		return nil
	}
	choices, err := q.ListProjectPromotionReleases(ctx, project.ID)
	if err != nil || len(choices) == 0 {
		return err
	}
	selected := choices[0]
	if raw := r.URL.Query().Get("release_id"); raw != "" {
		id, err := positivePreviewID(raw, "release_id")
		if err != nil {
			return sql.ErrNoRows
		}
		index := slices.IndexFunc(
			choices,
			func(choice db.ListProjectPromotionReleasesRow) bool {
				return choice.ID == id
			},
		)
		if index < 0 {
			return sql.ErrNoRows
		}
		selected = choices[index]
		panel.SelectedReleaseID = selected.ID
	}
	panel.PromotionReleases = choices
	panel.PromotionRelease = selected
	release := db.Release{
		ID:        selected.ID,
		Version:   selected.Version,
		ProjectID: project.ID,
	}
	envs := lifecycleDeployEnvironments(
		data.stages[project.LifecycleID.Int64], data.envsByID,
	)
	if len(panel.ArgoTargets) > 0 {
		envs, err = argoDeploymentTargets(
			ctx, h.repo, project, &release, panel.ArgoTargets, envs,
		)
	} else {
		err = scriptDeploymentStates(ctx, h.repo, project, release, envs)
	}
	if err != nil {
		return err
	}
	applySelectedReleaseReadiness(panel, envs)
	target := nextDeploymentEnvironment(envs)
	if target.Environment.ID == 0 {
		return nil
	}
	active, err := q.HasActiveProjectEnvironmentDeployment(
		ctx, db.HasActiveProjectEnvironmentDeploymentParams{
			ProjectID: project.ID, EnvironmentID: target.Environment.ID,
		},
	)
	if err == nil && active == 0 {
		panel.Promotion = target
	}
	return err
}

// Keep the live deployment history, but show readiness for the selection.
func applySelectedReleaseReadiness(
	panel *pages.LifecyclePanel, envs []pages.AvailableEnv,
) {
	selected := panel.PromotionRelease
	if selected.ID == panel.Releases.LatestRelease.ID {
		return
	}
	for i := range panel.Stages {
		stage := &panel.Stages[i]
		stage.ReleaseUpdate = nil
		stage.AvailableVersion = selected.Version
		for _, env := range envs {
			if stage.Environment.ID == env.Environment.ID {
				stage.ReleaseUpdate = &repository.EnvironmentReleaseAvailability{
					UpdateAvailable:  !env.State.AlreadyDeployed,
					ReadyToDeploy:    env.State.Deployable,
					RequiresApproval: env.State.RequiresApproval,
					Reason:           env.State.Reason,
				}
				break
			}
		}
	}
}

// buildPanelForProject returns the lifecycle/env panel data for any project.
// filterEmpty=true drops envs with no deployments from free-floating projects —
// used by the projects list page so the at-a-glance strip stays signal-rich
// even when the system has many envs. The project detail page uses
// filterEmpty=false so users can see the full list of lifecycle stages or
// every env, including untouched ones, when picking a deployment target.
func (h *ProjectHandler) buildPanelForProject(
	r *http.Request,
	project db.Project,
	data *projectPanelData,
	filterEmpty bool,
) (pages.LifecyclePanel, error) {
	panel, err := h.buildEnvironmentPanel(r, project, data, filterEmpty)
	if err != nil {
		return panel, err
	}
	panel.Releases = data.releases[project.ID]
	for i := range panel.Stages {
		for _, state := range panel.Releases.Environments {
			if state.EnvironmentID == panel.Stages[i].Environment.ID {
				panel.Stages[i].ReleaseUpdate = &state
			}
		}
		if panel.Releases.LatestRelease != nil {
			panel.Stages[i].AvailableVersion = panel.Releases.LatestRelease.Version
		}
	}
	return panel, nil
}

func (h *ProjectHandler) buildEnvironmentPanel(
	r *http.Request,
	project db.Project,
	data *projectPanelData,
	filterEmpty bool,
) (pages.LifecyclePanel, error) {
	if !project.LifecycleID.Valid {
		return buildFreeFloatingPanel(project.ID, data, filterEmpty), nil
	}

	lc, loaded := data.lifecycles[project.LifecycleID.Int64]
	if !loaded {
		var err error
		lc, err = h.repo.Queries.GetLifecycle(
			r.Context(),
			project.LifecycleID.Int64,
		)
		if err != nil {
			return pages.LifecyclePanel{}, err
		}
		stages, err := h.repo.Queries.ListLifecycleStages(r.Context(), lc.ID)
		if err != nil {
			return pages.LifecyclePanel{}, err
		}
		data.lifecycles[lc.ID], data.stages[lc.ID] = lc, stages
	}
	stages := data.stages[lc.ID]
	views := make([]pages.LifecyclePanelStage, len(stages))
	for i, s := range stages {
		views[i] = populateStageView(
			project.ID,
			pages.LifecyclePanelStage{
				Stage:       s,
				Environment: data.envsByID[s.EnvironmentID],
			},
			data,
		)
	}
	return pages.LifecyclePanel{Lifecycle: lc, Stages: views}, nil
}

// buildFreeFloatingPanel preserves the loaded environment order. When
// filterEmpty is true, envs the project has not deployed to are dropped —
// the projects list page uses this so the dot strip stays signal-rich.
func buildFreeFloatingPanel(
	projectID int64,
	data *projectPanelData,
	filterEmpty bool,
) pages.LifecyclePanel {
	views := make([]pages.LifecyclePanelStage, 0, len(data.environments))
	for _, e := range data.environments {
		stage := populateStageView(
			projectID,
			pages.LifecyclePanelStage{
				Stage: db.LifecycleStage{
					EnvironmentID: e.ID,
					SortOrder:     e.ID,
				},
				Environment: e,
			},
			data,
		)
		if filterEmpty && stage.LatestAttempt == nil &&
			!data.releases[projectID].UpdatesAvailable {
			continue
		}
		views = append(views, stage)
	}
	return pages.LifecyclePanel{
		Stages: views, HasEnvironments: len(data.environments) > 0,
	}
}

// populateStageView finds the latest attempt and latest successful deployment.
func populateStageView(
	projectID int64,
	v pages.LifecyclePanelStage,
	data *projectPanelData,
) pages.LifecyclePanelStage {
	for _, row := range data.deployments[[2]int64{projectID, v.Environment.ID}] {
		deployment := row.Deployment
		if deployment.Status == "succeeded" &&
			row.IsCheck == 0 &&
			row.IsStepRetry == 0 &&
			v.LatestDeployment == nil {
			v.LatestDeployment = &deployment
			v.LatestVersion = row.Version
		}
		if v.LatestAttempt == nil {
			v.LatestAttempt = &deployment
			v.AttemptVersion = row.Version
		}
	}
	return v
}

type projectPanelData struct {
	releases     map[int64]repository.ProjectReleaseAvailability
	environments []db.Environment
	envsByID     map[int64]db.Environment
	deployments  map[[2]int64][]db.ListProjectPanelDeploymentsRow
	lifecycles   map[int64]db.Lifecycle
	stages       map[int64][]db.LifecycleStage
}

func (h *ProjectHandler) loadProjectPanelData(
	r *http.Request,
	projects []db.Project,
	environments []db.Environment,
) (*projectPanelData, error) {
	data := &projectPanelData{
		environments: environments,
		envsByID:     make(map[int64]db.Environment, len(environments)),
		deployments:  make(map[[2]int64][]db.ListProjectPanelDeploymentsRow),
		lifecycles:   make(map[int64]db.Lifecycle),
		stages:       make(map[int64][]db.LifecycleStage),
	}
	projectIDs := make([]int64, 0, len(projects))
	for _, project := range projects {
		projectIDs = append(projectIDs, project.ID)
	}
	environmentIDs := make([]int64, 0, len(environments))
	for _, env := range environments {
		data.envsByID[env.ID] = env
		environmentIDs = append(environmentIDs, env.ID)
	}
	rows, err := h.repo.ProjectPanelDeployments(
		r.Context(),
		projectIDs,
		environmentIDs,
	)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		key := [2]int64{row.ProjectID, row.Deployment.EnvironmentID}
		data.deployments[key] = append(data.deployments[key], row)
	}
	for _, project := range projects {
		if _, loaded := data.lifecycles[project.LifecycleID.Int64]; !project.LifecycleID.Valid ||
			loaded {
			continue
		}
		id := project.LifecycleID.Int64
		data.lifecycles[id], err = h.repo.Queries.GetLifecycle(r.Context(), id)
		if err != nil {
			return nil, err
		}
		data.stages[id], err = h.repo.Queries.ListLifecycleStages(
			r.Context(),
			id,
		)
		if err != nil {
			return nil, err
		}
	}
	data.releases, err = h.repo.ReleaseAvailabilityForPanel(
		r.Context(), projects, environments, rows, data.stages,
	)
	if err != nil {
		return nil, err
	}
	return data, nil
}
